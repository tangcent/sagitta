package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/skills"
)

func TestInstallSkillsDefault(t *testing.T) {
	home := t.TempDir()
	absent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("CLAUDE_CONFIG_DIR", absent)

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(home, ".agents", "skills", "sagitta", "SKILL.md"))
	if _, err := os.Stat(absent); !os.IsNotExist(err) {
		t.Fatalf("created %s without Claude Code: %v", absent, err)
	}
	if strings.Contains(out.String(), "Linked") || strings.Contains(out.String(), "Copied") {
		t.Fatalf("unexpected Claude Code action: %s", out.String())
	}
}

func TestInstallSkillsLinksClaude(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(filepath.Join(claude, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claude)

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(claude, "skills", "sagitta")
	checkSkillFile(t, filepath.Join(link, "SKILL.md"))
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is not a link: %v", link, info.Mode())
		}
	}

	// Installing again keeps the same layout.
	if err := installSkill(home, "", io.Discard); err != nil {
		t.Fatalf("second install: %v", err)
	}
	checkSkillFile(t, filepath.Join(link, "SKILL.md"))
}

func TestInstallSkillsReplacesEarlierCopy(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(t.TempDir(), ".claude")
	earlier := filepath.Join(claude, "skills", "sagitta")
	if err := os.MkdirAll(earlier, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "SKILL.md"), []byte(skills.Sagitta), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claude)

	if err := installSkill(home, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(earlier, "SKILL.md"))
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(earlier)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("the earlier copy was not replaced by a link: %v", info.Mode())
		}
	}
}

func TestInstallSkillsKeepsUserFiles(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(t.TempDir(), ".claude")
	earlier := filepath.Join(claude, "skills", "sagitta")
	if err := os.MkdirAll(earlier, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "SKILL.md"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlier, "notes.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claude)

	if err := installSkill(home, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(earlier, "SKILL.md"))
	if _, err := os.Stat(filepath.Join(earlier, "notes.md")); err != nil {
		t.Fatalf("a user file was removed: %v", err)
	}
}

func TestInstallSkillsExplicitDir(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "trae", "skills")

	if err := installSkill(home, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(dir, "sagitta", "SKILL.md"))
	if _, err := os.Stat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("an explicit --dir also wrote the shared folder: %v", err)
	}
}

func TestInstallSkillsFollowsSharedFolderLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a directory link needs Developer Mode")
	}
	home := t.TempDir()
	shared := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claude, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(claude, "skills")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(shared, "sagitta", "SKILL.md"))
	if !strings.Contains(out.String(), "reads the shared copy") {
		t.Fatalf("did not notice the shared folder link: %s", out.String())
	}
	info, err := os.Lstat(filepath.Join(shared, "sagitta"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("created a link inside the shared folder")
	}
}

func TestInstallSkillsClaudeOnPathWithoutConfigDir(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(home, ".claude", "skills", "sagitta", "SKILL.md"))
	if !strings.Contains(out.String(), "Claude Code") {
		t.Fatalf("did not report Claude Code: %s", out.String())
	}
}

func TestInstallSkillsLinksTRAE(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(t.TempDir(), "absent")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(home, ".agents", "skills", "sagitta")
	checkSkillFile(t, filepath.Join(shared, "SKILL.md"))

	// Both TRAE builds are detected from the home folder.
	if err := os.MkdirAll(filepath.Join(home, ".trae-cn"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".trae"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".trae-cn", ".trae"} {
		link := filepath.Join(home, name, "skills", "sagitta")
		checkSkillFile(t, filepath.Join(link, "SKILL.md"))
		if runtime.GOOS != "windows" {
			info, err := os.Lstat(link)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("%s is not a link: %v", link, info.Mode())
			}
		}
	}
	if !strings.Contains(out.String(), "TRAE") {
		t.Fatalf("did not report TRAE install: %s", out.String())
	}
}

func TestInstallSkillsCoversAllClients(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(t.TempDir(), ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("KIRO_HOME", "")

	roots := []struct {
		label string
		path  string
	}{
		{"Claude Code", claude},
		{"TRAE", filepath.Join(home, ".trae-cn")},
		{"TRAE", filepath.Join(home, ".trae")},
		{"WorkBuddy", filepath.Join(home, ".workbuddy")},
		{"Kiro", filepath.Join(home, ".kiro")},
		{"Devin Desktop", filepath.Join(home, ".config", "devin")},
		{"Windsurf", filepath.Join(home, ".codeium", "windsurf")},
		{"Antigravity CLI", filepath.Join(home, ".gemini", "antigravity-cli")},
	}
	for _, r := range roots {
		if err := os.MkdirAll(r.path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(home, ".agents", "skills", "sagitta", "SKILL.md"))
	for _, r := range roots {
		link := filepath.Join(r.path, "skills", "sagitta")
		checkSkillFile(t, filepath.Join(link, "SKILL.md"))
		if !strings.Contains(out.String(), r.label) {
			t.Fatalf("did not report %s: %s", r.label, out.String())
		}
	}

	// A second install is idempotent with links or copies in place.
	out.Reset()
	if err := installSkill(home, "", &out); err != nil {
		t.Fatalf("second install: %v", err)
	}
	for _, r := range roots {
		checkSkillFile(t, filepath.Join(r.path, "skills", "sagitta", "SKILL.md"))
	}
}

func TestInstallSkillsKiroHomeOverride(t *testing.T) {
	home := t.TempDir()
	kiro := filepath.Join(t.TempDir(), "kiro-home")
	if err := os.MkdirAll(kiro, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KIRO_HOME", kiro)

	var out strings.Builder
	if err := installSkill(home, "", &out); err != nil {
		t.Fatal(err)
	}
	checkSkillFile(t, filepath.Join(kiro, "skills", "sagitta", "SKILL.md"))
	if _, err := os.Stat(filepath.Join(home, ".kiro", "skills", "sagitta", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("also wrote to ~/.kiro despite KIRO_HOME: %v", err)
	}
}

func TestInstallMCPShowsTRAE(t *testing.T) {
	c := &installCmd{}
	var out strings.Builder
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := runInstall(globals{}, c, "install mcp")
	w.Close()
	os.Stdout = old
	if runErr != nil {
		t.Fatal(runErr)
	}
	if _, err := io.Copy(&out, r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	got := out.String()
	if !strings.Contains(got, "TRAE:") || !strings.Contains(got, "mcpServers") || !strings.Contains(got, `"mcp"`) {
		t.Fatalf("TRAE MCP configuration missing: %s", got)
	}
}

func checkSkillFile(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != skills.Sagitta {
		t.Fatalf("%s does not hold the Sagitta skill", path)
	}
}
