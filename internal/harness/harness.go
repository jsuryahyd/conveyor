// Package harness holds Conveyor's deterministic checks on an agent's work: pure functions over a Facts
// snapshot that return Gaps. The Stop hook gates completion on them; docs/harness-checks.md catalogs them.
package harness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/store"
	"github.com/JayaSuryaOolio/conveyor/internal/transcript"
	"github.com/JayaSuryaOolio/conveyor/internal/workspace"
)

// MaxAge is how old Facts may be before the Stop gate refreshes them.
const MaxAge = 30 * time.Second

// Gap is one thing a run still owes. Check names the check, Msg is the prompt text for the agent.
type Gap struct{ Check, Msg string }

// RepoFacts is what git says about one task repo's worktree. Err set means it could not be read
// (not a worktree any more): its checks are skipped.
type RepoFacts struct {
	Name, Branch, Default, Path string
	HasPR, HasMD, HasChangeset  bool // PR recorded; CLAUDE.md exists; .changeset/config.json exists
	Dirty, Unpushed             bool
	NeedsChangeset              bool   // the branch changes code but adds no .changeset/*.md
	Ahead                       int    // commits ahead of origin/<default>
	Head                        string // HEAD sha now
	Moved                       bool   // HEAD differs from the head the previous run ended on (or none was stored)
	Err                         error
}

// Facts is a snapshot the checks read. The caller fills Task, Default, Run/Events, Uses and WantPR;
// Refresh fills Repos and Collected.
type Facts struct {
	Task      store.Task
	Default   map[int64]string // repo id to default branch
	RunStart  string           // the run's started_at; an instructions_loaded event counts only after it
	Events    []store.Event
	Uses      []transcript.ToolUse // whole-session transcript tool calls
	UsesErr   error                // set when the transcript could not be read: transcript checks are skipped
	CheckCmds []string             // the task repos' check_command values; none means the keyword fallback
	WantPR    bool                 // false when the PR refresh failed or the task kind opens no PR
	WantLoop  bool                 // the brief's review loop is owed (a first code run); see UnloopedEdit
	PrevHeads map[string]string    // repo name to the sha the previous run ended on; nil before any run ended
	Repos     []RepoFacts
	Collected time.Time
	Collect   Collector // nil means GitCollector
}

// Collector fills f.Repos from the worktrees.
type Collector func(f *Facts)

// Refresh re-collects the git facts.
func (f *Facts) Refresh() {
	c := f.Collect
	if c == nil {
		c = GitCollector
	}
	c(f)
	f.Collected = time.Now()
}

// Stale reports whether the facts are older than maxAge (or never collected).
func (f *Facts) Stale(maxAge time.Duration) bool {
	return f.Collected.IsZero() || time.Since(f.Collected) > maxAge
}

// Validate reports facts that contradict themselves, which a check would misread.
func (f *Facts) Validate() error {
	var errs []error
	for _, r := range f.Repos {
		if r.Path == "" || r.Name == "" {
			errs = append(errs, errors.New("repo facts without a name or path"))
		}
		if r.Err == nil && r.Ahead < 0 {
			errs = append(errs, errors.New(r.Name+": negative commits ahead"))
		}
	}
	return errors.Join(errs...)
}

// GitCollector reads each task repo's worktree through git.
func GitCollector(f *Facts) {
	f.Repos = nil
	for _, tr := range f.Task.Repos {
		if tr.WorktreePath == nil {
			continue
		}
		wt, def := *tr.WorktreePath, f.Default[tr.RepoID]
		r := RepoFacts{Name: tr.RepoName, Branch: tr.Branch, Default: def, Path: wt, HasPR: tr.PRURL != nil}
		out, err := workspace.Git(wt, "--no-optional-locks", "status", "--porcelain=v2") // global option: goes before the subcommand
		if err != nil {
			r.Err = err
			f.Repos = append(f.Repos, r)
			continue
		}
		r.Dirty = out != ""
		if out, err := workspace.Git(wt, "rev-list", "--count", "origin/"+def+"..HEAD"); err == nil {
			r.Ahead, _ = strconv.Atoi(out)
		}
		if r.Ahead > 0 {
			out, err := workspace.Git(wt, "rev-list", "--count", "origin/"+tr.Branch+"..HEAD")
			r.Unpushed = err != nil || out != "0"
			r.HasChangeset = fileExists(filepath.Join(wt, ".changeset", "config.json"))
			r.NeedsChangeset = r.HasChangeset && needsChangeset(wt, "origin/"+def)
		}
		r.Head, _ = workspace.Git(wt, "rev-parse", "HEAD")
		r.Moved = r.Head == "" || f.PrevHeads[tr.RepoName] != r.Head // compares shas, so a revert or reset to the old sha is "not moved"
		r.HasMD = fileExists(filepath.Join(wt, "CLAUDE.md"))
		f.Repos = append(f.Repos, r)
	}
}

// Heads is each task repo's current HEAD sha, by repo name; repos without a readable worktree are left out.
func Heads(t store.Task) map[string]string {
	out := map[string]string{}
	for _, tr := range t.Repos {
		if tr.WorktreePath == nil {
			continue
		}
		if h, err := workspace.Git(*tr.WorktreePath, "rev-parse", "HEAD"); err == nil && h != "" {
			out[tr.RepoName] = h
		}
	}
	return out
}

// RecordHeads stores the heads at a run's end as a run_head event. The gate only reads these (never writes),
// so a run is compared against the run before it and the check cannot feed itself.
func RecordHeads(db *sql.DB, t store.Task) error {
	h := Heads(t)
	if len(h) == 0 {
		return nil
	}
	b, _ := json.Marshal(h)
	return store.RecordEvent(db, t.ID, "run_head", string(b))
}

// PrevHeads is the newest run_head event stored before runStart, or nil.
func PrevHeads(events []store.Event, runStart string) map[string]string {
	var best store.Event
	for _, e := range events {
		if e.Kind == "run_head" && e.CreatedAt <= runStart && e.CreatedAt >= best.CreatedAt {
			best = e
		}
	}
	var out map[string]string
	if best.Detail == "" || json.Unmarshal([]byte(best.Detail), &out) != nil {
		return nil
	}
	return out
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }
