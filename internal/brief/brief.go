// Package brief renders BRIEF.md, the hot-tier context an agent reads first, and the launch prompts.
package brief

import (
	"cmp"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/JayaSuryaOolio/conveyor/internal/connectors"
	"github.com/JayaSuryaOolio/conveyor/internal/harness"
	"github.com/JayaSuryaOolio/conveyor/internal/playbook"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
)

// The brief is a template: fixed sections in a fixed order, each variable one size-capped, because it is
// read on every run and the effective context is about 60k tokens (docs/research/brief-template.md).
// Order: header (key, Jira, labels, epic, kind, skills), Repos, Decisions, Description, [Continues],
// Acceptance criteria, [Other repos' context], Latest run, Recent runs, Human comments, Relations,
// split help, Status block, Rules, Older history. Whatever a cap drops stays reachable through a named command.
const (
	maxBriefBytes    = 24000 // whole brief, about 6k tokens; the sum of the caps below plus fixed text
	maxDecisionLine  = 240   // one decision or pitfall line
	maxDecisionBytes = 4000  // Decisions: oldest dropped past this, with a count
	maxDescription   = 6000  // Description, runes
	maxParentDesc    = 2000  // a follow-up's parent description, runes
	maxCriteria      = 1500  // Acceptance criteria, runes
	maxRunLine       = 300   // Latest run state/next, one run summary
	maxComments      = 20    // human comments carried
	maxCommentLine   = 200   // first line of each
	maxRelations     = 30    // relation lines
	maxRelationLine  = 160
)

const statusBlock = `## Status block

End every final reply with this block, except a first-run Approach. Omit it to ask the human a question instead.
Your final reply, with or without the block, is posted to the thread as your comment. ` + "`conveyor task comment`" + ` adds to this task's thread outside a reply, such as when an automation or background task woke you.
Blocked on something only the human can do (install a tool, log in, make a decision)? Omit the block and ask: status: failed triggers an automatic retry.

` + "```" + `
<conveyor>
status: done | failed
summary: one paragraph
state: branch ..., PR #N, tests: pass|fail|not run
next: what remains
criteria:
- [x] AC1 - evidence
- [ ] AC2 - why not
learning: only a repo-wide trap (not specific to one task or feature) that cost you >10 min and is not in CLAUDE.md/SKILL.md/LEARNINGS.md. Name the file or command. Feature-level facts go in that feature's SKILL.md or a code comment, not here. Omit the line otherwise. (repeatable line)
decision: what you chose — why; record one whenever you pick between options or the human states one (repeatable line; omit when none)
finding: a fact nobody planned for that came to light from a review, CI, a test run or the human, and what it changed (source: review|CI|test|human) (repeatable line; omit when none)
dispute: D<n> | one-line reason, when you think decision D<n> is a mistake; undispute: D<n> once resolved (repeatable lines)
spawn: [todo] child task title | description with everything its agent needs (repeatable line; omit it entirely when there is nothing to spawn, never write a placeholder like "none"; [todo] is optional: the child starts once unblocked, else it waits in backlog)
</conveyor>
` + "```" + `
`

// relationsHelp tells the agent how to split work: Conveyor only stores the relations, the agent does the handoff.
const relationsHelp = `
To split work or hand a part off, create a sub-task (` + "`--parent`" + `, key CV-1A) or a sibling (same ` + "`--parent`" + ` as this task); give it ` + "`--repo`" + ` of the repo it must change, which may differ from this task's, and a description with everything its agent needs, in light markdown (a short goal line, bullets for steps, code formatting for paths and commands; no headings or padding, it costs the child's context):

` + "```" + `
conveyor task new "title" --repo <repo> --parent <KEY> --desc "..." [--todo] [--agent <name>]
conveyor task link <KEY> blocks <OTHER>      # OTHER waits until KEY is done or cancelled
conveyor task link <KEY> relates <OTHER>
conveyor task parent <KEY> <PARENT>|--none   # re-parent; keys do not change
conveyor task unlink <KEY> blocks <OTHER>
conveyor task repo <KEY> add <REPO>          # attach another registered repo to a task (worktree appears on its next run)
conveyor task message <KEY> "..." [--reply]  # tell another task's agent; it reads it on its next run (--reply: its answer comes back here)
` + "```" + `

If this task depends on another task's unmerged PR, record it with ` + "`conveyor task link <THAT-KEY> blocks <KEY>`" + ` instead of a learning.

New tasks start in backlog; pass ` + "`--todo`" + ` to let the dispatcher launch them.
`

const defaultRules = `- Work only inside the worktrees listed above. Every one of them is yours, not just the one the session starts in: change whichever the task needs, using absolute paths or ` + "`git -C <path>`" + `; never cd out of your worktree (use a subshell, (cd <dir> && cmd)). For more than a small change in a repo other than the one the session starts in, hand it to a sub-task with ` + "`--repo <that repo>`" + ` instead: its session starts in that repo and loads its CLAUDE.md, skills, commands and agents, which this session does not fully see.
- Open at most one PR per repo.
- Only runs Conveyor launched or opened are recorded; your own ` + "`claude -p`" + ` probes are not. To see whether another session (the human in a terminal) is active in a worktree, run ` + "`claude agents --json --all`" + ` and match its ` + "`cwd`" + `.
- Never push to the default branch.
- The repo's CLAUDE.md, skills, commands and agents are the authority on how to work in it (build, test, commit, PR, changesets). Use them over your own defaults and over generic user-level skills; where they disagree with this brief, follow the repo, except for the worktree, PR and status block rules here.
`

// Built-in prompt templates; empty prompt_fresh / prompt_resume settings use these.
const (
	DefaultFresh  = "You are working on Conveyor task {key}: {title}. Read {brief} first and follow it.\n{comments}"
	DefaultResume = "New comments on {key}:\n{comments}\n(The brief at {brief} is up to date.)"
	// resumeNoComments is DefaultResume's stand-in when the run was requeued without a new comment.
	resumeNoComments = "{key} was resumed with no new comments. Do not re-report your last reply; continue any unfinished work, or end with one line saying nothing changed.\n(The brief at {brief} is up to date.)"
)

// authorityRunner returns the active runner for a task.
func authorityRunner(db *sql.DB, task store.Task) string {
	if task.Runner != nil && *task.Runner != "" {
		return *task.Runner
	}
	return store.GetSetting(db, "default_runner")
}

// rules is the Rules section body: the defaults, the PR comment prefix rule, then (if extra) the user's extra rules.
func rules(db *sql.DB, extra bool) string {
	return rulesForTask(db, store.Task{}, extra)
}

func rulesForTask(db *sql.DB, task store.Task, extra bool) string {
	doc := "CLAUDE.md"
	if authorityRunner(db, task) == "agy" {
		doc = "AGENTS.md"
	}
	r := fmt.Sprintf(`- Work only inside the worktrees listed above. Every one of them is yours, not just the one the session starts in: change whichever the task needs, using absolute paths or `+"`git -C <path>`"+`; never cd out of your worktree (use a subshell, (cd <dir> && cmd)). For more than a small change in a repo other than the one the session starts in, hand it to a sub-task with `+"`--repo <that repo>`"+` instead: its session starts in that repo and loads its %s, skills, commands and agents, which this session does not fully see.
- Open at most one PR per repo.
- Never push to the default branch.
- The repo's %s, skills, commands and agents are the authority on how to work in it (build, test, commit, PR, changesets). Use them over your own defaults and over generic user-level skills; where they disagree with this brief, follow the repo, except for the worktree, PR and status block rules here.
`, doc, doc) + loopRule
	if p := store.GetSetting(db, "pr_comment_prefix"); p != "" {
		r += fmt.Sprintf("- Start every comment or reply you post on a PR or issue with `%s`.\n", p)
	}
	if x := strings.TrimSpace(store.GetSetting(db, "brief_extra_rules")); extra && x != "" {
		r += x + "\n"
	}
	return r
}

// loopRule asks a run to loop with subagents before it reports done (docs/loop-engineering.md).
// The run decides whether its stage calls for it; nothing enforces it yet.
const loopRule = "- Loop before `status: done`: when this run wrote code, have a subagent that has not seen your reasoning review the diff against this brief and the repo's conventions (the repo's reviewer or architect agent if it has one, else a general one), and have one exercise the change when it has behaviour to run. Fix what is valid; at most two rounds. No loop when the run only addresses PR review comments or makes a small fix to a nearly done task. Put what the loop found in your summary.\n"

// approachRule is added to a task's first-run brief unless its approach was discussed or is stated.
const approachRule = "- First run: before changing any code, reply with an Approach and no status block; the task then waits in needs_you. Lead with a diagram, the human reads pictures faster than text: write ONE self-contained HTML file to `approach.html` next to BRIEF.md (inline JS and CSS, no external loads: no CDN, fonts, images or fetch; it runs in a sandboxed iframe with the network blocked) and start the Approach with `![approach](<its absolute path>)`. Build it from cards joined by arrows, with short text boxes; arrow grammar: a database write is a thick solid arrow with a filled head labelled `WRITE`, a database read a thin dotted arrow with an open head labelled `READ`, any other call or send a plain solid arrow, a failure a red dashed arrow; label every arrow with the verb or action it carries (`INSERT outbox row`, `publish event`), and draw no arrow legend, the labels say it; a click on a card highlights its predecessors and successors and dims the rest. Layout: draw ONE inline SVG overlay for every arrow, computed from the cards' bounding boxes and redrawn on resize, so an arrow never wraps or detaches when a card wraps (no text arrows like `→` between flex items); if you keep a legend, it is only the new-vs-reused colour key, in the top-right corner beside the title; colours come from CSS variables with a `@media (prefers-color-scheme: dark)` override so the diagram follows the device theme (the iframe cannot see the app's theme); lane and card headings say the point at a glance (a verb phrase such as `What we change` or `Why it fails`, not a bare `Fix`), so the reader need not read the text below the frame. If you cannot, write a self-contained SVG (inline styles, no scripts or external refs) to `approach.svg` instead and embed that. Draw the change, not a generic box chart: the layers or modules it touches as lanes, the request or data flow through them as numbered arrows, new parts in one colour and reused ones (with paths) in another, and the open decisions as callouts on the spot they affect. Text after it only for what the picture cannot say: new names, open decisions, risks, in a few short lines. Change nothing until the human acks; then record the approach as `decision:` lines and build it.\n"

// firstRun: the brief is for, or is re-rendered during, the task's first run. The dispatcher renders
// before it creates the run row, but the task page (core.Actions) renders again while that run is live,
// and dropping the Approach rule then means the agent may read a brief without it (CV-262).
func firstRun(runs []store.Run) bool {
	return len(runs) == 0 || len(runs) == 1 && runs[0].EndedAt == nil
}

// NeedsApproach: not labelled approach_discussed, and the description has no line starting "Approach".
func NeedsApproach(task store.Task) bool {
	for _, l := range task.Labels {
		if l == "approach_discussed" {
			return false
		}
	}
	for _, l := range strings.Split(task.Description, "\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimLeft(l, "#* ")), "approach") {
			return false
		}
	}
	return true
}

// Protocol is the status-block protocol and the built-in rules (extra rules excluded), for display.
func Protocol(db *sql.DB) string { return statusBlock + "\n## Rules\n\n" + rules(db, false) }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Render writes <ws>/BRIEF.md and returns its path.
func Render(db *sql.DB, home string, task store.Task) (string, error) {
	text, err := Build(db, task)
	if err != nil {
		return "", err
	}
	dir := workspace.Dir(home, task.Key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create workspace dir: %w", err)
	}
	path := filepath.Join(dir, "BRIEF.md")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return "", fmt.Errorf("write brief: %w", err)
	}
	if err := writeLearnings(home, task); err != nil {
		return "", err
	}
	return path, nil
}

// writeLearnings writes <ws>/CLAUDE.md from each task repo's LEARNINGS.md, or removes it when there are none.
// The workspace folder is an ancestor of the session's cwd, so Claude Code loads it without being told to.
func writeLearnings(home string, task store.Task) error {
	var b strings.Builder
	for _, r := range task.Repos {
		if l, err := os.ReadFile(workspace.LearningsFile(home, r.RepoName)); err == nil && len(strings.TrimSpace(string(l))) > 0 {
			fmt.Fprintf(&b, "# %s learnings\n\n%s\n\n", r.RepoName, strings.TrimSpace(string(l)))
		}
	}
	path := filepath.Join(workspace.Dir(home, task.Key), "CLAUDE.md")
	if b.Len() == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove learnings: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write learnings: %w", err)
	}
	return nil
}

// Path is where Render writes the task's brief.
func Path(home string, task store.Task) string {
	return filepath.Join(workspace.Dir(home, task.Key), "BRIEF.md")
}

// Build renders the brief text without writing anything.
func Build(db *sql.DB, task store.Task) (string, error) {
	runs, err := store.ListRuns(db, task.ID)
	if err != nil {
		return "", err
	}
	comments, err := store.ListComments(db, task.ID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	// Name the key as Conveyor's: a bare "Key: CV-220" reads like a tracker ticket and ends up in PRs as "Fixes CV-220".
	fmt.Fprintf(&b, "# %s\n\nConveyor key (local): %s\n", task.Title, task.Key)
	if j := cmp.Or(deref(task.ExternalURL), deref(task.ExternalKey), store.LabelValue(task, "jira:")); j != "" {
		fmt.Fprintf(&b, "Jira: %s\n", j)
	}
	if err := labelLines(&b, db, task); err != nil {
		return "", err
	}
	b.WriteString("\n## Repos\n\n")
	for _, r := range task.Repos {
		pr := "none"
		if r.PRURL != nil {
			pr = *r.PRURL
		}
		fmt.Fprintf(&b, "- %s: %s (branch `%s`, PR: %s)\n", r.RepoName, deref(r.WorktreePath), r.Branch, pr)
	}
	for _, k := range []struct{ kind, head string }{{store.KindDecision, "Decisions"}, {store.KindFinding, "Findings"}} {
		if err := decisions(&b, db, task, k.kind, k.head); err != nil {
			return "", err
		}
	}
	desc := strings.TrimSpace(task.Description)
	if desc == "" {
		desc = "(none)"
	}
	if c := clip(desc, maxDescription); c != desc {
		desc = c + fmt.Sprintf("\n\n(clipped; full text: `conveyor task show %s`)", task.Key)
	}
	fmt.Fprintf(&b, "\n## Description\n\n%s\n", desc)
	if task.Source == "followup" && task.ParentID != nil {
		if err := parentContext(&b, db, *task.ParentID); err != nil {
			return "", err
		}
	}
	fmt.Fprintf(&b, "\n## Acceptance criteria\n\n%s\n", clip(criteria(runs, "see description"), maxCriteria))
	runnerTitle, doc := "Claude Code", "CLAUDE.md"
	if authorityRunner(db, task) == "agy" {
		runnerTitle, doc = "Antigravity", "AGENTS.md"
	}
	if w := workflows(db, task, doc); w != "" {
		fmt.Fprintf(&b, "\n## Other repos' context\n\n%s loaded only the primary repo's %s, skills, commands and agents. For these repos, read the files named here (`.claude/commands/<name>.md`, `.claude/skills/<name>/SKILL.md`, `.claude/agents/<name>.md`) when the work touches them.\n\n%s", runnerTitle, doc, w)
	}
	history(&b, "##", runs, comments)
	rel, err := store.ListRelations(db, task)
	if err != nil {
		return "", err
	}
	var rels []string
	if rel.Parent != nil {
		rels = append(rels, fmt.Sprintf("- parent: %s %s (%s)", rel.Parent.Key, rel.Parent.Title, rel.Parent.Status))
	}
	for _, c := range rel.Children {
		rels = append(rels, fmt.Sprintf("- sub-task: %s %s (%s)", c.Key, c.Title, c.Status))
	}
	for _, l := range rel.Links {
		rels = append(rels, fmt.Sprintf("- %s: %s %s (%s)", l.Label, l.Task.Key, l.Task.Title, l.Task.Status))
	}
	for i := range rels {
		rels[i] = clip(rels[i], maxRelationLine)
	}
	if n := len(rels) - maxRelations; n > 0 {
		rels = append(rels[:maxRelations], fmt.Sprintf("- (%d more: `conveyor task graph %s`)", n, task.Key))
	}
	fmt.Fprintf(&b, "\n## Relations\n\n")
	if len(rels) > 0 {
		b.WriteString(strings.Join(rels, "\n") + "\n")
	}
	b.WriteString(relationsHelp)
	if x := connectors.Injected(db, true, func(i connectors.ManifestInject) string { return i.Brief }); x != "" {
		b.WriteString("\n" + x + "\n")
	}
	rl := rulesForTask(db, task, true)
	if firstRun(runs) && NeedsApproach(task) {
		rl += approachRule
	}
	fmt.Fprintf(&b, "\n%s\n## Rules\n\n%s\n## Older history\n\nFull thread: `conveyor task show %s --thread --json`\n", statusBlock, rl, task.Key)
	return b.String(), nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// decisions writes the Decisions or Findings section (kind): durable entries, disputed ones followed by a pitfall line.
func decisions(b *strings.Builder, db *sql.DB, task store.Task, kind, head string) error {
	all, err := store.ListDecisions(db, task.ID)
	if err != nil {
		return err
	}
	var ds []store.Decision
	for _, d := range all {
		if d.Kind == kind {
			ds = append(ds, d)
		}
	}
	if len(ds) == 0 {
		return nil
	}
	var blocks []string
	for _, d := range ds {
		s := clip(fmt.Sprintf("- D%d (%s): %s", d.ID, d.Author, d.Body), maxDecisionLine) + "\n"
		if d.DisputedBy != "" {
			s += clip(fmt.Sprintf("  pitfall (%s): %s", d.DisputedBy, d.Dispute), maxDecisionLine) + "\n"
		}
		blocks = append(blocks, s)
	}
	size, from := 0, len(blocks)
	for from > 0 && size+len(blocks[from-1]) <= maxDecisionBytes {
		from--
		size += len(blocks[from])
	}
	fmt.Fprintf(b, "\n## %s\n\n", head)
	if from > 0 {
		fmt.Fprintf(b, "(%d older %s omitted: `conveyor task decision %s list`)\n", from, strings.ToLower(head), task.Key)
	}
	b.WriteString(strings.Join(blocks[from:], ""))
	return nil
}

// kindRules is the one-line rule per epic_kind (docs/epic-builder.md §2.1).
var kindRules = map[string]string{
	"grilling":  "ask the human your questions and wait for the answers, record the decision on the epic root's Decisions so far, open no PR.",
	"prototype": "build a throwaway branch or notes that answer the design question and show it to the human; open no PR to merge.",
	"research":  "read code and docs and report findings in the status block and on the epic root; change no code, open no PR.",
	"build":     "write the failing test first, open one PR, cite the AC ids it covers. Never merge it.",
}

// labelLines writes the Labels line and what the epic labels tell the agent:
// its epic and stage, the rule for its kind and the skills to load.
func labelLines(b *strings.Builder, db *sql.DB, task store.Task) error {
	if len(task.Labels) == 0 {
		return nil
	}
	fmt.Fprintf(b, "Labels: %s\n", strings.Join(task.Labels, ", "))
	if name := store.EpicName(task); name != "" {
		root, err := store.EpicRoot(db, task)
		if err != nil {
			return err
		}
		flow := "none"
		if f, err := store.ActiveFlow(db, root.ID); err != nil {
			return err
		} else if f != nil {
			flow = fmt.Sprint(f.Attempt)
		}
		fmt.Fprintf(b, "Epic %s (root %s), stage %s, flow %s. ", name, root.Key, store.EpicStage(root), flow)
		if task.ID == root.ID {
			fmt.Fprintf(b, "Load the epic skill and run `conveyor epic status %s` first.\n", root.Key)
		} else {
			// A child run answers its own task: epic status/check cost calls and bury the answer.
			b.WriteString("Do your step by the Kind rule (the epic skill is optional for a child), and skip `conveyor epic status` and `epic check` unless the task asks. Lead your summary with the answer to the latest human comment; leave checks of other tasks to the root.\n")
		}
	}
	if k := store.LabelValue(task, store.PrefixKind); kindRules[k] != "" {
		fmt.Fprintf(b, "Kind %s: %s\n", k, kindRules[k])
	}
	if p := playbook.Of(task.Labels); p != playbook.Default {
		fmt.Fprintf(b, "Playbook %s: load the epic skill and follow its planners/%s.md.\n", p, p)
	}
	var skills []string
	for _, l := range task.Labels {
		if s, ok := strings.CutPrefix(l, "skill:"); ok && s != "" {
			skills = append(skills, s)
		}
	}
	if len(skills) > 0 {
		fmt.Fprintf(b, "Load these skills before starting: %s.\n", strings.Join(skills, ", "))
	}
	if slices.Contains(task.Labels, "test:browser") {
		b.WriteString(browserRule)
	}
	if slices.Contains(task.Labels, "reply:asd-ste100") {
		b.WriteString(steRule)
	}
	if harness.Stacked(task) {
		bases, err := harness.StackBases(db, task)
		if err != nil {
			return err
		}
		var on []string
		for _, r := range task.Repos {
			if bs := bases[r.RepoID]; len(bs) > 0 {
				on = append(on, fmt.Sprintf("%s: `%s`", r.RepoName, strings.Join(bs, "` + `")))
			}
		}
		where := "the default branch (no open blockers)"
		if len(on) > 0 {
			where = "your open blockers' branches (" + strings.Join(on, "; ") + ")"
		}
		fmt.Fprintf(b, "Stacked: before each run Conveyor rebuilt your branch on %s, and it does so again before every run; a run never starts unless that worked. "+
			"Push with `--force-with-lease`. Rebase, never merge, other branches into yours: the rebuild keeps only your non-merge commits. "+
			"Open your PR with `--base` set to the first branch listed for its repo (the default branch once that blocker is merged); with more than one listed, its diff also shows the others' commits until they merge. Never merge it before its blockers.\n", where)
	}
	return nil
}

// browserRule is the test:browser instruction. The dispatcher launches those runs with --chrome (claude-in-chrome tools).
const browserRule = "Browser test: test your change in a browser each iteration. If the repo has UI e2e tests, run and extend those. " +
	"Otherwise explore once with the claude-in-chrome tools (read the console and network too, not only screenshots), " +
	"then save a Playwright script in your workspace and rerun it later instead of re-exploring. " +
	"Use the human's credentials only if given; never use the support user login (Microsoft AD), and open an incognito or guest window rather than the human's logged-in profile. " +
	"Save a flow worth repeating to ~/work/scripts.\n"

// steRule is the reply:asd-ste100 instruction: write for the human in ASD-STE100 Simplified Technical English.
const steRule = "ASD-STE100: write the Approach, specs, PR title and description, and PR comments in ASD-STE100 Simplified Technical English " +
	"(approved words in their one approved meaning, sentences of at most 20 words in procedures and 25 in descriptions, one instruction per sentence, " +
	"active voice, no -ing forms or phrasal verbs). Code, identifiers and quoted output stay as they are. " +
	"The review step of every playbook also checks that text against ASD-STE100 and rewrites what fails.\n"

// criteria is the latest run's acceptance criteria, or def.
func criteria(runs []store.Run, def string) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if c := strings.TrimSpace(deref(runs[i].Criteria)); c != "" {
			return c
		}
	}
	return def
}

// history writes the latest run, recent run summaries and human comments, with headings at level h.
func history(b *strings.Builder, h string, runs []store.Run, comments []store.Comment) {
	if len(runs) > 0 {
		last := runs[len(runs)-1]
		fmt.Fprintf(b, "\n%s Latest run\n\nState: %s\nNext: %s\n", h, clip(oneLine(deref(last.State)), maxRunLine), clip(oneLine(deref(last.Next)), maxRunLine))
	}
	var sums []string
	for _, r := range runs {
		s, e := oneLine(deref(r.Summary)), oneLine(deref(r.Error))
		if s == "" && e == "" {
			continue
		}
		line := fmt.Sprintf("- run %d", r.ID)
		if bs := oneLine(deref(r.BlockStatus)); bs != "" {
			line += " [" + bs + "]"
		}
		if s != "" {
			line += ": " + clip(s, maxRunLine/2) // leave room so the error survives the final clip
		}
		if e != "" {
			line += " | error: " + e
		}
		sums = append(sums, clip(line, maxRunLine))
	}
	if len(sums) > 3 {
		sums = sums[len(sums)-3:]
	}
	if len(sums) > 0 {
		fmt.Fprintf(b, "\n%s Recent runs\n\n%s\n", h, strings.Join(sums, "\n"))
	}
	var human []string
	for _, c := range comments {
		if c.Author == store.AuthorHuman {
			human = append(human, clip("- "+firstLine(c.Body), maxCommentLine))
		}
	}
	if len(human) > maxComments {
		human = human[len(human)-maxComments:]
	}
	if len(human) > 0 {
		fmt.Fprintf(b, "\n%s Human comments\n\n%s\n", h, strings.Join(human, "\n"))
	}
}

// parentContext writes the context a follow-up continues from: the parent's
// description, criteria, latest run, run summaries and human comments.
func parentContext(b *strings.Builder, db *sql.DB, parentID int64) error {
	p, err := store.GetTask(db, parentID)
	if err != nil {
		return err
	}
	runs, err := store.ListRuns(db, p.ID)
	if err != nil {
		return err
	}
	comments, err := store.ListComments(db, p.ID)
	if err != nil {
		return err
	}
	var prs []string
	for _, r := range p.Repos {
		if r.PRURL != nil {
			prs = append(prs, fmt.Sprintf("%s (%s)", *r.PRURL, strings.ToLower(deref(r.PRState))))
		}
	}
	fmt.Fprintf(b, "\n## Continues %s: %s\n\nThis task is a follow-up of %s, whose PR is merged (%s). Start from the default branch; the parent's work is already in it. Its context:\n",
		p.Key, p.Title, p.Key, strings.Join(prs, ", "))
	fmt.Fprintf(b, "\n### Its description\n\n%s\n\n### Its acceptance criteria\n\n%s\n", clip(strings.TrimSpace(p.Description), maxParentDesc), clip(criteria(runs, "(none recorded)"), maxCriteria))
	history(b, "###", runs, comments)
	return nil
}

func deltaText(delta []store.Comment) string {
	lines := make([]string, len(delta))
	for i, c := range delta {
		lines[i] = fmt.Sprintf("- [%s] %s", c.Author, c.Body)
	}
	return strings.Join(lines, "\n")
}

func fill(tmpl, def string, task store.Task, briefPath string, delta []store.Comment) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = def
	}
	return strings.TrimSpace(strings.NewReplacer("{key}", task.Key, "{title}", task.Title, "{brief}", briefPath, "{comments}", deltaText(delta)).Replace(tmpl))
}

// FreshPrompt is the first prompt of a fresh session; tmpl is the prompt_fresh setting.
func FreshPrompt(task store.Task, briefPath string, delta []store.Comment, tmpl string) string {
	return fill(tmpl, DefaultFresh, task, briefPath, delta)
}

// ResumePrompt is the prompt that resumes a hot session with new comments; tmpl is the prompt_resume setting.
func ResumePrompt(task store.Task, briefPath string, delta []store.Comment, tmpl string) string {
	def := DefaultResume
	if len(delta) == 0 {
		def = resumeNoComments
	}
	return fill(tmpl, def, task, briefPath, delta)
}

// WithInjected appends the prompt text enabled apps inject to a launch prompt.
func WithInjected(db *sql.DB, prompt string) string {
	if x := connectors.Injected(db, false, func(i connectors.ManifestInject) string { return i.Prompt }); x != "" {
		return prompt + "\n\n" + x
	}
	return prompt
}

// Preview renders the brief and the fresh prompt as a launch would, writing nothing.
func Preview(db *sql.DB, home string, task store.Task) (text, prompt string, err error) {
	if text, err = Build(db, task); err != nil {
		return "", "", err
	}
	delta, err := store.UnconsumedComments(db, task.ID)
	if err != nil {
		return "", "", err
	}
	return text, WithInjected(db, FreshPrompt(task, Path(home, task), delta, store.GetSetting(db, "prompt_fresh"))), nil
}
