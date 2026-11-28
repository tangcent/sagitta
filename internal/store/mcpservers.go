package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// MCPServerVersion is one stored, immutable version of a registered MCP
// server: how it is started and the tools it offered when approved.
type MCPServerVersion struct {
	Name       string          `json:"name"`
	Version    int             `json:"version"`
	Config     json.RawMessage `json:"config"`
	Hash       string          `json:"content_hash"`
	ApprovedBy string          `json:"approved_by"`
	CreatedAt  time.Time       `json:"created_at"`
	Removed    bool            `json:"removed,omitempty"`
}

// AddMCPServerVersion stores a server version, or returns the latest one
// when it has the same content (reused). Either way the server is no
// longer marked removed.
func (s *Store) AddMCPServerVersion(name string, cfg json.RawMessage, hash, approvedBy string, now time.Time) (version int, reused bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var latest int
	var latestHash sql.NullString
	err = tx.QueryRow(`SELECT version, content_hash FROM mcp_server_versions WHERE name = ? ORDER BY version DESC LIMIT 1`, name).Scan(&latest, &latestHash)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	if _, err := tx.Exec(`DELETE FROM mcp_servers_removed WHERE name = ?`, name); err != nil {
		return 0, false, err
	}
	if latest > 0 && latestHash.String == hash {
		return latest, true, tx.Commit()
	}
	version = latest + 1
	if _, err := tx.Exec(`INSERT INTO mcp_server_versions(name, version, config_json, content_hash, approved_by, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		name, version, string(cfg), hash, approvedBy, ms(now)); err != nil {
		return 0, false, err
	}
	return version, false, tx.Commit()
}

// RemoveMCPServer marks every version of a server removed. It reports
// false if no such server is registered or it is already removed.
func (s *Store) RemoveMCPServer(name string, now time.Time) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mcp_server_versions WHERE name = ? AND name NOT IN (SELECT name FROM mcp_servers_removed)`, name).Scan(&n); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	_, err := s.db.Exec(`INSERT INTO mcp_servers_removed(name, removed_at) VALUES (?, ?)`, name, ms(now))
	return err == nil, err
}

// ListMCPServerVersions returns every server version in creation order.
func (s *Store) ListMCPServerVersions() ([]MCPServerVersion, error) {
	rows, err := s.db.Query(`SELECT v.name, v.version, v.config_json, v.content_hash, v.approved_by, v.created_at, r.name IS NOT NULL
		FROM mcp_server_versions v LEFT JOIN mcp_servers_removed r ON r.name = v.name ORDER BY v.created_at, v.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPServerVersion
	for rows.Next() {
		var v MCPServerVersion
		var cfg string
		var created int64
		if err := rows.Scan(&v.Name, &v.Version, &cfg, &v.Hash, &v.ApprovedBy, &created, &v.Removed); err != nil {
			return nil, err
		}
		v.Config, v.CreatedAt = json.RawMessage(cfg), time.UnixMilli(created).UTC()
		out = append(out, v)
	}
	return out, rows.Err()
}
