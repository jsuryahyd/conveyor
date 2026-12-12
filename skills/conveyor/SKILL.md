---
name: conveyor
description: Operate, troubleshoot and change Conveyor (this repo) - the local kanban that dispatches tasks to Claude Code background sessions. Use when inspecting tasks/runs, debugging why a task did or didn't run, reading its logs or DB, or editing its Go/Wails/React code.
---

# Conveyor: agent reference

Kept short on purpose. When this file and the code disagree, the code wins; fix this file in the same PR.
Long-form: `docs/guide.md` (behaviour), `docs/tech-spec.md` (original design, partly stale).

## Model in one paragraph

A **task** (`CV-12`; sub-tasks `CV-12A`, `CV-12A1`) has repos, a status, a comment thread and **runs**. The **dispatcher** (inside the app, or `conveyor daemon`; one per home via `dispatcher.lock`) ticks every `dispatch_tick_secs` (default 5, clamped 1-15; heartbeat in the `meta` table): reap vanished sessions, sync PRs, run automations, launch `todo` tasks (up to `max_parallel`, skipping ones with open `blocks` links; a `stack` label lets blockers in review through and rebuilds the worktrees on their branches before each run, or parks the task in needs_you if that fails, `internal/harness/stack.go`). Launches, epic wake-ups and automations are also event-driven in the dispatcher's own process (`store.Wake`: comment debounce timers, send-now, status changes, run ends, next automation due); the tick is the safety net for CLI/UI writes. A launch makes `~/.conveyor/workspaces/<KEY>/<repo>` worktrees (running the repo's `setup_script`, log `setup-<repo>.log`) + `BRIEF.md` and runs `claude --bg ... --permission-mode bypassPermissions --settings <home>/claude-settings.json`. Claude Code **hooks** call `conveyor hook <Event>`; the `Stop` hook parses the `<conveyor>` status block and moves the task to `review`/`needs_you`. A human comment on a finished task requeues it (resume if context < `resume_threshold`, else fresh; always fresh after a failed run or for an epic root in `build`/`verify`, see `dispatch.resumable`; a comment starting `#fresh` or `#resume` forces it: `dispatch.sessionDirective`); on a running task it is queued for the next run. Once a PR of the task is merged, a comment instead starts a follow-up sub-task (`core.followUp`, source `followup`) whose brief carries the parent's context; `--ask` requeues it to answer without code changes, `--note` only comments (the app asks which).

First-run Approach: `internal/brief` adds the `approachRule` to the brief when a task has no runs, no `approach_discussed` label and no "Approach" line in its description; the agent writes `approach.html` (SVG fallback) next to BRIEF.md, posts an Approach that embeds it (`core.AttachmentHandler` serves `.html` under the home with a no-network CSP and `.svg` with scripts blocked; `md-render.tsx` shows html in `<iframe sandbox="allow-scripts">`), ends `needs_you` (a `status: done` block on that run is still held in `needs_you` by `approachRun` in `internal/hook`, event `approach_hold`; epics exempt), then records `decision:` lines after the ack.

Diagram arrows (approach.html and any diagram an agent draws; text in `approachRule`): database write = thick solid arrow, filled head, labelled `WRITE`; database read = thin dotted arrow, open head, labelled `READ`; other call or send = plain solid arrow; failure = red dashed. Every arrow is labelled with its verb or action (`INSERT outbox row`, `publish event`); no arrow legend, the labels are the key. Reference: the Outbox Event Lifecycle artifact (https://claude.ai/code/artifact/a6692a88-fff6-4b1b-8250-40f9e2c29328).

Loop step: `loopRule` in `internal/brief` (every brief) asks a run that changed code to have subagents review and exercise the diff before `status: done`, except when it only addresses PR review comments or finishes a nearly done task. Not enforced by the Stop gate. Design and next steps: `docs/loop-engineering.md`.

The law: help the human get things done, not make them weaker; the agent types, the human owns the approach. Decisions (`decision:`/`dispute:` status-block lines, `conveyor task decision`) are rendered under `## Decisions` in every brief; follow them, dispute one rather than undo it. Human habits this supports, so point the human at them when relevant: approve the approach, read the first diff before the bots, state decisions as decisions, turn style fixes into skill lines, batch feedback, `#fresh` only after decisions are recorded (`docs/guide.md`, "Working with agents").

Statuses: backlog, todo, running, needs_you, review, failed, done, cancelled, archived (parked; human-only in and out). Allowed moves: `internal/store/status.go`.
Model precedence: task `model` > agent file `model:` > `default_model` setting.

## Commands you'll use

```
conveyor [--home dir] <cmd>          # no args = usage; list/show take --json
conveyor task list [--status todo,running] --json
conveyor task show KEY --thread --runs [--json]
conveyor harness grade RUNNER GRADE | models [--json] | stale --current MODEL   # difficulty -> model; runs by (runner, model); ledger rows by an older model
conveyor task brief KEY --preview     # what the agent is told
conveyor task precheck KEY            # start check: must the next run re-read the description
conveyor task log KEY [--follow]      # live session output
conveyor task sessions KEY [--json]   # Claude session ids (runs + manual)
conveyor app open NAME KEY            # runs the first action; a quick action (--output) prints its output
conveyor task new "t" --repo r [--desc ..] [--todo] [--parent KEY] (--repo/--agent optional with --parent: default to the parent's) [--model m] [--agent a]
conveyor task comment KEY "text" [--ask|--note] [--as human|agent]   # author: agent (no requeue) inside a Conveyor session ($CONVEYOR_HOOKS), else human (requeues); from a session on another task's KEY (no --as) it is sent as `task message` from the session's task   conveyor task move KEY <status> [--stop]   # --stop: confirm ending running runs (review|done)
conveyor task stop KEY                # end the running bg session -> needs_you
conveyor task set KEY [--repo r] [--branch b] [--pr url] [--model m] [--runner r] [--desc d]   # --desc: any status; after a run, a system comment quotes the old one
conveyor task link KEY blocks|relates OTHER     conveyor task unlink KEY kind OTHER
conveyor task message TO <text|-> [--from KEY] [--reply]   # task-to-task comment (source `task:FROM`, FROM defaults to the cwd's workspace); refuses backlog/cancelled. --reply: dispatcher (`TickReplies`) sends the reading run's final message back, or "KEY stopped: <status> – <reason>", once; max 3 --reply per task pair since the last human comment (core/message.go)
conveyor task parent KEY PARENT|--none
conveyor task repo KEY add|rm NAME   # rm refused once the repo has a PR or is the last one
conveyor task label KEY add|rm NAME     # labels: many per task (labels + task_labels tables), filter chips on the Board
conveyor task label KEY set <prefix>:<value>   # replaces only labels with that prefix (epic_stage:build keeps epic:os)
conveyor task graph KEY [--json]         # parent tree + links around KEY
conveyor task new "t" --repo r --epic [--epic-name n]   # epic root: labels epic + epic:<name> (default: lower-cased key)
conveyor epic status|check|flows|prs|search|sessions|log|audit|approve|restart KEY   # docs/epic-builder.md §13; status/prs take --json
conveyor agent list|add|model         conveyor config list|get|set [--reveal]
conveyor detect [--fix]                # agent runners found and the active default_runner; --fix sets default_runner if missing or not installed
conveyor repo add|list|rm|setup|check <name> [script|command|-]   # check = repo check_command: only Bash calls containing it satisfy the tests-after-edit gate (empty: keyword fallback)
conveyor models [--json]            # model list (API with ANTHROPIC_API_KEY, else built-in); names are not validated, a bad model fails the session -> needs_you
conveyor state export [FILE] | import FILE [--repo A=name]   # settings/connectors/automations/user agents, repos as placeholders
conveyor state backup [--keep N]   # whole DB to <home>/backups via VACUUM INTO, keeps newest N (5); state-backup automation runs it every 6h
conveyor ui go board [--label L] [--repo R] | task KEY | KEY | epic KEY [--task KEY] | learnings|automations|apps|agents|logs|settings|focus   # drive the open app; exit 3 if it is not running (3 s wait). `ui palette [QUERY]` opens Cmd+K prefilled; `ui current [--json]` prints the view. Transport: `ui_intents` rows consumed in the app's data_version poll (`internal/ui/intents.go`), 10 s TTL
conveyor actions [KEY|@] [--json]   # builtin/app/nav entries with argv, `confirm`, `needs_text` (`core.ControlActions`); no KEY = no-task entries only. Check PR is the `examples/pr-check.json` connector, not a built-in
conveyor <any command> @             # a positional arg exactly `@` becomes the task open in the app (from <home>/ui-state.json, written by the `SetView` binding); exit 3 when the app is closed or shows no task. Rewrite: `cmd/conveyor/main.go`
conveyor plugin status|install|uninstall [claude|agy]   # `hooks` is an alias; writes ~/.claude/skills/conveyor/ (hooks + conveyor, epic, conveyor-drift, write-migration, flow-player skills), removes the old ~/.claude/skills/epic
conveyor epic review-check KEY [--step N]   # one PR review check: new feedback -> one system comment (requeues); none -> next backoff (30m, 2h, 8h, stop). Scheduled as a one-shot automation (run_at) 10m after a new PR head, or now via the task page button
conveyor review-webhook [--status|--stop]   # opt-in connector (examples/review-webhooks.json, embedded in package examples): loopback listener + `gh webhook forward` per repo with an open PR; a review event schedules that task's check now. Starts detached (re-execs `--serve`), pid `<home>/apps/<app-id>.pid`, log `logs/app/<app-id>.log` (`--app`, default `review-webhooks`)
conveyor jira source|sync EPIC ...      # Jira epic source (internal/jira): dispatcher poller (app or daemon) ticks 30s, pulls sources past interval_sec; errors land on the source's last_error
conveyor daemon                       # dispatcher in the foreground
conveyor serve [--addr 127.0.0.1:7340] # headless app over HTTP (internal/serve: POST /rpc/<Method> reflects onto ui.App, GET /events is SSE, POST /login takes a `conveyor otp` code; one session, loopback only). ui.App reaches its window only through ui.Host (Wails impl in root app.go), so internal/ui imports no Wails
conveyor detect [--fix]               # agent runners found (claude, agy) and the active default_runner; --fix sets default_runner if it is missing or not installed
```

Use a throwaway home for experiments: `conveyor --home $(mktemp -d) ...`. Never point tests at `~/.conveyor` or write to the real `~/.claude/agents`.

## Where things live

| What | Path |
|---|---|
| DB (sqlite) | `~/.conveyor/conveyor.db` - `sqlite3 ~/.conveyor/conveyor.db '.tables'` |
| App log | `~/.conveyor/conveyor.log` (+ `.1`) |
| Dispatcher / hook logs | `~/.conveyor/logs/dispatcher.log` (launch/reap/errors, app or daemon), `logs/hook.log` (one line per non-PreToolUse hook event of a Conveyor session, + errors) |
| Task workspace | `~/.conveyor/workspaces/<KEY>/{<repo>/,BRIEF.md,attachments/}` |
| Session hooks file | `~/.conveyor/claude-settings.json` (rewritten each launch). An auto run's `status: done` Stop is checked first (`internal/hook/complete.go`: clean worktree, pushed branch, PR, changeset, CLAUDE.md loaded, brief skills used, no code edit after the last test/build/lint; `internal/harness/checks.go`); gaps block the Stop once, feed back as the next prompt and leave a `completion_check` event |
| Session transcripts | `~/.claude/projects/...` (token counts come from here) |

## Code map

| Area | Path |
|---|---|
| CLI entry, one file per command | `cmd/conveyor/cmd_*.go`, tests `cli_test.go` |
| Domain ops shared by CLI + app | `internal/core` |
| Schema, migrations, queries, status rules, links | `internal/store` (`schema.go`, `status.go`, `links.go`) |
| Dispatch loop, reap, launch, model choice | `internal/dispatch` |
| Hook events -> store | `internal/hook` (Stop completion gate `complete.go`, see `docs/harness-checks.md`); status block parser `internal/statusblock` |
| `claude` CLI wrapper, settings/hooks files | `internal/claude` |
| BRIEF.md + launch prompts (golden test) | `internal/brief` (`testdata/brief.golden`) |
| Worktrees | `internal/workspace`; PRs `internal/gh`; terminals `internal/term`, `internal/terminal` |
| Learnings / automations / Jira | `internal/learning`, `internal/automation`, `internal/jira` |
| Wails bindings (thin) | `internal/ui/app.go`; app entry `main.go` |
| Example connectors | `examples/*.json` (embedded, listed under Connectors > Detected, never auto-installed): working manifests to copy when writing a new connector |
| UI (React + Mantine) | `frontend/src`: `App.tsx` nav, `views.tsx` board/focus popup/task page, `workspace.tsx` task sidebar, `relations.tsx`, `epic.tsx` + `epicLayout.ts` (epic view on @xyflow/react: cards, groups, header strip; layering tested by `node --experimental-strip-types --test frontend/test/epicLayout.test.mjs`; `ListSkills` binding feeds the skills picker), `forms.tsx` dialogs + settings (incl. Repos tab), `agents.tsx`, `automations.tsx`, `connectors.tsx`, `logs.tsx`, `terminals.tsx` |

## Testing in the repo root (graft)

Some tools only work from the repo's main checkout (a dev stack, Tilt, an IDE or test runner bound to that path). If `conveyor app list` shows a **Graft** connector, its `graft` CLI mirrors your worktree's files onto the root checkout so you can run the tests there. Skip it when the tests run fine in the worktree.

```
cd ~/.conveyor/workspaces/<KEY>/<repo>
graft start --stash-root-changes   # prints the root path; always pass the flag: without a terminal a dirty root is refused
graft list                         # verify: "<root>  <-  <this worktree>  (pid N)"
git -C <root> status --short       # verify: shows your worktree's changes
cd <root> && <run tests>           # edit in the worktree, never in the root: the mirror overwrites it
graft stop <root>                  # always: resets the root and restores the stashed changes
```

One worktree per root: if `start` says another worktree is mirroring, don't stop it (another task owns it); test in your worktree and say so in the status block.

## Troubleshooting recipes

Known failure modes with confirm/fix steps: `docs/troubleshooting.md` (e.g. a run stuck in running after its session finished, an untracked second PR, a resumed run adopted by a new session id). Run/session id architecture and invariants: `docs/session-identity.md`. Add to it when you fix a new one.

- **Task not launching:** is a dispatcher running (`dispatcher.lock`, app status dot green)? Task in `todo`? Open blockers (`task show KEY --json` -> relations)? `max_parallel` reached? Recent comment still in `comment_debounce_secs`? Then `grep KEY ~/.conveyor/conveyor.log`.
- **Launch fails:** read the system comment on the thread. "workspace not trusted" = run `claude` once in the main repo.
- **Stuck in running:** `claude agents --json --all` - is the bg session alive? Interactive runs are reaped (finished, task -> needs_you) once their session leaves that list. `logs/hook.log` for hook errors.
- **Wrong context for the agent:** `conveyor task brief KEY --preview`.
- **UI shows stale data:** UI polls `PRAGMA data_version`; check the app log for binding errors.

## Changing the code

- Tests: `go test ./...` (fast, uses fake `claude` via `execCommand`); `gofmt -l .`; `go vet ./...`.
- Frontend: `cd frontend && npm ci && npm run build` (tsc + vite). A fresh worktree has no `frontend/node_modules`, so run `npm ci` before `tsc` or vite.
- New/changed Go binding in `internal/ui`: `wails generate module`, then `git checkout -- frontend/wailsjs/runtime` (don't commit runtime churn). `wails dev` hot-reloads frontend changes but not Go: restart it after a binding change.
- After `wails build`/`npm run build`: `git checkout -- frontend/dist/.gitkeep frontend/package.json.md5`.
- Devtools: `wails.json` sets `build:tags: devtools`, so every `wails build`/`wails dev` includes Window > Inspect (⌥⌘I). Wails v2 compiles the inspector out without that tag (it uses private WebKit APIs, a Mac App Store rejection risk, which does not apply to us). A plain `go build` has none. See `devtools.go`.
- Run the UI live: `wails dev` (browser at http://localhost:34115). Install: `scripts/install.sh`.
- UI on a throwaway home: `CONVEYOR_HOME=<tmp> wails dev -devserver localhost:<port>`.
- Frontend PRs: add a Playwright screenshot to the PR description (`scripts/screenshot/`, mocks the Wails bindings with a Proxy on `window.go.ui.App`, no Go backend needed). If the latest playwright wants a newer chromium than installed, pass the cached one (e.g. chromium-1243 or the headless shell) via `executablePath`. Don't commit the image: GitHub has no CLI upload for PR images, so ask the human to drag it into the description, or link it by commit SHA and remove the file in a later commit.
- Connector commands (`apps`): `{key}` is substituted already shell-quoted, so never put it inside double quotes or the quotes show in the toast. Never open a user-supplied file with a configured app's command (`open -a Terminal file.sh` runs it); limit file opening to known editors and `open -R`.
- Bot review comments (cubic, coderabbit) start with HTML comments and tags; strip them before showing a comment in a toast.
- Sub-tasks: always set `--desc`/`--desc-file` at creation, or the agent has no context. A `spawn:` line in the status block (`spawn: [todo] title | desc` creates it in todo, else backlog) only gives the sub-task the parent's summary/state/next; when it needs real context use `conveyor task new --parent KEY --desc ...`. When the approach was already agreed (discussed with the human, or recorded as parent decisions), run `conveyor task label KEY add approach_discussed` on the new sub-task so it skips the first-run Approach; a `spawn:` task has no label, so put an "Approach" line in its description instead.
- Keep every major action reachable from the CLI; the UI calls the same `core.Service`.
- Manifest `settings` (v3): values live in `connectors.settings` (`store.GetConnectorSettings`), validated in `internal/connectors/manifest.go`; `resolveAction` exposes them as `${{ setting.key }}`.
- Manifest schema changes: bump `core.ManifestVersion` and convert the old shape in `migrateManifest` (installed manifests are stored raw and migrated on every parse).
- Update `docs/guide.md` (and this file) when behaviour or commands change.
