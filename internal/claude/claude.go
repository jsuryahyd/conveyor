// Package claude wraps the `claude` CLI (tech-spec §7): command building and exec only, no DB access.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// ErrNotFound means the claude binary is not on PATH.
	ErrNotFound = errors.New("claude CLI not found")
	// ErrUntrusted means Claude Code refused to run in an untrusted workspace.
	ErrUntrusted = errors.New("workspace not trusted by Claude Code")
)

var execCommand = exec.CommandContext // swapped in tests

// LaunchSpec describes a fresh background launch.
type LaunchSpec struct {
	Cwd          string   // primary worktree
	AddDirs      []string // other worktrees
	Prompt       string
	Name         string // task key
	SettingsPath string
	Model, Agent string // optional
	MCPConfig    string // optional; set if <Cwd>/.mcp.json exists (caller decides)
	Bypass       bool   // true for auto runs
	Chrome       bool   // --chrome: claude-in-chrome browser tools (test:browser label); a resume must pass it again
}

// Args returns argv after "claude", with the prompt before --add-dir (the flag is variadic).
func (s LaunchSpec) Args() []string {
	a := []string{"--bg", s.Prompt, "--name", s.Name, "--settings", s.SettingsPath}
	if s.Bypass {
		a = append(a, "--permission-mode", "bypassPermissions")
	}
	a = append(a, "--strict-mcp-config")
	if s.Chrome {
		a = append(a, "--chrome")
	}
	if s.MCPConfig != "" {
		a = append(a, "--mcp-config", s.MCPConfig)
	}
	if s.Model != "" {
		a = append(a, "--model", s.Model)
	}
	if s.Agent != "" {
		a = append(a, "--agent", s.Agent)
	}
	if len(s.AddDirs) > 0 {
		a = append(a, "--add-dir")
		a = append(a, s.AddDirs...)
	}
	return a
}

var (
	bgRe   = regexp.MustCompile(`backgrounded\s*·\s*(\S+)`)
	copyRe = regexp.MustCompile(`started a copy as\s+([0-9A-Za-z_-]+)`)
)

// run executes claude with args in dir and returns combined output.
func run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := execCommand(ctx, "claude", args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	out := buf.String()
	if errors.Is(err, exec.ErrNotFound) {
		return out, ErrNotFound
	}
	if strings.Contains(out, "Workspace not trusted") {
		return out, fmt.Errorf("%w: %s", ErrUntrusted, strings.TrimSpace(out))
	}
	if err != nil {
		return out, fmt.Errorf("claude %s: %w: %s", args[0], err, strings.TrimSpace(out))
	}
	return out, nil
}

// keepCwd makes Claude reset the Bash tool's cwd after every command, so an agent's `cd` cannot move the
// session out of its workspace (hooks key the run off that cwd, and a stray one left a run unfinished).
const keepCwd = "CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR=1"

// Launch runs `claude --bg ...` and returns the background id.
func Launch(ctx context.Context, s LaunchSpec) (string, error) {
	out, err := run(ctx, s.Cwd, []string{"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1", keepCwd}, s.Args()...)
	if err != nil {
		return "", err
	}
	m := bgRe.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("claude launch: no background id in output: %s", strings.TrimSpace(out))
	}
	return m[1], nil
}

// Resume stops bgID (errors ignored) then resumes sessionID with --bg --resume and --settings (Claude may not carry the hooks over)
// and addDirs and --chrome again: a resumed session forgets its --add-dir dirs and its browser tools, and the settings block writes outside the working directories.
// It returns the printed bg id, or X if the output says "started a copy as X".
func Resume(ctx context.Context, cwd, bgID, sessionID, settingsPath, prompt string, addDirs []string, chrome bool) (string, error) {
	_ = Stop(ctx, bgID)
	args := []string{"--bg", "--resume", sessionID, "--settings", settingsPath}
	if chrome { // a resumed session drops --chrome; verified with ToolSearch on claude 2.1.333
		args = append(args, "--chrome")
	}
	args = append(args, prompt)
	if len(addDirs) > 0 { // after the prompt: the flag is variadic
		args = append(append(args, "--add-dir"), addDirs...)
	}
	out, err := run(ctx, cwd, []string{keepCwd}, args...)
	if err != nil {
		return "", err
	}
	if m := copyRe.FindStringSubmatch(out); m != nil {
		return m[1], nil
	}
	if m := bgRe.FindStringSubmatch(out); m != nil {
		return m[1], nil
	}
	return "", fmt.Errorf("claude resume: no background id in output: %s", strings.TrimSpace(out))
}

// Agent is one entry of `claude agents --json`. Interactive sessions may lack ID.
type Agent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Cwd       string `json:"cwd"`
	State     string `json:"state"`
	Status    string `json:"status"`
	SessionID string `json:"sessionId"`
	PID       int    `json:"pid"`
}

// Agents runs `claude agents --json --all`.
func Agents(ctx context.Context) ([]Agent, error) {
	out, err := run(ctx, "", nil, "agents", "--json", "--all")
	if err != nil {
		return nil, err
	}
	var as []Agent
	if err := json.Unmarshal([]byte(out), &as); err != nil {
		return nil, fmt.Errorf("parse claude agents output: %w", err)
	}
	return as, nil
}

// Stop runs `claude stop <bgID>`.
func Stop(ctx context.Context, bgID string) error {
	_, err := run(ctx, "", nil, "stop", bgID)
	return err
}

// Remove runs `claude rm <bgID>`.
func Remove(ctx context.Context, bgID string) error {
	_, err := run(ctx, "", nil, "rm", bgID)
	return err
}

// q single-quotes s for a POSIX shell.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// AttachCommand is the terminal command to attach to a background session.
func AttachCommand(bgID string) string { return "claude attach " + q(bgID) }

// ResumeCommand resumes a session interactively (no bypass, no --bg), re-adding addDirs (Resume says why).
func ResumeCommand(sessionID, settingsPath string, addDirs []string) string {
	return "claude --resume " + q(sessionID) + " --settings " + q(settingsPath) + addDirFlags(addDirs)
}

func addDirFlags(dirs []string) (s string) {
	for _, d := range dirs {
		s += " --add-dir " + q(d)
	}
	return s
}

// FreshCommand starts an interactive session primed with the brief.
func FreshCommand(settingsPath, briefPath string, addDirs []string) string {
	// The prompt goes before --add-dir, which is variadic.
	return "claude --settings " + q(settingsPath) + " " + q("Read "+briefPath+" first, then wait for my instructions.") + addDirFlags(addDirs)
}

// hookCommand is the command Claude Code runs for ev. The user-level install
// (userhooks.go) writes the same string, so Claude Code runs it once per event.
func hookCommand(conveyorBin, home, ev string) string {
	return q(conveyorBin) + " --home " + q(home) + " hook " + ev
}

func hookEntry(conveyorBin, home, ev string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hookCommand(conveyorBin, home, ev)}}}
}

// WriteSettings writes <home>/claude-settings.json atomically and returns its path.
func WriteSettings(home, conveyorBin string) (string, error) {
	hook := func(ev string) []any { return []any{hookEntry(conveyorBin, home, ev)} }
	pre := hook("PreToolUse")
	pre[0].(map[string]any)["matcher"] = "Bash|AskUserQuestion"
	b, err := json.MarshalIndent(map[string]any{
		"worktree": map[string]any{"bgIsolation": "none"},
		// Tells the Conveyor plugin's hooks these ones run already (see pluginFiles).
		"env":         map[string]any{"CONVEYOR_HOOKS": home},
		"permissions": writeScope(),
		"hooks": map[string]any{
			"PreToolUse":       pre,
			"UserPromptSubmit": hook("UserPromptSubmit"),
			"Stop":             hook("Stop"),
			"Notification":     hook("Notification"),
			// Recorded for the Stop completion check: did the session load the repo's CLAUDE.md.
			"InstructionsLoaded": hook("InstructionsLoaded"),
		},
	}, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal settings: %w", err)
	}
	path := filepath.Join(home, "claude-settings.json")
	if err := writeAtomic(path, append(b, '\n'), 0o644); err != nil {
		return "", fmt.Errorf("write settings: %w", err)
	}
	return path, nil
}

// writeScope confines Claude's Edit/Write/NotebookEdit tools to the session's working directories (cwd and
// --add-dir: the task's worktrees and its workspace dir) in every permission mode, bypass included, plus the temp dirs (the
// scratchpad lives in /tmp) and ~/.claude's memory and plans. Claude Code (2.1.314+) enforces it and
// tells the agent which dirs are allowed; older versions ignore the key. Bash writes are not covered.
func writeScope() map[string]any {
	dirs := []string{"/tmp", filepath.Clean(os.TempDir())}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, ".claude", "projects"), filepath.Join(h, ".claude", "plans"))
	}
	// Allow rules keep the auto-mode classifier from denying the push an agent needs after a rebase.
	// ponytail: lease only (plain --force stays gated); the rtk-prefixed form is what agents here type.
	allow := []string{"Bash(git push --force-with-lease:*)", "Bash(rtk git push --force-with-lease:*)"}
	return map[string]any{"blockWritesOutsideWorkingDirectories": true, "additionalDirectories": dirs, "allow": allow}
}

// writeAtomic replaces path via a uniquely named temp file in the same directory,
// so concurrent writers (the sidebar loads actions and sessions at once) never
// rename each other's temp file away.
func writeAtomic(path string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
