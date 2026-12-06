package automation

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/core"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
)

func at(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }

func TestDue(t *testing.T) {
	last := "2026-01-01T10:00:00Z"
	a := store.Automation{Schedule: "*/15 * * * *", Enabled: true, LastRunAt: &last}
	for _, c := range []struct {
		name string
		mod  func(*store.Automation)
		now  string
		want bool
	}{
		{"before next slot", nil, "2026-01-01T10:14:59Z", false},
		{"at next slot", nil, "2026-01-01T10:15:00Z", true},
		{"missed window fires", nil, "2026-01-01T13:07:00Z", true},
		{"disabled", func(a *store.Automation) { a.Enabled = false }, "2026-01-01T13:07:00Z", false},
		{"bad schedule", func(a *store.Automation) { a.Schedule = "nope" }, "2026-01-01T13:07:00Z", false},
	} {
		x := a
		if c.mod != nil {
			c.mod(&x)
		}
		if got := Due(x, at(c.now)); got != c.want {
			t.Errorf("%s: Due=%v want %v", c.name, got, c.want)
		}
	}
	// a missed run fires once: after recording, it is not due again
	now := at("2026-01-01T13:07:00Z")
	ts := now.Format(time.RFC3339)
	a.LastRunAt = &ts
	if Due(a, now.Add(time.Minute)) {
		t.Error("fired twice for one missed window")
	}
}

// env builds a service with repo "a" and fake conveyor/gh binaries on PATH that log argv.
func env(t *testing.T) (*core.Service, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store.AddRepo(db, store.Repo{Name: "a", Path: "/x/a", DefaultBranch: "main"})
	bind := t.TempDir()
	log := filepath.Join(bind, "argv.log")
	script := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bind, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script("conveyor", `echo "conveyor $@" >> "`+log+`"; echo cli-ok`)
	// gh reports new comments only for PRs whose URL ends in /1
	script("gh", `echo "gh $@" >> "`+log+`"; case "$3" in */1) echo 2;; *) echo 0;; esac`)
	t.Setenv("PATH", bind+":"+os.Getenv("PATH"))
	return &core.Service{DB: db, Home: t.TempDir(), Bin: filepath.Join(bind, "conveyor")}, log
}

func mk(t *testing.T, kind, arg, pre string) store.Automation {
	return store.Automation{Name: "x", Schedule: "* * * * *", Precheck: pre, ActionKind: kind, ActionArg: arg, Enabled: true}
}

func TestRunOneCreateTask(t *testing.T) {
	svc, _ := env(t)
	a := mk(t, "create_task", `{"title":"Fix","description":"saw {output}","repos":["a"],"agent":"reviewer","start":true}`, `echo boom`)
	res, err := RunOne(context.Background(), svc, a)
	if err != nil || res != "created CV-1" {
		t.Fatalf("%q %v", res, err)
	}
	tk, _ := store.GetTaskByKey(svc.DB, "CV-1")
	if tk.Description != "saw boom" || tk.Status != store.StatusTodo || tk.Agent == nil || *tk.Agent != "reviewer" {
		t.Fatalf("%+v", tk)
	}
	// failing precheck skips
	a.Precheck = "exit 1"
	if res, err := RunOne(context.Background(), svc, a); err != nil || !strings.HasPrefix(res, "skipped") {
		t.Fatalf("%q %v", res, err)
	}
	if ts, _ := store.ListTasks(svc.DB); len(ts) != 1 {
		t.Fatal("skipped run created a task")
	}
}

func TestRunOneCommentPRReview(t *testing.T) {
	svc, _ := env(t)
	svc.CreateTask(core.NewTaskInput{Title: "T", Repos: []string{"a"}})
	a := mk(t, "comment", `{"task_key":"CV-1","pr_review":true,"body":"hi"}`, `printf yo`)
	if _, err := RunOne(context.Background(), svc, a); err != nil {
		t.Fatal(err)
	}
	tk, _ := store.GetTaskByKey(svc.DB, "CV-1")
	if cs, _ := store.ListComments(svc.DB, tk.ID); len(cs) != 1 || cs[0].Source != core.SourcePRReview {
		t.Fatalf("%+v", cs)
	}
}

func TestRunOneCommentKey(t *testing.T) {
	svc, _ := env(t)
	svc.CreateTask(core.NewTaskInput{Title: "T", Repos: []string{"a"}})
	a := mk(t, "comment", `{"task_key":"CV-1","body":"hi {output}"}`, `printf yo`)
	if res, err := RunOne(context.Background(), svc, a); err != nil || res != "commented on CV-1" {
		t.Fatalf("%q %v", res, err)
	}
	tk, _ := store.GetTaskByKey(svc.DB, "CV-1")
	cs, _ := store.ListComments(svc.DB, tk.ID)
	if len(cs) != 1 || cs[0].Body != "hi yo" || cs[0].Author != store.AuthorSystem {
		t.Fatalf("%+v", cs)
	}
}

func TestPRSweepTemplate(t *testing.T) {
	svc, log := env(t)
	repo, _ := store.GetRepoByName(svc.DB, "a")
	for i, pr := range []string{"https://gh/o/r/pull/1", "https://gh/o/r/pull/2"} {
		pr := pr
		_ = i
		tk, err := store.CreateTask(svc.DB, store.Task{Title: "T", Status: store.StatusReview},
			[]store.TaskRepo{{RepoID: repo.ID, IsPrimary: true, Branch: "t", PRURL: &pr}})
		if err != nil {
			t.Fatal(err)
		}
		_ = tk
	}
	a := Templates["pr-sweep"]
	since := "2026-01-01T00:00:00Z"
	a.LastRunAt = &since
	res, err := RunOne(context.Background(), svc, a)
	if err != nil || res != "commented on CV-1" {
		t.Fatalf("%q %v", res, err)
	}
	t1, _ := store.GetTaskByKey(svc.DB, "CV-1")
	t2, _ := store.GetTaskByKey(svc.DB, "CV-2")
	if t1.Status != store.StatusTodo || t2.Status != store.StatusReview {
		t.Fatalf("statuses %s %s", t1.Status, t2.Status)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "gh pr view https://gh/o/r/pull/1") {
		t.Fatalf("gh argv: %s", b)
	}
}

func TestRunOneCLI(t *testing.T) {
	svc, log := env(t)
	a := mk(t, "cli", `{"args":["import","jira","--jql","x y"]}`, "")
	res, err := RunOne(context.Background(), svc, a)
	if err != nil || res != "cli-ok" {
		t.Fatalf("%q %v", res, err)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "conveyor --home "+svc.Home+" import jira --jql x y") {
		t.Fatalf("argv: %s", b)
	}
}

func TestTickRecordsRun(t *testing.T) {
	svc, _ := env(t)
	old := "2026-01-01T00:00:00Z"
	a := mk(t, "create_task", `{"title":"Tick","repos":["a"]}`, "")
	a.LastRunAt = &old
	store.CreateAutomation(svc.DB, a)
	now := at("2026-01-01T00:05:00Z")
	if err := Tick(context.Background(), svc, now); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetAutomation(svc.DB, "x")
	if *got.LastRunAt != now.Format(time.RFC3339) || *got.LastResult != "created CV-1" {
		t.Fatalf("%+v", got)
	}
	Tick(context.Background(), svc, now.Add(time.Second)) // not due again
	if ts, _ := store.ListTasks(svc.DB); len(ts) != 1 {
		t.Fatalf("%d tasks", len(ts))
	}
}

func TestOneShotFiresOnceIgnoringSchedule(t *testing.T) {
	svc, _ := env(t)
	r, _ := store.GetRepoByName(svc.DB, "a")
	tk, err := store.CreateTask(svc.DB, store.Task{Title: "t", Status: store.StatusReview}, []store.TaskRepo{{RepoID: r.ID, IsPrimary: true, Branch: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	a := store.Automation{Name: "shot:" + tk.Key, Schedule: "", ActionKind: "comment", TaskID: &tk.ID,
		ActionArg: `{"task_key":"` + tk.Key + `","body":"ping"}`}
	now := at("2026-01-01T00:05:00Z")
	if err := store.ScheduleOnce(svc.DB, a, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	Tick(context.Background(), svc, now) // not yet
	if cs, _ := store.ListComments(svc.DB, tk.ID); len(cs) != 0 {
		t.Fatal("fired early")
	}
	for _, d := range []time.Duration{time.Minute, 2 * time.Minute} {
		if err := Tick(context.Background(), svc, now.Add(d)); err != nil {
			t.Fatal(err)
		}
	}
	if cs, _ := store.ListComments(svc.DB, tk.ID); len(cs) != 1 {
		t.Fatalf("%d comments, want 1", len(cs))
	}
	if as, _ := store.ListAutomations(svc.DB); len(as) != 1 { // only the seeded prune-closed
		t.Fatalf("not deleted: %+v", as)
	}
}

func TestAddRejectsDuplicateName(t *testing.T) {
	svc, _ := env(t)
	a := mk(t, "cli", `{"args":["task","list"]}`, "")
	if err := Add(svc, a); err != nil {
		t.Fatal(err)
	}
	if err := Add(svc, a); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second Add: %v, want already exists", err)
	}
}

// gitRepo registers a real repo "g" with a bare origin, so workspace.Ensure can add worktrees.
func gitRepo(t *testing.T, svc *core.Service) store.Repo {
	t.Helper()
	root := t.TempDir()
	p, o := filepath.Join(root, "g"), filepath.Join(root, "g.git")
	git := func(dir string, args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=a@b", "-c", "user.name=t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(p, 0o755)
	git(p, "init", "-b", "main")
	git(p, "commit", "--allow-empty", "-m", "init")
	git(root, "init", "--bare", o)
	git(p, "remote", "add", "origin", o)
	git(p, "push", "origin", "main")
	r, err := store.AddRepo(svc.DB, store.Repo{Name: "g", Path: p, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPruneClosed(t *testing.T) {
	svc, _ := env(t)
	fake, _ := store.GetRepoByName(svc.DB, "a")
	real := gitRepo(t, svc)
	// mk makes a task; with a worktree when on the real repo.
	mk := func(repo store.Repo, status store.Status, age time.Duration, labels ...string) store.Task {
		tk, err := store.CreateTask(svc.DB, store.Task{Title: "T", Status: status}, []store.TaskRepo{{RepoID: repo.ID, IsPrimary: true, Branch: "t"}})
		if err != nil {
			t.Fatal(err)
		}
		if repo.ID == real.ID {
			if tk, err = workspace.Ensure(svc.DB, svc.Home, tk); err != nil {
				t.Fatal(err)
			}
		}
		for _, l := range labels {
			store.AddLabel(svc.DB, tk.ID, l)
		}
		ts := time.Now().Add(-age).UTC().Format(time.RFC3339)
		svc.DB.Exec(`UPDATE tasks SET updated_at=? WHERE id=?`, ts, tk.ID)
		store.SetSetting(svc.DB, "slack_thread:C:"+tk.Key, tk.Key)
		store.SetSetting(svc.DB, "slack_task:"+tk.Key, "C:"+tk.Key)
		return tk
	}
	day := 24 * time.Hour
	oldDone, oldCan := mk(fake, store.StatusDone, 8*day), mk(fake, store.StatusCancelled, 9*day)
	newDone, run, todo := mk(fake, store.StatusDone, day), mk(fake, store.StatusRunning, 30*day), mk(fake, store.StatusTodo, 30*day)
	archived := mk(fake, store.StatusCancelled, 30*day, store.LabelArchived)
	wtDone := mk(real, store.StatusDone, 8*day)
	wtArchived := mk(real, store.StatusDone, 8*day, store.LabelArchived)
	wtDirty := mk(real, store.StatusDone, 8*day)
	dirty := filepath.Join(workspace.PrimaryPath(wtDirty), "wip")
	os.WriteFile(dirty, []byte("x"), 0o644)
	att := filepath.Join(workspace.Dir(svc.Home, wtDone.Key), "attachments")
	os.MkdirAll(att, 0o755)
	os.WriteFile(filepath.Join(att, "a.png"), []byte("x"), 0o644)
	store.SetSetting(svc.DB, "slack_thread:C:orphan", "CV-999")
	store.SetSetting(svc.DB, "slack_task:CV-998", "C:x")

	a := Templates["prune-closed"]
	res, err := RunOne(context.Background(), svc, a)
	if err != nil || res != "pruned 4 tasks, 10 slack links, 1 dirty workspaces kept" {
		t.Fatalf("%q %v", res, err)
	}
	for _, k := range []string{oldDone.Key, oldCan.Key, wtDone.Key, wtDirty.Key} {
		if _, err := store.GetTaskByKey(svc.DB, k); err == nil {
			t.Errorf("%s kept", k)
		}
	}
	for _, tk := range []store.Task{newDone, run, todo, archived, wtArchived} {
		if _, err := store.GetTaskByKey(svc.DB, tk.Key); err != nil {
			t.Errorf("%s pruned", tk.Key)
		}
		if store.GetSetting(svc.DB, "slack_task:"+tk.Key) == "" {
			t.Errorf("%s link pruned", tk.Key)
		}
	}
	for _, tk := range []store.Task{wtDone, wtArchived} { // attachments go with a deleted task
		if _, err := os.Stat(workspace.Dir(svc.Home, tk.Key)); !os.IsNotExist(err) {
			t.Errorf("%s workspace remains", tk.Key)
		}
	}
	if got, _ := store.GetTaskByKey(svc.DB, wtArchived.Key); got.Repos[0].WorktreePath != nil {
		t.Error("archived task still points at its worktree")
	}
	if _, err := os.Stat(dirty); err != nil {
		t.Fatalf("dirty worktree removed: %v", err)
	}

	// the row is soft-deleted; once clean, the next run's sync removes the workspace
	os.Remove(dirty)
	if res, err := RunOne(context.Background(), svc, a); err != nil || res != "pruned 0 tasks, 0 slack links, 0 dirty workspaces kept" {
		t.Fatalf("%q %v", res, err)
	}
	if _, err := os.Stat(workspace.Dir(svc.Home, wtDirty.Key)); !os.IsNotExist(err) {
		t.Error("cleaned workspace remains")
	}
}

func TestPruneClosedKeepsOpenDescendants(t *testing.T) {
	svc, _ := env(t)
	fake, _ := store.GetRepoByName(svc.DB, "a")
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	mk := func(status store.Status, parent *int64) store.Task {
		tk, err := store.CreateTask(svc.DB, store.Task{Title: "T", Status: status, ParentID: parent}, []store.TaskRepo{{RepoID: fake.ID, IsPrimary: true, Branch: "t"}})
		if err != nil {
			t.Fatal(err)
		}
		svc.DB.Exec(`UPDATE tasks SET updated_at=? WHERE id=?`, old, tk.ID)
		return tk
	}
	gp := mk(store.StatusDone, nil)
	p := mk(store.StatusCancelled, &gp.ID)
	child := mk(store.StatusReview, &p.ID)
	a := Templates["prune-closed"]
	if _, err := RunOne(context.Background(), svc, a); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{gp.Key, p.Key, child.Key} {
		if _, err := store.GetTaskByKey(svc.DB, k); err != nil {
			t.Fatalf("%s pruned while a descendant is open", k)
		}
	}
	svc.DB.Exec(`UPDATE tasks SET status=?, updated_at=? WHERE id=?`, string(store.StatusDone), old, child.ID)
	if _, err := RunOne(context.Background(), svc, a); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{gp.Key, p.Key, child.Key} {
		if _, err := store.GetTaskByKey(svc.DB, k); err == nil {
			t.Errorf("%s kept after all closed", k)
		}
	}
}

func TestPruneSeededAndDue(t *testing.T) {
	svc, _ := env(t)
	if err := Tick(context.Background(), svc, time.Now()); err != nil {
		t.Fatal(err)
	}
	a, err := store.GetAutomation(svc.DB, "prune-closed")
	if err != nil || a.LastResult == nil || !strings.HasPrefix(*a.LastResult, "pruned") {
		t.Fatalf("%+v %v", a, err)
	}
	store.DeleteAutomation(svc.DB, "prune-closed")
	Tick(context.Background(), svc, time.Now())
	if _, err := store.GetAutomation(svc.DB, "prune-closed"); err == nil {
		t.Error("reseeded after rm")
	}
}

// close-tracker automations (created per task by agents) must skip while the task is running:
// running -> done is not a legal move, so the action would fail on every tick.
func TestCloseTrackerSkipsWhileRunning(t *testing.T) {
	svc, log := env(t)
	stub := t.TempDir()
	st := filepath.Join(stub, "status")
	os.WriteFile(filepath.Join(stub, "conveyor"), []byte("#!/bin/sh\nprintf '{\\n  \"status\": \"%s\",\\n}\\n' \"$(cat "+st+")\"\n"), 0o755)
	t.Setenv("PATH", stub+":"+os.Getenv("PATH"))
	pre := `st=$(conveyor task show CV-1 --json | grep -m1 "^  \"status\": " | cut -d\" -f4); case "$st" in running|done|cancelled) exit 1;; esac`
	a := mk(t, "cli", `{"args":["task","move","CV-1","done","--stop"]}`, pre)
	for status, want := range map[string]string{"running": "skipped: precheck failed", "review": "cli-ok", "done": "skipped: precheck failed"} {
		os.WriteFile(st, []byte(status), 0o644)
		if res, err := RunOne(context.Background(), svc, a); err != nil || res != want {
			t.Errorf("%s: %q %v, want %q", status, res, err, want)
		}
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), "task move CV-1 done --stop") != 1 {
		t.Errorf("move should run exactly once: %s", b)
	}
}

func TestRunOneLogsFailure(t *testing.T) {
	svc, _ := env(t)
	a := mk(t, "bad", `{"task_key":"CV-1"}`, "")
	a.ActionKind = "nope"
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	if _, err := RunOne(context.Background(), svc, a); err == nil {
		t.Fatal("want error")
	}
	for _, w := range []string{"automation run failed", "automation=x", "task=CV-1", `unknown action kind`} {
		if !strings.Contains(buf.String(), w) {
			t.Fatalf("missing %q in %s", w, buf.String())
		}
	}
}

func TestNextDue(t *testing.T) {
	last := "2026-01-01T00:00:00Z"
	at := "2026-01-01T00:05:00Z"
	list := []store.Automation{
		{Enabled: true, Schedule: "0 * * * *", LastRunAt: &last},
		{Enabled: true, RunAt: &at},
		{Enabled: false, Schedule: "* * * * *", LastRunAt: &last},
	}
	if got := NextDue(list); !got.Equal(time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC)) {
		t.Errorf("got %v", got)
	}
	if !NextDue(nil).IsZero() {
		t.Error("none should be zero")
	}
}
