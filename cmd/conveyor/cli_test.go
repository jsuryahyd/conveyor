package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/core"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
)

var bin string

func TestMain(m *testing.M) {
	os.Unsetenv("CONVEYOR_HOOKS") // an agent session sets it; the CLI tests act as a human
	dir, err := os.MkdirTemp("", "cvbin")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "conveyor")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		panic(string(b))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func cv(t *testing.T, home string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--home", home}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("conveyor %v: %v\n%s", args, err, b)
	}
	return string(b)
}

func TestCLIFlow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir()) // keep the real ~/.claude/agents out of `agent list`
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	name := filepath.Base(repo)
	if out := cv(t, home, "repo", "add", repo); !strings.Contains(out, "default branch main") {
		t.Fatal(out)
	}
	cv(t, home, "repo", "setup", name, "direnv allow .")
	if out := cv(t, home, "repo", "setup", name); strings.TrimSpace(out) != "direnv allow ." {
		t.Fatal(out)
	}
	cv(t, home, "repo", "check", name, "make ci")
	if out := cv(t, home, "repo", "check", name); strings.TrimSpace(out) != "make ci" {
		t.Fatal(out)
	}
	cv(t, home, "task", "new", "Do the thing", "--repo", name, "--todo")
	var tasks []struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(cv(t, home, "task", "list", "--json")), &tasks); err != nil || len(tasks) != 1 || tasks[0].Key != "CV-1" || tasks[0].Status != "todo" {
		t.Fatalf("list: %v %+v", err, tasks)
	}
	cv(t, home, "task", "comment", "CV-1", "hello")
	if out := cv(t, home, "task", "show", "CV-1", "--thread"); !strings.Contains(out, "human: hello") {
		t.Fatal(out)
	}
	cv(t, home, "config", "set", "max_parallel", "7")
	if out := cv(t, home, "config", "get", "max_parallel"); strings.TrimSpace(out) != "7" {
		t.Fatal(out)
	}
	cv(t, home, "config", "set", "slack_bot_token", "xoxb-1234567890-secret")
	if out := cv(t, home, "config", "list"); strings.Contains(out, "1234567890") || !strings.Contains(out, "slack_bot_token=xoxb****") {
		t.Fatal(out)
	}
	if out := cv(t, home, "config", "list", "--reveal"); !strings.Contains(out, "slack_bot_token=xoxb-1234567890-secret") {
		t.Fatal(out)
	}
	if out := cv(t, home, "config", "get", "slack_bot_token", "--reveal"); strings.TrimSpace(out) != "xoxb-1234567890-secret" {
		t.Fatal(out)
	}
	cv(t, home, "task", "set", "CV-1", "--branch", "feat/x", "--pr", "https://gh/pr/1")
	if out := cv(t, home, "task", "show", "CV-1"); !strings.Contains(out, "branch feat/x") || !strings.Contains(out, "https://gh/pr/1") {
		t.Fatal(out)
	}
	cv(t, home, "task", "set", "CV-1", "--model", "opus")
	if out := cv(t, home, "task", "show", "CV-1", "--json"); !strings.Contains(out, `"model": "opus"`) {
		t.Fatal(out)
	}
	cv(t, home, "task", "set", "CV-1", "--pr", "")
	if out := cv(t, home, "task", "show", "CV-1"); !strings.Contains(out, "branch feat/x") || strings.Contains(out, "gh/pr") {
		t.Fatal(out)
	}
	if b, err := exec.Command(bin, "--home", home, "task", "new", "NoDesc", "--repo", name, "--parent", "CV-1").CombinedOutput(); err == nil {
		t.Fatalf("sub-task without --desc was created: %s", b)
	}
	if out := cv(t, home, "task", "new", "Sub", "--repo", name, "--parent", "CV-1", "--desc", "d"); !strings.HasPrefix(out, "CV-1A ") {
		t.Fatal(out)
	}
	cv(t, home, "task", "new", "Other", "--repo", name)
	cv(t, home, "task", "link", "CV-1A", "blocks", "CV-2")
	if out := cv(t, home, "task", "show", "CV-2"); !strings.Contains(out, "is blocked by: CV-1A") {
		t.Fatal(out)
	}
	if out := cv(t, home, "task", "show", "CV-1"); !strings.Contains(out, "child: CV-1A") {
		t.Fatal(out)
	}
	cv(t, home, "task", "unlink", "CV-1A", "blocks", "CV-2")
	if out := cv(t, home, "task", "show", "CV-2"); strings.Contains(out, "blocked") {
		t.Fatal(out)
	}
	cv(t, home, "agent", "add", "rev", "--desc", "Reviews", "--prompt", "Be strict", "--model", "opus", "--repo", name)
	if out := cv(t, home, "agent", "list", "--repo", name); !strings.Contains(out, "MODEL") || !strings.Contains(out, "opus") {
		t.Fatal(out)
	}
	cv(t, home, "agent", "model", "rev", "", "--repo", name)
	if out := cv(t, home, "agent", "list", "--repo", name); strings.Contains(out, "opus") {
		t.Fatal(out)
	}
	cv(t, home, "task", "cancel", "CV-1")
	if out := cv(t, home, "task", "list", "--status", "cancelled"); !strings.Contains(out, "CV-1") {
		t.Fatal(out)
	}
	// a non-repo path is rejected
	if b, err := exec.Command(bin, "--home", home, "repo", "add", t.TempDir()).CombinedOutput(); err == nil {
		t.Fatalf("expected failure: %s", b)
	}
}

func TestHookAlwaysExitsZero(t *testing.T) {
	home := t.TempDir()
	cmd := exec.Command(bin, "--home", home, "hook", "Stop")
	cmd.Stdin = strings.NewReader("{garbage")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("hook failed: %v %s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(home, "logs", "hook.log")); err != nil || len(b) == 0 {
		t.Fatalf("log: %v %q", err, b)
	}
}

// hook.log gets a line per Conveyor-session event (so a missing Stop shows) and none for foreign sessions.
func TestHookLogScope(t *testing.T) {
	home := t.TempDir()
	hook := func(event, cwd string) {
		cmd := exec.Command(bin, "--home", home, "hook", event)
		cmd.Stdin = strings.NewReader(`{"session_id":"s1","cwd":"` + cwd + `"}`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v %s", err, out)
		}
	}
	hook("Stop", t.TempDir())
	if _, err := os.Stat(filepath.Join(home, "logs", "hook.log")); !os.IsNotExist(err) {
		t.Fatalf("foreign session logged: %v", err)
	}
	hook("Stop", filepath.Join(home, "workspaces", "CV-9", "repo"))
	b, _ := os.ReadFile(filepath.Join(home, "logs", "hook.log"))
	if !strings.Contains(string(b), "CV-9 [Stop] session=s1") {
		t.Fatalf("log: %q", b)
	}
}

// The plugin's copy of a hook stands down in a session whose --settings run it (CONVEYOR_HOOKS set).
func TestHookPluginCopy(t *testing.T) {
	home := t.TempDir()
	hook := func(env ...string) int {
		cmd := exec.Command(bin, "--home", home, "hook", "Stop")
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = strings.NewReader(`{"session_id":"s1","cwd":"` + filepath.Join(home, "workspaces", "CV-9", "repo") + `"}`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook failed: %v %s", err, out)
		}
		b, _ := os.ReadFile(filepath.Join(home, "logs", "hook.log"))
		return strings.Count(string(b), "[Stop]")
	}
	if n := hook("CLAUDE_PLUGIN_ROOT=/p", "CONVEYOR_HOOKS="+home); n != 0 {
		t.Fatalf("plugin copy ran: %d", n)
	}
	if n := hook("CLAUDE_PLUGIN_ROOT=/p", "CONVEYOR_HOOKS="); n != 1 { // a session the user started: the plugin reports it
		t.Fatalf("plugin hook skipped: %d", n)
	}
}

func TestAutomationCLI(t *testing.T) {
	home := t.TempDir()
	cv(t, home, "automation", "add", "--template", "pr-sweep")
	if out := cv(t, home, "automation", "list"); !strings.Contains(out, "pr-sweep") || !strings.Contains(out, "*/15 * * * *") {
		t.Fatal(out)
	}
	cv(t, home, "automation", "disable", "pr-sweep")
	if out := cv(t, home, "automation", "list"); !strings.Contains(out, "false") {
		t.Fatal(out)
	}
	if b, err := exec.Command(bin, "--home", home, "automation", "add", "bad", "--schedule", "nope", "--kind", "cli", "--arg", "{}").CombinedOutput(); err == nil {
		t.Fatalf("expected bad schedule to fail: %s", b)
	}
	if b, err := exec.Command(bin, "--home", home, "automation", "add", "bad", "--schedule", "* * * * *", "--kind", "cli", "--arg", "not json").CombinedOutput(); err == nil || !strings.Contains(string(b), "not valid JSON") {
		t.Fatalf("expected invalid --arg to fail: %s", b)
	}
	cv(t, home, "automation", "rm", "pr-sweep")
}

// Model names are not validated: agent list resolves aliases, shows the default for a blank, and keeps unknown names.
func TestCLIModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	if out := strings.Join(strings.Fields(cv(t, home, "models")), " "); !strings.Contains(out, "claude-fable-5-1 fable fable") || !strings.Contains(out, "(source: builtin)") {
		t.Fatal(out)
	}
	cv(t, home, "config", "set", "default_model", "sonnet")
	cv(t, home, "agent", "add", "a", "--desc", "d", "--prompt", "p", "--model", "opus")
	cv(t, home, "agent", "add", "b", "--desc", "d", "--prompt", "p")
	cv(t, home, "agent", "add", "c", "--desc", "d", "--prompt", "p", "--model", "claude-whatever-1")
	out := cv(t, home, "agent", "list")
	for _, want := range []string{"opus -> claude-opus-5-5", "(default: sonnet)", "claude-whatever-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
}

func TestReviewWebhookCLI(t *testing.T) {
	home, ghDir := t.TempDir(), t.TempDir()
	run := func() ([]byte, error) {
		return exec.Command(bin, "--home", home, "review-webhook").CombinedOutput()
	}
	t.Setenv("PATH", ghDir+":/usr/bin:/bin")

	// gh without the extension: a clear error, nothing started
	os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if b, err := run(); err == nil || !strings.Contains(string(b), "gh extension install cli/gh-webhook") {
		t.Fatalf("want missing-extension error, got %v: %s", err, b)
	}
	if _, err := exec.Command(bin, "--home", home, "review-webhook", "--status").CombinedOutput(); err == nil {
		t.Fatal("status ok with nothing running")
	}

	// gh with the extension (forward just sleeps): start, status, stop
	os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\n[ \"$3\" = --help ] && exit 0\nsleep 30\n"), 0o755)
	if b, err := run(); err != nil {
		t.Fatalf("start: %v: %s", err, b)
	}
	for i := 0; i < 50 && runningPID(home, defaultConnector) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if out := cv(t, home, "review-webhook", "--status"); !strings.Contains(out, "running") {
		t.Fatal(out)
	}
	cv(t, home, "review-webhook", "--stop")
	for i := 0; i < 50 && runningPID(home, defaultConnector) != 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if runningPID(home, defaultConnector) != 0 {
		t.Fatal("still running after --stop")
	}
	// a second instance under its own id gets its own pid file and log
	if out := cv(t, home, "review-webhook", "--app", "rw-v2"); !strings.Contains(out, "logs/app/rw-v2.log") {
		t.Fatal(out)
	}
	for i := 0; i < 50 && runningPID(home, "rw-v2") == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if runningPID(home, defaultConnector) != 0 || runningPID(home, "rw-v2") == 0 {
		t.Fatal("instances not independent")
	}
	if _, err := os.Stat(filepath.Join(home, "logs", "app", "rw-v2.log")); err != nil {
		t.Fatal(err)
	}
	cv(t, home, "review-webhook", "--app", "rw-v2", "--stop")
}

// cvFail runs conveyor expecting a non-zero exit and returns its output.
func cvFail(t *testing.T, home string, args ...string) string {
	t.Helper()
	b, err := exec.Command(bin, append([]string{"--home", home}, args...)...).CombinedOutput()
	if err == nil {
		t.Fatalf("conveyor %v: want failure\n%s", args, b)
	}
	return string(b)
}

func TestEpicCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	name := filepath.Base(repo)
	cv(t, home, "repo", "add", repo)

	desc := "## Acceptance criteria\n- [ ] AC1 first\n- [ ] AC2 second\n"
	cv(t, home, "task", "new", "Big thing", "--repo", name, "--epic", "--desc", desc)
	if out := cvFail(t, home, "task", "new", "Clash", "--repo", name, "--epic-name", "cv-1"); !strings.Contains(out, "taken") {
		t.Fatal(out) // default name is the lower-cased key
	}
	cv(t, home, "task", "new", "Build it", "--repo", name, "--parent", "CV-1", "--desc", "covers AC1", "--agent", "sse")
	cv(t, home, "task", "label", "CV-1A", "set", "epic_kind:build")

	// Checks: the child lacks epic:cv-1; AC2 is uncovered.
	out := cvFail(t, home, "epic", "check", "CV-1")
	for _, want := range []string{"CV-1A: missing label epic:cv-1", "AC2 is covered by no build task"} {
		if !strings.Contains(out, want) {
			t.Fatalf("check missing %q:\n%s", want, out)
		}
	}
	out = cvFail(t, home, "epic", "check", "CV-1", "--fix")
	if strings.Contains(out, "missing label") || !strings.Contains(out, "AC2") {
		t.Fatalf("--fix should repair labels only:\n%s", out)
	}
	cv(t, home, "task", "label", "CV-1A", "set", "epic_kind:research") // prefix swap keeps epic:cv-1
	if out := cv(t, home, "task", "show", "CV-1A"); !strings.Contains(out, "epic:cv-1") || !strings.Contains(out, "epic_kind:research") {
		t.Fatal(out)
	}

	// Status JSON, approve, restart.
	var st struct {
		Stage string
		Flow  *struct{ Attempt int }
		Tasks []struct{ Key string }
	}
	if err := json.Unmarshal([]byte(cv(t, home, "epic", "status", "CV-1", "--json")), &st); err != nil || st.Stage != "chart" || st.Flow != nil || len(st.Tasks) != 1 {
		t.Fatalf("status: %v %+v", err, st)
	}
	cv(t, home, "epic", "approve", "CV-1")
	cvFail(t, home, "epic", "approve", "CV-1") // only once
	if out := cv(t, home, "task", "show", "CV-1"); !strings.Contains(out, "epic_stage:decide") {
		t.Fatal(out)
	}
	cvFail(t, home, "epic", "restart", "CV-1") // reason required
	cv(t, home, "epic", "restart", "CV-1", "--reason", "wrong plan")
	if out := cv(t, home, "epic", "flows", "CV-1"); !strings.Contains(out, "flow 1  abandoned") || !strings.Contains(out, "flow 2  active") {
		t.Fatal(out)
	}
	if out := cv(t, home, "task", "show", "CV-1A"); !strings.Contains(out, "cancelled") {
		t.Fatal(out) // open sub-tasks are cancelled
	}
	if out := cv(t, home, "task", "graph", "CV-1A"); !strings.Contains(out, "CV-1  ") || !strings.Contains(out, "(child of CV-1)") {
		t.Fatal(out)
	}
}

// Hook, store and CLI actions of an epic member land in audit.jsonl; epic audit filters by flow and since.
func TestEpicAuditCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	name := filepath.Base(repo)
	cv(t, home, "repo", "add", repo)
	cv(t, home, "task", "new", "Big thing", "--repo", name, "--epic", "--desc", "## Acceptance criteria\n- [ ] AC1 x\n")
	cv(t, home, "task", "new", "Build it", "--repo", name, "--parent", "CV-1", "--desc", "AC1")
	cv(t, home, "task", "label", "CV-1A", "set", "epic:cv-1")
	cv(t, home, "epic", "approve", "CV-1") // flow 1

	cwd := filepath.Join(home, "workspaces", "CV-1A")
	os.MkdirAll(cwd, 0o755)
	hookEvent := func(event, payload string) string {
		c := exec.Command(bin, "--home", home, "hook", event)
		c.Env = append(os.Environ(), "CONVEYOR_TERMINAL=1") // the hook only records sessions Conveyor opened
		c.Stdin = strings.NewReader(payload)
		b, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("hook %s: %v\n%s", event, err, b)
		}
		return string(b)
	}
	pay := func(extra string) string { return `{"session_id":"S1","cwd":"` + cwd + `"` + extra + `}` }
	hookEvent("UserPromptSubmit", pay(""))
	hookEvent("PreToolUse", pay(`,"tool_name":"Bash","tool_input":{"command":"git push origin HEAD"}`))
	if out := hookEvent("PreToolUse", pay(`,"tool_name":"Bash","tool_input":{"command":"gh pr merge 3"}`)); !strings.Contains(out, "deny") {
		t.Fatalf("merge not denied: %s", out)
	}
	hookEvent("PreToolUse", pay(`,"tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Which DB?","options":[{"label":"sqlite","description":"local"},{"label":"pg"}]}]}`))
	if th := cv(t, home, "task", "show", "CV-1A", "--thread"); !strings.Contains(th, "1. Which DB?") || !strings.Contains(th, "- sqlite: local") {
		t.Fatalf("AskUserQuestion not posted to the thread:\n%s", th)
	}
	hookEvent("Stop", pay(`,"last_assistant_message":"<conveyor>\nstatus: done\nsummary: s\n</conveyor>"`))
	cv(t, home, "epic", "log", "CV-1", "chose option B")
	cv(t, home, "epic", "restart", "CV-1", "--reason", "wrong plan") // flow 2

	events := func(args ...string) (ev []string) {
		for _, l := range strings.Split(strings.TrimSpace(cv(t, home, append([]string{"epic", "audit", "CV-1A", "--json"}, args...)...)), "\n") {
			var r map[string]any
			if err := json.Unmarshal([]byte(l), &r); err != nil || r["root"] != "CV-1" || r["epic"] != "cv-1" {
				t.Fatalf("bad record %q: %v", l, err)
			}
			ev = append(ev, r["event"].(string))
		}
		return
	}
	all := strings.Join(events(), " ")
	if n := strings.Count(all, "epic.run.start"); n != 1 {
		t.Errorf("epic.run.start x%d, want 1: %s", n, all)
	}
	for _, want := range []string{"epic.run.start", "epic.command", "epic.merge_denied", "epic.run.end", "epic.status_block", "epic.log", "epic.flow.end", "epic.flow.start"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %s in %s", want, all)
		}
	}
	if f1 := strings.Join(events("--flow", "1"), " "); !strings.Contains(f1, "epic.run.start") || strings.Count(f1, "epic.flow.start") != 1 {
		t.Errorf("flow 1: %s", f1)
	}
	if f2 := events("--flow", "2"); len(f2) != 1 || f2[0] != "epic.flow.start" {
		t.Errorf("flow 2: %v", f2)
	}
	if out := cv(t, home, "epic", "audit", "CV-1", "--since", "1h"); !strings.Contains(out, "chose option B") {
		t.Errorf("since 1h: %s", out)
	}
	time.Sleep(1100 * time.Millisecond)
	if out := strings.TrimSpace(cv(t, home, "epic", "audit", "CV-1", "--since", "1s")); out != "" {
		t.Errorf("since 1s should be empty: %s", out)
	}
}

// epic prs --commits and epic search read each PR branch's git log; epic sessions greps run transcripts.
func TestEpicBranchesAndSessionsCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("HOME", proj)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if b, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	git("init", "-b", "main")
	git("commit", "--allow-empty", "-m", "init")
	git("checkout", "-b", "feat/x")
	for _, c := range []string{"widget", "gadget"} { // -G matches diff content, so each commit adds a file
		os.WriteFile(filepath.Join(repo, c+".txt"), []byte("the "+c+"\n"), 0o644)
		git("add", ".")
		git("commit", "-m", "add "+c)
	}
	git("checkout", "main")
	name := filepath.Base(repo)
	cv(t, home, "repo", "add", repo)
	cv(t, home, "task", "new", "Big thing", "--repo", name, "--epic", "--desc", "## Acceptance criteria\n- [ ] AC1 x\n")
	cv(t, home, "task", "new", "Build it", "--repo", name, "--parent", "CV-1", "--desc", "AC1")
	cv(t, home, "task", "new", "No PR", "--repo", name, "--parent", "CV-1", "--desc", "AC1") // skipped: no PR
	cv(t, home, "task", "set", "CV-1A", "--branch", "feat/x", "--pr", "https://gh/pr/1")

	// Worktree path and a run with a session are only set by the dispatcher, so write them directly.
	wt := "/work/CV-1A"
	db, err := store.Open(core.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	tk, err := store.GetTaskByKey(db, "CV-1A")
	if err != nil {
		t.Fatal(err)
	}
	r := tk.Repos[0]
	r.WorktreePath = &wt
	if err := store.UpdateTaskRepo(db, r); err != nil {
		t.Fatal(err)
	}
	sid := "sess1"
	if _, err := store.CreateRun(db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "finished", SessionID: &sid}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	dir := filepath.Join(proj, ".claude", "projects", regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(wt, "-"))
	os.MkdirAll(dir, 0o755)
	tr := filepath.Join(dir, sid+".jsonl")
	os.WriteFile(tr, []byte(`{"type":"user","message":{"content":"hello"}}`+"\n"+`{"type":"assistant","text":"Fixed the FLUX capacitor"}`+"\n"), 0o644)

	out := cv(t, home, "epic", "prs", "CV-1", "--commits")
	if !strings.Contains(out, "CV-1A "+name+"/feat/x") || !strings.Contains(out, "add widget") || !strings.Contains(out, "add gadget") || strings.Contains(out, "init") || strings.Contains(out, "CV-1B") {
		t.Fatalf("prs --commits:\n%s", out)
	}
	if out := cv(t, home, "epic", "prs", "CV-1"); strings.Contains(out, "widget") {
		t.Fatalf("prs without --commits lists commits:\n%s", out)
	}

	out = cv(t, home, "epic", "search", "CV-1", "gadget")
	if !strings.Contains(out, "add gadget") || strings.Contains(out, "widget") {
		t.Fatalf("search gadget:\n%s", out)
	}
	if out := cv(t, home, "epic", "search", "CV-1", "nomatch"); strings.TrimSpace(out) != "" {
		t.Fatalf("search nomatch:\n%s", out)
	}

	out = cv(t, home, "epic", "sessions", "CV-1")
	if !strings.Contains(out, "CV-1A run 1 sess1 "+tr) {
		t.Fatalf("sessions:\n%s", out)
	}
	out = cv(t, home, "epic", "sessions", "CV-1", "--grep", "flux")
	if !strings.Contains(out, "sess1") || !strings.Contains(out, "    {\"type\":\"assistant\",\"text\":\"Fixed the FLUX capacitor\"}") {
		t.Fatalf("sessions --grep:\n%s", out)
	}
	if out := cv(t, home, "epic", "sessions", "CV-1", "--grep", "absent"); strings.TrimSpace(out) != "" {
		t.Fatalf("sessions --grep absent:\n%s", out)
	}
}

// AC1/AC4: attach a source, sync via a fake acli, detach.
func TestJiraCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	name := filepath.Base(repo)
	cv(t, home, "repo", "add", repo)
	cv(t, home, "task", "new", "Epic", "--repo", name, "--epic")

	acli := t.TempDir()
	script := "#!/bin/sh\ncase \"$5\" in \"key = OS-1 \"*) echo '[{\"key\":\"OS-1\"}]';; \"parent = OS-1\"*) echo '[{\"key\":\"OS-2\",\"fields\":{\"summary\":\"child\"}}]';; *) echo '[]';; esac\n"
	os.WriteFile(filepath.Join(acli, "acli"), []byte(script), 0o755)
	t.Setenv("PATH", acli+":"+os.Getenv("PATH"))

	if out := cv(t, home, "jira", "source", "CV-1"); !strings.Contains(out, "no jira source") {
		t.Fatal(out)
	}
	if out := cvFail(t, home, "jira", "source", "CV-1", "--key", "bad"); !strings.Contains(out, "invalid jira key") {
		t.Fatal(out)
	}
	if out := cvFail(t, home, "jira", "source", "CV-1", "--key", "OS-2"); !strings.Contains(out, "not assigned") {
		t.Fatal(out)
	}
	if out := cv(t, home, "jira", "source", "CV-1"); !strings.Contains(out, "no jira source") {
		t.Fatal(out)
	}
	cv(t, home, "jira", "source", "CV-1", "--key", "OS-1", "--repo", name, "--interval", "60")
	if out := cv(t, home, "jira", "sync", "CV-1"); !strings.Contains(out, "created CV-1A") {
		t.Fatal(out)
	}
	if out := cv(t, home, "jira", "source", "CV-1"); !strings.Contains(out, "key=OS-1") || !strings.Contains(out, "interval=60s") || strings.Contains(out, "last_sync=\n") {
		t.Fatal(out)
	}
	cv(t, home, "jira", "source", "CV-1", "--clear")
	if out := cv(t, home, "jira", "source", "CV-1"); !strings.Contains(out, "no jira source") {
		t.Fatal(out)
	}
}

// AC9: fake acli end to end through the binary: pull, idempotent re-pull, label->repo, write-back, epic completion.
func TestJiraEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	var names []string
	for i := 0; i < 2; i++ {
		repo := t.TempDir()
		for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
			if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, b)
			}
		}
		cv(t, home, "repo", "add", repo)
		names = append(names, filepath.Base(repo))
	}
	cv(t, home, "task", "new", "Epic", "--repo", names[0], "--epic")

	// search answers <dir>/<parent key>.json; every call is logged to <dir>/argv.
	dir := t.TempDir()
	script := `#!/bin/sh
echo "$*" >> ` + dir + `/argv
case "$5" in "key = "*) k=${5#key = }; echo "[{\"key\":\"${k%% *}\"}]"; exit 0;; esac
case "$3 $4" in "transition "*|"comment update") exit 0;; "comment create") echo '{"id":"c1"}'; exit 0;; esac
k=${5#parent = }; k=${k%% *}
cat ` + dir + `/$k.json 2>/dev/null || echo '[]'
`
	os.WriteFile(filepath.Join(dir, "acli"), []byte(script), 0o755)
	os.WriteFile(filepath.Join(dir, "OS-1.json"), []byte(`[
{"key":"OS-10","fields":{"summary":"Ten","labels":["repo:`+names[1]+`"]}},
{"key":"OS-11","fields":{"summary":"Eleven","labels":[]}}]`), 0o644)
	os.WriteFile(filepath.Join(dir, "OS-10.json"), []byte(`[{"key":"OS-100","fields":{"summary":"Sub","labels":[]}}]`), 0o644)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	argv := func() string { b, _ := os.ReadFile(filepath.Join(dir, "argv")); return string(b) }

	cv(t, home, "jira", "source", "CV-1", "--key", "OS-1", "--repo", names[0])
	out := cv(t, home, "jira", "sync", "CV-1")
	if strings.Count(out, "created ") != 3 {
		t.Fatalf("pull:\n%s", out)
	}
	// Keys: CV-1A=OS-10 (label repo), CV-1A1=OS-100 (sub-task), CV-1B=OS-11 (default repo).
	if s := cv(t, home, "task", "show", "CV-1A", "--json"); !strings.Contains(s, names[1]) || !strings.Contains(s, "OS-10") {
		t.Fatalf("label->repo:\n%s", s)
	}
	if s := cv(t, home, "task", "show", "CV-1B", "--json"); !strings.Contains(s, names[0]) {
		t.Fatalf("default repo:\n%s", s)
	}
	if out := cv(t, home, "jira", "sync", "CV-1"); strings.Contains(out, "created") {
		t.Fatalf("re-pull not idempotent:\n%s", out)
	}

	cv(t, home, "task", "move", "CV-1A", "todo")
	if !strings.Contains(argv(), "transition --key OS-10 --status To Do --yes") {
		t.Fatalf("no write-back:\n%s", argv())
	}
	if strings.Contains(argv(), "--key OS-1 ") && strings.Contains(argv(), "--status Done") {
		t.Fatal("epic completed early")
	}
	for _, k := range []string{"CV-1A", "CV-1A1", "CV-1B"} {
		cv(t, home, "task", "move", k, "cancelled") // done needs a run; cancelled also counts as finished
	}
	if !strings.Contains(argv(), "transition --key OS-1 --status Done --yes") {
		t.Fatalf("epic not completed:\n%s", argv())
	}
	if s := cv(t, home, "jira", "source", "CV-1"); !strings.Contains(s, "done=true") {
		t.Fatal(s)
	}
}

// Plain command apps from an older database become manifest apps on the next start; `app convert` is gone.
func TestCLIPlainAppMigration(t *testing.T) {
	home := t.TempDir()
	db, err := store.Open(core.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE connectors; CREATE TABLE apps (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, command TEXT NOT NULL, output INTEGER NOT NULL DEFAULT 0,
		manifest TEXT NOT NULL DEFAULT '', disabled INTEGER NOT NULL DEFAULT 0, settings TEXT NOT NULL DEFAULT '{}');
		INSERT INTO apps (name, command, output) VALUES ('Old', 'echo old {key}', 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if out := cv(t, home, "app", "list"); !strings.Contains(out, "Old") || !strings.Contains(out, "open") {
		t.Fatal(out)
	}
	if out := cv(t, home, "app", "export", "Old"); !strings.Contains(out, `"output": true`) || !strings.Contains(out, "echo old ${{ task.key }}") {
		t.Fatal(out)
	}
	if b, err := exec.Command(bin, "--home", home, "app", "convert", "Old").CombinedOutput(); err == nil {
		t.Fatalf("app convert still exists: %s", b)
	}
}

// `app add` always installs a manifest app, from --command or a preset.
func TestCLIAppAddManifest(t *testing.T) {
	home := t.TempDir()
	cv(t, home, "app", "add", "Lint", "--command", "make lint {cwd}", "--output")
	cv(t, home, "app", "add", "Finder")
	out := cv(t, home, "app", "export", "Lint")
	if !strings.Contains(out, `"output": true`) || !strings.Contains(out, "make lint ${{ worktree.path }}") {
		t.Fatal(out)
	}
	if out := cv(t, home, "app", "list"); !strings.Contains(out, "Finder") {
		t.Fatal(out)
	}
	if b, err := exec.Command(bin, "--home", home, "app", "add", "Nope").CombinedOutput(); err == nil || !strings.Contains(string(b), "no installed preset") {
		t.Fatalf("%v %s", err, b)
	}
}

// cvCode runs the CLI and returns combined output and exit code.
func cvCode(t *testing.T, home string, args ...string) (string, int) {
	t.Helper()
	b, err := exec.Command(bin, append([]string{"--home", home}, args...)...).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(b), ee.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), 0
}

func intentCount(t *testing.T, home string) int {
	t.Helper()
	db, err := core.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	db.QueryRow(`SELECT count(*) FROM ui_intents WHERE consumed_at IS NULL`).Scan(&n)
	return n
}

func TestUIGo(t *testing.T) {
	home := t.TempDir()
	db, err := core.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	store.AddRepo(db, store.Repo{Name: "a", Path: "/x/a", DefaultBranch: "main"})
	db.Close()
	cv(t, home, "task", "new", "x", "--repo", "a")

	if out, code := cvCode(t, home, "ui", "go", "BAD-1"); code != 1 || intentCount(t, home) != 0 {
		t.Fatalf("bad key: code %d rows %d\n%s", code, intentCount(t, home), out)
	}
	if out, code := cvCode(t, home, "ui", "go", "nowhere"); code != 1 {
		t.Fatalf("bad view: code %d\n%s", code, out)
	}
	// A stand-in for the app consuming rows: the CLI exits 0 and the intent carries the view.
	app, _ := core.OpenDB(home)
	defer app.Close()
	got := make(chan store.Intent, 1)
	go func() {
		for {
			if is, _ := store.ConsumeIntents(app, time.Now()); len(is) > 0 {
				got <- is[0]
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if out, code := cvCode(t, home, "ui", "go", "CV-1"); code != 0 {
		t.Fatalf("consumed: code %d\n%s", code, out)
	}
	if i := <-got; i.Verb != "go" || string(i.Args) != `{"name":"task","key":"CV-1"}` {
		t.Fatalf("intent %+v", i)
	}
	// `automations --q` carries the search text (a connector action's `run` can pass a task key).
	go func() {
		for {
			if is, _ := store.ConsumeIntents(app, time.Now()); len(is) > 0 {
				got <- is[0]
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if out, code := cvCode(t, home, "ui", "go", "automations", "--q", "CV-1"); code != 0 {
		t.Fatalf("automations --q: code %d\n%s", code, out)
	}
	if i := <-got; string(i.Args) != `{"name":"automations","q":"CV-1"}` {
		t.Fatalf("intent %+v", i)
	}
	// No app consumes the row: wait out the 3 s, exit 3, leave nothing behind.
	if out, code := cvCode(t, home, "ui", "go", "CV-1"); code != 3 || !strings.Contains(out, "not running") || intentCount(t, home) != 0 {
		t.Fatalf("no app: code %d rows %d\n%s", code, intentCount(t, home), out)
	}
}

func TestAtToken(t *testing.T) {
	home := t.TempDir()
	db, err := core.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	store.AddRepo(db, store.Repo{Name: "a", Path: "/x/a", DefaultBranch: "main"})
	db.Close()
	cv(t, home, "task", "new", "x", "--repo", "a")
	cv(t, home, "task", "new", "y", "--repo", "a")

	if out, code := cvCode(t, home, "task", "show", "@"); code != 3 || !strings.Contains(out, "not running") {
		t.Fatalf("no state file: %d\n%s", code, out)
	}
	dead := exec.Command("true")
	dead.Run() // exited and reaped: its pid is dead
	if err := core.WriteUIState(home, core.UIView{Name: "task", Key: "CV-1"}, dead.Process.Pid, time.Now()); err != nil {
		t.Fatal(err)
	}
	if out, code := cvCode(t, home, "task", "show", "@"); code != 3 || !strings.Contains(out, "not running") {
		t.Fatalf("dead pid: %d\n%s", code, out)
	}
	for _, c := range []struct {
		v    core.UIView
		want string // "" = no task open
	}{
		{core.UIView{Name: "task", Key: "CV-1"}, "CV-1"},
		{core.UIView{Name: "epic", Key: "CV-1", Task: "CV-2"}, "CV-2"},
		{core.UIView{Name: "epic", Key: "CV-1"}, "CV-1"},
		{core.UIView{Name: "board"}, ""},
	} {
		core.WriteUIState(home, c.v, os.Getpid(), time.Now())
		out, code := cvCode(t, home, "task", "show", "@", "--json")
		if c.want == "" {
			if code != 3 || !strings.Contains(out, "no task is open") {
				t.Fatalf("%+v: %d\n%s", c.v, code, out)
			}
			continue
		}
		if code != 0 || !strings.Contains(out, `"key": "`+c.want+`"`) {
			t.Fatalf("%+v: %d\n%s", c.v, code, out)
		}
	}
	if out := cv(t, home, "ui", "current", "--json"); !strings.Contains(out, `"name": "board"`) {
		t.Fatal(out)
	}
}

// Golden: a running task with the bundled PR check installed.
func TestActionsGolden(t *testing.T) {
	home := t.TempDir()
	db, err := core.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	store.AddRepo(db, store.Repo{Name: "a", Path: "/x/a", DefaultBranch: "main"})
	db.Close()
	cv(t, home, "task", "new", "x", "--repo", "a")
	db, _ = core.OpenDB(home)
	db.Exec(`UPDATE tasks SET status='running'`) // humans can't move into running
	db.Close()
	cv(t, home, "app", "install", "../../examples/pr-check.json")

	const want = `[
{"label":"Move to review","kind":"builtin","argv":["conveyor","task","move","CV-1","review"]},
{"label":"Cancel","kind":"builtin","argv":["conveyor","task","cancel","CV-1"],"confirm":"Cancel CV-1?"},
{"label":"Stop","kind":"builtin","argv":["conveyor","task","stop","CV-1"],"confirm":"Stop CV-1?"},
{"label":"Open shell","kind":"builtin","argv":["conveyor","task","open","CV-1","--shell"]},
{"label":"Open resume","kind":"builtin","argv":["conveyor","task","open","CV-1","--resume"]},
{"label":"Open fresh","kind":"builtin","argv":["conveyor","task","open","CV-1","--fresh"]},
{"label":"Comment","kind":"builtin","argv":["conveyor","task","comment","CV-1","{text}"],"needs_text":true},
{"label":"Check PR","kind":"app","app":"PR check","argv":["conveyor","app","run","PR check","check","CV-1","--place","task_sidebar"]},
{"label":"Open in PR check","kind":"app","app":"PR check","argv":["conveyor","app","open","PR check","CV-1"]},
{"label":"Open task","kind":"nav","argv":["conveyor","ui","go","CV-1"]}
]`
	var norm = func(s string) string {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err, s)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	if got := cv(t, home, "actions", "CV-1", "--json"); norm(got) != norm(want) {
		t.Fatalf("got %s\nwant %s", norm(got), norm(want))
	}
	if got := norm(cv(t, home, "actions", "--json")); strings.Contains(got, "CV-1") || !strings.Contains(got, `"ui","palette"`) {
		t.Fatalf("no-key list: %s", got)
	}
	if _, code := cvCode(t, home, "actions", "NOPE-9"); code != 1 {
		t.Fatalf("bad key: code %d", code)
	}
}

// harness grade maps difficulty to a runner's model; harness models groups runs by (runner, model); show --runs prints it.
func TestHarnessModelsCLI(t *testing.T) {
	home := t.TempDir()
	if got := strings.TrimSpace(cv(t, home, "harness", "grade", "agy", "hard")); got != "gemini-4-hydrogen-high" {
		t.Fatalf("grade: %q", got)
	}
	if out := cvFail(t, home, "harness", "grade", "claude", "trivial"); !strings.Contains(out, "grades: easy, medium, hard") {
		t.Fatal(out)
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "i"}} {
		if b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	cv(t, home, "repo", "add", repo)
	cv(t, home, "task", "new", "T", "--repo", filepath.Base(repo))
	db, err := core.OpenDB(home)
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := store.GetTaskByKey(db, "CV-1")
	store.CreateRun(db, store.Run{TaskID: tk.ID, Kind: "auto", Mode: "fresh", Status: "finished", Runner: "claude", Model: "opus"})
	db.Close()
	if out := cv(t, home, "task", "show", "CV-1", "--runs"); !strings.Contains(out, "finished model=opus") {
		t.Fatal(out)
	}
	if out := cv(t, home, "harness", "models"); !regexp.MustCompile(`claude\s+opus\s+1\s+0\s+0\s+0`).MatchString(out) {
		t.Fatal(out)
	}
	if out := cv(t, home, "harness", "stale", "--ledger", "../../docs/harness-ledger.md", "--current", "Nothing 1"); !strings.Contains(out, "CV-112D4") {
		t.Fatal(out)
	}
}

// From an agent session, `task comment` on another task's key is sent as a task message from the
// session's task (it wakes the target); on its own key it stays an agent comment.
func TestAgentCommentOnOtherTaskIsMessage(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	if b, err := exec.Command("git", "-C", repo, "init", "-b", "main").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, b)
	}
	cv(t, home, "repo", "add", repo)
	cv(t, home, "task", "new", "Sender", "--repo", filepath.Base(repo))
	cv(t, home, "task", "new", "Target", "--repo", filepath.Base(repo), "--todo")
	cwd := filepath.Join(home, "workspaces", "CV-1", "repo")
	os.MkdirAll(cwd, 0o755)
	comment := func(key, body string) string {
		c := exec.Command(bin, "--home", home, "task", "comment", key, body)
		c.Dir, c.Env = cwd, append(os.Environ(), "CONVEYOR_HOOKS="+home)
		b, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("task comment %s: %v\n%s", key, err, b)
		}
		return string(b)
	}
	if out := comment("CV-2", "please rebase"); !strings.Contains(out, "CV-2: queued") {
		t.Fatalf("not sent as a message: %q", out)
	}
	comment("CV-1", "note to self")
	source := func(key string) (author, src string) {
		var task struct {
			Comments []struct{ Author, Source string } `json:"comments"`
		}
		if err := json.Unmarshal([]byte(cv(t, home, "task", "show", key, "--thread", "--json")), &task); err != nil || len(task.Comments) == 0 {
			t.Fatalf("show %s: %v %+v", key, err, task)
		}
		c := task.Comments[len(task.Comments)-1]
		return c.Author, c.Source
	}
	if a, s := source("CV-2"); a != store.AuthorSystem || s != core.SourceTask+"CV-1" {
		t.Errorf("CV-2 got %s/%s, want system/task:CV-1", a, s)
	}
	if a, s := source("CV-1"); a != store.AuthorAgent || s != "" {
		t.Errorf("CV-1 got %s/%s, want agent", a, s)
	}
}

// An action whose run calls `connector run` on itself must fail fast, not recurse forever.
func TestConnectorRunRefusesReentry(t *testing.T) {
	home := t.TempDir()
	m := filepath.Join(t.TempDir(), "m.json")
	run := bin + " --home " + home + " connector run loop a"
	b, _ := json.Marshal(map[string]any{"version": 4, "name": "loop", "actions": []map[string]any{
		{"id": "a", "label": "A", "places": []string{"global_nav"}, "run": run}}})
	os.WriteFile(m, b, 0o644)
	cv(t, home, "connector", "install", m)
	cmd := exec.Command(bin, "--home", home, "connector", "run", "loop", "a")
	done := make(chan []byte)
	go func() { out, _ := cmd.CombinedOutput(); done <- out }()
	select {
	case out := <-done:
		if cmd.ProcessState.Success() || !strings.Contains(string(out), "already running") {
			t.Fatalf("want refusal, got %v: %s", cmd.ProcessState, out)
		}
	case <-time.After(20 * time.Second):
		cmd.Process.Kill()
		t.Fatal("connector run hung")
	}
}
