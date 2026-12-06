// Package automation runs scheduled actions: a cron schedule, an optional
// shell precheck that costs no tokens, and an action (design §9).
package automation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/core"
	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
	"github.com/robfig/cron/v3"
)

const (
	precheckTimeout = 60 * time.Second
	maxOutput       = 8 << 10
)

// bin is the conveyor CLI the cli kind runs: svc.Bin, else this executable.
func bin(svc *core.Service) (string, error) {
	if svc.Bin != "" {
		return svc.Bin, nil
	}
	return os.Executable()
}

// Due reports whether the cron schedule matched between last_run_at and now.
// A missed run fires once. Disabled or unparsable automations are never due.
func Due(a store.Automation, now time.Time) bool {
	if a.RunAt != nil { // one-shot: the schedule is ignored
		at, err := time.Parse(time.RFC3339, *a.RunAt)
		return a.Enabled && err == nil && !at.After(now)
	}
	if !a.Enabled || a.LastRunAt == nil {
		return false
	}
	sched, err := cron.ParseStandard(a.Schedule)
	if err != nil {
		return false
	}
	last, err := time.Parse(time.RFC3339, *a.LastRunAt)
	if err != nil {
		return false
	}
	return !sched.Next(last).After(now)
}

// NextDue is the earliest time any enabled automation becomes due, or the zero time when none will.
func NextDue(list []store.Automation) time.Time {
	var next time.Time
	for _, a := range list {
		var at time.Time
		if a.RunAt != nil {
			at, _ = time.Parse(time.RFC3339, *a.RunAt)
		} else if a.LastRunAt != nil {
			sched, err := cron.ParseStandard(a.Schedule)
			last, err2 := time.Parse(time.RFC3339, *a.LastRunAt)
			if err != nil || err2 != nil {
				continue
			}
			at = sched.Next(last)
		}
		if a.Enabled && !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next
}

// ValidSchedule checks a cron expression.
func ValidSchedule(s string) error {
	if _, err := cron.ParseStandard(s); err != nil {
		return fmt.Errorf("schedule %q: %w", s, err)
	}
	return nil
}

type action struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Repos       []string `json:"repos"`
	Agent       string   `json:"agent"`
	Start       bool     `json:"start"`
	TaskStatus  string   `json:"task_status"`
	TaskKey     string   `json:"task_key"`
	Body        string   `json:"body"`
	// PRReview marks a comment action as PR review feedback (core.SourcePRReview), so the task's session starts fresh.
	PRReview bool     `json:"pr_review"`
	Args     []string `json:"args"`
}

// precheck runs `sh -c script`. ok is false when it exits non-zero; out is stdout (≤ 8 KB).
func precheck(ctx context.Context, script string, env []string) (out string, ok bool, err error) {
	if strings.TrimSpace(script) == "" {
		return "", true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, precheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	runErr := cmd.Run()
	out = strings.TrimSpace(buf.String())
	if len(out) > maxOutput {
		out = out[:maxOutput]
	}
	var ee *exec.ExitError
	switch {
	case runErr == nil:
		return out, true, nil
	case ctx.Err() != nil:
		return out, false, fmt.Errorf("precheck timed out: %w", ctx.Err())
	case errors.As(runErr, &ee):
		return out, false, nil
	}
	return out, false, fmt.Errorf("precheck: %w", runErr)
}

// baseEnv is the process env without the per-task variables, plus extra.
func baseEnv(a store.Automation, extra ...string) []string {
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CONVEYOR_TASK_") && !strings.HasPrefix(e, "SINCE=") {
			env = append(env, e)
		}
	}
	since := "1970-01-01T00:00:00Z"
	if a.LastRunAt != nil {
		since = *a.LastRunAt
	}
	return append(append(env, "SINCE="+since), extra...)
}

// RunOne runs the automation's precheck and action and returns a one-line result.
// A failing precheck is a skip, not an error.
// A failure is logged with the automation name, id (it has no run table, the id is its run id),
// task key and output, so it can be found in conveyor.log afterwards.
func RunOne(ctx context.Context, svc *core.Service, a store.Automation) (string, error) {
	res, err := runOne(ctx, svc, a)
	if err != nil {
		var act action
		_ = json.Unmarshal([]byte(a.ActionArg), &act)
		log.Printf("automation run failed: automation=%s run_id=%d task=%s error=%q output=%q", a.Name, a.ID, act.TaskKey, err.Error(), res)
	}
	return res, err
}

func runOne(ctx context.Context, svc *core.Service, a store.Automation) (string, error) {
	var act action
	if err := json.Unmarshal([]byte(a.ActionArg), &act); err != nil {
		return "", fmt.Errorf("action_arg: %w", err)
	}
	if a.ActionKind == "comment" && act.TaskStatus != "" {
		return commentByStatus(ctx, svc, a, act)
	}
	out, ok, err := precheck(ctx, a.Precheck, baseEnv(a))
	if err != nil {
		return "", err
	}
	if !ok {
		return "skipped: precheck failed", nil
	}
	return act.run(ctx, svc, a.Name, a.ActionKind, out, act.TaskKey)
}

func (act action) run(ctx context.Context, svc *core.Service, name, kind, out, key string) (string, error) {
	sub := func(s string) string { return strings.ReplaceAll(s, "{output}", out) }
	switch kind {
	case "create_task":
		t, err := svc.CreateTask(core.NewTaskInput{Title: sub(act.Title), Description: sub(act.Description), Repos: act.Repos, Agent: act.Agent, Start: act.Start, CreatedBy: "automation:" + name})
		if err != nil {
			return "", err
		}
		return "created " + t.Key, nil
	case "cli":
		b, err := bin(svc)
		if err != nil {
			return "", fmt.Errorf("find conveyor binary: %w", err)
		}
		cmd := exec.CommandContext(ctx, b, append([]string{"--home", svc.Home}, act.Args...)...)
		cmd.Env = append(os.Environ(), "CONVEYOR_CREATED_BY=automation:"+name) // read by `task new`
		o, err := cmd.CombinedOutput()
		res := strings.TrimSpace(string(o))
		if len(res) > maxOutput {
			res = res[:maxOutput]
		}
		if err != nil {
			return res, fmt.Errorf("conveyor %s: %w", strings.Join(act.Args, " "), err)
		}
		return res, nil
	case "prune":
		return pruneClosed(svc, 7*24*time.Hour, time.Now())
	case "comment":
		if key == "" || act.Body == "" {
			return "", errors.New("comment needs task_status or task_key, and body")
		}
		source := ""
		if act.PRReview {
			source = core.SourcePRReview
		}
		if _, err := svc.AddCommentVia(key, store.AuthorSystem, source, sub(act.Body), core.FollowUp); err != nil {
			return "", err
		}
		return "commented on " + key, nil
	}
	return "", fmt.Errorf("unknown action kind %q", kind)
}

// commentByStatus runs the precheck once per task in the status and comments where it passes.
func commentByStatus(ctx context.Context, svc *core.Service, a store.Automation, act action) (string, error) {
	tasks, err := store.ListTasks(svc.DB, store.Status(act.TaskStatus))
	if err != nil {
		return "", err
	}
	var done []string
	var errs []error
	for _, t := range tasks {
		var branch, pr string
		for _, r := range t.Repos {
			if r.IsPrimary {
				branch, pr = r.Branch, deref(r.PRURL)
			}
		}
		out, ok, err := precheck(ctx, a.Precheck, baseEnv(a, "CONVEYOR_TASK_KEY="+t.Key, "CONVEYOR_TASK_BRANCH="+branch, "CONVEYOR_TASK_PR="+pr))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.Key, err))
			continue
		}
		if !ok {
			continue
		}
		if _, err := act.run(ctx, svc, a.Name, a.ActionKind, out, t.Key); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.Key, err))
			continue
		}
		done = append(done, t.Key)
	}
	res := "commented on " + strings.Join(done, ", ")
	if len(done) == 0 {
		res = fmt.Sprintf("no matching tasks (%d in %s)", len(tasks), act.TaskStatus)
	}
	return res, errors.Join(errs...)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Tick runs every due automation and records last_run_at and last_result.
func Tick(ctx context.Context, svc *core.Service, now time.Time) error {
	if err := seedBuiltins(svc); err != nil {
		return err
	}
	list, err := store.ListAutomations(svc.DB)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range list {
		if ctx.Err() != nil {
			break
		}
		if !Due(a, now) {
			continue
		}
		if a.RunAt != nil {
			// Delete before running so it fires exactly once, and so the run can schedule its successor.
			if err := store.DeleteAutomationByID(svc.DB, a.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			if _, err := RunOne(ctx, svc, a); err != nil {
				errs = append(errs, fmt.Errorf("automation %s: %w", a.Name, err))
			}
			continue
		}
		res, err := RunOne(ctx, svc, a)
		if err != nil {
			errs = append(errs, fmt.Errorf("automation %s: %w", a.Name, err))
			res = strings.TrimSpace("error: " + err.Error() + " " + res)
		}
		if err := Record(svc, a, res, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Record stores a run's time and result on the automation.
func Record(svc *core.Service, a store.Automation, result string, now time.Time) error {
	ts := now.UTC().Format(time.RFC3339)
	a.LastRunAt, a.LastResult = &ts, &result
	return store.UpdateAutomation(svc.DB, a)
}

// Run runs the named automation now (ignoring its schedule) and records the result.
func Run(ctx context.Context, svc *core.Service, name string) (string, error) {
	a, err := store.GetAutomation(svc.DB, name)
	if err != nil {
		return "", err
	}
	res, runErr := RunOne(ctx, svc, a)
	if runErr != nil {
		res = "error: " + runErr.Error()
	}
	if err := Record(svc, a, res, time.Now()); err != nil {
		return res, fmt.Errorf("record result: %w", err)
	}
	return res, runErr
}

// SetEnabled enables or disables the named automation.
func SetEnabled(svc *core.Service, name string, enabled bool) error {
	a, err := store.GetAutomation(svc.DB, name)
	if err != nil {
		return err
	}
	a.Enabled = enabled
	return store.UpdateAutomation(svc.DB, a)
}

// Add validates a and creates it enabled with no run history; a taken name is an error.
func Add(svc *core.Service, a store.Automation) error {
	a.Enabled = true
	a.LastRunAt, a.LastResult = nil, nil
	if err := Validate(a); err != nil {
		return err
	}
	if _, err := store.GetAutomation(svc.DB, a.Name); err == nil {
		return fmt.Errorf("automation %q already exists", a.Name)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err := store.CreateAutomation(svc.DB, a)
	return err
}

// Templates are the built-in automations installed by `automation add --template`.
var Templates = map[string]store.Automation{
	"pr-sweep": {
		Name:       "pr-sweep",
		Schedule:   "*/15 * * * *",
		Precheck:   `gh pr view "$CONVEYOR_TASK_PR" --json reviews,comments --jq '[.reviews[],.comments[]] | map(select(.updatedAt > env.SINCE)) | length' | grep -qv '^0$'`,
		ActionKind: "comment",
		ActionArg:  `{"task_status":"review","pr_review":true,"body":"New PR review comments since the last sweep. Address them, push, and reply on the PR threads."}`,
		Enabled:    true,
	},
	"prune-closed": {
		Name:       "prune-closed",
		Schedule:   "17 3 * * *",
		ActionKind: "prune",
		ActionArg:  `{}`,
		Enabled:    true,
	},
	"state-backup": {
		Name:       "state-backup",
		Schedule:   "0 */6 * * *",
		ActionKind: "cli",
		ActionArg:  `{"args":["state","backup","--keep","5"]}`,
		Enabled:    true,
	},
}

// seedBuiltins installs prune-closed once (so `automation rm` or disable sticks). It is created
// as never run, so the first tick clears the existing backlog.
func seedBuiltins(svc *core.Service) error {
	if store.GetSetting(svc.DB, "seeded_prune_closed") != "" {
		return nil
	}
	a := Templates["prune-closed"]
	never := "1970-01-01T00:00:00Z"
	a.LastRunAt = &never
	if _, err := store.GetAutomation(svc.DB, a.Name); errors.Is(err, sql.ErrNoRows) {
		if _, err := store.CreateAutomation(svc.DB, a); err != nil {
			return err
		}
	}
	return store.SetSetting(svc.DB, "seeded_prune_closed", "1")
}

// pruneClosed soft-deletes every done/cancelled task last updated before at-olderThan, except those
// carrying the archived label, which keep their row but lose their workspace. Then workspace.Sync
// removes the folders of soft-deleted tasks; a dirty one stays and is retried on the next run.
func pruneClosed(svc *core.Service, olderThan time.Duration, at time.Time) (string, error) {
	cutoff := at.Add(-olderThan).UTC().Format(time.RFC3339)
	ts, err := store.ListTasks(svc.DB, store.StatusDone, store.StatusCancelled)
	if err != nil {
		return "", err
	}
	all, err := store.ListTasks(svc.DB)
	if err != nil {
		return "", err
	}
	// A closed task with an open descendant stays: deleting it would orphan the open children.
	parent := map[int64]*int64{}
	for _, t := range all {
		parent[t.ID] = t.ParentID
	}
	hasOpen := map[int64]bool{}
	for _, t := range all {
		if t.Status == store.StatusDone || t.Status == store.StatusCancelled {
			continue
		}
		for p := t.ParentID; p != nil && !hasOpen[*p]; p = parent[*p] {
			hasOpen[*p] = true
		}
	}
	var del []int64
	kept := 0
	for _, t := range ts {
		if t.UpdatedAt >= cutoff || hasOpen[t.ID] {
			continue
		}
		if !slices.Contains(t.Labels, store.LabelArchived) {
			del = append(del, t.ID)
		} else if err := workspace.Remove(svc.DB, svc.Home, t, false); err != nil {
			log.Printf("prune %s: keep workspace: %v", t.Key, err)
			kept++
		}
	}
	n, l, err := store.DeleteTasks(svc.DB, del, at)
	if err != nil {
		return "", err
	}
	k, err := workspace.Sync(svc.DB, svc.Home)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pruned %d tasks, %d slack links, %d dirty workspaces kept", n, l, kept+k), nil
}
