package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// ToolVersion is one stored, immutable reusable tool version.
type ToolVersion struct {
	Name       string          `json:"name"`
	Version    int             `json:"version"`
	Definition json.RawMessage `json:"definition"`
	Hash       string          `json:"content_hash"`
	ApprovedBy string          `json:"approved_by"`
	CreatedAt  time.Time       `json:"created_at"`
}

// AddToolVersion stores a new version of a tool and returns its number.
// If the latest version has the same content hash, that version is
// returned instead and reused is true. With expect > 0 the stored version
// must be expect, otherwise ErrConflict (someone published in between).
func (s *Store) AddToolVersion(name string, def json.RawMessage, hash, approvedBy string, expect int, now time.Time) (version int, reused bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var latest int
	var latestHash sql.NullString
	err = tx.QueryRow(`SELECT version, content_hash FROM tool_versions WHERE name = ? ORDER BY version DESC LIMIT 1`, name).Scan(&latest, &latestHash)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	if latest > 0 && latestHash.String == hash {
		if expect > 0 && expect != latest {
			return 0, false, fmt.Errorf("%w: tool %s is now at version %d with the same content", ErrConflict, name, latest)
		}
		return latest, true, nil
	}
	version = latest + 1
	if expect > 0 && expect != version {
		return 0, false, fmt.Errorf("%w: tool %s gained version %d since this was reviewed; review again", ErrConflict, name, latest)
	}
	if _, err := tx.Exec(`INSERT INTO tool_versions(name, version, definition_json, content_hash, approved_by, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		name, version, string(def), hash, approvedBy, ms(now)); err != nil {
		return 0, false, err
	}
	return version, false, tx.Commit()
}

// ListToolVersions returns every tool version in creation order.
func (s *Store) ListToolVersions() ([]ToolVersion, error) {
	rows, err := s.db.Query(`SELECT name, version, definition_json, content_hash, approved_by, created_at FROM tool_versions ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ToolVersion
	for rows.Next() {
		var t ToolVersion
		var def string
		var created int64
		if err := rows.Scan(&t.Name, &t.Version, &def, &t.Hash, &t.ApprovedBy, &created); err != nil {
			return nil, err
		}
		t.Definition, t.CreatedAt = json.RawMessage(def), time.UnixMilli(created).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}
