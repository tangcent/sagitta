package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/tangcent/sagitta/internal/model"
)

// Draft states.
const (
	DraftPlanning       = "planning"
	DraftNeedsInput     = "needs_input"
	DraftReadyForReview = "ready_for_review"
	DraftRegistered     = "registered"
	DraftExpired        = "expired"
)

// ErrStale is returned when a draft changed since the revision the caller
// last saw.
var ErrStale = errors.New("stale revision")

// Draft is a stored task draft. Fields other than the identity, revision,
// state and timestamps are kept as one JSON record so the draft shape can
// grow without migrations.
type Draft struct {
	ID        string    `json:"draft_id"`
	Revision  int       `json:"revision"`
	State     string    `json:"state"`
	TaskID    string    `json:"task_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Body      DraftBody `json:"-"`
}

// DraftBody is the rest of a draft.
type DraftBody struct {
	Request string `json:"request"`
	// PlannedBy is "service" (the configured planner provider) or "agent"
	// (the calling agent session plans and submits the workflow).
	PlannedBy    string          `json:"planned_by"`
	BaseVersion  int             `json:"base_version,omitempty"`
	Conversation []Turn          `json:"conversation"`
	Definition   json.RawMessage `json:"definition,omitempty"`
	Summary      string          `json:"summary"`
	NextAction   json.RawMessage `json:"next_action,omitempty"`
	Review       json.RawMessage `json:"review,omitempty"`
	// Tools are reusable tools proposed with the workflow; registering the
	// draft publishes them.
	Tools json.RawMessage `json:"tools,omitempty"`
	// Need is a capability the planner asked for that is not installed
	// yet, while the user decides.
	Need    json.RawMessage `json:"need,omitempty"`
	Planner PlannerUsage    `json:"planner"`
	Error   string          `json:"error,omitempty"`
}

// Turn is one message in a draft's conversation.
type Turn struct {
	Role string    `json:"role"` // user or planner
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// PlannerUsage totals the planner's model calls for a draft.
type PlannerUsage struct {
	Calls         int             `json:"calls"`
	InputTokens   int64           `json:"input_tokens"`
	OutputTokens  int64           `json:"output_tokens"`
	UsageComplete bool            `json:"usage_complete"`
	ModelUsed     model.Selection `json:"model_used,omitzero"`
}

// InsertDraft stores a new draft.
func (s *Store) InsertDraft(d Draft) error {
	body, _ := json.Marshal(d.Body)
	_, err := s.db.Exec(`INSERT INTO drafts(id, revision, state, task_id, record_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Revision, d.State, nullStr(d.TaskID), string(body), ms(d.CreatedAt), ms(d.UpdatedAt))
	return err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// UpdateDraft replaces a draft if its stored revision is still expected.
// It sets d.Revision to expected+1.
func (s *Store) UpdateDraft(d *Draft, expected int) error {
	body, _ := json.Marshal(d.Body)
	res, err := s.db.Exec(`UPDATE drafts SET revision = ?, state = ?, task_id = ?, record_json = ?, updated_at = ? WHERE id = ? AND revision = ?`,
		expected+1, d.State, nullStr(d.TaskID), string(body), ms(d.UpdatedAt), d.ID, expected)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, gerr := s.GetDraft(d.ID); gerr != nil {
			return gerr
		}
		return ErrStale
	}
	d.Revision = expected + 1
	return nil
}

const draftCols = `id, revision, state, task_id, record_json, created_at, updated_at`

func scanDraft(row interface{ Scan(...any) error }) (Draft, error) {
	var d Draft
	var task sql.NullString
	var body string
	var created, updated int64
	if err := row.Scan(&d.ID, &d.Revision, &d.State, &task, &body, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return d, ErrNotFound
		}
		return d, err
	}
	d.TaskID = task.String
	d.CreatedAt, d.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	err := json.Unmarshal([]byte(body), &d.Body)
	return d, err
}

// GetDraft loads a draft.
func (s *Store) GetDraft(id string) (Draft, error) {
	return scanDraft(s.db.QueryRow(`SELECT `+draftCols+` FROM drafts WHERE id = ?`, id))
}

// ListDrafts lists drafts, most recently updated first.
func (s *Store) ListDrafts(limit int) ([]Draft, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+draftCols+` FROM drafts ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Draft{}
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ExpireDrafts marks drafts untouched since before cutoff as expired.
// Registered drafts are left alone. Expiring counts as a change, so the
// revision increases.
func (s *Store) ExpireDrafts(cutoff, now time.Time) (int64, error) {
	res, err := s.db.Exec(`UPDATE drafts SET state = 'expired', revision = revision + 1, updated_at = ?
		WHERE updated_at < ? AND state NOT IN ('registered', 'expired')`, ms(now), ms(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetSetting decodes a setting into v; ok is false if it is unset.
func (s *Store) GetSetting(key string, v any) (bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT value_json FROM settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), v)
}

// PutSettings saves related settings together.
func (s *Store) PutSettings(values map[string]any, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(settingUpsert, key, string(data), ms(now)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const settingUpsert = `INSERT INTO settings(key, value_json, updated_at) VALUES (?, ?, ?)
	ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`

// PutSetting stores a setting.
func (s *Store) PutSetting(key string, v any, now time.Time) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(settingUpsert, key, string(b), ms(now))
	return err
}
