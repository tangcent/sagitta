package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFrontMatter(t *testing.T) {
	m := FrontMatter([]byte("---\nname: pdf\ndescription: 'Read: and fill PDFs'\nmetadata:\n  nested: x\n---\nbody"))
	if m["name"] != "pdf" || m["description"] != "Read: and fill PDFs" || m["nested"] != "" {
		t.Fatalf("%v", m)
	}
	if m := FrontMatter([]byte("---\nname: pdf\n")); len(m) != 0 {
		t.Fatalf("unterminated block: %v", m)
	}
	if m := FrontMatter([]byte("# Title\nname: pdf\n")); len(m) != 0 {
		t.Fatalf("no block: %v", m)
	}
}

func TestBody(t *testing.T) {
	b, cut := Body([]byte("---\nname: x\n---\n\nline one\nline two\n"), 100)
	if b != "line one\nline two\n" || cut {
		t.Fatalf("%q %v", b, cut)
	}
	if b, cut := Body([]byte("line one\nline two\n"), 12); b != "line one\n" || !cut {
		t.Fatalf("cut: %q %v", b, cut)
	}
}

func TestCleanPath(t *testing.T) {
	for in, want := range map[string]string{"rules.json": "rules.json", "a/./b.md": "a/b.md", "a/../b.md": "b.md"} {
		if got, err := CleanPath(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "/etc/hosts", "..", "../x", "a/../../x", `a\b`, "."} {
		if _, err := CleanPath(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestRead(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "real")
	os.MkdirAll(filepath.Join(dir, "ref"), 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: A demo.\n---\nUse it.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "ref", "a.md"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(base, "outside.txt"), []byte("secret"), 0o644)
	os.Symlink(filepath.Join(base, "outside.txt"), filepath.Join(dir, "ref", "link.txt"))
	os.Symlink(dir, filepath.Join(base, "linked"))

	s, err := Read(filepath.Join(base, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "demo" || s.Description != "A demo." || s.Dir != filepath.Join(base, "linked") || len(s.Files) != 2 ||
		s.Files[0].Path != "SKILL.md" || s.Files[1].Path != "ref/a.md" || strings.Join(s.Skipped, ";") != "ref/link.txt: symbolic link" {
		t.Fatalf("%+v", s)
	}
	h := s.Hash()
	os.WriteFile(filepath.Join(dir, "ref", "a.md"), []byte("b"), 0o644)
	if s2, _ := Read(dir); s2.Hash() == h {
		t.Fatal("hash did not change with content")
	}

	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# no front matter\n"), 0o644)
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "no description") {
		t.Fatalf("no description: %v", err)
	}
	if _, err := Read(filepath.Join(base, "missing")); err == nil {
		t.Fatal("missing folder accepted")
	}
	big := filepath.Join(base, "big")
	os.MkdirAll(big, 0o755)
	os.WriteFile(filepath.Join(big, "SKILL.md"), []byte("---\ndescription: x\n---\n"), 0o644)
	os.WriteFile(filepath.Join(big, "huge.txt"), make([]byte, MaxFileBytes+1), 0o644)
	if _, err := Read(big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("huge file: %v", err)
	}
}
