package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/agy"
	"github.com/JayaSuryaOolio/conveyor/internal/core"
	"github.com/JayaSuryaOolio/conveyor/internal/runner"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=a@b", "-c", "user.name=t"}, args...)...)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// fakeClaude puts a `claude` script on PATH. Each call appends "cwd|argv(\x1f-joined)" to the log.
// `agents` prints <dir>/agents.json (default []); `--bg` prints a bg id; a <dir>/fail file makes it exit 1 printing its content.
func fakeClaude(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/bash
d="$(dirname "$0")"
printf '%s|' "$PWD" >> "$d/log"
printf '%s\x1f' "$@" >> "$d/log"
printf '\n' >> "$d/log"
if [ "$1" = agents ]; then cat "$d/agents.json" 2>/dev/null || echo '[]'; exit 0; fi
if [ -f "$d/fail" ]; then cat "$d/fail"; exit 1; fi
if [ "$1" = --bg ]; then echo "backgrounded · abcd0001"; fi
`
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// launches returns the logged claude calls that start or resume a session.
func launches(t *testing.T, dir string) [][]string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "log"))
	var out [][]string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		cwd, args, _ := strings.Cut(l, "|")
		a := append([]string{cwd}, strings.Split(strings.TrimSuffix(args, "\x1f"), "\x1f")...)
		if a[1] == "--bg" {
			out = append(out, a)
		}
	}
	return out
}

type env struct {
	db   *sql.DB
	d    *Dispatcher
	fake string
	repo store.Repo
	root string
	now  time.Time
}

func setup(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, o := filepath.Join(root, "api"), filepath.Join(root, "api-origin.git")
	os.MkdirAll(p, 0o755)
	git(t, p, "init", "-b", "main")
	git(t, p, "commit", "--allow-empty", "-m", "init")
	git(t, root, "init", "--bare", o)
	git(t, p, "remote", "add", "origin", o)
	git(t, p, "push", "origin", "main")
	repo, err := store.AddRepo(db, store.Repo{Name: "api", Path: p, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{db: db, fake: fakeClaude(t), repo: repo, root: root, now: time.Now()}
	e.d = &Dispatcher{Svc: &core.Service{DB: db, Home: filepath.Join(root, "home"), Bin: "/bin/conveyor"},
		Now: func() time.Time { return e.now }, Log: log.New(io.Discard, "", 0)}
	return e
}

func (e *env) task(t *testing.T, title string, prio int) store.Task {
	t.Helper()
	tk, err := store.CreateTask(e.db, store.Task{Title: title, Status: store.StatusTodo, Priority: prio},
		[]store.TaskRepo{{RepoID: e.repo.ID, IsPrimary: true, Branch: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func (e *env) get(t *testing.T, id int64) store.Task {
	t.Helper()
	tk, err := store.GetTask(e.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func (e *env) tick(t *testing.T) {
	t.Helper()
	if err := e.d.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func real(p string) string { r, _ := filepath.EvalSymlinks(p); return r }

func TestLaunchFresh(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "Do it", 0)
	e.tick(t)
	got := e.get(t, tk.ID)
	if got.Status != store.StatusRunning {
		t.Fatalf("status %s", got.Status)
	}
	ls := launches(t, e.fake)
	if len(ls) != 1 {
		t.Fatalf("launches: %v", ls)
	}
	a := ls[0]
	wantCwd := filepath.Join(e.d.Svc.Home, "workspaces", tk.Key, "api")
	if real(a[0]) != real(wantCwd) {
		t.Errorf("cwd %s, want %s", a[0], wantCwd)
	}
	joined := strings.Join(a, " ")
	for _, w := range []string{"--bg You are working on Conveyor task " + tk.Key + ": Do it.", "--name " + tk.Key, "--permission-mode bypassPermissions", "--settings " + filepath.Join(e.d.Svc.Home, "claude-settings.json"), "--strict-mcp-config"} {
		if !strings.Contains(joined, w) {
			t.Errorf("argv missing %q: %q", w, joined)
		}
	}
	run, err := store.LatestRun(e.db, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.BgID == nil || *run.BgID != "abcd0001" || run.Mode != "fresh" || run.Kind != "auto" || run.Status != "launching" {
		t.Errorf("run %+v", run)
	}
	if _, err := os.Stat(filepath.Join(e.d.Svc.Home, "workspaces", tk.Key, "BRIEF.md")); err != nil {
		t.Error(err)
	}
	e.tick(t) // running with an active run: no second launch
	if n := len(launches(t, e.fake)); n != 1 {
		t.Errorf("relaunched: %d", n)
	}
}

func TestBlockedTaskWaits(t *testing.T) {
	e := setup(t)
	blocker := e.task(t, "first", 0)
	waiting := e.task(t, "second", 0)
	if err := store.AddLink(e.db, blocker.ID, waiting.ID, store.LinkBlocks); err != nil {
		t.Fatal(err)
	}
	// blocker is todo too, so it launches; the blocked task must not.
	e.tick(t)
	if e.get(t, waiting.ID).Status != store.StatusTodo || e.get(t, blocker.ID).Status != store.StatusRunning {
		t.Fatal("blocked task launched, or blocker did not")
	}
	if _, err := store.UpdateTaskStatus(e.db, blocker.ID, store.StatusReview, store.ActorSystem); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, blocker.ID, store.StatusDone, store.ActorHuman); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if e.get(t, waiting.ID).Status != store.StatusRunning {
		t.Fatal("task did not launch once its blocker was done")
	}
}

// stack: a blocker in review lets the task start, on the blocker's branch; a restack that fails parks it in needs_you.
func TestStackedTaskStartsOnBlockerInReview(t *testing.T) {
	e := setup(t)
	blocker := e.task(t, "first", 0)
	waiting := e.task(t, "second", 0)
	store.AddLink(e.db, blocker.ID, waiting.ID, store.LinkBlocks)
	store.AddLabel(e.db, waiting.ID, store.LabelStack)
	e.tick(t) // blocker launches and gets its worktree
	bwt := *e.get(t, blocker.ID).Repos[0].WorktreePath
	git(t, bwt, "commit", "--allow-empty", "-m", "blocker work")
	e.db.Exec(`UPDATE tasks SET status=? WHERE id=?`, store.StatusReview, blocker.ID)
	e.tick(t)
	w := e.get(t, waiting.ID)
	if w.Status != store.StatusRunning {
		t.Fatalf("stacked task did not start: %s", w.Status)
	}
	if err := exec.Command("git", "-C", *w.Repos[0].WorktreePath, "merge-base", "--is-ancestor", e.get(t, blocker.ID).Repos[0].Branch, "HEAD").Run(); err != nil {
		t.Fatal("stacked task's branch is not on its blocker's branch")
	}

	// A blocker in review whose branch does not exist: not started, a system comment says why.
	ghost := e.task(t, "ghost", 0)
	held := e.task(t, "third", 0)
	e.db.Exec(`UPDATE tasks SET status=? WHERE id=?`, store.StatusReview, ghost.ID)
	store.AddLink(e.db, ghost.ID, held.ID, store.LinkBlocks)
	store.AddLabel(e.db, held.ID, store.LabelStack)
	e.tick(t)
	cs, _ := store.ListComments(e.db, held.ID)
	if got := e.get(t, held.ID).Status; got != store.StatusNeedsYou || len(cs) == 0 || !strings.Contains(cs[len(cs)-1].Body, "does not exist") {
		t.Fatalf("held task: status %s, comments %+v", got, cs)
	}
}

// Backlog is parked: clearing blockers never starts it. Only todo tasks auto-start (TestBlockedTaskWaits).
func TestBacklogTaskStaysParkedWhenBlockerDone(t *testing.T) {
	e := setup(t)
	a, parked := e.task(t, "a", 0), e.task(t, "parked", 0)
	if err := store.AddLink(e.db, a.ID, parked.ID, store.LinkBlocks); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, parked.ID, store.StatusBacklog, store.ActorHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, a.ID, store.StatusCancelled, store.ActorHuman); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if got := e.get(t, parked.ID).Status; got != store.StatusBacklog {
		t.Fatalf("backlog task is %s, want backlog", got)
	}
}

func TestDebounce(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	if _, err := store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	e.now = base.Add(5 * time.Second)
	e.tick(t)
	if e.get(t, tk.ID).Status != store.StatusTodo {
		t.Fatal("launched inside the debounce window")
	}
	e.now = base.Add(25 * time.Second)
	e.tick(t)
	if e.get(t, tk.ID).Status != store.StatusRunning {
		t.Fatal("did not launch after the debounce window")
	}
	if raw, _ := os.ReadFile(filepath.Join(e.fake, "log")); !strings.Contains(string(raw), "\n- [human] hi") {
		t.Error("prompt lacks the comment delta")
	}
	if left, _ := store.UnconsumedComments(e.db, tk.ID); len(left) != 0 {
		t.Error("comment not consumed")
	}
}

func TestResumeVsFresh(t *testing.T) {
	for _, tc := range []struct {
		peak   int64
		body   string
		fails  int
		labels []string
		resume bool
	}{
		{1000, "more", 0, nil, true},
		{100000, "more", 0, nil, false},
		{1000, "#fresh\nstart over", 0, nil, false},
		{100000, "#resume please", 0, nil, true},
		{1000, "retry", 1, nil, false},                                              // last run failed: fresh
		{1000, "#resume retry", 1, nil, true},                                       // unless forced
		{1000, "settled", 0, []string{"epic", "epic:e", "epic_stage:build"}, false}, // root about to verify: fresh
		{1000, "more", 0, []string{"epic", "epic:e", "epic_stage:spec"}, true},
		{1000, "more", 0, []string{"epic:e", "epic_stage:build"}, true}, // a member, not the root
	} {
		e := setup(t)
		tk := e.task(t, "t", 0)
		for _, l := range tc.labels {
			if err := store.AddLabel(e.db, tk.ID, l); err != nil {
				t.Fatal(err)
			}
		}
		if tc.fails > 0 {
			tk = e.get(t, tk.ID)
			tk.ConsecutiveFailures = tc.fails
			if err := store.UpdateTask(e.db, tk); err != nil {
				t.Fatal(err)
			}
		}
		r, _ := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
		sess, bg := "sess-1", "oldbg001"
		r.SessionID, r.BgID, r.Status, r.CtxPeak = &sess, &bg, "finished", tc.peak
		if err := store.UpdateRun(e.db, r); err != nil {
			t.Fatal(err)
		}
		store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: tc.body})
		e.now = time.Now().Add(time.Minute)
		e.tick(t)
		a := strings.Join(launches(t, e.fake)[0], " ")
		if tc.resume {
			if !strings.Contains(a, "--bg --resume sess-1 --settings "+filepath.Join(e.d.Svc.Home, "claude-settings.json")+" New comments on "+tk.Key) || strings.Contains(a, "--permission-mode") {
				t.Errorf("%+v: not a bare resume: %q", tc, a)
			}
		} else if strings.Contains(a, "--resume") || !strings.Contains(a, "You are working on") {
			t.Errorf("%+v: not fresh: %q", tc, a)
		}
		run, _ := store.LatestRun(e.db, tk.ID)
		if tc.resume && (run.Mode != "resume" || run.SessionID == nil || *run.SessionID != sess) {
			t.Errorf("resume run %+v", run)
		}
	}
}

// A PR review comment starts fresh unless the latest run was itself triggered by PR review comments.
func TestPRReviewFreshUnlessLastWasPRReview(t *testing.T) {
	for _, tc := range []struct {
		prevSource, body string
		resume           bool
	}{
		{"", "", false},                 // last run was a work run
		{core.SourcePRReview, "", true}, // last run was a PR review
		{"", "#resume go on", true},     // explicit directive wins
	} {
		e := setup(t)
		tk := e.task(t, "t", 0)
		r, _ := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
		sess, bg := "sess-1", "oldbg001"
		r.SessionID, r.BgID, r.Status, r.CtxPeak = &sess, &bg, "finished", 1000
		store.UpdateRun(e.db, r)
		prev, _ := store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorSystem, Source: tc.prevSource, Body: "earlier"})
		store.ConsumeComments(e.db, []int64{prev.ID}, r.ID)
		store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorSystem, Source: core.SourcePRReview, Body: "PR review on x"})
		if tc.body != "" {
			store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: tc.body})
		}
		e.now = time.Now().Add(time.Minute)
		e.tick(t)
		if a := strings.Join(launches(t, e.fake)[0], " "); strings.Contains(a, "--resume") != tc.resume {
			t.Errorf("%+v: resume=%v: %q", tc, !tc.resume, a)
		}
	}
}

func TestMaxParallel(t *testing.T) {
	e := setup(t)
	store.SetSetting(e.db, "max_parallel", "1")
	lo, hi := e.task(t, "low", 0), e.task(t, "high", 5)
	e.tick(t)
	if e.get(t, hi.ID).Status != store.StatusRunning || e.get(t, lo.ID).Status != store.StatusTodo {
		t.Fatalf("hi=%s lo=%s", e.get(t, hi.ID).Status, e.get(t, lo.ID).Status)
	}
	e.tick(t)
	if n := len(launches(t, e.fake)); n != 1 {
		t.Errorf("launches %d", n)
	}
}

func TestLaunchFailures(t *testing.T) {
	e := setup(t)
	store.SetSetting(e.db, "max_consecutive_failures", "2")
	os.WriteFile(filepath.Join(e.fake, "fail"), []byte("Workspace not trusted\n"), 0o644)
	tk := e.task(t, "t", 0)
	e.tick(t)
	got := e.get(t, tk.ID)
	if got.Status != store.StatusTodo || got.ConsecutiveFailures != 1 {
		t.Fatalf("after 1: %s/%d", got.Status, got.ConsecutiveFailures)
	}
	run, _ := store.LatestRun(e.db, tk.ID)
	if run.Status != "failed" || run.Error == nil || !strings.Contains(*run.Error, "not trusted") {
		t.Fatalf("run %+v", run)
	}
	e.tick(t)
	got = e.get(t, tk.ID)
	if got.Status != store.StatusFailed || got.ConsecutiveFailures != 2 {
		t.Fatalf("after 2: %s/%d", got.Status, got.ConsecutiveFailures)
	}
	cs, _ := store.ListComments(e.db, tk.ID)
	if len(cs) == 0 || cs[len(cs)-1].Author != store.AuthorSystem || !strings.Contains(cs[len(cs)-1].Body, "open "+e.repo.Path+" in Claude once") {
		t.Fatalf("comments %+v", cs)
	}
}

func TestFailedLaunchKeepsCommentDelta(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: "please do X"})
	fail := filepath.Join(e.fake, "fail")
	os.WriteFile(fail, []byte("boom\n"), 0o644)
	e.now = time.Now().Add(time.Minute)
	e.tick(t)
	if left, _ := store.UnconsumedComments(e.db, tk.ID); len(left) != 1 {
		t.Fatalf("comment lost after failed launch: %d unconsumed", len(left))
	}
	os.Remove(fail)
	e.tick(t)
	if raw, _ := os.ReadFile(filepath.Join(e.fake, "log")); !strings.Contains(string(raw), "\n- [human] please do X") {
		t.Error("retry prompt lacks the comment")
	}
	if left, _ := store.UnconsumedComments(e.db, tk.ID); len(left) != 0 {
		t.Error("comment not consumed by the successful run")
	}
}

func TestStatusFailureReleasesComments(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	c, _ := store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: "please do X"})
	// Another actor moves the task off todo after the dispatcher picked it, so todo->running fails.
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}
	run, err := e.d.start(t.Context(), tk, []store.Comment{c})
	if err == nil {
		t.Fatal("start succeeded despite the status conflict")
	}
	if left, _ := store.UnconsumedComments(e.db, tk.ID); len(left) != 1 {
		t.Fatalf("comment stays consumed by a run that never launched: %d unconsumed", len(left))
	}
	if err := e.d.fail(tk, run, err); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetRun(e.db, run.ID); got.Status != "failed" {
		t.Fatalf("run left %s", got.Status)
	}
}

func TestReapVanished(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	e.tick(t) // launches, bg abcd0001
	run, _ := store.LatestRun(e.db, tk.ID)

	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001"}]`), 0o644)
	e.now = time.Now().Add(time.Minute)
	e.tick(t)
	if e.get(t, tk.ID).Status != store.StatusRunning {
		t.Fatal("reaped a live session")
	}

	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[]`), 0o644)
	e.now = time.Now().Add(5 * time.Second) // younger than the grace period
	e.tick(t)
	if e.get(t, tk.ID).Status != store.StatusRunning {
		t.Fatal("reaped inside the grace period")
	}

	e.now = time.Now().Add(time.Minute)
	e.tick(t)
	got, _ := store.GetRun(e.db, run.ID)
	if got.Status != "failed" || got.Error == nil || *got.Error != "session vanished" {
		t.Fatalf("run %+v", got)
	}
	if e.get(t, tk.ID).Status != store.StatusNeedsYou {
		t.Fatalf("task %s", e.get(t, tk.ID).Status)
	}
	cs, _ := store.ListComments(e.db, tk.ID)
	if len(cs) != 1 || cs[0].Author != store.AuthorSystem {
		t.Fatalf("comments %+v", cs)
	}
}

// A session that errored at startup (unknown model) stays in `claude agents` with state failed:
// the task goes to needs_you at once, with a hint, instead of sitting in running forever.
func TestReapFailedSession(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	e.tick(t) // launches, bg abcd0001
	run, _ := store.LatestRun(e.db, tk.ID)

	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001","sessionId":"s1","state":"failed"}]`), 0o644)
	e.tick(t) // inside the grace period: a vanished session would be spared
	got, _ := store.GetRun(e.db, run.ID)
	if got.Status != "failed" || got.Error == nil || *got.Error != "session failed" {
		t.Fatalf("run %+v", got)
	}
	if e.get(t, tk.ID).Status != store.StatusNeedsYou {
		t.Fatalf("task %s", e.get(t, tk.ID).Status)
	}
	cs, _ := store.ListComments(e.db, tk.ID)
	if len(cs) != 1 || !strings.Contains(cs[0].Body, "unknown model") {
		t.Fatalf("comments %+v", cs)
	}
}

func TestReapInteractive(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	sess := "sess-manual"
	run, err := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "interactive", Mode: "fresh", Status: "running", SessionID: &sess})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}

	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"sessionId":"sess-manual","pid":42}]`), 0o644)
	e.now = time.Now().Add(time.Minute)
	e.d.reap(t.Context())
	if got, _ := store.GetRun(e.db, run.ID); got.Status != "running" {
		t.Fatal("reaped a live session")
	}

	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[]`), 0o644)
	e.now = time.Now().Add(5 * time.Second) // younger than the grace period
	e.d.reap(t.Context())
	if got, _ := store.GetRun(e.db, run.ID); got.Status != "running" {
		t.Fatal("reaped inside the grace period")
	}

	e.now = time.Now().Add(time.Minute)
	e.d.reap(t.Context())
	got, _ := store.GetRun(e.db, run.ID)
	if got.Status != "finished" || got.Error != nil || got.EndedAt == nil {
		t.Fatalf("run %+v", got)
	}
	if e.get(t, tk.ID).Status != store.StatusNeedsYou {
		t.Fatalf("task %s", e.get(t, tk.ID).Status)
	}
}

func TestReapVanishedWithQueuedCommentRequeues(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	e.tick(t)
	if _, err := store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: "while running"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[]`), 0o644)
	e.now = time.Now().Add(time.Minute)
	e.tick(t) // reaps, requeues, and relaunches with the queued comment
	if left, _ := store.UnconsumedComments(e.db, tk.ID); len(left) != 0 {
		t.Fatalf("%d comments still queued; task %s", len(left), e.get(t, tk.ID).Status)
	}
}

func TestAdoptSessionWithoutHooks(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	e.tick(t) // launches, bg abcd0001, hooks never fire
	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001","sessionId":"sess-9","status":"busy"}]`), 0o644)
	e.tick(t)
	run, _ := store.LatestRun(e.db, tk.ID)
	if run.Status != "running" || run.SessionID == nil || *run.SessionID != "sess-9" {
		t.Fatalf("run %+v", run)
	}
}

func TestReapLaunchingNoBg(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	// Simulate a crash between CreateRun and saving the bg id.
	run, err := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}
	e.now = time.Now().Add(5 * time.Second) // inside the grace period
	e.d.reap(t.Context())
	if got, _ := store.GetRun(e.db, run.ID); got.Status != "launching" {
		t.Fatal("reaped inside the grace period")
	}

	e.now = time.Now().Add(time.Minute)
	if err := e.d.reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetRun(e.db, run.ID)
	if got.Status != "failed" || got.Error == nil || *got.Error != "launch interrupted" {
		t.Fatalf("run %+v", got)
	}
	if e.get(t, tk.ID).Status != store.StatusNeedsYou {
		t.Fatalf("task %s", e.get(t, tk.ID).Status)
	}
	if cs, _ := store.ListComments(e.db, tk.ID); len(cs) != 1 || cs[0].Author != store.AuthorSystem {
		t.Fatalf("comments %+v", cs)
	}
}

func TestLockExclusive(t *testing.T) {
	home := t.TempDir()
	rel, err := Lock(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(home); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	rel()
	rel2, err := Lock(home)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	rel2()
}

func TestPRMergeRemovesSessions(t *testing.T) {
	e := setup(t)
	ghDir := t.TempDir()
	gh := "#!/bin/sh\necho '[{\"url\":\"https://x/pr/1\",\"state\":\"MERGED\",\"number\":1,\"reviewDecision\":\"\",\"updatedAt\":\"2026-01-01T00:00:00Z\"}]'\n"
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tk, err := store.CreateTask(e.db, store.Task{Title: "Merged", Status: store.StatusReview},
		[]store.TaskRepo{{RepoID: e.repo.ID, IsPrimary: true, Branch: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	bg := "abcd0001"
	if _, err := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "finished", BgID: &bg}); err != nil {
		t.Fatal(err)
	}
	e.d.syncPRs(t.Context())
	if got := e.get(t, tk.ID); got.Status != store.StatusDone {
		t.Fatalf("status %s", got.Status)
	}
	b, _ := os.ReadFile(filepath.Join(e.fake, "log"))
	if !strings.Contains(string(b), "|rm\x1fabcd0001\x1f\n") {
		t.Fatalf("no rm call in log: %q", b)
	}
}

func TestModelPrecedence(t *testing.T) {
	e := setup(t)
	t.Setenv("HOME", t.TempDir())
	store.SetSetting(e.db, "default_model", "sonnet")
	dir := filepath.Join(e.repo.Path, ".claude", "agents")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.md"), []byte("---\nname: a\nmodel: opus\n---\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.md"), []byte("---\nname: b\n---\n"), 0o644)
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		model, agent *string
		want         string
	}{
		{nil, nil, "sonnet"}, {str("haiku"), str("a"), "haiku"}, {nil, str("a"), ""}, {nil, str("b"), "sonnet"},
	} {
		tk := e.task(t, "t", 0)
		tk.Model, tk.Agent = c.model, c.agent
		if got := e.d.model(tk); got != c.want {
			t.Errorf("%v %v: got %q want %q", c.model, c.agent, got, c.want)
		}
	}
}

// A running resume whose bg agent works under a new session id follows that id, so its Stop hook finds it.
func TestReapFollowsResumedSessionID(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	bg, old := "abcd0001", "sess-old"
	r, _ := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "resume", Status: "running", BgID: &bg, SessionID: &old})
	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001","sessionId":"sess-new","status":"busy"}]`), 0o644)
	if err := e.d.reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetRun(e.db, r.ID); got.Status != "running" || *got.SessionID != "sess-new" {
		t.Fatalf("run %+v", got)
	}
}

// endedRun records a finished run of the task at the given time.
func (e *env) endedRun(t *testing.T, task store.Task, at time.Time) {
	t.Helper()
	r, err := store.CreateRun(e.db, store.Run{TaskID: task.ID, Kind: "auto", Mode: "fresh", Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	end := at.UTC().Format(time.RFC3339)
	r.Status, r.EndedAt = "done", &end
	if err := store.UpdateRun(e.db, r); err != nil {
		t.Fatal(err)
	}
}

func (e *env) epic(t *testing.T, status store.Status) (root, child store.Task) {
	t.Helper()
	root = e.task(t, "Epic", 0)
	if err := store.MakeEpic(e.db, root.ID, "os"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.StartFlow(e.db, root.ID); err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateTask(e.db, store.Task{Title: "Child", Status: store.StatusBacklog, ParentID: &root.ID},
		[]store.TaskRepo{{RepoID: e.repo.ID, IsPrimary: true, Branch: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, root.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, root.ID, status, store.ActorSystem); err != nil {
		t.Fatal(err)
	}
	return root, child
}

func TestEpicWakesWhenChildrenSettle(t *testing.T) {
	e := setup(t)
	root, child := e.epic(t, store.StatusNeedsYou)
	t0 := time.Now().Add(-time.Hour)
	e.endedRun(t, root, t0)

	// A child still working: the epic stays asleep.
	store.UpdateTaskStatus(e.db, child.ID, store.StatusTodo, store.ActorHuman)
	store.UpdateTaskStatus(e.db, child.ID, store.StatusRunning, store.ActorSystem)
	e.endedRun(t, child, t0.Add(time.Minute))
	e.d.wakeEpics()
	if got := e.get(t, root.ID); got.Status != store.StatusNeedsYou {
		t.Fatalf("woke with a child running: %s", got.Status)
	}

	// The child settles after the epic's last run: the epic wakes once.
	store.UpdateTaskStatus(e.db, child.ID, store.StatusReview, store.ActorSystem)
	e.d.wakeEpics()
	if got := e.get(t, root.ID); got.Status != store.StatusTodo {
		t.Fatalf("not woken: %s", got.Status)
	}
	cs, _ := store.ListComments(e.db, root.ID)
	if n := len(cs); n != 1 || cs[0].Body != "all sub-tasks settled (stage chart)" {
		t.Fatalf("comments = %+v", cs)
	}
	// No flow restart without a human.
	if f, _ := store.ActiveFlow(e.db, root.ID); f == nil || f.Attempt != 1 {
		t.Fatalf("flow = %+v", f)
	}
}

func TestEpicWaitsWhileChildrenQueued(t *testing.T) {
	e := setup(t)
	root, child := e.epic(t, store.StatusNeedsYou)
	store.UpdateTaskStatus(e.db, root.ID, store.StatusTodo, store.ActorHuman)
	store.UpdateTaskStatus(e.db, child.ID, store.StatusTodo, store.ActorHuman)
	e.tick(t)
	if got := e.get(t, root.ID); got.Status != store.StatusTodo {
		t.Fatalf("epic launched beside its todo child: %s", got.Status)
	}
	if got := e.get(t, child.ID); got.Status != store.StatusRunning {
		t.Fatalf("child: %s", got.Status)
	}
}

// A human comment on an epic must not wait for its sub-tasks to settle.
func TestEpicLaunchesForHumanCommentBesideTodoChild(t *testing.T) {
	e := setup(t)
	root, child := e.epic(t, store.StatusNeedsYou)
	store.UpdateTaskStatus(e.db, root.ID, store.StatusTodo, store.ActorHuman)
	store.UpdateTaskStatus(e.db, child.ID, store.StatusTodo, store.ActorHuman)
	c, err := store.AddComment(e.db, store.Comment{TaskID: root.ID, Author: "human", Body: "expand on AC4"})
	if err != nil {
		t.Fatal(err)
	}
	e.db.Exec(`UPDATE comments SET send_now=1 WHERE id=?`, c.ID)
	e.tick(t)
	if got := e.get(t, root.ID); got.Status != store.StatusRunning {
		t.Fatalf("epic did not answer the human comment: %s", got.Status)
	}
}

// A spawned `[todo]` child blocked by a task starts once the blocker is done; a plain one stays in backlog.
func TestSpawnedTodoChildStartsAfterBlocker(t *testing.T) {
	e := setup(t)
	parent, blocker := e.task(t, "parent", 0), e.task(t, "blocker", 0)
	parent, _ = store.GetTask(e.db, parent.ID)
	kids, err := core.SpawnChildren(e.db, parent, []string{"[todo] auto | do it", "parked | do it later"})
	if err != nil || len(kids) != 2 {
		t.Fatalf("spawn: %v %d", err, len(kids))
	}
	auto, parked := kids[0], kids[1]
	if auto.Status != store.StatusTodo || parked.Status != store.StatusBacklog {
		t.Fatalf("statuses %s/%s", auto.Status, parked.Status)
	}
	for _, id := range []int64{auto.ID, parked.ID} {
		if err := store.AddLink(e.db, blocker.ID, id, store.LinkBlocks); err != nil {
			t.Fatal(err)
		}
	}
	e.tick(t) // blocker launches; its children wait
	if got := e.get(t, auto.ID).Status; got != store.StatusTodo {
		t.Fatalf("blocked todo child is %s", got)
	}
	for _, to := range []struct {
		s store.Status
		a store.Actor
	}{{store.StatusReview, store.ActorSystem}, {store.StatusDone, store.ActorHuman}} {
		if _, err := store.UpdateTaskStatus(e.db, blocker.ID, to.s, to.a); err != nil {
			t.Fatal(err)
		}
	}
	e.tick(t)
	if got := e.get(t, auto.ID).Status; got != store.StatusRunning {
		t.Fatalf("todo child is %s, want running", got)
	}
	if got := e.get(t, parked.ID).Status; got != store.StatusBacklog {
		t.Fatalf("backlog child is %s", got)
	}
}

func TestReapAgy(t *testing.T) {
	e := setup(t)
	runnerName := "agy"
	tk := e.task(t, "t", 0)
	tk.Runner = &runnerName
	tk.Description = "Approach: settled" // not a first-run Approach, so done goes to review
	if err := store.UpdateTask(e.db, tk); err != nil {
		t.Fatal(err)
	}

	pid := "9999999" // non-existent PID
	run, err := store.CreateRun(e.db, store.Run{
		TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "running", BgID: &pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}

	logPath := runner.BgLogPath(e.d.Svc.Home, tk.Key)
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	os.WriteFile(logPath, []byte("<conveyor>\nstatus: done\nsummary: completed agy run\nstate: clean\nnext: none\n</conveyor>"), 0o644)

	e.now = time.Now().Add(time.Minute)
	e.d.reap(t.Context())

	got, err := store.GetRun(e.db, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "finished" {
		t.Fatalf("expected run finished, got %s", got.Status)
	}
	if got.Summary == nil || *got.Summary != "completed agy run" {
		t.Fatalf("unexpected summary: %v", got.Summary)
	}
	if e.get(t, tk.ID).Status != store.StatusReview {
		t.Fatalf("expected task status review, got %s", e.get(t, tk.ID).Status)
	}
}

func TestReapAgyInterruptedDoesNotCopyPriorReply(t *testing.T) {
	e := setup(t)
	runnerName := "agy"
	tk := e.task(t, "t", 0)
	tk.Runner = &runnerName
	tk.Description = "Approach: settled" // not a first-run Approach, so done goes to review
	if err := store.UpdateTask(e.db, tk); err != nil {
		t.Fatal(err)
	}

	pid := "9999999"
	run, err := store.CreateRun(e.db, store.Run{
		TaskID: tk.ID, Kind: "auto", Mode: "resume", Status: "running", BgID: &pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}

	logPath := runner.BgLogPath(e.d.Svc.Home, tk.Key)
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	// Prior run had finished with a status block; current run appended a turn marker and interrupted.
	logContent := "<conveyor>\nstatus: done\nsummary: prior reply\nstate: clean\nnext: none\n</conveyor>" +
		agy.TurnMarker +
		"working on next task...\nerror: interrupted\n"
	os.WriteFile(logPath, []byte(logContent), 0o644)

	e.now = time.Now().Add(time.Minute)
	e.d.reap(t.Context())

	got, err := store.GetRun(e.db, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "finished" {
		t.Fatalf("expected run finished, got %s", got.Status)
	}
	if got.Summary != nil {
		t.Fatalf("expected nil summary on interrupt, got %q (prior reply copied)", *got.Summary)
	}
	if e.get(t, tk.ID).Status != store.StatusNeedsYou {
		t.Fatalf("expected task status needs_you, got %s", e.get(t, tk.ID).Status)
	}
}

func TestReapAgyQuotingInterruptDoesNotFalsePositive(t *testing.T) {
	e := setup(t)
	runnerName := "agy"
	tk := e.task(t, "t", 0)
	tk.Runner = &runnerName
	tk.Description = "Approach: settled" // not a first-run Approach, so done goes to review
	if err := store.UpdateTask(e.db, tk); err != nil {
		t.Fatal(err)
	}

	pid := "9999999"
	run, err := store.CreateRun(e.db, store.Run{
		TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "running", BgID: &pid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}

	logPath := runner.BgLogPath(e.d.Svc.Home, tk.Key)
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	// Output quotes "error: interrupted" early in explanation, followed by padding and valid status block.
	padding := strings.Repeat("investigating the interrupted run and resolving the issue.\n", 10)
	logContent := "Earlier I saw error: interrupted in the session logs.\n" + padding +
		"<conveyor>\nstatus: done\nsummary: successfully handled quote\nstate: clean\nnext: none\n</conveyor>\n"
	os.WriteFile(logPath, []byte(logContent), 0o644)

	e.now = time.Now().Add(time.Minute)
	e.d.reap(t.Context())

	got, err := store.GetRun(e.db, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "finished" {
		t.Fatalf("expected run finished, got %s", got.Status)
	}
	if got.Summary == nil || *got.Summary != "successfully handled quote" {
		t.Fatalf("expected parsed summary, got %v", got.Summary)
	}
	if e.get(t, tk.ID).Status != store.StatusReview {
		t.Fatalf("expected task status review, got %s", e.get(t, tk.ID).Status)
	}
}

// attachCmd returns the task's "attach" action command, via core like the UI.
func (e *env) attachCmd(t *testing.T, key string) string {
	t.Helper()
	acts, err := (&core.Service{DB: e.db, Home: e.d.Svc.Home, Bin: "/bin/conveyor"}).Actions(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.Kind == "attach" {
			return a.Cmd
		}
	}
	t.Fatalf("no attach action in %+v", acts)
	return ""
}

// A run keeps the runner it started with: switching the task (and default_runner) to agy while a
// Claude run is live must not reap or attach it as agy.
func TestRunKeepsRunnerClaudeToAgy(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	e.tick(t) // launches a claude run, bg abcd0001
	run, _ := store.LatestRun(e.db, tk.ID)
	if run.Runner != "claude" {
		t.Fatalf("run runner %q", run.Runner)
	}
	agy := "agy"
	tk = e.get(t, tk.ID)
	tk.Runner = &agy
	if err := store.UpdateTask(e.db, tk); err != nil {
		t.Fatal(err)
	}
	store.SetSetting(e.db, "default_runner", "agy")

	if got := e.attachCmd(t, tk.Key); got != "claude attach 'abcd0001'" {
		t.Fatalf("attach %q", got)
	}
	os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001"}]`), 0o644)
	e.now = time.Now().Add(time.Minute)
	e.tick(t) // agy would see no PID "abcd0001" and finish the run
	if got, _ := store.GetRun(e.db, run.ID); got.Status != "running" && got.Status != "launching" {
		t.Fatalf("live claude run reaped: %+v", got)
	}
	if e.get(t, tk.ID).Status != store.StatusRunning {
		t.Fatalf("task %s", e.get(t, tk.ID).Status)
	}
}

// The reverse: an agy run reaps and attaches as agy after the task switches to claude.
func TestRunKeepsRunnerAgyToClaude(t *testing.T) {
	e := setup(t)
	tk := e.task(t, "t", 0)
	tk, err := workspace.Ensure(e.db, e.d.Svc.Home, tk)
	if err != nil {
		t.Fatal(err)
	}
	claudeName := "claude"
	tk.Runner = &claudeName
	if err := store.UpdateTask(e.db, tk); err != nil {
		t.Fatal(err)
	}
	pid, sess := "9999999", "conv-1" // non-existent PID: the agy run has ended
	run, err := store.CreateRun(e.db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "running", BgID: &pid, SessionID: &sess, Runner: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskStatus(e.db, tk.ID, store.StatusRunning, store.ActorSystem); err != nil {
		t.Fatal(err)
	}

	if got := e.attachCmd(t, tk.Key); !strings.HasPrefix(got, "kill -TERM 9999999 ") {
		t.Fatalf("attach %q", got)
	}
	logPath := runner.BgLogPath(e.d.Svc.Home, tk.Key)
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	os.WriteFile(logPath, []byte("<conveyor>\nstatus: done\nsummary: agy done\nstate: clean\nnext: none\n</conveyor>"), 0o644)
	e.now = time.Now().Add(time.Minute)
	if err := e.d.reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetRun(e.db, run.ID)
	if got.Status != "finished" || got.Summary == nil || *got.Summary != "agy done" { // claude would fail it as vanished
		t.Fatalf("run %+v", got)
	}
}

func TestRunStartsJiraPoller(t *testing.T) {
	e := setup(t)
	started := make(chan *core.Service, 1)
	old := pollJira
	pollJira = func(_ context.Context, svc *core.Service) { started <- svc }
	t.Cleanup(func() { pollJira = old })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.d.Run(ctx)
	select {
	case svc := <-started:
		if svc.DB != e.db {
			t.Fatal("poller got the wrong DB")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dispatcher did not start the Jira poller")
	}
}

// A run whose task was cancelled, or whose finished session is still listed as done, must not hold a
// max_parallel slot forever.
func TestReapStaleListedSession(t *testing.T) {
	for _, c := range []struct{ status, state string }{
		{"cancelled", "working"},
		{"needs_you", "done"},
	} {
		e := setup(t)
		tk := e.task(t, "t", 0)
		e.tick(t) // launches, bg abcd0001
		run, _ := store.LatestRun(e.db, tk.ID)

		os.WriteFile(filepath.Join(e.fake, "agents.json"), []byte(`[{"id":"abcd0001","sessionId":"s1","state":"`+c.state+`"}]`), 0o644)
		e.now = time.Now().Add(time.Minute)
		e.tick(t) // adopts the session id: still a live running task
		if _, err := e.db.Exec(`UPDATE tasks SET status=? WHERE id=?`, c.status, tk.ID); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		if got, _ := store.GetRun(e.db, run.ID); got.Status != "failed" {
			t.Fatalf("%s/%s: run %+v", c.status, c.state, got)
		}
	}
}

// A comment starts its run at created_at+debounce from the wake timer, long before the next tick.
func TestCommentLaunchesWithoutWaitingForTick(t *testing.T) {
	e := setup(t)
	e.d.Now = nil // real clock: Run's timers do not follow e.now
	store.SetSetting(e.db, "comment_debounce_secs", "2")
	store.SetSetting(e.db, "dispatch_tick_secs", "15")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.d.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for i := 0; store.GetMeta(e.db, "dispatch_last_tick_at") == ""; i++ { // the first tick is over
		if i > 100 {
			t.Fatal("no first tick")
		}
		time.Sleep(50 * time.Millisecond)
	}
	tk := e.task(t, "t", 0)
	start := time.Now()
	if _, err := store.AddComment(e.db, store.Comment{TaskID: tk.ID, Author: store.AuthorHuman, Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	for e.get(t, tk.ID).Status != store.StatusRunning {
		if time.Since(start) > 3*time.Second { // debounce 2s + 1s
			t.Fatal("comment did not launch within debounce + 1s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTickWritesHeartbeat(t *testing.T) {
	e := setup(t)
	store.SetSetting(e.db, "dispatch_tick_secs", "99") // clamped to 15
	e.tick(t)
	last, every, ok := store.Heartbeat(e.db)
	if !ok || every != 15*time.Second || e.now.Sub(last) > time.Second {
		t.Fatalf("heartbeat = %v %v %v", last, every, ok)
	}
	if store.HeartbeatStale(e.db, e.now.Add(44*time.Second)) || !store.HeartbeatStale(e.db, e.now.Add(46*time.Second)) {
		t.Error("stale should start after 3 intervals")
	}
}

func TestSkillPreflight(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // ListSkills also scans ~/.claude
	e := setup(t)
	sk := filepath.Join(e.repo.Path, ".claude", "skills", "tdd")
	os.MkdirAll(sk, 0o755)
	os.WriteFile(filepath.Join(sk, "SKILL.md"), []byte("---\nname: tdd\ndescription: d\n---\n"), 0o644)
	bad, ok := e.task(t, "Bad", 1), e.task(t, "Ok", 0)
	store.AddLabel(e.db, bad.ID, "skill:tdd")
	store.AddLabel(e.db, bad.ID, "skill:nope")
	store.AddLabel(e.db, ok.ID, "skill:tdd")
	store.AddLabel(e.db, ok.ID, "skill:plug:thing") // namespaced: not checkable, passes
	e.tick(t)
	if got := e.get(t, bad.ID); got.Status != store.StatusNeedsYou {
		t.Fatalf("bad status %s", got.Status)
	}
	if got := e.get(t, ok.ID); got.Status != store.StatusRunning {
		t.Fatalf("ok status %s", got.Status)
	}
	cs, _ := store.ListComments(e.db, bad.ID)
	if len(cs) != 1 || cs[0].Author != store.AuthorSystem || !strings.Contains(cs[0].Body, "nope") || strings.Contains(cs[0].Body, "tdd") {
		t.Errorf("comments %+v", cs)
	}
	if ls := launches(t, e.fake); len(ls) != 1 {
		t.Errorf("launches %v", ls)
	}
}

// A launched run records the model it resolved to, including one set only by the agent's frontmatter.
func TestRunRecordsModel(t *testing.T) {
	e := setup(t)
	t.Setenv("HOME", t.TempDir())
	store.SetSetting(e.db, "default_model", "sonnet")
	dir := filepath.Join(e.repo.Path, ".claude", "agents")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.md"), []byte("---\nname: a\nmodel: opus\n---\n"), 0o644)
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		model, agent *string
		want         string
	}{{nil, nil, "sonnet"}, {str("haiku"), nil, "haiku"}, {nil, str("a"), "opus"}} {
		tk := e.task(t, "t", 0)
		tk.Model, tk.Agent = c.model, c.agent
		if err := store.UpdateTask(e.db, tk); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		if run, _ := store.LatestRun(e.db, tk.ID); run.Model != c.want {
			t.Errorf("%v %v: run model %q want %q", c.model, c.agent, run.Model, c.want)
		}
	}
}
