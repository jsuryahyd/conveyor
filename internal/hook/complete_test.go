package hook

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JayaSuryaOolio/conveyor/internal/harness"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/transcript"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
)

func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// worktree gives the task repo a real clone of a bare origin, on the task branch, with CLAUDE.md on main.
func (e env) worktree(t *testing.T) (string, store.TaskRepo) {
	t.Helper()
	origin, wt := filepath.Join(t.TempDir(), "o.git"), e.cwd()
	gitT(t, ".", "init", "-q", "--bare", "-b", "main", origin)
	gitT(t, ".", "clone", "-q", origin, wt)
	gitT(t, wt, "config", "user.email", "t@t")
	gitT(t, wt, "config", "user.name", "t")
	gitT(t, wt, "checkout", "-q", "-b", "main")
	os.WriteFile(filepath.Join(wt, "CLAUDE.md"), []byte("rules\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "init")
	gitT(t, wt, "push", "-q", "origin", "main")
	tr := e.task.Repos[0]
	gitT(t, wt, "checkout", "-q", "-b", tr.Branch)
	tr.WorktreePath = &wt
	if err := store.UpdateTaskRepo(e.db, tr); err != nil {
		t.Fatal(err)
	}
	return wt, tr
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	return p
}

func TestStopCompletionCheckBlocksThenFinishes(t *testing.T) {
	e := setup(t, store.StatusRunning)
	if err := store.AddLabel(e.db, e.task.ID, "skill:tdd"); err != nil {
		t.Fatal(err)
	}
	wt, _ := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "x.go"), []byte("package x\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "work")
	os.WriteFile(filepath.Join(wt, "dirty"), []byte("d"), 0o644)
	tp := writeTranscript(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{}}]}}`)
	r := e.run(t, "auto", "running", "S1", "p")

	out, err := e.fireOut(t, "Stop", map[string]any{"session_id": "S1", "last_assistant_message": "The answer.\n" + doneMsg, "transcript_path": tp})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"decision":"block"`, "uncommitted changes", "not pushed", "CLAUDE.md", `skill \"tdd\"`} {
		if !strings.Contains(out, want) {
			t.Errorf("block answer lacks %q:\n%s", want, out)
		}
	}
	if got, _ := store.GetRun(e.db, r.ID); got.Status != "running" {
		t.Fatalf("blocked stop finished the run: %s", got.Status)
	}
	if e.status(t).Status != store.StatusRunning {
		t.Fatal("blocked stop moved the task")
	}

	// The session continues from the hook; its next stop finishes whatever it still lacks.
	out, err = e.fireOut(t, "Stop", map[string]any{"session_id": "S1", "last_assistant_message": "Cleaned up.\n" + doneMsg, "transcript_path": tp, "stop_hook_active": true})
	if err != nil || out != "" {
		t.Fatalf("second stop: %q %v", out, err)
	}
	// The blocked stop's reply (often the real answer) is posted ahead of the fix-up message.
	if cs, _ := store.ListComments(e.db, e.task.ID); len(cs) != 1 || cs[0].Body != "The answer.\nAll good.\n\nCleaned up.\nAll good." {
		t.Fatalf("comments %+v", cs)
	}
	if e.status(t).Status != store.StatusReview {
		t.Fatalf("status %s, want review", e.status(t).Status)
	}
}

// A blocked Stop's decision/finding/learning/spawn lines are carried to the run's final Stop.
func TestBlockedStopKeepsBlockLines(t *testing.T) {
	e := setup(t, store.StatusRunning)
	store.AddLabel(e.db, e.task.ID, "skill:tdd")
	wt, _ := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "dirty"), []byte("d"), 0o644) // uncommitted: the first Stop is blocked
	tp := writeTranscript(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{}}]}}`)
	e.run(t, "auto", "running", "S1", "p")
	blocked := "Answer.\n<conveyor>\nstatus: done\nsummary: s\nlearning: held learning\ndecision: held d — why\ndecision: both d — why\nfinding: held f (source: test)\nspawn: held child | do it\n</conveyor>"
	if out, err := e.fireOut(t, "Stop", map[string]any{"session_id": "S1", "last_assistant_message": blocked, "transcript_path": tp}); err != nil || !strings.Contains(out, "block") {
		t.Fatalf("first stop not blocked: %q %v", out, err)
	}
	os.Remove(filepath.Join(wt, "dirty"))
	final := "Done.\n<conveyor>\nstatus: done\nsummary: s\ndecision: both d — why\ndecision: final d — why\n</conveyor>"
	if out, err := e.fireOut(t, "Stop", map[string]any{"session_id": "S1", "last_assistant_message": final, "transcript_path": tp, "stop_hook_active": true}); err != nil || out != "" {
		t.Fatalf("second stop: %q %v", out, err)
	}
	ds, _ := store.ListDecisions(e.db, e.task.ID)
	var got []string
	for _, d := range ds {
		got = append(got, d.Kind+":"+d.Body)
	}
	if want := "decision:held d — why decision:both d — why decision:final d — why finding:held f (source: test)"; strings.Join(got, " ") != want {
		t.Errorf("entries %q, want %q", strings.Join(got, " "), want)
	}
	if ls, _ := store.ListLearnings(e.db); len(ls) != 1 || ls[0].Body != "held learning" {
		t.Errorf("learnings %+v", ls)
	}
	var kids int
	e.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE parent_id=? AND title='held child'`, e.task.ID).Scan(&kids)
	if kids != 1 {
		t.Errorf("held child spawned %d times, want 1", kids)
	}
	cs, _ := store.ListComments(e.db, e.task.ID)
	if len(cs) != 1 || strings.Contains(cs[0].Body, "<held>") || !strings.HasPrefix(cs[0].Body, "Answer.") {
		t.Errorf("comments %+v", cs)
	}
}

func TestCompletionGapsSatisfied(t *testing.T) {
	e := setup(t, store.StatusRunning)
	store.AddLabel(e.db, e.task.ID, "skill:tdd")
	wt, tr := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "x.go"), []byte("package x\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "work")
	gitT(t, wt, "push", "-q", "-u", "origin", tr.Branch)
	r := e.run(t, "auto", "running", "S1", "p")
	md := filepath.Join(wt, "CLAUDE.md")
	tp := writeTranscript(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Skill","input":{"skill":"mattpocock-skills:tdd"}}]}}`)
	p := payload{LastAssistantMessage: doneMsg, TranscriptPath: tp}

	// PR missing and CLAUDE.md not loaded yet.
	gaps, err := completionGaps(e.db, e.status(t), r, p, true)
	if err != nil || len(gaps) != 2 || !strings.Contains(gaps[0], "no PR") || !strings.Contains(gaps[1], "CLAUDE.md") {
		t.Fatalf("gaps %q %v", gaps, err)
	}
	if _, err := e.fireOut(t, "InstructionsLoaded", map[string]any{"session_id": "S1", "file_path": md}); err != nil {
		t.Fatal(err)
	}
	url := "https://github.com/o/a/pull/1"
	tr.PRURL = &url
	store.UpdateTaskRepo(e.db, tr)
	if gaps, err := completionGaps(e.db, e.status(t), r, p, true); err != nil || len(gaps) != 0 {
		t.Fatalf("gaps %q %v", gaps, err)
	}
	// A failed run is not checked.
	p.LastAssistantMessage = failMsg
	os.WriteFile(filepath.Join(wt, "dirty"), []byte("d"), 0o644)
	if gaps, _ := completionGaps(e.db, e.status(t), r, p, true); len(gaps) != 0 {
		t.Fatalf("failed run checked: %q", gaps)
	}
}

func TestUntestedEdit(t *testing.T) {
	edit, doc := transcript.ToolUse{Name: "Edit", FilePath: "/w/a.go"}, transcript.ToolUse{Name: "Write", FilePath: "/w/README.md"}
	test, ls := transcript.ToolUse{Name: "Bash", Command: "go test ./..."}, transcript.ToolUse{Name: "Bash", Command: "ls"}
	for _, c := range []struct {
		uses []transcript.ToolUse
		cmds []string
		want string
	}{
		{[]transcript.ToolUse{edit, test}, nil, ""},
		{[]transcript.ToolUse{test, edit, ls}, nil, "/w/a.go"},
		{[]transcript.ToolUse{test, doc}, nil, ""},
		{nil, nil, ""},
		// With a check_command only a Bash call containing it counts; the keyword fallback is off.
		{[]transcript.ToolUse{edit, test}, []string{"make ci"}, "/w/a.go"},
		{[]transcript.ToolUse{edit, {Name: "Bash", Command: "cd x && make ci"}}, []string{"make ci"}, ""},
		{[]transcript.ToolUse{edit, test}, []string{"make ci", "go test"}, ""},
	} {
		if got := untestedEdit(c.uses, c.cmds); got != c.want {
			t.Errorf("%v: got %q want %q", c.uses, got, c.want)
		}
	}
}

func TestCompletionGapsChangeset(t *testing.T) {
	e := setup(t, store.StatusRunning)
	wt, tr := e.worktree(t)
	url := "https://github.com/o/a/pull/1"
	tr.PRURL = &url
	store.UpdateTaskRepo(e.db, tr)
	commit := func(file string) {
		os.MkdirAll(filepath.Dir(filepath.Join(wt, file)), 0o755)
		os.WriteFile(filepath.Join(wt, file), []byte("x"), 0o644)
		gitT(t, wt, "add", ".")
		gitT(t, wt, "commit", "-qm", file)
	}
	gitT(t, wt, "checkout", "-q", "main")
	commit(".changeset/config.json")
	gitT(t, wt, "push", "-q", "origin", "main")
	gitT(t, wt, "checkout", "-q", tr.Branch)
	gitT(t, wt, "merge", "-q", "main")
	commit("a.ts")
	gitT(t, wt, "push", "-q", "-u", "origin", tr.Branch)
	r := e.run(t, "auto", "running", "S1", "p")
	md := filepath.Join(wt, "CLAUDE.md")
	tp := writeTranscript(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"`+md+`"}}]}}`)
	p := payload{LastAssistantMessage: doneMsg, TranscriptPath: tp}
	if gaps, _ := completionGaps(e.db, e.status(t), r, p, true); len(gaps) != 1 || !strings.Contains(gaps[0], "no .changeset") {
		t.Fatalf("want changeset gap: %q", gaps)
	}
	commit(".changeset/brave-cats.md")
	gitT(t, wt, "push", "-q", "origin", tr.Branch)
	if gaps, _ := completionGaps(e.db, e.status(t), r, p, true); len(gaps) != 0 {
		t.Fatalf("gaps %q", gaps)
	}
}

// An Approach run that edited code and reported done is not told to commit, push and open a PR:
// nothing is owed before the human acks, and approach_hold parks it in needs_you (CV-262).
func TestApproachRunSkipsCompletionCheck(t *testing.T) {
	e := setup(t, store.StatusRunning)
	e.task.Description = "do it"
	if err := store.UpdateTask(e.db, e.task); err != nil {
		t.Fatal(err)
	}
	wt, _ := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "x.go"), []byte("package x\n"), 0o644)
	e.run(t, "auto", "running", "S1", "p")
	out, err := e.fireOut(t, "Stop", map[string]any{"session_id": "S1", "last_assistant_message": "Built it.\n" + doneMsg})
	if err != nil || out != "" {
		t.Fatalf("approach run blocked: %q %v", out, err)
	}
	if got := e.status(t).Status; got != store.StatusNeedsYou {
		t.Fatalf("status %s, want needs_you", got)
	}
}

// A run that adds no commits owes no PR for older ones; a moved head owes it again; a reset back to the stored sha is not a move.
func TestCompletionGapsScopedToRunHead(t *testing.T) {
	e := setup(t, store.StatusRunning)
	wt, tr := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "x.go"), []byte("package x\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "work")
	gitT(t, wt, "push", "-q", "-u", "origin", tr.Branch)
	e.run(t, "auto", "finished", "S0", "p")
	task := e.status(t)
	if err := harness.RecordHeads(e.db, task); err != nil {
		t.Fatal(err)
	}
	r := e.run(t, "auto", "running", "S1", "p")
	md := filepath.Join(wt, "CLAUDE.md")
	e.fireOut(t, "InstructionsLoaded", map[string]any{"session_id": "S1", "file_path": md})
	p := payload{LastAssistantMessage: doneMsg}
	gaps := func() []string {
		g, err := completionGaps(e.db, e.status(t), r, p, true)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	if g := gaps(); len(g) != 0 {
		t.Fatalf("no new commits, yet gaps %q", g)
	}
	old, _ := workspace.Git(wt, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(wt, "y.go"), []byte("package y\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "more")
	gitT(t, wt, "push", "-q", "origin", tr.Branch)
	if g := gaps(); len(g) != 1 || !strings.Contains(g[0], "no PR") {
		t.Fatalf("moved head: %q", g)
	}
	gitT(t, wt, "reset", "-q", "--hard", old)
	if g := gaps(); len(g) != 0 {
		t.Fatalf("reset to the stored sha: %q", g)
	}
	store.AddLabel(e.db, e.task.ID, "epic_kind:research")
	gitT(t, wt, "revert", "--no-edit", "-n", "HEAD")
	if g := gaps(); len(g) != 0 { // dirty tree, but research tasks are not gated
		t.Fatalf("research gated: %q", g)
	}
}

func TestUnloopedEdit(t *testing.T) {
	edit := transcript.ToolUse{Name: "Edit", FilePath: "a.go"}
	agent := transcript.ToolUse{Name: "Agent"}
	if got := harness.UnloopedEdit([]transcript.ToolUse{edit}); got != "a.go" {
		t.Errorf("edit without a subagent: %q", got)
	}
	if got := harness.UnloopedEdit([]transcript.ToolUse{edit, agent}); got != "" {
		t.Errorf("reviewed: %q", got)
	}
	if got := harness.UnloopedEdit([]transcript.ToolUse{edit, agent, edit}); got != "a.go" {
		t.Errorf("edited after the review: %q", got)
	}
	if got := harness.UnloopedEdit([]transcript.ToolUse{agent}); got != "" {
		t.Errorf("no code edit: %q", got)
	}
}

// The review loop is owed on the first run that ends done after code edits, not on later follow-ups.
func TestCompletionGapsLoopOwedOnce(t *testing.T) {
	e := setup(t, store.StatusRunning)
	wt, tr := e.worktree(t)
	os.WriteFile(filepath.Join(wt, "x.go"), []byte("package x\n"), 0o644)
	gitT(t, wt, "add", ".")
	gitT(t, wt, "commit", "-qm", "work")
	gitT(t, wt, "push", "-q", "-u", "origin", tr.Branch)
	url := "https://github.com/o/a/pull/1"
	tr.PRURL = &url
	store.UpdateTaskRepo(e.db, tr)
	e.fireOut(t, "InstructionsLoaded", map[string]any{"session_id": "S1", "file_path": filepath.Join(wt, "CLAUDE.md")})
	edit := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"x.go"}}]}}`
	tp := writeTranscript(t, edit, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`)
	p := payload{LastAssistantMessage: doneMsg, TranscriptPath: tp}
	r := e.run(t, "auto", "running", "S1", "p")
	if g, err := completionGaps(e.db, e.status(t), r, p, true); err != nil || len(g) != 1 || !strings.Contains(g[0], "subagent") {
		t.Fatalf("first code run: %q %v", g, err)
	}
	if err := harness.RecordHeads(e.db, e.status(t)); err != nil {
		t.Fatal(err)
	}
	r2 := e.run(t, "auto", "running", "S1", "p")
	if g, err := completionGaps(e.db, e.status(t), r2, p, true); err != nil || len(g) != 0 {
		t.Fatalf("follow-up run: %q %v", g, err)
	}
}
