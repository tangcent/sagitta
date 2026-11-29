package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/workflow"
)

const (
	// MaxRunEventItems bounds how many queued items one run receives.
	MaxRunEventItems = 1000
	// MaxEventAttempts bounds how often a queued item starts a run that
	// fails before any write step began.
	MaxEventAttempts = 3
)

// Observation is one source result. A poll may establish a silent baseline.
type Observation struct {
	SourceKey string
	Items     []workflow.EventItem
	Cursor    *string
	Baseline  bool
}

// SourceCursor returns the last successful observation's cursor and whether
// the source has been initialized, including when its first check was empty.
func (s *Store) SourceCursor(taskID, sourceKey string) (string, bool, error) {
	var cursor string
	err := s.db.QueryRow(`SELECT cursor FROM trigger_sources WHERE task_id = ? AND source_key = ?`, taskID, sourceKey).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return cursor, err == nil, err
}

// SourceItemKnown reports whether an item ID was already received from a
// source, whether it is queued, running or finished.
func (s *Store) SourceItemKnown(taskID, sourceKey, itemID string) (bool, error) {
	var known bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM trigger_seen WHERE task_id = ? AND source_key = ? AND item_id = ?)`,
		taskID, sourceKey, itemID).Scan(&known)
	return known, err
}

// applyObservation is called in the run claim transaction. It stores new
// items as queued (or as handled for a silent baseline) and moves the cursor,
// so an active run never makes the source deliver the same data again.
func applyObservation(tx *sql.Tx, taskID string, ob Observation) error {
	var cursor sql.NullString
	err := tx.QueryRow(`SELECT cursor FROM trigger_sources WHERE task_id = ? AND source_key = ?`,
		taskID, ob.SourceKey).Scan(&cursor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	baseline := ob.Baseline && !cursor.Valid
	nextCursor := cursor.String
	if ob.Cursor != nil {
		nextCursor = *ob.Cursor
	}
	if !cursor.Valid || nextCursor != cursor.String {
		if _, err := tx.Exec(`INSERT INTO trigger_sources(task_id, source_key, cursor) VALUES (?, ?, ?)
			ON CONFLICT(task_id, source_key) DO UPDATE SET cursor = excluded.cursor`,
			taskID, ob.SourceKey, nextCursor); err != nil {
			return err
		}
	}
	for _, item := range ob.Items {
		payload, err := json.Marshal(item.Payload)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO trigger_seen(task_id, source_key, item_id, payload_json, done) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(task_id, source_key, item_id) DO NOTHING`,
			taskID, ob.SourceKey, item.ID, string(payload), baseline); err != nil {
			return err
		}
	}
	return nil
}

// claimPending assigns queued items to runID, oldest first, unless a run of
// the task is already active.
func claimPending(tx *sql.Tx, taskID, sourceKey, runID string) ([]workflow.EventItem, error) {
	var active bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE task_id = ? AND status = 'running')`, taskID).Scan(&active); err != nil {
		return nil, err
	}
	if active {
		return nil, nil
	}
	rows, err := tx.Query(`SELECT item_id, payload_json FROM trigger_seen
		WHERE task_id = ? AND source_key = ? AND done = 0 AND run_id IS NULL ORDER BY rowid LIMIT ?`,
		taskID, sourceKey, MaxRunEventItems)
	if err != nil {
		return nil, err
	}
	var items []workflow.EventItem
	for rows.Next() {
		var item workflow.EventItem
		var payload string
		if err := rows.Scan(&item.ID, &payload); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &item.Payload); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, item := range items {
		if _, err := tx.Exec(`UPDATE trigger_seen SET run_id = ?, attempts = attempts + 1
			WHERE task_id = ? AND source_key = ? AND item_id = ?`, runID, taskID, sourceKey, item.ID); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// settleEvents runs in a run's finish transaction. Items of a successful or
// cancelled run are handled. Items of a run that failed or was interrupted
// before any write step began return to the queue until MaxEventAttempts;
// after a possible external effect they are not replayed.
func settleEvents(tx *sql.Tx, runID, status string, effectStarted bool) error {
	if status == runner.StatusSucceeded || status == runner.StatusCancelled || effectStarted {
		_, err := tx.Exec(`UPDATE trigger_seen SET done = 1 WHERE run_id = ?`, runID)
		return err
	}
	_, err := tx.Exec(`UPDATE trigger_seen SET done = CASE WHEN attempts >= ? THEN 1 ELSE 0 END,
		run_id = CASE WHEN attempts >= ? THEN run_id ELSE NULL END WHERE run_id = ?`,
		MaxEventAttempts, MaxEventAttempts, runID)
	return err
}

// PendingEventTasks returns active tasks with queued items and no active run.
func (s *Store) PendingEventTasks() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT q.task_id FROM trigger_seen q JOIN tasks t ON t.id = q.task_id
		WHERE q.done = 0 AND q.run_id IS NULL AND t.status = 'active'
		AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.task_id = q.task_id AND r.status = 'running')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// PruneSources removes cursors and item IDs of a task's sources other than
// keep. An empty keep removes them all.
func (s *Store) PruneSources(taskID, keep string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM trigger_seen WHERE task_id = ? AND source_key != ?`, taskID, keep); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM trigger_sources WHERE task_id = ? AND source_key != ?`, taskID, keep); err != nil {
		return err
	}
	return tx.Commit()
}

// AdvancePoll schedules a retry after a check failed without updating its cursor.
func (s *Store) AdvancePoll(taskID string, expected, next time.Time) error {
	_, err := s.db.Exec(`UPDATE tasks SET next_fire_at = ? WHERE id = ? AND status = 'active' AND next_fire_at = ?`,
		ms(next), taskID, ms(expected))
	return err
}
