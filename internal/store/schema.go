package store

import (
	"database/sql"
	"fmt"
	"runtime"
)

const schema = `
CREATE TABLE IF NOT EXISTS repos (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  path TEXT NOT NULL UNIQUE,
  default_branch TEXT NOT NULL,
  created_at TEXT NOT NULL,
  setup_script TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS tasks (
  id INTEGER PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'backlog',
  priority INTEGER NOT NULL DEFAULT 0,
  model TEXT,
  agent TEXT,
  runner TEXT,
  source TEXT NOT NULL DEFAULT 'manual',
  external_key TEXT UNIQUE,
  external_url TEXT,
  parent_id INTEGER REFERENCES tasks(id),
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS task_repos (
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  repo_id INTEGER NOT NULL REFERENCES repos(id),
  is_primary INTEGER NOT NULL DEFAULT 0,
  branch TEXT NOT NULL,
  worktree_path TEXT,
  pr_url TEXT,
  pr_state TEXT,
  PRIMARY KEY (task_id, repo_id)
);

CREATE TABLE IF NOT EXISTS runs (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  mode TEXT NOT NULL,
  bg_id TEXT,
  session_id TEXT,
  status TEXT NOT NULL,
  prompt TEXT NOT NULL DEFAULT '',
  block_status TEXT,
  summary TEXT, state TEXT, next TEXT, criteria TEXT,
  final_message TEXT,
  tokens_in INTEGER NOT NULL DEFAULT 0, tokens_out INTEGER NOT NULL DEFAULT 0,
  cache_read INTEGER NOT NULL DEFAULT 0, cache_write INTEGER NOT NULL DEFAULT 0,
  ctx_peak INTEGER NOT NULL DEFAULT 0,
  api_calls INTEGER NOT NULL DEFAULT 0,
  hook_denials INTEGER NOT NULL DEFAULT 0, rereads INTEGER NOT NULL DEFAULT 0,
  dup_bash INTEGER NOT NULL DEFAULT 0, big_results INTEGER NOT NULL DEFAULT 0,
  error TEXT,
  started_at TEXT NOT NULL,
  ended_at TEXT,
  runner TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_runs_task ON runs(task_id);
CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id);

CREATE TABLE IF NOT EXISTS comments (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  author TEXT NOT NULL,
  body TEXT NOT NULL,
  run_id INTEGER REFERENCES runs(id),
  consumed_by_run_id INTEGER REFERENCES runs(id),
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_comments_task ON comments(task_id);

CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY,
  task_id INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS learnings (
  id INTEGER PRIMARY KEY,
  task_id INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
  run_id INTEGER REFERENCES runs(id) ON DELETE SET NULL,
  repo_id INTEGER REFERENCES repos(id),
  body TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'proposed',
  target TEXT,
  applied_task_id INTEGER REFERENCES tasks(id),
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS automations (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  schedule TEXT NOT NULL,
  precheck TEXT NOT NULL DEFAULT '',
  action_kind TEXT NOT NULL,
  action_arg TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  last_run_at TEXT,
  last_result TEXT
);

-- Per-PR review state: head for push detection, watermark for review checks.
-- ponytail: migrate into epic_flow_prs (epic-builder §7) once sub-task B lands.
CREATE TABLE IF NOT EXISTS pr_reviews (
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  repo_id INTEGER NOT NULL REFERENCES repos(id),
  head_sha TEXT NOT NULL DEFAULT '',
  seen_comment_id INTEGER NOT NULL DEFAULT 0,
  unresolved INTEGER NOT NULL DEFAULT 0,
  review TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (task_id, repo_id)
);

CREATE TABLE IF NOT EXISTS task_links (
  from_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  to_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  PRIMARY KEY (from_id, to_id, kind)
);

CREATE TABLE IF NOT EXISTS labels (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE
);

CREATE TABLE IF NOT EXISTS task_labels (
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  label_id INTEGER NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
  PRIMARY KEY (task_id, label_id)
);
CREATE INDEX IF NOT EXISTS idx_task_labels_label ON task_labels(label_id);

CREATE TABLE IF NOT EXISTS epic_flows (
  id INTEGER PRIMARY KEY,
  epic_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  attempt INTEGER NOT NULL,
  status TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL, ended_at TEXT,
  UNIQUE (epic_id, attempt)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_epic_flows_active ON epic_flows(epic_id) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS epic_flow_prs (
  flow_id INTEGER NOT NULL REFERENCES epic_flows(id) ON DELETE CASCADE,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  repo_id INTEGER REFERENCES repos(id),
  pr_url TEXT, head_sha TEXT, review TEXT, checks TEXT,
  unresolved INTEGER NOT NULL DEFAULT 0,
  seen_comment_id INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  UNIQUE (flow_id, task_id, repo_id)
);

CREATE TABLE IF NOT EXISTS jira_sources (
  epic_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
  jira_key TEXT NOT NULL,
  default_repo TEXT NOT NULL DEFAULT '',
  interval_sec INTEGER NOT NULL DEFAULT 300,
  status_map TEXT NOT NULL DEFAULT '',
  last_sync TEXT,
  last_error TEXT NOT NULL DEFAULT '',
  done INTEGER NOT NULL DEFAULT 0
);

-- what Conveyor last wrote to Jira for a task: transition name and the branch/PR comment (id + body)
CREATE TABLE IF NOT EXISTS jira_sync (
  task_id INTEGER PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
  status TEXT NOT NULL DEFAULT '',
  comment_id TEXT NOT NULL DEFAULT '',
  comment TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS decisions (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  body TEXT NOT NULL,
  author TEXT NOT NULL,
  disputed_by TEXT NOT NULL DEFAULT '',
  dispute TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'decision',
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_decisions_task ON decisions(task_id);

CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- meta holds daemon-written state (the dispatcher heartbeat), kept apart from user settings.
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS connectors (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  manifest TEXT NOT NULL DEFAULT '',
  disabled INTEGER NOT NULL DEFAULT 0,
  settings TEXT NOT NULL DEFAULT '{}'
);

-- ui_intents is the CLI-to-app channel (docs/ui-control-spec.md §2): the CLI inserts, the app consumes.
CREATE TABLE IF NOT EXISTS ui_intents (
  id INTEGER PRIMARY KEY,
  verb TEXT NOT NULL,
  args TEXT NOT NULL,
  created_at TEXT NOT NULL,
  consumed_at TEXT
);
`

// Migrate drops the v1 tables and creates the v2 schema if missing. Later
// column additions go here as idempotent migrateAddX steps.
func Migrate(db *sql.DB) error {
	if err := migrateRenameApps(db); err != nil {
		return err
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS kanban_task_events; DROP TABLE IF EXISTS kanban_tasks;`); err != nil {
		return fmt.Errorf("drop v1 tables: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// Seed reserved labels; NOCASE matching also lower-cases an older custom spelling.
	if _, err := db.Exec(`INSERT OR IGNORE INTO labels (name) VALUES ('approved'),('archived'),('reply:asd-ste100'),('spec:asd-ste100');
UPDATE labels SET name=lower(name) WHERE name IN ('approved','archived')`); err != nil {
		return fmt.Errorf("seed reserved labels: %w", err)
	}
	if _, err := db.Exec(`DELETE FROM task_links WHERE kind='duplicates'`); err != nil {
		return fmt.Errorf("drop duplicates links: %w", err)
	}
	if _, err := db.Exec(`UPDATE events SET kind='connector' WHERE kind='app'`); err != nil {
		return fmt.Errorf("rename app events: %w", err)
	}
	if err := migrateConnectorColumns(db); err != nil {
		return err
	}
	if err := migrateAddConnectorManifest(db); err != nil {
		return err
	}
	if err := migrateAddConnectorDisabled(db); err != nil {
		return err
	}
	if err := migrateAddConnectorSettings(db); err != nil {
		return err
	}
	if err := migrateAddPRReported(db); err != nil {
		return err
	}
	if err := migrateSplitPRWatermark(db); err != nil {
		return err
	}
	if err := migrateAddDecisionKind(db); err != nil {
		return err
	}
	if err := migrateAddTaskCreatedBy(db); err != nil {
		return err
	}
	if err := migrateAddTaskRunner(db); err != nil {
		return err
	}
	if err := migrateAddRepoSetupScript(db); err != nil {
		return err
	}
	if err := migrateAddRepoCheckCommand(db); err != nil {
		return err
	}
	if err := migrateAddCommentSource(db); err != nil {
		return err
	}
	if err := migrateAddCommentEdits(db); err != nil {
		return err
	}
	if err := migrateAddTaskDescriptionEdits(db); err != nil {
		return err
	}
	if err := migrateAddTaskDeletedAt(db); err != nil {
		return err
	}
	if err := migrateAddCommentReply(db); err != nil {
		return err
	}
	if err := migrateAddRunWaste(db); err != nil {
		return err
	}
	if err := migrateAddRunRunner(db); err != nil {
		return err
	}
	if err := migrateAddRunModel(db); err != nil {
		return err
	}
	if err := migrateAddRunToolFailures(db); err != nil {
		return err
	}
	if err := migrateTerminalTemplate(db); err != nil {
		return err
	}
	if err := migrateAddCommentSendNow(db); err != nil {
return err
}
return migrateAddAutomationOneShot(db)
}

// migrateTerminalTemplate replaces hardcoded macOS osascript templates with the OS default on non-macOS systems.
func migrateTerminalTemplate(db *sql.DB) error {
	if runtime.GOOS == "darwin" {
		return nil
	}
	macTemplate := `osascript -e 'tell application "Terminal" to do script "cd {cwd} && {cmd}"' -e 'tell application "Terminal" to activate'`
	_, err := db.Exec(`UPDATE settings SET value=? WHERE key='terminal_template' AND value=?`, DefaultTerminalTemplate(), macTemplate)
	return err
}

// migrateAddRunWaste adds the runs waste counts; older runs read 0.
func migrateAddRunWaste(db *sql.DB) error {
	for _, col := range []string{"hook_denials", "rereads", "dup_bash", "big_results"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('runs') WHERE name=?`, col).Scan(&n); err != nil {
			return fmt.Errorf("check runs.%s: %w", col, err)
		}
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + col + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("add runs.%s: %w", col, err)
			}
		}
	}
	return nil
}

// migrateAddAutomationOneShot adds automations.run_at/task_id/flow_id.
// flow_id has no FK yet: epic_flows (epic-builder §7) lands in a parallel sub-task.
func migrateAddAutomationOneShot(db *sql.DB) error {
	for col, def := range map[string]string{
		"run_at":  "TEXT",
		"task_id": "INTEGER REFERENCES tasks(id) ON DELETE CASCADE",
		"flow_id": "INTEGER",
	} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('automations') WHERE name=?`, col).Scan(&n); err != nil {
			return fmt.Errorf("check automations.%s: %w", col, err)
		}
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE automations ADD COLUMN ` + col + ` ` + def); err != nil {
				return fmt.Errorf("add automations.%s: %w", col, err)
			}
		}
	}
	return nil
}

// migrateAddRepoSetupScript adds repos.setup_script; existing repos get no script.
func migrateAddRepoSetupScript(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('repos') WHERE name='setup_script'`).Scan(&n); err != nil {
		return fmt.Errorf("check repos.setup_script: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE repos ADD COLUMN setup_script TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add repos.setup_script: %w", err)
		}
	}
	return nil
}

// migrateAddRepoCheckCommand adds repos.check_command; existing repos get none (keyword fallback).
func migrateAddRepoCheckCommand(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('repos') WHERE name='check_command'`).Scan(&n); err != nil {
		return fmt.Errorf("check repos.check_command: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE repos ADD COLUMN check_command TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add repos.check_command: %w", err)
		}
	}
	return nil
}

// migrateAddCommentSendNow adds comments.send_now (a queued comment released past the debounce).
func migrateAddCommentSendNow(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('comments') WHERE name='send_now'`).Scan(&n); err != nil {
		return fmt.Errorf("check comments.send_now: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN send_now INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add comments.send_now: %w", err)
		}
	}
	return nil
}

// migrateAddCommentSource adds comments.source (where a comment came from, e.g. "slack"; "" = the app).
func migrateAddCommentSource(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('comments') WHERE name='source'`).Scan(&n); err != nil {
		return fmt.Errorf("check comments.source: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN source TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add comments.source: %w", err)
		}
	}
	return nil
}

// migrateAddTaskDeletedAt adds tasks.deleted_at (CV-206): DeleteTasks soft-deletes so keys are never reused.
func migrateAddTaskDeletedAt(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('tasks') WHERE name='deleted_at'`).Scan(&n); err != nil {
		return fmt.Errorf("check tasks.deleted_at: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN deleted_at TEXT`); err != nil {
			return fmt.Errorf("add tasks.deleted_at: %w", err)
		}
	}
	return nil
}

// migrateAddCommentEdits adds comments.edits (JSON list of replaced versions; "" = never edited).
func migrateAddCommentEdits(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('comments') WHERE name='edits'`).Scan(&n); err != nil {
		return fmt.Errorf("check comments.edits: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN edits TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add comments.edits: %w", err)
		}
	}
	return nil
}

// migrateAddTaskDescriptionEdits adds tasks.description_edits (JSON list of replaced descriptions; "" = never edited).
func migrateAddTaskDescriptionEdits(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('tasks') WHERE name='description_edits'`).Scan(&n); err != nil {
		return fmt.Errorf("check tasks.description_edits: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN description_edits TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add tasks.description_edits: %w", err)
		}
	}
	return nil
}

// migrateAddCommentReply adds comments.wants_reply (a task message sent with --reply) and
// comments.replied_at (when the reply went back to the sender; NULL = not yet).
func migrateAddCommentReply(db *sql.DB) error {
	for col, def := range map[string]string{"wants_reply": "INTEGER NOT NULL DEFAULT 0", "replied_at": "TEXT"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('comments') WHERE name=?`, col).Scan(&n); err != nil {
			return fmt.Errorf("check comments.%s: %w", col, err)
		}
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN ` + col + ` ` + def); err != nil {
				return fmt.Errorf("add comments.%s: %w", col, err)
			}
		}
	}
	return nil
}

// migrateAddTaskCreatedBy adds tasks.created_by; existing rows stay NULL.
func migrateAddTaskCreatedBy(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('tasks') WHERE name='created_by'`).Scan(&n); err != nil {
		return fmt.Errorf("check tasks.created_by: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN created_by TEXT`); err != nil {
			return fmt.Errorf("add tasks.created_by: %w", err)
		}
	}
	return nil
}

// migrateAddTaskRunner adds tasks.runner to databases created before it existed.
func migrateAddTaskRunner(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('tasks') WHERE name='runner'`).Scan(&n); err != nil {
		return fmt.Errorf("check tasks.runner: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN runner TEXT`); err != nil {
			return fmt.Errorf("add tasks.runner: %w", err)
		}
	}
	return nil
}

// migrateAddRunRunner adds runs.runner; older runs read "" and fall back to the task's runner.
func migrateAddRunRunner(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('runs') WHERE name='runner'`).Scan(&n); err != nil {
		return fmt.Errorf("check runs.runner: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN runner TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add runs.runner: %w", err)
		}
	}
	return nil
}

// migrateAddRunModel adds runs.model; older runs read "" (model unknown).
func migrateAddRunModel(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('runs') WHERE name='model'`).Scan(&n); err != nil {
		return fmt.Errorf("check runs.model: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN model TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add runs.model: %w", err)
		}
	}
	return nil
}

// migrateAddRunToolFailures adds runs.tool_failures; older runs read "" (not recorded).
func migrateAddRunToolFailures(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('runs') WHERE name='tool_failures'`).Scan(&n); err != nil {
		return fmt.Errorf("check runs.tool_failures: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN tool_failures TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add runs.tool_failures: %w", err)
		}
	}
	return nil
}

// migrateConnectorColumns adds connectors.output and drops the legacy connectors.global on older databases.
func migrateConnectorColumns(db *sql.DB) error {
	has := func(col string) (n int, err error) {
		err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('connectors') WHERE name=?`, col).Scan(&n)
		return n, err
	}
	if n, err := has("global"); err != nil {
		return fmt.Errorf("check connectors.global: %w", err)
	} else if n > 0 {
		if _, err := db.Exec(`ALTER TABLE connectors DROP COLUMN global`); err != nil {
			return fmt.Errorf("drop connectors.global: %w", err)
		}
	}
	return nil
}

// migrateAddConnectorManifest adds connectors.manifest (the plugin manifest JSON, "" for a plain app).
func migrateAddConnectorManifest(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('connectors') WHERE name='manifest'`).Scan(&n); err != nil {
		return fmt.Errorf("check connectors.manifest: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE connectors ADD COLUMN manifest TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add connectors.manifest: %w", err)
		}
	}
	return nil
}

// migrateAddConnectorDisabled adds connectors.disabled.
func migrateAddConnectorDisabled(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('connectors') WHERE name='disabled'`).Scan(&n); err != nil {
		return fmt.Errorf("check connectors.disabled: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE connectors ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add connectors.disabled: %w", err)
		}
	}
	return nil
}

// migrateAddConnectorSettings adds connectors.settings (JSON object of the user's values for the manifest's settings).
func migrateAddConnectorSettings(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('connectors') WHERE name='settings'`).Scan(&n); err != nil {
		return fmt.Errorf("check connectors.settings: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE connectors ADD COLUMN settings TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return fmt.Errorf("add connectors.settings: %w", err)
		}
	}
	return nil
}

// migrateAddPRReported adds pr_reviews.reported (the CI/conflict state last sent to the agent).
func migrateAddPRReported(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pr_reviews') WHERE name='reported'`).Scan(&n); err != nil {
		return fmt.Errorf("check pr_reviews.reported: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE pr_reviews ADD COLUMN reported TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add pr_reviews.reported: %w", err)
		}
	}
	return nil
}

// migrateAddDecisionKind adds decisions.kind ('decision' | 'finding', CV-213).
func migrateAddDecisionKind(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('decisions') WHERE name='kind'`).Scan(&n); err != nil {
		return fmt.Errorf("check decisions.kind: %w", err)
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE decisions ADD COLUMN kind TEXT NOT NULL DEFAULT 'decision'`); err != nil {
			return fmt.Errorf("add decisions.kind: %w", err)
		}
	}
	return nil
}

// migrateSplitPRWatermark adds per-type review watermarks (CV-195). The old single watermark was a
// max over all id ranges, so it is kept for issue comments only; rows that had one get -1 for
// reviews and inline comments, which the next check baselines instead of resending handled feedback.
func migrateSplitPRWatermark(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('pr_reviews') WHERE name='seen_review_id'`).Scan(&n); err != nil {
		return fmt.Errorf("check pr_reviews.seen_review_id: %w", err)
	}
	if n > 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE pr_reviews ADD COLUMN seen_review_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE pr_reviews ADD COLUMN seen_inline_id INTEGER NOT NULL DEFAULT 0`,
		`UPDATE pr_reviews SET seen_review_id=-1, seen_inline_id=-1 WHERE seen_comment_id > 0`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("split pr_reviews watermark: %w", err)
		}
	}
	return tx.Commit()
}

// migrateRenameApps renames the pre-rebrand apps table to connectors (CV-161). It runs before
// the schema so databases keep their rows; a fresh database has no apps table and skips it.
func migrateRenameApps(db *sql.DB) error {
	var apps, conns int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='apps'`).Scan(&apps); err != nil {
		return fmt.Errorf("check apps table: %w", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='connectors'`).Scan(&conns); err != nil {
		return fmt.Errorf("check connectors table: %w", err)
	}
	if apps == 1 && conns == 0 {
		if _, err := db.Exec(`ALTER TABLE apps RENAME TO connectors`); err != nil {
			return fmt.Errorf("rename apps to connectors: %w", err)
		}
	}
	return nil
}
