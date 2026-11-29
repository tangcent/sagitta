// Package store persists tasks, approved workflow versions, task state, runs
// and step records in SQLite.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Task statuses.
const (
	TaskActive  = "active"
	TaskPaused  = "paused"
	TaskDeleted = "deleted"
)

// Run statuses beyond the runner's.
const (
	RunInterrupted = "interrupted"
)

// ErrNotFound is returned when a task or run does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a unique constraint (such as a task name) is
// violated.
var ErrConflict = errors.New("conflict")

// Store wraps the SQLite database.
type Store struct{ db *sql.DB }

// Task is a registered task.
type Task struct {
	ID             string           `json:"id"`
	Name           string           `json:"name"`
	Status         string           `json:"status"`
	CurrentVersion int              `json:"current_version"`
	Trigger        workflow.Trigger `json:"trigger"`
	NextFireAt     *time.Time       `json:"next_fire_at,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	DeletedAt      *time.Time       `json:"deleted_at,omitempty"`
}

// Version is one approved, runnable workflow version.
type Version struct {
	TaskID      string              `json:"task_id"`
	Version     int                 `json:"version"`
	Definition  workflow.Definition `json:"definition"`
	ContentHash string              `json:"content_hash"`
	ApprovedAt  time.Time           `json:"approved_at"`
	ApprovedBy  string              `json:"approved_by"`
}

// Run is one execution record, including skipped triggers.
type Run struct {
	ID              string               `json:"id"`
	TaskID          string               `json:"task_id"`
	TaskName        string               `json:"task_name"`
	Version         int                  `json:"version"`
	Trigger         string               `json:"trigger"` // schedule, catch_up, manual, poll, listener
	EventItems      []workflow.EventItem `json:"event_items,omitempty"`
	ScheduledFor    *time.Time           `json:"scheduled_for,omitempty"`
	Status          string               `json:"status"`
	Reason          string               `json:"reason,omitempty"`
	Error           string               `json:"error,omitempty"`
	CreatedAt       time.Time            `json:"created_at"`
	StartedAt       *time.Time           `json:"started_at,omitempty"`
	FinishedAt      *time.Time           `json:"finished_at,omitempty"`
	Outputs         []any                `json:"outputs"`
	ModelCalls      int                  `json:"model_calls"`
	InputTokens     *int64               `json:"input_tokens,omitempty"`
	OutputTokens    *int64               `json:"output_tokens,omitempty"`
	UsageComplete   bool                 `json:"usage_complete"`
	EffectStarted   bool                 `json:"effect_started"`
	CancelRequested bool                 `json:"cancel_requested"`
	Steps           []runner.StepRecord  `json:"steps,omitempty"`
}

var migrations = []string{
	`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		status TEXT NOT NULL,
		current_version INTEGER NOT NULL,
		trigger_json TEXT NOT NULL,
		next_fire_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		deleted_at INTEGER
	);
	CREATE UNIQUE INDEX tasks_live_name ON tasks(name) WHERE status != 'deleted';
	CREATE TABLE task_versions (
		task_id TEXT NOT NULL REFERENCES tasks(id),
		version INTEGER NOT NULL,
		definition_json TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		approved_at INTEGER NOT NULL,
		approved_by TEXT NOT NULL,
		PRIMARY KEY (task_id, version)
	);
	CREATE TABLE task_state (
		task_id TEXT NOT NULL REFERENCES tasks(id),
		key TEXT NOT NULL,
		value_json TEXT NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (task_id, key)
	);
	CREATE TABLE runs (
		id TEXT PRIMARY KEY,
		task_id TEXT NOT NULL REFERENCES tasks(id),
		version INTEGER NOT NULL,
		trigger TEXT NOT NULL,
		scheduled_for INTEGER,
		status TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		started_at INTEGER,
		finished_at INTEGER,
		outputs_json TEXT NOT NULL DEFAULT '[]',
		model_calls INTEGER NOT NULL DEFAULT 0,
		input_tokens INTEGER,
		output_tokens INTEGER,
		usage_complete INTEGER NOT NULL DEFAULT 1,
		effect_started INTEGER NOT NULL DEFAULT 0,
		cancel_requested INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX runs_by_task ON runs(task_id, created_at);
	CREATE UNIQUE INDEX runs_one_active ON runs(task_id) WHERE status = 'running';
	CREATE TABLE run_steps (
		run_id TEXT NOT NULL REFERENCES runs(id),
		idx INTEGER NOT NULL,
		record_json TEXT NOT NULL,
		status TEXT NOT NULL,
		effect TEXT NOT NULL,
		PRIMARY KEY (run_id, idx)
	);`,
	`CREATE TABLE settings (
		key TEXT PRIMARY KEY,
		value_json TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE drafts (
		id TEXT PRIMARY KEY,
		revision INTEGER NOT NULL,
		state TEXT NOT NULL,
		task_id TEXT,
		record_json TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE INDEX drafts_by_update ON drafts(updated_at);`,
	`CREATE TABLE tool_versions (
		name TEXT NOT NULL,
		version INTEGER NOT NULL,
		definition_json TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		approved_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (name, version)
	);`,
	`CREATE TABLE mcp_server_versions (
		name TEXT NOT NULL,
		version INTEGER NOT NULL,
		config_json TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		approved_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (name, version)
	);
	CREATE TABLE mcp_servers_removed (
		name TEXT PRIMARY KEY,
		removed_at INTEGER NOT NULL
	);`,
	`CREATE TABLE skill_versions (
		name TEXT NOT NULL,
		version INTEGER NOT NULL,
		description TEXT NOT NULL,
		source_dir TEXT NOT NULL,
		skipped_json TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		approved_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (name, version)
	);
	CREATE TABLE skill_files (
		name TEXT NOT NULL,
		version INTEGER NOT NULL,
		path TEXT NOT NULL,
		content BLOB NOT NULL,
		PRIMARY KEY (name, version, path)
	);
	CREATE TABLE skills_removed (
		name TEXT PRIMARY KEY,
		removed_at INTEGER NOT NULL
	);`,
	`ALTER TABLE runs ADD COLUMN event_items_json TEXT NOT NULL DEFAULT '[]';
	CREATE TABLE trigger_sources (
		task_id TEXT NOT NULL REFERENCES tasks(id),
		source_key TEXT NOT NULL,
		cursor TEXT NOT NULL,
		PRIMARY KEY (task_id, source_key)
	);
	CREATE TABLE trigger_seen (
		task_id TEXT NOT NULL,
		source_key TEXT NOT NULL,
		item_id TEXT NOT NULL,
		PRIMARY KEY (task_id, source_key, item_id),
		FOREIGN KEY (task_id, source_key) REFERENCES trigger_sources(task_id, source_key)
	);`,
	// Received items stay queued until a run handles them.
	`ALTER TABLE trigger_seen ADD COLUMN payload_json TEXT NOT NULL DEFAULT 'null';
	ALTER TABLE trigger_seen ADD COLUMN run_id TEXT;
	ALTER TABLE trigger_seen ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE trigger_seen ADD COLUMN done INTEGER NOT NULL DEFAULT 1;
	CREATE INDEX trigger_seen_pending ON trigger_seen(done, run_id);
	CREATE INDEX trigger_seen_run ON trigger_seen(run_id);`,
}

// Open opens (creating if needed) the database at path and applies
// migrations.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d)", cur, len(migrations))
	}
	for i := cur; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, i+1, ms(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// NewID returns a random identifier with the given prefix.
func NewID(prefix string) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func msPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func fromMs(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}

func isUnique(err error) bool {
	return err != nil && (contains(err.Error(), "UNIQUE constraint failed"))
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// CreateTask inserts a task with its first approved version.
func (s *Store) CreateTask(t Task, def workflow.Definition, hash, approvedBy string) error {
	trig, _ := json.Marshal(t.Trigger)
	defJSON, _ := json.Marshal(def)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO tasks(id, name, status, current_version, trigger_json, next_fire_at, created_at, updated_at)
		VALUES (?, ?, ?, 1, ?, ?, ?, ?)`, t.ID, t.Name, t.Status, string(trig), msPtr(t.NextFireAt), ms(t.CreatedAt), ms(t.CreatedAt))
	if isUnique(err) {
		return fmt.Errorf("%w: a task named %q already exists", ErrConflict, t.Name)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO task_versions(task_id, version, definition_json, content_hash, approved_at, approved_by)
		VALUES (?, 1, ?, ?, ?, ?)`, t.ID, string(defJSON), hash, ms(t.CreatedAt), approvedBy); err != nil {
		return err
	}
	return tx.Commit()
}

const taskCols = `id, name, status, current_version, trigger_json, next_fire_at, created_at, updated_at, deleted_at`

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var trig string
	var next, deleted sql.NullInt64
	var created, updated int64
	if err := row.Scan(&t.ID, &t.Name, &t.Status, &t.CurrentVersion, &trig, &next, &created, &updated, &deleted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return t, ErrNotFound
		}
		return t, err
	}
	_ = json.Unmarshal([]byte(trig), &t.Trigger)
	t.NextFireAt, t.DeletedAt = fromMs(next), fromMs(deleted)
	t.CreatedAt, t.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return t, nil
}

// GetTask finds a task by ID, or by name among tasks that are not deleted.
func (s *Store) GetTask(ref string) (Task, error) {
	t, err := scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, ref))
	if errors.Is(err, ErrNotFound) {
		t, err = scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE name = ? AND status != 'deleted'`, ref))
	}
	return t, err
}

// ListTasks lists tasks, newest first.
func (s *Store) ListTasks(includeDeleted bool) ([]Task, error) {
	q := `SELECT ` + taskCols + ` FROM tasks`
	if !includeDeleted {
		q += ` WHERE status != 'deleted'`
	}
	rows, err := s.db.Query(q + ` ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetVersion loads one workflow version.
func (s *Store) GetVersion(taskID string, version int) (Version, error) {
	var v Version
	var defJSON string
	var approved int64
	err := s.db.QueryRow(`SELECT task_id, version, definition_json, content_hash, approved_at, approved_by
		FROM task_versions WHERE task_id = ? AND version = ?`, taskID, version).
		Scan(&v.TaskID, &v.Version, &defJSON, &v.ContentHash, &approved, &v.ApprovedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.ApprovedAt = time.UnixMilli(approved).UTC()
	err = json.Unmarshal([]byte(defJSON), &v.Definition)
	return v, err
}

// AddVersion stores a new approved version and makes it current. The
// task's trigger, name and next fire time are updated in the same
// transaction.
func (s *Store) AddVersion(t Task, def workflow.Definition, hash, approvedBy string, now time.Time) (int, error) {
	defJSON, _ := json.Marshal(def)
	trig, _ := json.Marshal(t.Trigger)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var cur int
	if err := tx.QueryRow(`SELECT current_version FROM tasks WHERE id = ? AND status != 'deleted'`, t.ID).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	next := cur + 1
	if _, err := tx.Exec(`INSERT INTO task_versions(task_id, version, definition_json, content_hash, approved_at, approved_by)
		VALUES (?, ?, ?, ?, ?, ?)`, t.ID, next, string(defJSON), hash, ms(now), approvedBy); err != nil {
		return 0, err
	}
	_, err = tx.Exec(`UPDATE tasks SET current_version = ?, name = ?, trigger_json = ?, next_fire_at = ?, updated_at = ? WHERE id = ?`,
		next, t.Name, string(trig), msPtr(t.NextFireAt), ms(now), t.ID)
	if isUnique(err) {
		return 0, fmt.Errorf("%w: a task named %q already exists", ErrConflict, t.Name)
	}
	if err != nil {
		return 0, err
	}
	return next, tx.Commit()
}

// UpdateSchedule changes a task's name, trigger and next fire time without
// creating a version; the stored definition of the current version is
// updated to match, keeping its approval.
func (s *Store) UpdateSchedule(t Task, def workflow.Definition, now time.Time) error {
	defJSON, _ := json.Marshal(def)
	trig, _ := json.Marshal(t.Trigger)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE tasks SET name = ?, trigger_json = ?, next_fire_at = ?, updated_at = ? WHERE id = ? AND status != 'deleted'`,
		t.Name, string(trig), msPtr(t.NextFireAt), ms(now), t.ID)
	if isUnique(err) {
		return fmt.Errorf("%w: a task named %q already exists", ErrConflict, t.Name)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`UPDATE task_versions SET definition_json = ? WHERE task_id = ? AND version = ?`,
		string(defJSON), t.ID, t.CurrentVersion); err != nil {
		return err
	}
	return tx.Commit()
}

// SetStatus changes a task's status and next fire time. Deleting also sets
// deleted_at. Deleted tasks cannot change status again.
func (s *Store) SetStatus(id, status string, next *time.Time, now time.Time) error {
	var deleted any
	if status == TaskDeleted {
		deleted = ms(now)
	}
	res, err := s.db.Exec(`UPDATE tasks SET status = ?, next_fire_at = ?, updated_at = ?, deleted_at = COALESCE(?, deleted_at)
		WHERE id = ? AND status != 'deleted'`, status, msPtr(next), ms(now), deleted, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DueTasks returns active tasks whose next fire time is at or before now.
func (s *Store) DueTasks(now time.Time) ([]Task, error) {
	rows, err := s.db.Query(`SELECT `+taskCols+` FROM tasks WHERE status = 'active' AND next_fire_at IS NOT NULL AND next_fire_at <= ? ORDER BY next_fire_at`, ms(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Claim describes a trigger to record.
type Claim struct {
	TaskID string
	// ExpectedNext and NewNext, when ExpectedNext is non-nil, make this a
	// scheduled claim: it succeeds only if the task's next fire time still
	// equals ExpectedNext, and moves it to NewNext.
	ExpectedNext *time.Time
	NewNext      *time.Time
	Trigger      string
	ScheduledFor *time.Time
	// SkipReason, if set, records the trigger as skipped instead of running.
	SkipReason  string
	Now         time.Time
	Observation *Observation
	// SourceVersion binds an observation to the version used to produce it.
	SourceVersion int
}

// ClaimRun records a trigger in one transaction: it advances the schedule
// (for scheduled claims), checks for an active run, and inserts either a
// running or a skipped run. claimed is false if another claimer already
// advanced the schedule.
func (s *Store) ClaimRun(c Claim) (run Run, claimed bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return run, false, err
	}
	defer tx.Rollback()
	var status string
	var version int
	if err := tx.QueryRow(`SELECT status, current_version FROM tasks WHERE id = ?`, c.TaskID).Scan(&status, &version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return run, false, ErrNotFound
		}
		return run, false, err
	}
	if status == TaskDeleted {
		return run, false, ErrNotFound
	}
	if c.Observation != nil && (status != TaskActive || version != c.SourceVersion) {
		return run, false, nil
	}
	if c.ExpectedNext != nil {
		res, err := tx.Exec(`UPDATE tasks SET next_fire_at = ? WHERE id = ? AND status = 'active' AND next_fire_at = ?`,
			msPtr(c.NewNext), c.TaskID, ms(*c.ExpectedNext))
		if err != nil {
			return run, false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return run, false, nil
		}
	}
	runID := NewID("r_")
	var items []workflow.EventItem
	if c.Observation != nil {
		if err := applyObservation(tx, c.TaskID, *c.Observation); err != nil {
			return run, false, err
		}
		// New items wait in the queue while another run is active.
		if items, err = claimPending(tx, c.TaskID, c.Observation.SourceKey, runID); err != nil {
			return run, false, err
		}
		if len(items) == 0 {
			return run, false, tx.Commit()
		}
	}
	run = Run{ID: runID, TaskID: c.TaskID, Version: version, Trigger: c.Trigger, ScheduledFor: c.ScheduledFor, CreatedAt: c.Now, Outputs: []any{}, EventItems: items, UsageComplete: true}
	if c.SkipReason != "" {
		run.Status, run.Reason = runner.StatusSkipped, c.SkipReason
	} else {
		var active string
		err := tx.QueryRow(`SELECT id FROM runs WHERE task_id = ? AND status = 'running'`, c.TaskID).Scan(&active)
		switch {
		case err == nil:
			run.Status, run.Reason = runner.StatusSkipped, "previous run "+active+" was still active"
		case errors.Is(err, sql.ErrNoRows):
			run.Status = runner.StatusRunning
			now := c.Now
			run.StartedAt = &now
		default:
			return run, false, err
		}
	}
	var finished any
	if run.Status == runner.StatusSkipped {
		finished = ms(c.Now)
		run.FinishedAt = &c.Now
	}
	eventData, err := json.Marshal(items)
	if err != nil {
		return run, false, err
	}
	if _, err := tx.Exec(`INSERT INTO runs(id, task_id, version, trigger, scheduled_for, status, reason, created_at, started_at, finished_at, event_items_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, run.ID, run.TaskID, run.Version, run.Trigger, msPtr(run.ScheduledFor),
		run.Status, run.Reason, ms(c.Now), msPtr(run.StartedAt), finished, string(eventData)); err != nil {
		return run, false, err
	}
	return run, true, tx.Commit()
}

// RecordStep stores a step's latest progress.
func (s *Store) RecordStep(runID string, rec runner.StepRecord) error {
	b, _ := json.Marshal(rec)
	_, err := s.db.Exec(`INSERT INTO run_steps(run_id, idx, record_json, status, effect) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(run_id, idx) DO UPDATE SET record_json = excluded.record_json, status = excluded.status, effect = excluded.effect`,
		runID, rec.Index, string(b), rec.Status, string(rec.Effect))
	return err
}

// MarkCancelRequested flags a run as having a pending cancellation.
func (s *Store) MarkCancelRequested(runID string) error {
	_, err := s.db.Exec(`UPDATE runs SET cancel_requested = 1 WHERE id = ?`, runID)
	return err
}

// FinishRun records a run's result. If the run succeeded, the task state is
// replaced by res.State in the same transaction.
func (s *Store) FinishRun(run Run, res runner.Result, now time.Time) error {
	outputs, _ := json.Marshal(res.Outputs)
	var inTok, outTok any
	if res.ModelCalls > 0 && res.UsageComplete {
		inTok, outTok = res.InputTokens, res.OutputTokens
	} else if res.ModelCalls == 0 {
		inTok, outTok = 0, 0
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE runs SET status = ?, error = ?, finished_at = ?, outputs_json = ?, model_calls = ?,
		input_tokens = ?, output_tokens = ?, usage_complete = ?, effect_started = ? WHERE id = ?`,
		res.Status, res.Error, ms(now), string(outputs), res.ModelCalls, inTok, outTok, res.UsageComplete, res.EffectStarted, run.ID); err != nil {
		return err
	}
	if err := settleEvents(tx, run.ID, res.Status, res.EffectStarted); err != nil {
		return err
	}
	if res.Status == runner.StatusSucceeded {
		if _, err := tx.Exec(`DELETE FROM task_state WHERE task_id = ?`, run.TaskID); err != nil {
			return err
		}
		for k, v := range res.State {
			b, _ := json.Marshal(v)
			if _, err := tx.Exec(`INSERT INTO task_state(task_id, key, value_json, updated_at) VALUES (?, ?, ?, ?)`,
				run.TaskID, k, string(b), ms(now)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// LoadState returns a task's committed state.
func (s *Store) LoadState(taskID string) (map[string]any, error) {
	rows, err := s.db.Query(`SELECT key, value_json FROM task_state WHERE task_id = ?`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]any{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		var val any
		_ = json.Unmarshal([]byte(v), &val)
		out[k] = val
	}
	return out, rows.Err()
}

// RecoverInterrupted marks runs left running by a previous service process
// as interrupted. A run whose write step had started is flagged so nobody
// assumes the effect did not happen. It returns the affected run IDs.
func (s *Store) RecoverInterrupted(now time.Time) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM runs WHERE status = 'running'`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		var writes int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM run_steps WHERE run_id = ? AND effect = 'write' AND status IN ('running', 'succeeded')`, id).Scan(&writes); err != nil {
			return nil, err
		}
		msg := "the service stopped before the run finished; it was not replayed"
		if writes > 0 {
			msg += "; a write step had started, so its effect may have occurred"
		}
		if _, err := tx.Exec(`UPDATE runs SET status = ?, error = ?, finished_at = ?, effect_started = MAX(effect_started, ?) WHERE id = ?`,
			RunInterrupted, msg, ms(now), writes > 0, id); err != nil {
			return nil, err
		}
		if err := settleEvents(tx, id, RunInterrupted, writes > 0); err != nil {
			return nil, err
		}
		// Steps that were mid-flight are marked interrupted too.
		srows, err := tx.Query(`SELECT idx, record_json FROM run_steps WHERE run_id = ? AND status = 'running'`, id)
		if err != nil {
			return nil, err
		}
		type upd struct {
			idx int
			rec string
		}
		var ups []upd
		for srows.Next() {
			var idx int
			var rj string
			if err := srows.Scan(&idx, &rj); err != nil {
				srows.Close()
				return nil, err
			}
			var rec runner.StepRecord
			_ = json.Unmarshal([]byte(rj), &rec)
			rec.Status, rec.Error = RunInterrupted, "service stopped during this step"
			b, _ := json.Marshal(rec)
			ups = append(ups, upd{idx, string(b)})
		}
		srows.Close()
		for _, u := range ups {
			if _, err := tx.Exec(`UPDATE run_steps SET status = ?, record_json = ? WHERE run_id = ? AND idx = ?`, RunInterrupted, u.rec, id, u.idx); err != nil {
				return nil, err
			}
		}
	}
	return ids, tx.Commit()
}

const runCols = `r.id, r.task_id, t.name, r.version, r.trigger, r.scheduled_for, r.status, r.reason, r.error, r.created_at,
	r.started_at, r.finished_at, r.outputs_json, r.model_calls, r.input_tokens, r.output_tokens, r.usage_complete,
	r.effect_started, r.cancel_requested, r.event_items_json`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var sched, started, finished, inTok, outTok sql.NullInt64
	var created int64
	var outputs, eventItems string
	if err := row.Scan(&r.ID, &r.TaskID, &r.TaskName, &r.Version, &r.Trigger, &sched, &r.Status, &r.Reason, &r.Error, &created,
		&started, &finished, &outputs, &r.ModelCalls, &inTok, &outTok, &r.UsageComplete, &r.EffectStarted, &r.CancelRequested, &eventItems); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	r.ScheduledFor, r.StartedAt, r.FinishedAt = fromMs(sched), fromMs(started), fromMs(finished)
	r.CreatedAt = time.UnixMilli(created).UTC()
	if inTok.Valid {
		r.InputTokens = &inTok.Int64
	}
	if outTok.Valid {
		r.OutputTokens = &outTok.Int64
	}
	_ = json.Unmarshal([]byte(outputs), &r.Outputs)
	if err := json.Unmarshal([]byte(eventItems), &r.EventItems); err != nil {
		return r, err
	}
	return r, nil
}

// GetRun loads a run with its steps.
func (s *Store) GetRun(id string) (Run, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs r JOIN tasks t ON t.id = r.task_id WHERE r.id = ?`, id))
	if err != nil {
		return r, err
	}
	rows, err := s.db.Query(`SELECT record_json FROM run_steps WHERE run_id = ? ORDER BY idx`, id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var rj string
		if err := rows.Scan(&rj); err != nil {
			return r, err
		}
		var rec runner.StepRecord
		_ = json.Unmarshal([]byte(rj), &rec)
		r.Steps = append(r.Steps, rec)
	}
	return r, rows.Err()
}

// ListRuns lists runs, newest first. An empty taskID lists all tasks.
func (s *Store) ListRuns(taskID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT ` + runCols + ` FROM runs r JOIN tasks t ON t.id = r.task_id`
	args := []any{}
	if taskID != "" {
		q += ` WHERE r.task_id = ?`
		args = append(args, taskID)
	}
	q += ` ORDER BY r.created_at DESC, r.rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Ping checks the database.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
