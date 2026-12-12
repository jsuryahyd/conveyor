# Conveyor user guide

Conveyor is a local kanban board. You describe a task, Conveyor starts a Claude Code session for it in its own git worktree, and the session reports back when it stops. You review the result, comment to send it back, or mark it done.

This guide covers day-to-day use. For setup see the [README](../README.md); for the design see [tech-spec.md](tech-spec.md). Where the two disagree with the code, the code is right.

## Concepts

- **Task.** A card with a key (`CV-12`, the prefix is the `key_prefix` setting), a title, a description, one or more repos, a status, a priority, an optional model and agent, and a comment thread.
- **Run.** One launch of Claude for a task. A run has its own status (`launching`, `running`, `finished`, `failed`), a Claude session id, token counts, and the summary the agent wrote. A task usually has several runs. Runs started by the dispatcher are `auto`; sessions you start yourself in a task worktree are `interactive`.
- **Workspace and worktree.** Each task gets a folder `~/.conveyor/workspaces/<KEY>/` with one git worktree per repo, `<KEY>/<repo>`, on a branch named after the task title. The folder also holds `BRIEF.md`, which the agent reads first. A worktree branches from `origin/<default branch>` after a fetch, or reuses the branch if it already exists. A repo's **setup script** (Settings → Repos, or `conveyor repo setup <name> [script|-]`) runs with bash in each new worktree before the agent starts: stdin closed, 10 minute limit, output in `<KEY>/setup-<repo>.log`, `CONVEYOR_REPO`/`CONVEYOR_REPO_PATH` set. Use it to warm per-worktree caches, e.g. `direnv allow . && direnv exec . true </dev/null` so a nix-direnv dev shell is built before the agent needs it. A failing script fails the launch (the error carries the log tail) and runs again on the next launch.
- **Agent.** Optional. A named Claude Code agent (a prompt, optionally limited to one repo) that a task can run as. Its `model:` frontmatter line is the agent's default model: a task's own model wins, then the agent's, then `default_model`. `conveyor agent list|add|model`, or the Agents page.
- **Models.** The model pickers list the Anthropic Models API result when `ANTHROPIC_API_KEY` is set (`ANTHROPIC_BASE_URL` honoured), else a built-in list (`builtinModels` in `internal/core/models.go`; refresh it when models ship). A tier alias (`opus`, `sonnet`, `haiku`, `fable`) resolves to the newest id of that tier; `conveyor models` shows the list. Model names are not validated when set. If one is wrong, the Claude session fails at startup and the dispatcher moves the task to `needs_you` with a comment saying so (fix the model on the task, its agent or `default_model`, then comment to retry). A blank model means the default: the agent's, else `default_model`, else Claude Code's. `agent list` shows what an alias resolves to and `(default: X)` for a blank.
- **Learning.** A lesson an agent proposes at the end of a run. You accept or reject it; accepted ones go to Conveyor's own `repos/<repo>/LEARNINGS.md`, which every task on that repo loads, or, if you choose, into the repo's `CLAUDE.md` by a follow-up task.
- **Automation.** A cron schedule with an optional shell check that creates a task, comments on tasks, or runs a CLI command.
- **Connector.** A named shell command that opens a task worktree in an editor, terminal or other program.

## The board and the task page

The sidebar has Board, Epics (the board filtered to label `epic`), Learnings, Automations, Connectors, Agents, Logs and Settings (repos are a Settings tab). Press `g`, then `b`, `u`, `a` or `l`, to go to Board, Automations, Agents or Logs. Focus is not in the sidebar: it is a popup you open from the Cmd+K palette ("Focus") or with `conveyor ui go focus`.

The board has a column per status: Backlog, Todo, Running, Waiting on you, Failed (only shown when something has failed), Done, Cancelled and Archived. Waiting on you holds both `needs_you` (the agent is blocked; its card carries an orange "Needs you" badge) and `review` (the work is done, check it; no badge). Done and Cancelled are collapsed and show the last 7 days. Archived is collapsed and shows everything: it parks a backlog (or failed) task you want out of sight but not deleted; only a human moves a task there (Move to Archived) or back to Backlog/Todo, and no automation touches it. A bar above the board searches key and title (`/` focuses it, Esc clears), sorts every column by priority, last update, key or title (click the active sort again to reverse it), and filters by repo: click repo pills to show only those repos, combine several, Clear resets. Sort and repo picks are remembered; filtering is all in the UI. Focus is a single list of what wants your attention, in this order: needs_you, review, failed, running, todo.

The task page shows the description, the comment thread (yours, the agent's final replies, and system notes), the runs with their summaries and acceptance criteria, PR links per repo, and buttons to open a terminal, an editor or an app. Comments can include pasted images; they are saved under `~/.conveyor/workspaces/<KEY>/attachments`. In the comment and description editors, `@` autocompletes files tracked in the task's repos (its worktrees once created; files of non-primary repos as `../<repo>/path`) and `/` autocompletes skills and commands from the repos' and your `~/.claude/skills` and `~/.claude/commands`; rendered markdown colors `@file` and `/command` tokens. Suggestions are queried as you type (files are read from `git ls-files` each time, nothing is cached). On a task page, click an `@file` mention to open it in one of your configured editor apps or reveal it in Finder.

### Statuses

![Task lifecycle](diagrams/task-lifecycle.svg)

The diagram does not yet show reviving a cancelled task (cancelled -> backlog / todo); `internal/store/status.go` is the source of truth.

- **backlog**: parked. Nothing runs.
- **todo**: waiting for the dispatcher.
- **running**: a session is working on it.
- **needs_you**: the agent stopped without a final status block (it asked you something), or its session disappeared.
- **review**: the agent said it is done. If there is a PR, Conveyor watches it.

Before a `status: done` run can finish, the Stop hook's completion gate checks each repo this run changed (HEAD moved since the previous run ended, or a dirty tree) is committed, pushed, has a PR (and a changeset where the repo uses them), that its `CLAUDE.md` was read, that the brief's skills were loaded and that tests ran after the last code edit. Failures go back to the agent as its next prompt, once. Details and the ranked list of further checks: `docs/harness-checks.md`.
- **failed**: repeated failures. Comment to retry.
- **done**: finished, either by you or because every PR merged.
- **cancelled**: only you can cancel, from any status except done. You can revive a cancelled task by moving it back to backlog or todo.

Moving a task to done or cancelled also stops and removes its Claude background sessions. Its workspace (worktrees, `BRIEF.md`, attachments) is kept, so a revived task picks up where it left off; its next run starts a fresh session with a re-rendered brief.

## How dispatch works

One dispatcher runs per Conveyor home. It is part of the app, and `conveyor daemon` runs it in the foreground when the app is closed. A lock file (`dispatcher.lock`) keeps it to one; the app tries to take over every 10 seconds, so closing the daemon hands over to a running app.

Every `dispatch_tick_secs` (default 5, clamped 1-15) seconds, and whenever something wakes it (a comment, a status change, a run ending, the next automation due), the dispatcher:

1. Reaps runs. If a run's background session is gone from `claude agents`, after a 30 second grace, the run is marked failed ("session vanished") and the task goes to needs_you.
2. Every 60 seconds, checks PRs of tasks in review with `gh` (see below).
3. Runs due automations.
4. Launches `todo` tasks, highest priority first, up to `max_parallel` (default 3) at once. A task with new comments waits `comment_debounce_secs` (default 20) after the last one, so you can write several comments before it starts.
   Adding the label `approved` to a task queues a `spec approved` comment the same way; removing the label before a run takes it withdraws the comment (and a task that has run goes back to needs_you). It does not pass an epic's gate: use Approve for that.

To launch, it creates the worktrees, writes `claude-settings.json` and `BRIEF.md`, creates a run, marks the comments as consumed, moves the task to running and starts Claude:

```
claude --bg <prompt> --name <KEY> --settings <home>/claude-settings.json \
  --permission-mode bypassPermissions --strict-mcp-config [--model m] [--agent a] [--add-dir other-repos]
```

If the launch itself fails, the failure counter goes up and the task returns to todo. After `max_consecutive_failures` (default 3) in a row the task becomes failed with a system comment. Conveyor needs the repo to be trusted by Claude; the comment says so when that is the cause.

The agent works in the worktree and ends its last message with a status block:

```
<conveyor>
status: done | failed
summary: one paragraph
state: branch ..., PR #N, tests: pass|fail|not run
next: what remains
criteria:
- [x] AC1 - evidence
learning: only a repo-wide trap (not specific to one task or feature) that cost you >10 min and is not in CLAUDE.md/SKILL.md/LEARNINGS.md. Name the file or command. Feature-level facts go in that feature's SKILL.md or a code comment, not here. Omit the line otherwise. (repeatable line)
spawn: [todo] title of a follow-up task | its description
</conveyor>
```

Each `spawn:` line becomes a backlog sub-task (or a todo one the dispatcher starts, when the title starts with `[todo]`) with the parent's repos and the text after `|` as its description. A line without a description creates nothing and records a `spawn_failed` event, so no sub-task starts without context; `conveyor task new --parent` likewise requires `--desc`.

Without a block the agent is treated as asking you a question. `BRIEF.md` explains this protocol to the agent, along with the task, repos, latest runs and your comments. The `brief_extra_rules` setting adds your own rules to it. Its sections come in a fixed order and each is size-capped (about 24 KB in all, roughly 6k tokens); anything clipped stays reachable through the `conveyor` command the brief names. See `docs/research/brief-template.md`.

**Approach step.** On a task's first run, unless it has the `approach_discussed` label or its description has a line starting "Approach", the brief tells the agent to post a short Approach and end `needs_you` without changing code. Once you ack, the agent records the approach as `decision:` lines and builds. The Approach always leads with a `flow-player` diagram, `approach.html` next to BRIEF.md (cards and arrows, click a card to highlight what comes before and after) (agents can write in the task's workspace folder: it is an `--add-dir` of every session, and removing the worktrees clears it except `attachments/`), shown inline on the task page (in a sandboxed frame with no network): the layers it touches, the flow through them, new versus reused parts and the open decisions; arrows follow one grammar (database write: thick solid, filled head, `WRITE`; database read: thin dotted, open head, `READ`; other call or send: plain solid; failure: red dashed) and each carries a verb label instead of a legend; short text covers only what the picture cannot. The agent copies the plugin's `flow-player` skill (`skills/flow-player`) `player.html` and fills one `FLOW` object; the diagram has Play, Step and a narration line, and a picture with no order puts every arrow on step 1. Label a task `approach_discussed` when its approach is already settled (typically a sub-task created after the discussion) to skip it (`NeedsApproach` in `internal/brief`). If the Approach reply still carries a `status: done` block, the Stop hook skips the completion check and holds the task in `needs_you` anyway (`approachRun` in `internal/hook`; epics are exempt). The rule stays in BRIEF.md for the whole first run, so the task page re-rendering it mid-run does not drop it (`firstRun` in `internal/brief`).

**Loop step.** Every brief asks a run that wrote or reshaped code to loop before `status: done`: a subagent that has not seen its reasoning reviews the diff, another exercises the change when it has behaviour to run, the run fixes what is valid, for at most two rounds. Runs that only address PR review comments or make a small fix to a nearly done task are told to skip it. The Stop gate only checks, on a task's first code run, that a subagent ran after the last code edit (`harness.UnloopedEdit`); it cannot judge the review. Evidence, weaknesses and what may come next: `docs/loop-engineering.md`.

**Repo context comes first.** The session's working directory is the primary repo's worktree, a normal checkout of that repo, so Claude Code loads its `CLAUDE.md` and `.claude` skills, commands, agents and settings as usual. The brief tells the agent these are the authority on how to work in the repo, over its own defaults and generic user-level skills; only the worktree, PR and status block rules are Conveyor's. The task's other repos are attached with `--add-dir`, which does not load their `CLAUDE.md`, commands or agents, so the brief lists them (paths and one-liners) under "Other repos' context" for the agent to read when it works there. Gitignored files (`CLAUDE.local.md`, `.claude/settings.local.json`) are not in a worktree.

PR comments: the agent is told to start every PR or issue comment with `pr_comment_prefix` (default `ai agent: `), and a hook blocks `gh` comment commands that lack it.

## Task relations

Tasks can be related, as in Jira. Conveyor only stores the relations; an agent (for example an "engineering manager" that writes a spec and splits it) creates the tasks and hands work off itself, using the CLI that `BRIEF.md` describes.

- **Parent and sub-tasks**: `conveyor task new "..." --parent CV-1`. Without `--repo` a sub-task uses its parent's repos and primary repo, and without `--agent` its parent's agent; pass them to use different ones. In the New task dialog, pick a Parent: it prefills the repos, primary repo and agent from that task (still editable; picking another parent re-prefills, clearing it leaves the fields as they are). A sibling is just another child of the same parent. Child keys extend the parent's: CV-1A, CV-1B ... CV-1Z, CV-1AA, CV-1AB ... Grandchildren switch to digits so keys stay unambiguous: CV-1A1, CV-1A2 ..., then CV-1A1A. Top-level numbering (CV-2, CV-3 ...) ignores them.
- **Re-parenting**: `conveyor task parent CV-2 CV-1` makes an existing task a sub-task of another, `--none` clears it. Existing keys never change; only creating a task with `--parent` derives a CV-1A style key. A task can't become a sub-task of itself or of one of its own sub-tasks.
- **Links**: `blocks` and `relates`, shown from the other side as "is blocked by" and "relates to". A todo task that is blocked by a task not yet done or cancelled is not launched; the task page says why. Blocking loops are rejected: if A blocks B and B blocks C, then C can't block A. Label a task `stack` to let it start on unmerged work: its blockers in `review` stop blocking it, and before every run the dispatcher rebuilds each of its worktrees on its open blockers' branches (`harness.Restack`). The oldest blocker's branch is the base, the other blockers' branches are merged in, and the task's own commits are cherry-picked on top. Commits from where a blocker's branch used to be are dropped, so a blocker rewritten after review, or squash-merged, does not come back. Once every blocker is done, the base is `origin/<default>`. A worktree already on its bases is left as it is. This is all or nothing: if any repo is dirty, is mid-rebase, merge or cherry-pick, has a missing blocker branch or conflicts, no worktree moves, the run does not start, and the task goes to needs_you with a system comment that says why. The brief names the bases and says to open the PR against the first one and push with `--force-with-lease`. Merge commits on the task branch are not kept, so agents rebase instead of merging. Needs git 2.45 or later (`cherry-pick --empty=drop`). Epic sub-tasks ordered by `blocks` links usually want `stack`.

```
conveyor task link CV-1A blocks CV-1B
conveyor task unlink CV-1A blocks CV-1B
conveyor task label CV-1A add bug        # labels: shown on cards, filterable on the Board; `rm` removes
```

**Task messages**: `conveyor task message TO <text|-> [--from KEY] [--reply] [--ask|--note]` puts a system comment from one task in another's thread (`Service.Message`, source `task:FROM`, shown as "from CV-5"). `--from` defaults to the task whose workspace holds the cwd, so an agent session needs no flag. From an agent session, `task comment` on another task's key (without `--as`) is sent this way too, from the session's task. It goes through the same inbox as any comment: a running or todo target reads it with its next run, a finished one is requeued, and the command prints which. A backlog or cancelled target is refused with an error, never silently dropped. It is not a human comment.

With `--reply`, Conveyor (not the agent) guarantees an answer: when the run that read the message ends, the dispatcher tick (`Service.TickReplies`) sends that run's final message back to the sender as "reply from KEY", or "KEY stopped: <status> – <reason>" when the run failed, ended without `status: done` or the task was cancelled. The reply is a plain message (never `--reply` itself), delivered like `--ask` if the sender's PR is merged. `comments.replied_at` is set before sending, so a reply is sent at most once, also across restarts. Cap: at most 3 `--reply` messages between the same two tasks (either direction) since the last human comment on either; the 4th is refused until a human comments.

**Epics** (docs/epic-builder.md): `task new --epic` labels the root `epic` + `epic:<name>` (name unique among open epics). After charting, the epic waits in needs_you until `conveyor epic approve KEY` (or a human comment `approve`) starts flow 1 at stage `decide`; label `epic_gate:off` skips the wait. The dispatcher wakes an epic with a system comment when its sub-tasks have all settled; only `conveyor epic restart KEY --reason` abandons a flow (cancels open sub-tasks, starts the next flow at `spec`). Agents in epic runs cannot `gh pr merge`. Stage logic lives in the `epic` skill (`skills/epic/`, planner adapters in `skills/epic/planners/`), installed with the plugin; `plugin install` also seeds a user agent `epic-builder` whose prompt only loads it (never overwritten). The brief of a labelled task adds a `Labels:` line and, from them, the epic/stage/flow line (a root run is told to start with `epic status`; a child run to skip `epic status` and `epic check` unless asked and to lead its summary with the answer), the rule for its `epic_kind:` "Load these skills before starting" from `skill:*` labels, the browser-test rule for `test:browser`, and for `reply:asd-ste100` a rule to write the Approach, PR text and replies, and for `spec:asd-ste100` a rule to write spec files, in ASD-STE100 Simplified Technical English and to check that text in the review step of any playbook. `test:browser` also launches the run (and each resume) with `--chrome` so the claude-in-chrome tools are available; a resume without the flag loses them. Dispatcher launches only: the manual Resume / New-session commands shown in the UI do not add `--chrome`, and the agy runner ignores it.

**Epic view** (`e` on a task page, the sitemap icon on board cards and the task header, or sidebar *Epics* = board filtered by `label:epic`): sub-tasks as cards in a group per parent, layered by `blocks`. Cards edit agent, model, skills and kind; drag handle to handle to add a `blocks` link, select an edge and press Backspace to unlink, `+` on a group adds a sub-task. Header: stage pipeline, n/m done, wants-you count, Approve plan at the gate, Restart (reason required). Updates live on `db:changed`.

`conveyor task show` lists the parent, sub-tasks and links. The task page has a Relations section right below the description with the same: parent, sub-tasks and links, each with a trash icon to remove it, plus a row to add "blocks", "is blocked by", "relates to", "is parent of" or "is sub-task of". The picker lists only open tasks (done and cancelled are left out) with each task's status. Tasks that would form a loop, or are already related that way, are greyed out; for "is parent of" so is any task that already has a parent (marked "has parent"), so the UI never silently moves a sub-task. Re-parent explicitly with `conveyor task parent` or from the child's own page. Board cards show the parent key.

## Comments, resume and fresh sessions

A comment from you, or a system note, on a task in needs_you, review, failed or done puts it back in todo, and the dispatcher launches it again. A comment on a running task is queued (marked "queued" in the thread) and sent with the next run: when the run stops or its session vanishes, the task goes to todo instead of review or needs_you. A comment on a backlog or todo task just waits. Until a run receives it, your comment shows an edit icon that moves it back into the editor.

The description can be edited in any status (pencil on the task page, or `conveyor task set KEY --desc ...`). Each edit keeps the previous version and who replaced it: `human` for the UI or a plain terminal, `agent:<KEY>` for `task set` run inside a Conveyor agent session (detected from `CONVEYOR_HOOKS`/`CLAUDECODE` and the session's `workspaces/<KEY>` cwd). The task page pages through the versions like an edited comment (`< Current >`, dashed border on an old one). An edit posts no comment. Before every run the dispatcher runs the start check (`brief.RunPrecheck`; `conveyor task precheck KEY` prints it): it compares the last run's start, BRIEF.md's mtime and the latest description edit, and adds its decision to the run's prompt. The run is told to re-read the description, quoting the version its last run saw, only when someone other than the task's own agent edited it since that run started. An agent's edit of its own description wakes nothing. An edit by someone else while a run is live sends the task back to todo when the run stops, as a new comment would. An edit alone does not relaunch a finished task; comment to start a run.

**Stop run** (link beside the running timer, asks to confirm; or `conveyor task stop KEY`) marks the run failed ("stopped"), moves the task to needs_you (todo if comments are queued) and stops and removes the background Claude session. Comment to resume.

Once one of a task's PRs is merged, a comment on it no longer simply reopens it: a task keeps one branch and at most one PR per repo. The app asks what the comment is for:

- **More work** (the default, and what the CLI and automations do): Conveyor creates a follow-up sub-task (`CV-9` → `CV-9A`, in todo, same repos and agent, a fresh branch from the default branch) whose description is your comment, closes the original as done, and says so in a system note on both threads. The follow-up's `BRIEF.md` carries the parent's description, acceptance criteria, latest run, run summaries and comments, so its agent starts from where the parent ended without the parent's transcript.
- **A question** (`conveyor task comment KEY "..." --ask`; from an agent session the comment is authored as agent and never requeues, `--as human` overrides; on another task's key it is sent as a task message): the task is requeued with a system note telling its agent to answer without changing code or opening a PR.
- **Just a note** (`--note`): the comment is saved and nothing runs.

When the dispatcher launches a task that already has runs, it chooses between:

- **Resume**: stop the old background session and run `claude --bg --resume <session>` with only the new comments as the prompt. Used when the latest auto run finished, its session is known, and its peak context was below `resume_threshold` (default 60000 tokens). Not used, so the session starts fresh, when the last run failed (until a run reports done) or for an epic root in stage `build` or `verify` (it is about to check the AC against the work): a session judging its own failed attempt or its own plan tends to repeat it.
- **Fresh**: a new session that reads `BRIEF.md`, which carries the summaries of recent runs and your comments. Used otherwise.

To choose yourself, start a comment with `#fresh` or `#resume` (CLI, app or Slack; the latest pending one wins). `#fresh` always starts a new session; `#resume` resumes regardless of `resume_threshold` and those rules, as long as the last auto run finished with a known session.

## Working with agents: you own the approach

The rule Conveyor is built around: **help the human get things done, not make them weaker. The agent types; the human owns the approach.** Standards in the codebase and skills don't replace your call on which module, which existing API and what names. Tasks that skipped that call took about 8 PR rounds instead of one short plan (`docs/research/cv-117b-117i-study.md`).

**Decisions.** A run's status block can carry `decision: what — why` lines. Each is stored on the task as `D<n>` and listed under `## Decisions` in every later `BRIEF.md`, so it survives `#fresh`. Manage them with `conveyor task decision KEY list | add "what — why" | rm D<n> | dispute D<n> "reason" | undispute D<n>`, or from the task page. A `finding: fact (source: review|CI|test|human)` line records something nobody planned for that came to light along the way; it is stored beside decisions (`kind` finding), listed under `## Findings` in the brief and shown with the decisions on the task page ("Decisions & Findings"). An agent that thinks a decision is wrong writes `dispute: D<n> | reason` instead of quietly undoing it.

Habits that keep you in touch with the code:

- **Approve the approach.** Spend about 5 minutes on the first-run Approach (see "Approach step" above): which module, which existing API, what names. Approving it is the one thing only you can do; your ack becomes Decisions.
- **Read the first diff yourself, before the bots.** Bot rounds polish whatever shape exists. One look at round 1 catches the wrong module, a bool flag or a lookup on every call.
- **State decisions as decisions.** Write "Decision: X because Y" (or `task decision add`), and mark a question as a question so it isn't read as an order.
- **Turn style corrections into skill lines.** A correction fixes one PR; ask the agent to add it to the repo skill and the next task follows it.
- **Batch feedback.** One comment with every point, not one per run: each comment is a run, and each run re-derives context.
- **Use `#fresh` only after decisions are recorded.** A fresh session knows only what `BRIEF.md` holds.

## Interactive sessions and terminals

The app has embedded terminals on the task page: a shell in the worktree, or one of the actions below. Output survives switching away (a 256 KB replay buffer), and terminals are closed when the app quits. From the CLI, `conveyor task open KEY` opens an external terminal instead, through the `terminal_template` setting.

Actions on a task:

- **attach**: `claude attach` to the live background session of an active run. `conveyor task attach KEY`.
- **resume**: `claude --resume <session> --settings <home>/claude-settings.json` on the latest session.
- **fresh**: a new interactive `claude` that is told to read `BRIEF.md` and wait for your instructions.
- **shell**: a login shell in the worktree.

Sessions you started by hand in a worktree also appear on the task page, found by scanning `~/.claude/projects` for that worktree path.

With the Conveyor plugin installed (below), those manual sessions are also recorded as interactive runs, and replying to a task in needs_you moves it back to running.

## Hooks

![Hook and event flow](diagrams/hook-flow.svg)

Sessions report back through Claude Code hooks, which run `conveyor hook <Event>`. Conveyor-launched sessions get them through `--settings`. For sessions you start yourself, install the Conveyor plugin:

```
conveyor plugin install     # status | install | uninstall [claude|agy]; `conveyor hooks ...` is an alias
```

For Claude Code it writes `~/.claude/skills/conveyor/`, a skills-dir plugin Claude Code loads as `conveyor@skills-dir` (no marketplace step): `UserPromptSubmit`, `Stop` and `Notification` hooks plus the `conveyor`, `epic`, `conveyor-drift`, `write-migration` and `flow-player` skills (the ones embedded in `skills/skills.go`; `scripts/install.sh` runs `conveyor plugin install claude` and copies only the other `skills/` to `~/.claude/skills`). The PR prefix hook is not in it, so it never affects your other Claude sessions. Hooks ignore any session whose directory is not under `~/.conveyor/workspaces/<KEY>`. Claude Code doesn't dedupe a plugin hook against the same `--settings` hook, so Conveyor's `--settings` set `CONVEYOR_HOOKS` and the plugin's copy exits early there. Installing or uninstalling also removes the older install (hooks in `~/.claude/settings.json`, `~/.claude/skills/epic/`); while it is still there, or a file is missing or stale, the status is `outdated`.

For Antigravity (`agy`), it writes `~/.gemini/config/plugins/conveyor/`, containing `plugin.json`, `hooks.json` (`PreToolUse`, `Stop`), `skills/` (`conveyor`, `epic`, `conveyor-drift`, `write-migration`, `flow-player`) and `agents/` (`epic-builder` from `examples/agent-plugin/agents/`). The Connectors page shows the status per tool with install, update, and uninstall buttons.

## Learnings

At the end of a run the agent can add `learning:` lines. Each becomes a proposed learning on the Learnings page, linked to its task and repo.

- **Accept** with the default target `local` appends the learning to `~/.conveyor/repos/<repo>/LEARNINGS.md` and marks it applied. Nothing is written to your repo; edit that file to change or drop a learning.
- Every launch writes the task's repos' `LEARNINGS.md` into `workspaces/<KEY>/CLAUDE.md`. That folder is above the session's working directory, so Claude Code loads it on its own.
- **Accept** with a repo file as target (`CLAUDE.md`, a skill) is for the few lessons the whole team should share: it only marks the learning accepted until you Apply it.
- **Apply** (per repo) creates one todo task, "Apply learnings to <repo>", whose description lists the accepted learnings with their target files. Its agent edits those files and opens a PR like any other task. The learnings are marked applied. If an identical task is already pending, it is reused.
- **Personal** learnings (no repo) are not applied by a task. The page shows them for you to paste into `~/.claude/CLAUDE.md` yourself.
- **Reject** and **edit** work on proposed ones.

```
conveyor learning list [--status s]
conveyor learning accept ID [--target local|f]
conveyor learning apply [--repo r]
```

## Automations

An automation has a name, a standard 5-field cron schedule, an optional shell precheck, a kind and a JSON argument. The dispatcher checks on every tick and at the next due time. After downtime a missed run fires once. The precheck runs with `sh -c` (60 second limit); a non-zero exit skips the run, and its output (up to 8 KB) can be used as `{output}` in the arguments. The last run time and result are shown on the page.

Kinds:

- `create_task`: `{title, description, repos, agent, start}`. `agent` is optional (a Claude agent name, as on a task).
- `comment`: `{task_key | task_status, body, pr_review?}`. `pr_review: true` marks the comment as PR review feedback, so the task starts a fresh session unless its last run was also a PR review (a connector automation sets it the same way in `action_arg`). With `task_status` it comments on every task in that status, running the precheck once per task with `CONVEYOR_TASK_KEY`, `CONVEYOR_TASK_BRANCH` and `CONVEYOR_TASK_PR` set.
- `cli`: `{args}`, run as a `conveyor` command.

Built-in templates: `pr-sweep` (every 15 minutes, comments on tasks in review that have new PR reviews) and `state-backup`:

```
conveyor automation add --template pr-sweep
conveyor automation add --template state-backup   # every 6 hours: conveyor state backup --keep 5
conveyor automation add NAME --schedule "0 9 * * 1-5" --kind create_task --arg '{"title":"Daily check","repos":["my-repo"],"start":true}' [--precheck CMD]
conveyor automation list | enable NAME | disable NAME | run NAME | rm NAME
```

**Conveyor doctor.** `scripts/install.sh` installs the `conveyor-doctor` skill (`skills/conveyor-doctor`) to `~/.claude/skills` and, when the Conveyor checkout is a registered repo, adds the `conveyor-doctor` automation: every Monday at 09:00 it creates and starts a "Conveyor doctor: weekly run review" task. Its agent samples the week's longest, shortest, failed and most-commented runs, reads their briefs, transcripts and threads plus recent logs, has a fresh subagent restate a few briefs to catch ones that don't stand alone, checks this guide, the conveyor skill and `CLAUDE.md` against the code, and proposes fixes (doc drift is fixed in the same PR): a PR to Conveyor's default prompts, `conveyor config set` commands for your own settings, backlog tasks for other repos' `CLAUDE.md`, and learnings. Run it now with `conveyor automation run conveyor-doctor`; turn it off with `conveyor automation disable conveyor-doctor`.

**Pruning.** The built-in `prune-closed` automation (seeded once, daily at 03:17; disable or `automation rm` it to opt out) removes the workspace (git worktrees) of done/cancelled tasks last updated more than 7 days ago, then soft-deletes those tasks: the task row stays, hidden from every view, so its key is never reused, while its runs and comments are deleted; it also removes every Slack thread link whose task no longer exists. A task labelled `archived` keeps its row; only its workspace goes. A workspace with uncommitted or untracked changes is left alone, with its task, and retried on the next run. Its last result shows the counts.

**Reserved labels.** `approved` and `archived` always exist and carry behaviour. Other spellings of them (`Archived`, `APPROVED`) are rejected.

**Database backups.** `scripts/install.sh` adds the `state-backup` automation (the `state-backup` template): every 6 hours it runs `conveyor state backup --keep 5`, which copies the whole `conveyor.db` (tasks, runs, comments and everything `state export` carries) to `<home>/backups/conveyor-<UTC time>.db` with SQLite `VACUUM INTO` and deletes all but the newest 5. To restore, quit the app and daemon and copy a backup over `<home>/conveyor.db` (remove `conveyor.db-wal` and `conveyor.db-shm` first).

**Doc drift.** `scripts/install.sh` also adds the `conveyor-drift` automation (same registered-repo condition): every Wednesday at 09:00 it creates and starts a "Conveyor docs: drift check" task that runs the plugin's `conveyor-drift` skill (`skills/conveyor-drift`). Its agent checks this guide, the conveyor skill and `CLAUDE.md` against the code (commands and flags, settings and defaults in `internal/store/settings.go`, named functions and files), fixes the docs to match the code in one PR, lists suspected missing features it didn't fix, or reports "No drift detected". Run it now with `conveyor automation run conveyor-drift`.

## Connectors

Every connector is a manifest connector. `app add --command` (and the New connector form) wraps a shell command in a one-action manifest, replacing `{cwd}` with the quoted worktree path and `{key}` with the task key; apps from older versions are converted on start. The Connectors page offers presets detected on your Mac (editors, terminals, git clients, Finder). Apps show up as a row of icons on each repo of the task page; hover for the name. A launched icon flashes a check or a cross, and Graft shows a green dot while it runs for that worktree (click again to stop it).

```
conveyor app presets
conveyor app add Cursor                        # preset
conveyor app add Zed --command 'zed {cwd}'
conveyor app add --from-app "Visual Studio Code" [--replace]   # manifest connector from an installed .app
conveyor app open Zed CV-12 [--repo r]
```

**Re-entry guard.** Every action runs with `CONVEYOR_ACTIONS` listing the `app/id` chain being run; `conveyor connector run` exits 1 if its action is already in that list, so an action that runs itself (directly or through others) fails instead of looping.

**Quick actions.** A connector with the Quick action switch on (`--output`) is not an opener: it runs to completion in the task's primary worktree, and its output shows as a toast (or is printed by `conveyor app open`). It appears as a button in the task sidebar. There are no special variables beyond `{cwd}` and `{key}`; scripts get anything else from the CLI, for example `conveyor task sessions KEY [--json]`, which lists the task's Claude session ids (Conveyor runs plus sessions you started in its worktrees). A task's Claude cost through [ccusage](https://github.com/ryoppippi/ccusage) (needs `npx` and `jq`, takes a few seconds):

```
conveyor app add Usage --output --command 'ids=$(conveyor task sessions {key} --json) && npx -y ccusage session --json --offline | jq -r --argjson ids "$ids" '"'"'[.session[] | select(.period as $p | $ids | index($p))] | "Claude usage: $\((map(.totalCost) | add // 0) * 100 | round / 100) across \(length) of \($ids | length) sessions"'"'"
```

**Manifest connectors.** A manifest (`conveyor app install FILE`, or the Connectors page) declares actions placed in UI slots (`global_nav`, `task_sidebar`, `board_card`), plus agents and automations installed with the app. Run scripts use `${{ var }}` placeholders (`task.key`, `worktree.path`, ...). A manifest may set `check`, a shell sample run (30 s limit); install fails and stores nothing if it exits non-zero (the bundled `acli` example checks `acli --version`). An action can carry a `confirm` text, asked before it runs or starts its service (never before stopping). An action can carry an `icon` (a `data:image/` URL) to show as an icon button, and `"timeline": true` to log an `app` entry in the task's timeline each time it runs for a task. Version 4 adds `inject`, plain text added for every task while the app is enabled: `prompt` (appended to each launch prompt), `brief` (an `## App: <name>` section of BRIEF.md) and `review` (appended to the comment that hands PR review feedback to the agent).

An action's icon is either `icon` (an inline `data:image/` URL: base64 PNG, or SVG with `%23` for `#`) or `iconPath` (an absolute or `~/` png, jpg, gif, webp, svg or icns file of at most 1 MB (icns is converted to png), or a macOS `.app` bundle whose icon is extracted, e.g. `/Applications/Visual Studio Code.app`). Installing copies an `iconPath` file to `<home>/app-icons` and stores the manifest pointing at the copy, so the original can move or be deleted; uninstall removes the copy. Export (`ExportApp`, state export) inlines the icon so manifests move between machines.

An action is a long-running **service** at a place when `services` has an entry for that place: its `status` script (exit 0 = running) lights a green dot, and a click then runs `stop` instead of `run`. Each place has its own service, so one action can run a different service in the task sidebar than on board cards, and an optional per-place `run` replaces the action's `run` there. Places without an entry are plain buttons.

```json
{"version": 2, "name": "Preview", "actions": [{"id": "preview", "label": "Preview", "places": ["task_sidebar", "board_card"],
  "run": "cd ${{ worktree.path }} && make serve &",
  "services": {
    "task_sidebar": {"status": "lsof -ti :3000", "stop": "kill $(lsof -ti :3000)"},
    "board_card":   {"run": "cd ${{ worktree.path }} && make storybook &", "status": "lsof -ti :6006", "stop": "kill $(lsof -ti :6006)"}}}]}
```

`conveyor app run APP ACTION [KEY] --place p` runs an action as shown at a place. Manifests carry a `version` (current: 4; absent means 1). Older versions keep working: a version 1 action's single `service` becomes the service at each of its places.

**Connector settings (v3).** A manifest may declare `settings`: `{key, type, default, description, options}` with `type` one of `string`, `boolean`, `number`, `enum` (`options` lists the choices); keys match `[a-z0-9_]+`. The Connectors page shows a Settings icon for such apps that opens a modal to edit them; values are stored per app in the DB (`connectors.settings`) and scripts read them as `${{ setting.key }}` (shell-quoted; booleans are `true`/`false`). Unsaved settings use the default. Uninstalling or replacing an app drops its values. The bundled Review webhooks app has one boolean per forwarded GitHub event; the listener reads them when it starts, so restart it after a change.

Not yet: connector hooks (a connector reacting to task events). Later, Claude itself could be a connector: the agent that works a task would come from a manifest, with other agents (Codex, Gemini CLI, ...) installed as alternative apps instead of being built in.

## Pull requests

For tasks in review, every 60 seconds Conveyor runs `gh pr list --head <branch>` in each repo and stores the PR URL and state. If every PR is merged or closed and at least one merged, the task moves to done. If every PR was closed without merging, a system comment is added and the task goes to needs_you. `conveyor task sync KEY` does this once, on demand. You can also attach a PR by hand: `conveyor task set KEY --repo r --pr URL`.

### Review webhooks (opt-in)

PR review checks run on push and a backoff (30 min, 2 h, 8 h). Each check sends review feedback newer than the last check, plus every unresolved inline thread whose last comment is not an `ai agent:` reply, however old, so the agent replies in each thread it handled. The agent never resolves a bot's thread in the same pass: the bot resolves it itself, and when a later check shows the bot's reply after the agent's and it agrees, the agent resolves it (the feedback shows the thread id). For human reviewers the agent acknowledges, does the work and replies, never asks the reviewer anything (an unclear request gets only `clarification needed`, and the question goes to the owner as a `Decision needed:` final reply, which reaches Slack through the needs_you notification), and never resolves their threads. Each check also reads the head commit's check runs: failed or timed-out ones, and merge conflicts, go into the same system comment that requeues the task, once per head sha and failing set (a repeat check stays quiet). The failing check names (JSON list, `[]` when green) are stored with the head sha, review state and unresolved count in `epic_flow_prs` for epic tasks (`conveyor epic prs`). For instant checks, Conveyor starts the review-webhook listener by itself (under the id of the enabled connector whose action runs `conveyor review-webhook`, found by manifest so a variant with another id shares one instance; `review-webhooks` when none is installed) while an epic task (label `epic` or `epic:<name>`) is unfinished; for non-epic tasks, add the bundled **Review webhooks** example from "Detected on this Mac" on the Connectors screen (or `conveyor app install examples/review-webhooks.json`). Once started (by an epic or the app), Conveyor runs `conveyor review-webhook` itself: a listener on `127.0.0.1` (random port, pid in `<home>/apps/<app-id>.pid`, log `logs/app/<app-id>.log`; the id is the manifest `id`, else its name as a slug, and is `${{ app.id }}` in scripts so two versions of an app can run side by side) plus one `gh webhook forward` per repo with an open PR of any unfinished task (needs `gh extension install cli/gh-webhook` and admin on the repo; GitHub allows one forward per repo, so a leftover hook fails a forward with `422 Hook already exists`, so the listener deletes the repo's old `gh webhook forward` hooks before each forward; needs the `admin:repo_hook` token scope). No tunnel (ngrok etc.) is needed: `gh webhook forward` registers a hook that GitHub relays over a websocket the extension opens outbound, and Conveyor's listener only receives from that local process. A review or review comment schedules that task's check for now. Without an open epic, the app or the extension, tasks keep the timed checks. `--status` exits 0 when running; `--stop` stops it (Conveyor restarts it within a minute while the app is enabled (its service is `"autostart": true`, which the dispatcher honors for any app) or an epic is open; uninstall the app and finish the epic to opt out).

## Driving the open app from the CLI

`conveyor ui go` moves the running app (and raises its window) without touching the mouse, so a shell alias, Raycast or a voice tool can navigate it:

```
conveyor ui go CV-128                  # same as: ui go task CV-128
conveyor ui go board --label epic      # also --repo R
conveyor ui go epic CV-120 --task CV-120B
conveyor ui go learnings|automations|apps|agents|logs|settings|focus
conveyor ui go automations --q CV-128  # prefill the search box
conveyor ui palette "review"           # Cmd+K, prefilled
conveyor ui current [--json]           # what the app shows now
```

A bad task key or view name fails at once (exit 1). If the app does not pick the request up within 3 seconds the command prints `Conveyor app is not running` and exits 3; a request is never replayed later.

**`@` is the task you are looking at.** A positional argument that is exactly `@` becomes the task open in the app (the task page, or the task modal on an epic page, else the epic itself): `conveyor task move @ review`. With the app closed, or no task open, the command exits 3.

The app writes its current view to `<home>/ui-state.json` on each navigation.

**`conveyor actions [KEY|@] [--json]`** lists everything a tool can run, each with a ready `argv`, so it needs no hard-coded Conveyor knowledge. Kinds: `builtin` (the moves a human may make from the task's status, `stop` while running, `task open --shell|--resume|--fresh`, `comment` with `needs_text`: replace `{text}` in argv), `app` (each enabled connector's `task_sidebar` and `board_card` actions, plus `app open`; `confirm` comes from the manifest) and `nav` (`ui go` task and epic). Without KEY it lists only what needs no task: `ui go` views, `ui palette`, and `global_nav` connector actions. `confirm` is a contract for the caller; the CLI never prompts. `cancel`, `done` and `stop` always carry it.

**Check PR** is not built in: install the bundled `examples/pr-check.json` (Connectors > Detected, or `conveyor app install examples/pr-check.json`). Its `check` action runs `conveyor epic review-check KEY` and shows the result, so `conveyor app run "PR check" check @` and `actions` pick it up. It runs even when the task has no PR; the output then says so.

## Remote backend

Conveyor can run headless on a machine that stays on (an EC2 instance, a home server) while your laptop is closed. `conveyor serve` is the desktop app without a window: the same DB, dispatcher (so Slack, Jira polling, automations and PR sync keep running), worktrees, `claude` sessions and embedded terminals, shown over HTTP instead of in a Wails window. The device you look at it from holds no state.

**On the server** (needs `git`, `gh` and `claude` installed and logged in, as on a laptop):

```
conveyor plugin install claude            # hooks and skills
conveyor serve [--addr 127.0.0.1:7340]    # foreground; put it under systemd, tmux or nohup
```

The binary carries the UI. Build it where the frontend is built, after `scripts/install.sh` or `npm run build` in `frontend/` (for a Linux server from a Mac: `GOOS=linux GOARCH=amd64 go build -o conveyor ./cmd/conveyor`, then copy it over). `serve` warns at start when it was built without the UI.

**From your device:**

```
ssh -L 7340:127.0.0.1:7340 you@server     # the tunnel is the transport
ssh you@server conveyor otp               # prints a one-time code
```

The first command is ssh port forwarding: while it stays open, `localhost:7340` on your machine is carried through ssh to `127.0.0.1:7340` on the server, where `conveyor serve` listens (`-L <local port>:127.0.0.1:<server port>`; add `-N` for a tunnel with no shell, `-i key.pem` for EC2). Open `http://localhost:7340` in a browser on your machine and enter the code. The browser tab is the client for now; "Connect to remote" in the desktop app is a follow-up.

- **Security.** The port can run commands as you (agents run with `bypassPermissions`), so `serve` binds loopback only and refuses any other address; there is no TLS or password of Conveyor's own. SSH is the credential: only someone with a shell on the server can mint a code. A code is 8 digits, lasts 60 seconds, works once and is dropped after 5 wrong guesses. Requests with a non-loopback `Host` or a foreign `Origin` are refused. The browser session is a cookie on `localhost`, which browsers send to every port of `localhost`, so do not open a local server you do not trust in the same browser while logged in.
- **One session.** Logging in while another client is connected asks "take over?"; on yes the old client is told and logged out. Restarting `serve` ends the session (running tasks are not affected); log in again with a new code.
- **What runs where.** Everything acts on the server: "Open in Terminal" and "open in editor" actions, connector actions and graft run there (and fail on a machine without a desktop); the embedded terminals work. Export/import state and export manifest have no file dialog; use `conveyor state export|import` and `conveyor app export` over ssh. `conveyor ui go` on the server moves the connected client.
- **Not both at once on one home.** The desktop app and `serve` can share a home (one holds the dispatcher lock), but embedded terminals belong to the process that started them.

## Settings

Settings are in the app (Settings page) or `conveyor config list|get|set`. Secret settings (keys containing `token`, `secret` or `password`, or ending `_key`) are masked in `config list` (first 4 characters + `****`) and `config get` refuses them; add `--reveal` to print them.

- **General**: `key_prefix` (CV), `user_name`, `default_model`, `default_runner` (`claude`, or `agy` for Antigravity; a task can override it with `--runner`; `conveyor detect [--fix]` shows the installed runners).
- **Chat** (Slack bridge, see [slack.md](slack.md)): `chat_enabled` (on), `chat_transport` (slack), `chat_statuses` (`needs_you,review,done,failed`) and the `slack_*` tokens and ids.
- **Dispatch**: `dispatch_tick_secs` (5, clamped 1-15), `max_parallel` (3), `resume_threshold` (60000), `comment_debounce_secs` (20), `max_consecutive_failures` (3).
- **External terminal**: `terminal_template`, the command for external terminals (`{cwd}` and `{cmd}` are substituted; default uses macOS Terminal).
- **Prompts**: `pr_comment_prefix`, `brief_extra_rules`, and `prompt_fresh` / `prompt_resume` to replace the launch prompts (placeholders `{key}`, `{title}`, `{brief}`, `{comments}`). Empty means the built-in prompt. The page also shows the status block protocol the agent is given.
- **Repos**: registered repos and their setup scripts (see Workspace and worktree).
- **Moving to a fresh install**: `conveyor state export [file]` / `import <file> [--repo A=name]` (or the Export state / Import state buttons on Settings → General, which import without repo mapping) carries settings, connectors, automations and user agents as JSON; repos are never exported (automations get placeholders `A`, `B`, ...), import only adds what's missing, and `scripts/uninstall.sh` saves it to `<home>/state.json` for the next `install.sh` to pick up.

## CLI cheat-sheet

Global flag: `conveyor [--home dir] <command>`. Running a command with no arguments prints its usage. List and show commands take `--json`.

```
conveyor repo add <path> [--name n]       conveyor repo list | rm <name> | setup <name> [script|-] | check <name> [command|-]

conveyor task new "<title>" --repo a[,b] [--primary r] [--desc t | --desc-file f]
                  [--todo] [--model m] [--agent a] [--runner r] [--parent KEY] [--priority n]
conveyor task list [--status a,b]         conveyor task show KEY [--thread] [--runs]
conveyor task comment KEY <text|-> [--ask|--note] [--as human|agent]   conveyor task move KEY <status> [--stop]
conveyor task done KEY [--stop]           conveyor task cancel KEY
conveyor task stop KEY                    conveyor task sessions KEY [--json]
conveyor task repo KEY add|rm NAME
conveyor task set KEY [--repo r] [--branch b] [--pr url] [--model m] [--runner r] [--desc d | --desc-file f]
conveyor task link KEY blocks|relates OTHER    conveyor task unlink KEY kind OTHER
conveyor task message TO <text|-> [--from KEY] [--reply] [--ask|--note]
conveyor task parent KEY PARENT|--none   conveyor task label KEY add|rm NAME | set <prefix>:<value>
conveyor task graph KEY [--json]          conveyor task new "t" --repo r --epic [--epic-name n]
conveyor epic status KEY [--flow N] [--json]    conveyor epic check KEY [--fix]
conveyor epic prs KEY [--commits] [--json]      conveyor epic search KEY <regex>
conveyor epic sessions KEY [--grep text]        conveyor epic flows KEY
conveyor epic log KEY "<message>"               conveyor epic audit KEY
conveyor epic review-check KEY [--step N]
conveyor epic approve KEY                       conveyor epic restart KEY --reason "..."
conveyor task sync KEY                    conveyor task brief KEY [--preview]
conveyor task precheck KEY
conveyor task log KEY [--follow]          conveyor task attach KEY
conveyor task open KEY [--shell|--resume|--fresh] [--repo r] [--print]

conveyor agent list [--repo r]            conveyor agent add <name> --desc d (--prompt p | --prompt-file f) [--model m] [--repo r]
conveyor agent model <name> <model|""> [--repo r]   ("" inherits default_model)
conveyor models [--json] [--runner r]     # model list, tier and alias (default: the default_runner's)
conveyor learning list|accept|reject|edit|apply
conveyor automation list|add|enable|disable|run|rm
conveyor app list|presets|add|install|export|run|enable|disable|rm|open
conveyor plugin status|install|uninstall [claude|agy]   # `hooks` is an alias
conveyor detect [--fix]                        # agent runners found, active default_runner
conveyor harness grade RUNNER GRADE | models [--json] | stale --current MODEL [--ledger FILE]   # GRADE easy|medium|hard -> model for `task new --model`; finished runs per (runner, model); ledger rows by an older model
conveyor review-webhook [--status|--stop]      # opt-in review-webhooks connector (see Connectors)
conveyor config list [--reveal] | get <key> [--reveal] | set <key> <value>
conveyor state export [file] | import <file> [--repo A=name ...] | backup [--keep N]
conveyor --home <empty dir> mock seed          # mock repos, tasks, settings, connectors, automations (fixtures: internal/core/mock.go)
conveyor import jira --jql "..." --repo a      # needs acli: install it from the Connectors page (Templates) after `brew install acli` and `acli jira auth login`
conveyor jira source EPIC [--key PROJ-1 --repo R --interval SEC --status-map JSON | --clear]   # attach/show/detach a Jira epic as the epic's source
conveyor jira sync EPIC                  # pull now; the dispatcher (app or `conveyor daemon`) also polls every source per its interval (default 300s)
conveyor daemon                                # run the dispatcher in the foreground
conveyor serve [--addr 127.0.0.1:7340]         # headless app: dispatcher plus the UI over HTTP, loopback only (see "Remote backend")
conveyor otp                                   # one-time login code for serve
```

## Files on disk

`~/.conveyor` (or `CONVEYOR_HOME`, or `--home`):

```
repos/<repo>/LEARNINGS.md   accepted local learnings, loaded into that repo's tasks
conveyor.db                 tasks, runs, comments, events, learnings, automations, settings, connectors
conveyor.log                app log (rotated at 5 MB to conveyor.log.1)
claude-settings.json        hooks and options passed to launched sessions, rewritten at each launch
dispatcher.lock             held by whichever process is dispatching
serve-otp.json              hash of the pending `conveyor otp` login code, removed when used or expired
logs/dispatcher.log         dispatcher output (app or `conveyor daemon`): launches, reaps, errors
logs/hook.log               one line per Conveyor-session hook event (not PreToolUse), plus errors
workspaces/<KEY>/<repo>/    git worktrees
workspaces/<KEY>/BRIEF.md   the agent's brief
workspaces/<KEY>/attachments/   pasted images
```

Outside it, Conveyor reads `~/.claude/projects` (session transcripts), `~/.claude/agents`, and writes `~/.claude/skills/conveyor/` and removes Conveyor's old hooks from `~/.claude/settings.json` only through `conveyor plugin install`.

## Known issues

- **Pasting an image into the markdown editor does nothing (fixed on macOS, PR #424).** WKWebView gives an image-only paste event no data (`types` is `["Files"]`, `items` and `files` are empty, `navigator.clipboard.read()` returns nothing). This hit screenshots and "Copy Image" from a browser. Fix: when the event reports `Files` but carries none, the editor calls `SaveClipboardImage`, which reads the clipboard PNG natively and attaches it. #424 is on this branch (it landed as 75546b7); it was macOS only, and the same binding now reads the clipboard on Linux (`wl-paste`, else `xclip`; install one) and Windows (PowerShell) too.
- **Remaining gaps.** The native read takes PNG only: an image available only as TIFF or JPEG, and a file copied in Finder (the clipboard holds a file URL), still show the "no image on the clipboard" error. Windows is untested: WebView2 probably delivers the data to the paste event itself, so the native path may never run. Linux is untested on real WebKitGTK.
- **Pasted image shows a broken `?` under `wails dev`.** Vite answers `/attachments/...` before Wails' handler. Check image paste with `wails build`.

## Troubleshooting

Recipes for specific failures (a run stuck after its session finished, an untracked PR) are in [troubleshooting.md](troubleshooting.md) (run/session identity: [session-identity.md](session-identity.md)).

- **Logs.** The Logs page in the app has a switch: App (`~/.conveyor/conveyor.log`), Dispatcher (`logs/dispatcher.log`, written by whichever process holds the dispatcher lock: the app or `conveyor daemon`) and Hooks (`logs/hook.log`, a line per hook event of a Conveyor session except PreToolUse, and every error). A log that has not been written yet shows an empty message. From a terminal use `tail -f ~/.conveyor/<file>`. Each log rotates to `<file>.1` when opened past 5 MB; `.1` is only readable from a terminal.
- **Nothing starts.** Check that a dispatcher is running (the app, or `conveyor daemon`), the task is in todo, and fewer than `max_parallel` runs are active. A task you just commented on waits `comment_debounce_secs`.
- **"workspace not trusted".** Run `claude` once in the main repo and accept the trust prompt. A repo that has never been opened in `claude` still fails on its first task: trust the worktree path named in the error too (recipe in `docs/troubleshooting.md`).
- **Task is failed.** Read the system comment on the thread, fix the cause, then comment to retry.
- **Task stays in running after a manual session.** Stopping a manual session does not move the task, but once the session is gone from `claude agents` (terminal closed, process killed) the dispatcher finishes its run after a 30s grace and moves a running task to needs_you. If the dispatcher is not running, a human can move a running task only to review (or cancel it): `conveyor task move KEY review`.
- **Hooks do not fire for a manual session.** `conveyor hooks status`; the session must run inside `~/.conveyor/workspaces/<KEY>/...`.
- **A comment on a running task seems ignored.** It is delivered when the run stops.
