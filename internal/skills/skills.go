// Package skills reads installed agent skills (a folder with a SKILL.md
// and its companion files) into snapshots that Sagitta stores as
// versions.
//
// A workflow never reads a skill folder directly. Adding a skill copies
// its text files into the store as a new immutable version, and code steps
// read that copy through the skills they pin, so a skill that changes on
// disk cannot change what an approved workflow runs.
package skills

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Limits on what one skill version may hold.
const (
	MaxFiles      = 500
	MaxFileBytes  = 1 << 20
	MaxTotalBytes = 8 << 20
	// MaxBriefBytes bounds how much of SKILL.md a planning brief quotes.
	MaxBriefBytes = 8 << 10
)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// CheckName reports whether name can name a skill.
func CheckName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("skill name %q must be lowercase letters, digits, '-' and '_' (at most 64)", name)
	}
	return nil
}

// File is one stored file of a skill, by its slash-separated path inside
// the skill folder.
type File struct {
	Path    string `json:"path"`
	Content []byte `json:"-"`
	Size    int    `json:"size"`
}

// Snapshot is a skill folder as read at one time.
type Snapshot struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Dir is the absolute folder the files were read from.
	Dir   string `json:"dir"`
	Files []File `json:"files"`
	// Skipped lists what was not stored and why: hidden entries,
	// symbolic links and files that are not UTF-8 text.
	Skipped []string `json:"skipped,omitempty"`
}

// Hash identifies the stored content: every file's path and bytes. The
// name, description and folder are not part of it.
func (s Snapshot) Hash() string {
	h := sha256.New()
	for _, f := range s.Files {
		fmt.Fprintf(h, "%d:%s\n%d:", len(f.Path), f.Path, len(f.Content))
		h.Write(f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// File returns the stored file at p.
func (s Snapshot) File(p string) (File, bool) {
	for _, f := range s.Files {
		if f.Path == p {
			return f, true
		}
	}
	return File{}, false
}

// Read reads the skill in dir. SKILL.md must exist and start with a
// front matter block naming the skill and describing it.
func Read(dir string) (Snapshot, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Snapshot{}, err
	}
	abs = filepath.Clean(abs)
	st, err := os.Stat(abs)
	if err != nil {
		return Snapshot{}, err
	}
	if !st.IsDir() {
		return Snapshot{}, fmt.Errorf("%s is not a folder", abs)
	}
	main, err := os.ReadFile(filepath.Join(abs, "SKILL.md"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("%s has no SKILL.md: %w", abs, err)
	}
	meta := FrontMatter(main)
	s := Snapshot{Name: meta["name"], Description: meta["description"], Dir: abs}
	if s.Description == "" {
		return Snapshot{}, fmt.Errorf("%s/SKILL.md has no description in its front matter", abs)
	}
	// The folder itself may be a link (agents often link installed
	// skills); links inside it are skipped.
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Snapshot{}, err
	}
	total := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(d.Name(), ".") {
			s.Skipped = append(s.Skipped, rel+": hidden")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			s.Skipped = append(s.Skipped, rel+": symbolic link")
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			s.Skipped = append(s.Skipped, rel+": not a regular file")
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxFileBytes {
			return fmt.Errorf("%s is larger than %d bytes", rel, MaxFileBytes)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			s.Skipped = append(s.Skipped, rel+": not UTF-8 text")
			return nil
		}
		if len(s.Files) == MaxFiles {
			return fmt.Errorf("the skill has more than %d files", MaxFiles)
		}
		if total += len(b); total > MaxTotalBytes {
			return fmt.Errorf("the skill's files are larger than %d bytes in all", MaxTotalBytes)
		}
		s.Files = append(s.Files, File{Path: rel, Content: b, Size: len(b)})
		return nil
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("reading %s: %w", abs, err)
	}
	sort.Slice(s.Files, func(a, b int) bool { return s.Files[a].Path < s.Files[b].Path })
	return s, nil
}

// FrontMatter returns the "key: value" lines of a leading "---" block.
// Values may be quoted; nested YAML is ignored.
func FrontMatter(b []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), MaxFileBytes)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return out
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			return out
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return map[string]string{}
}

// Body returns SKILL.md without its front matter, cut to at most max
// bytes on a line boundary. cut reports whether anything was left out.
func Body(b []byte, max int) (body string, cut bool) {
	s := string(b)
	if strings.HasPrefix(s, "---") {
		if i := strings.Index(s[3:], "\n---"); i >= 0 {
			s = s[3+i+4:]
		}
	}
	s = strings.TrimLeft(s, "\r\n")
	if len(s) <= max {
		return s, false
	}
	s = s[:max]
	if i := strings.LastIndexByte(s, '\n'); i > 0 {
		s = s[:i+1]
	}
	return strings.ToValidUTF8(s, ""), true
}

// CleanPath checks a path a code step asks for inside a skill and returns
// it in stored form.
func CleanPath(p string) (string, error) {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return "", errors.New("a skill file path is relative to the skill folder, with '/' separators")
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("skill file path %q leaves the skill folder", p)
	}
	return c, nil
}

// Found is a skill folder found in an agent's skills folder.
type Found struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Dir         string `json:"dir"`
	// Problem is set when the folder cannot be added as it is.
	Problem string `json:"problem,omitempty"`
}

// DefaultDirs are the skills folders of the agent clients Sagitta knows.
func DefaultDirs(home string) []string {
	return []string{
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".agents", "skills"),
	}
}

// Discover lists the skill folders directly inside each of dirs. It reads
// only each SKILL.md's front matter. A folder reached twice through links
// is listed once.
func Discover(dirs []string) []Found {
	var out []Found
	seen := map[string]bool{}
	for _, root := range dirs {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(root, e.Name())
			real, err := filepath.EvalSymlinks(dir)
			if err != nil || seen[real] {
				continue
			}
			if st, err := os.Stat(real); err != nil || !st.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(real, "SKILL.md"))
			if err != nil {
				continue
			}
			seen[real] = true
			meta := FrontMatter(b)
			f := Found{Name: meta["name"], Description: meta["description"], Dir: dir}
			if f.Name == "" {
				f.Name = e.Name()
			}
			if err := CheckName(f.Name); err != nil {
				f.Problem = err.Error() + "; add it with --name"
			} else if f.Description == "" {
				f.Problem = "SKILL.md has no description in its front matter"
			}
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}
