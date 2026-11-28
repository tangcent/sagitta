package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// SkillVersion is one stored, immutable copy of an installed skill.
type SkillVersion struct {
	Name        string    `json:"name"`
	Version     int       `json:"version"`
	Description string    `json:"description"`
	SourceDir   string    `json:"source_dir"`
	Skipped     []string  `json:"skipped,omitempty"`
	Hash        string    `json:"content_hash"`
	ApprovedBy  string    `json:"approved_by"`
	CreatedAt   time.Time `json:"created_at"`
	Removed     bool      `json:"removed,omitempty"`
	// Files maps each stored path to its size; ReadSkillFile returns the
	// content.
	Files map[string]int `json:"files"`
}

// SkillFileContent is one file to store with a skill version.
type SkillFileContent struct {
	Path    string
	Content []byte
}

// AddSkillVersion stores a skill version with its files, or returns the
// latest version when it has the same content (reused). Either way the
// skill is no longer marked removed.
func (s *Store) AddSkillVersion(v SkillVersion, files []SkillFileContent, now time.Time) (version int, reused bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var latest int
	var latestHash sql.NullString
	err = tx.QueryRow(`SELECT version, content_hash FROM skill_versions WHERE name = ? ORDER BY version DESC LIMIT 1`, v.Name).Scan(&latest, &latestHash)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	if _, err := tx.Exec(`DELETE FROM skills_removed WHERE name = ?`, v.Name); err != nil {
		return 0, false, err
	}
	if latest > 0 && latestHash.String == v.Hash {
		return latest, true, tx.Commit()
	}
	version = latest + 1
	skipped, _ := json.Marshal(append([]string{}, v.Skipped...))
	if _, err := tx.Exec(`INSERT INTO skill_versions(name, version, description, source_dir, skipped_json, content_hash, approved_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		v.Name, version, v.Description, v.SourceDir, string(skipped), v.Hash, v.ApprovedBy, ms(now)); err != nil {
		return 0, false, err
	}
	for _, f := range files {
		if _, err := tx.Exec(`INSERT INTO skill_files(name, version, path, content) VALUES (?, ?, ?, ?)`, v.Name, version, f.Path, f.Content); err != nil {
			return 0, false, err
		}
	}
	return version, false, tx.Commit()
}

// RemoveSkill marks every version of a skill removed. It reports false if
// no such skill is registered or it is already removed.
func (s *Store) RemoveSkill(name string, now time.Time) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM skill_versions WHERE name = ? AND name NOT IN (SELECT name FROM skills_removed)`, name).Scan(&n); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	_, err := s.db.Exec(`INSERT INTO skills_removed(name, removed_at) VALUES (?, ?)`, name, ms(now))
	return err == nil, err
}

// ListSkillVersions returns every skill version in creation order, with
// file sizes but not contents.
func (s *Store) ListSkillVersions() ([]SkillVersion, error) {
	rows, err := s.db.Query(`SELECT v.name, v.version, v.description, v.source_dir, v.skipped_json, v.content_hash, v.approved_by, v.created_at, r.name IS NOT NULL
		FROM skill_versions v LEFT JOIN skills_removed r ON r.name = v.name ORDER BY v.created_at, v.rowid`)
	if err != nil {
		return nil, err
	}
	var out []SkillVersion
	for rows.Next() {
		var v SkillVersion
		var skipped string
		var created int64
		if err := rows.Scan(&v.Name, &v.Version, &v.Description, &v.SourceDir, &skipped, &v.Hash, &v.ApprovedBy, &created, &v.Removed); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(skipped), &v.Skipped)
		v.CreatedAt, v.Files = time.UnixMilli(created).UTC(), map[string]int{}
		out = append(out, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	frows, err := s.db.Query(`SELECT name, version, path, length(content) FROM skill_files`)
	if err != nil {
		return nil, err
	}
	defer frows.Close()
	idx := map[string]int{}
	for i, v := range out {
		idx[fmt.Sprint(v.Name, "@", v.Version)] = i
	}
	for frows.Next() {
		var name, p string
		var ver, size int
		if err := frows.Scan(&name, &ver, &p, &size); err != nil {
			return nil, err
		}
		if i, ok := idx[fmt.Sprint(name, "@", ver)]; ok {
			out[i].Files[p] = size
		}
	}
	return out, frows.Err()
}

// ReadSkillFile returns one stored file; ok is false if there is none.
func (s *Store) ReadSkillFile(name string, version int, path string) (content []byte, ok bool, err error) {
	err = s.db.QueryRow(`SELECT content FROM skill_files WHERE name = ? AND version = ? AND path = ?`, name, version, path).Scan(&content)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	return content, err == nil, err
}
