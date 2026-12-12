package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTest(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mkRepo(t *testing.T, db *sql.DB, name string) Repo {
	t.Helper()
	r, err := AddRepo(db, Repo{Name: name, Path: "/x/" + name, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mkTask(t *testing.T, db *sql.DB, st Status) Task {
	t.Helper()
	r, err := GetRepoByName(db, "a")
	if err != nil {
		r = mkRepo(t, db, "a")
	}
	tk, err := CreateTask(db, Task{Title: "t", Status: st}, []TaskRepo{{RepoID: r.ID, IsPrimary: true, Branch: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestTransitionTable(t *testing.T) {
	H, S := ActorHuman, ActorSystem
	valid := []struct {
		from, to Status
		actors   []Actor
	}{
		{StatusBacklog, StatusTodo, []Actor{H}},
		{StatusTodo, StatusBacklog, []Actor{H}},
		{StatusTodo, StatusRunning, []Actor{S}},
		{StatusRunning, StatusNeedsYou, []Actor{S}},
		{StatusRunning, StatusReview, []Actor{H, S}},
		{StatusRunning, StatusFailed, []Actor{S}},
		{StatusRunning, StatusTodo, []Actor{S}},
		{StatusNeedsYou, StatusRunning, []Actor{S}},
		{StatusNeedsYou, StatusTodo, []Actor{H, S}},
		{StatusNeedsYou, StatusDone, []Actor{H}},
		{StatusReview, StatusTodo, []Actor{H, S}},
		{StatusReview, StatusNeedsYou, []Actor{S}},
		{StatusReview, StatusDone, []Actor{H, S}},
		{StatusFailed, StatusTodo, []Actor{H, S}},
		{StatusDone, StatusTodo, []Actor{H, S}},
		{StatusCancelled, StatusBacklog, []Actor{H}},
		{StatusCancelled, StatusTodo, []Actor{H}},
		{StatusBacklog, StatusArchived, []Actor{H}},
		{StatusFailed, StatusArchived, []Actor{H}},
		{StatusArchived, StatusBacklog, []Actor{H}},
		{StatusArchived, StatusTodo, []Actor{H}},
	}
	for _, v := range valid {
		for _, a := range []Actor{H, S} {
			want := false
			for _, ok := range v.actors {
				want = want || ok == a
			}
			if got := ValidateTransition(v.from, v.to, a) == nil; got != want {
				t.Errorf("%s->%s by %s: allowed=%v want %v", v.from, v.to, a, got, want)
			}
		}
	}
	// cancel: human only, from any non-terminal status
	for _, from := range AllStatuses {
		terminal := from == StatusDone || from == StatusCancelled || from == StatusArchived
		if got := ValidateTransition(from, StatusCancelled, H) == nil; got == terminal {
			t.Errorf("cancel from %s by human: allowed=%v", from, got)
		}
		if ValidateTransition(from, StatusCancelled, S) == nil {
			t.Errorf("cancel from %s by system must fail", from)
		}
	}
	for _, e := range [][2]Status{{StatusBacklog, StatusRunning}, {StatusTodo, StatusDone}, {StatusDone, StatusReview}, {StatusRunning, StatusBacklog}, {StatusCancelled, StatusRunning}, {StatusCancelled, StatusDone}} {
		if ValidateTransition(e[0], e[1], H) == nil || ValidateTransition(e[0], e[1], S) == nil {
			t.Errorf("%s->%s must be invalid", e[0], e[1])
		}
	}
}

func TestUpdateTaskStatus(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusBacklog)
	if _, err := UpdateTaskStatus(db, tk.ID, StatusRunning, ActorSystem); err == nil {
		t.Fatal("backlog->running must fail")
	}
	got, err := UpdateTaskStatus(db, tk.ID, StatusTodo, ActorHuman)
	if err != nil || got.Status != StatusTodo {
		t.Fatalf("got %v %v", got.Status, err)
	}
	evs, _ := ListEvents(db, tk.ID)
	if len(evs) != 1 || evs[0].Kind != "status_changed" {
		t.Fatalf("events = %+v", evs)
	}
	ses, err := StatusEventsAfter(db, 0)
	if err != nil || len(ses) != 1 || ses[0].TaskID != tk.ID || ses[0].To != StatusTodo || ses[0].Actor != ActorHuman || ses[0].At.IsZero() {
		t.Fatalf("status events = %+v %v", ses, err)
	}
	if later, _ := HasLaterStatusEvent(db, tk.ID, ses[0].ID); later {
		t.Fatal("no later status event yet")
	}
	UpdateTaskStatus(db, tk.ID, StatusBacklog, ActorHuman)
	if later, _ := HasLaterStatusEvent(db, tk.ID, ses[0].ID); !later {
		t.Fatal("later status event not seen")
	}
}

func TestCreateTaskKeysAndPrimary(t *testing.T) {
	db := openTest(t)
	a, b := mkRepo(t, db, "a"), mkRepo(t, db, "b")
	t1, err := CreateTask(db, Task{Title: "one"}, []TaskRepo{{RepoID: a.ID, IsPrimary: true, Branch: "one"}, {RepoID: b.ID, Branch: "one"}})
	if err != nil {
		t.Fatal(err)
	}
	t2, _ := CreateTask(db, Task{Title: "two"}, []TaskRepo{{RepoID: a.ID, IsPrimary: true, Branch: "two"}})
	if t1.Key != "CV-1" || t2.Key != "CV-2" {
		t.Fatalf("keys %s %s", t1.Key, t2.Key)
	}
	if len(t1.Repos) != 2 || !t1.Repos[0].IsPrimary || t1.Repos[0].Branch != "cv/CV-1-one" {
		t.Fatalf("repos %+v", t1.Repos)
	}
	if _, err := CreateTask(db, Task{Title: "x"}, []TaskRepo{{RepoID: a.ID, Branch: "x"}}); err == nil {
		t.Fatal("0 primaries must fail")
	}
	if _, err := CreateTask(db, Task{Title: "x"}, []TaskRepo{{RepoID: a.ID, IsPrimary: true}, {RepoID: b.ID, IsPrimary: true}}); err == nil {
		t.Fatal("2 primaries must fail")
	}
	if _, err := GetTaskByKey(db, "CV-99"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("want ErrNoRows, got %v", err)
	}
	list, _ := ListTasks(db, StatusBacklog)
	if len(list) != 2 || list[0].Key != "CV-1" {
		t.Fatalf("list %+v", list)
	}
}

func TestCommentsConsume(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusBacklog)
	h, _ := AddComment(db, Comment{TaskID: tk.ID, Author: AuthorHuman, Body: "h"})
	AddComment(db, Comment{TaskID: tk.ID, Author: AuthorAgent, Body: "a"})
	s, _ := AddComment(db, Comment{TaskID: tk.ID, Author: AuthorSystem, Body: "s"})
	u, _ := UnconsumedComments(db, tk.ID)
	if len(u) != 2 {
		t.Fatalf("unconsumed %d", len(u))
	}
	run, err := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ConsumeComments(db, []int64{h.ID, s.ID}, run.ID); err != nil {
		t.Fatal(err)
	}
	if u, _ = UnconsumedComments(db, tk.ID); len(u) != 0 {
		t.Fatalf("still unconsumed %d", len(u))
	}
	if all, _ := ListComments(db, tk.ID); len(all) != 3 {
		t.Fatalf("all %d", len(all))
	}
}

func TestUnconsumeComments(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusBacklog)
	c, _ := AddComment(db, Comment{TaskID: tk.ID, Author: AuthorHuman, Body: "h"})
	r1, _ := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
	r2, _ := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
	other, _ := AddComment(db, Comment{TaskID: tk.ID, Author: AuthorHuman, Body: "o"})
	ConsumeComments(db, []int64{c.ID}, r1.ID)
	ConsumeComments(db, []int64{other.ID}, r2.ID)
	if err := UnconsumeComments(db, r1.ID); err != nil {
		t.Fatal(err)
	}
	u, _ := UnconsumedComments(db, tk.ID)
	if len(u) != 1 || u[0].ID != c.ID {
		t.Fatalf("unconsumed %+v, want only comment %d", u, c.ID)
	}
}

func TestRuns(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusTodo)
	sid := "uuid-1"
	r1, _ := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "launching"})
	r2, _ := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "resume", Status: "running", SessionID: &sid})
	if l, _ := LatestRun(db, tk.ID); l.ID != r2.ID {
		t.Fatal("latest")
	}
	if g, err := RunBySession(db, sid); err != nil || g.ID != r2.ID {
		t.Fatal("by session", err)
	}
	r1.Status = "finished"
	if err := UpdateRun(db, r1); err != nil {
		t.Fatal(err)
	}
	if a, _ := ActiveRuns(db); len(a) != 1 || a[0].ID != r2.ID {
		t.Fatalf("active %+v", a)
	}
	if _, err := RunBySession(db, "nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestRunBySessionNewest(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusTodo)
	sid := "shared"
	CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "finished", SessionID: &sid})
	r2, _ := CreateRun(db, Run{TaskID: tk.ID, Kind: "auto", Mode: "resume", Status: "running", SessionID: &sid})
	if g, err := RunBySession(db, sid); err != nil || g.ID != r2.ID {
		t.Fatalf("got %+v, %v; want newest run %d", g, err, r2.ID)
	}
}

func TestSettingsDefaults(t *testing.T) {
	db := openTest(t)
	if GetSetting(db, "key_prefix") != "CV" || GetSetting(db, "max_parallel") != "3" {
		t.Fatal("defaults")
	}
	SetSetting(db, "max_parallel", "5")
	if GetSetting(db, "max_parallel") != "5" || ListSettings(db)["max_parallel"] != "5" || ListSettings(db)["key_prefix"] != "CV" {
		t.Fatal("override")
	}
}

// Two processes creating tasks at once must not fail with SQLITE_BUSY when
// the deferred read->write upgrade loses the race.
func TestCreateTaskConcurrentHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	var dbs [2]*sql.DB
	for i := range dbs {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		dbs[i] = db
	}
	r := mkRepo(t, dbs[0], "a")
	const per = 20
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		keys = map[string]bool{}
	)
	for _, db := range dbs {
		for i := 0; i < per; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				tk, err := CreateTask(db, Task{Title: "t"}, []TaskRepo{{RepoID: r.ID, IsPrimary: true, Branch: "t"}})
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				keys[tk.Key] = true
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	if len(keys) != 2*per {
		t.Fatalf("got %d unique keys, want %d", len(keys), 2*per)
	}
}

func TestCreatedBy(t *testing.T) {
	db := openTest(t)
	r := mkRepo(t, db, "a")
	by := "automation:nightly"
	tk, err := CreateTask(db, Task{Title: "t", CreatedBy: &by}, []TaskRepo{{RepoID: r.ID, IsPrimary: true, Branch: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := GetTask(db, tk.ID); got.CreatedBy == nil || *got.CreatedBy != by {
		t.Fatalf("created_by = %v, want %q", got.CreatedBy, by)
	}
	old := mkTask(t, db, StatusBacklog) // no creator: stays NULL, the frontend falls back to inference
	if old.CreatedBy != nil {
		t.Fatalf("created_by = %q, want NULL", *old.CreatedBy)
	}
}

func TestDoneOrCancelledDeletesTaskAutomations(t *testing.T) {
	for _, tc := range []struct {
		to    Status
		actor Actor
	}{{StatusDone, ActorSystem}, {StatusCancelled, ActorHuman}} {
		db := openTest(t)
		tk := mkTask(t, db, StatusReview)
		other := mkTask(t, db, StatusReview)
		for _, x := range []Task{tk, other} {
			if err := ScheduleOnce(db, Automation{Name: "track-pr:" + x.Key, ActionKind: "cli", ActionArg: "{}", TaskID: &x.ID}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := UpdateTaskStatus(db, tk.ID, tc.to, tc.actor); err != nil {
			t.Fatal(err)
		}
		as, _ := ListAutomations(db)
		if len(as) != 1 || as[0].Name != "track-pr:"+other.Key {
			t.Fatalf("%s: %+v", tc.to, as)
		}
	}
}

func TestSlackTokenPrefix(t *testing.T) {
	db := openTest(t)
	for k, v := range map[string]string{"slack_app_token": "xoxe.xoxp-1-cfg", "slack_bot_token": "xapp-1"} {
		if SetSetting(db, k, v) == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
	for k, v := range map[string]string{"slack_app_token": "xapp-1", "slack_bot_token": "xoxb-1"} {
		if err := SetSetting(db, k, v); err != nil {
			t.Errorf("%s=%q: %v", k, v, err)
		}
	}
	if err := SetSetting(db, "slack_app_token", "xoxe.xapp-1-r"); err != nil {
		t.Error(err)
	}
	if err := SetSetting(db, "slack_app_token", ""); err != nil {
		t.Error(err)
	}
}

func TestRemoveTaskRepoHandsOverPrimaryAtomically(t *testing.T) {
	db := openTest(t)
	tk := mkTask(t, db, StatusTodo)
	for _, n := range []string{"c", "b"} {
		if err := AddTaskRepo(db, tk.ID, mkRepo(t, db, n).ID, "t"); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := GetRepoByName(db, "a")
	// A failing promotion must roll back the delete, so the task never loses its primary.
	if _, err := db.Exec(`CREATE TRIGGER no_promote BEFORE UPDATE ON task_repos BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if RemoveTaskRepo(db, tk.ID, a.ID) == nil {
		t.Fatal("want promotion error")
	}
	if got, _ := GetTask(db, tk.ID); len(got.Repos) != 3 || got.Repos[0].RepoName != "a" || !got.Repos[0].IsPrimary {
		t.Fatalf("delete not rolled back: %+v", got.Repos)
	}
	db.Exec(`DROP TRIGGER no_promote`)
	if err := RemoveTaskRepo(db, tk.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetTask(db, tk.ID); len(got.Repos) != 2 || got.Repos[0].RepoName != "b" || !got.Repos[0].IsPrimary || got.Repos[1].IsPrimary {
		t.Fatalf("want b primary: %+v", got.Repos)
	}
}

// CV-195: rows with the old single watermark keep it for issue comments and get -1 (baseline
// on next check) for reviews and inline comments; rows that never saw anything stay at 0.
func TestMigrateSplitsPRWatermark(t *testing.T) {
	db := openTest(t)
	if _, err := db.Exec(`DROP TABLE pr_reviews; CREATE TABLE pr_reviews (task_id INTEGER NOT NULL, repo_id INTEGER NOT NULL,
  head_sha TEXT NOT NULL DEFAULT '', seen_comment_id INTEGER NOT NULL DEFAULT 0, unresolved INTEGER NOT NULL DEFAULT 0,
  review TEXT NOT NULL DEFAULT '', reported TEXT NOT NULL DEFAULT '', PRIMARY KEY (task_id, repo_id));
 INSERT INTO pr_reviews (task_id, repo_id, seen_comment_id) VALUES (1, 1, 6954124677), (2, 1, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil { // idempotent
		t.Fatal(err)
	}
	for _, c := range []struct{ task, review, inline, convo int64 }{{1, -1, -1, 6954124677}, {2, 0, 0, 0}} {
		p, err := GetPRReview(db, c.task, 1)
		if err != nil || p.SeenReviewID != c.review || p.SeenInlineID != c.inline || p.SeenCommentID != c.convo {
			t.Errorf("task %d: %+v %v", c.task, p, err)
		}
	}
}

func TestTickSecsClampedOnWriteAndRead(t *testing.T) {
	db := openTest(t)
	for in, want := range map[string]int{"0": 1, "7": 7, "99": 15, "x": 5} {
		if err := SetSetting(db, "dispatch_tick_secs", in); err != nil {
			t.Fatal(err)
		}
		if got := TickSecs(db); got != want {
			t.Errorf("%q: got %d want %d", in, got, want)
		}
	}
}
