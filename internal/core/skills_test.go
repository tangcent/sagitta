package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/workflow"
)

const triageSkill = `---
name: triage
description: "How to label incoming review comments by urgency."
---
# Triage

Label a comment "urgent" when it contains one of the words in rules.json.
`

func writeSkill(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func triageWorkflow(skill string) workflow.Definition {
	src := `function main(input) {
  const rules = JSON.parse(sagitta.readSkillFile("` + skill + `", "rules.json"));
  return {urgent: rules.words.filter(w => input.text.includes(w))};
}`
	return workflow.Definition{Name: "triage-comments", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "label", Code: &workflow.CodeStep{Source: src,
			OutputSchema: json.RawMessage(`{"type":"object","properties":{"urgent":{"type":"array","items":{"type":"string"}}}}`),
			Permissions:  coderun.Permissions{Skills: []string{skill}}},
			Input: map[string]json.RawMessage{"text": json.RawMessage(`"please fix this blocker asap"`)}},
		{ID: "log", Op: "result.log", Input: map[string]json.RawMessage{"label": json.RawMessage(`"urgent"`), "value": json.RawMessage(`{"$ref":"label.urgent"}`)}},
	}}
}

// The installed skill loop: a skill folder is stored as a version, the
// planning brief shows it, a reviewed workflow pins it, and runs read the
// approved copy even after the folder changes or the skill is removed.
func TestSkillResourceLoop(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	e := newEnv(t)
	ctx := context.Background()
	skillDir := filepath.Join(t.TempDir(), "triage")
	writeSkill(t, skillDir, map[string]string{
		"SKILL.md":           triageSkill,
		"rules.json":         `{"words": ["blocker", "asap"]}`,
		"scripts/label.py":   "print('not run')\n",
		".git/HEAD":          "ref: main\n",
		"assets/logo.bin":    "\x00\x01\x02",
		"reference/notes.md": "More notes.\n",
	})

	// 1. Review stores nothing; adding stores version 1; adding the same
	// folder again keeps it.
	rv, err := e.c.ReviewSkill(skillDir, "")
	if err != nil || rv.Version != 1 || rv.Name != "triage" || rv.Files != 4 {
		t.Fatalf("review: %+v %v", rv, err)
	}
	if ss, _ := e.c.ListSkills(); len(ss) != 0 {
		t.Fatalf("review stored something: %+v", ss)
	}
	v1, err := e.c.AddSkill(skillDir, "", "cli")
	if err != nil || !v1.Created || v1.Ref() != "triage@1" || v1.Description != "How to label incoming review comments by urgency." {
		t.Fatalf("add: %+v %v", v1, err)
	}
	if skipped := strings.Join(v1.Skipped, ";"); !strings.Contains(skipped, ".git: hidden") || !strings.Contains(skipped, "assets/logo.bin: not UTF-8 text") {
		t.Fatalf("skipped: %v", v1.Skipped)
	}
	if again, err := e.c.AddSkill(skillDir, "", "cli"); err != nil || again.Created || again.Version != 1 {
		t.Fatalf("add again: %+v %v", again, err)
	}

	// 2. The brief carries the skill's instructions and files.
	d, err := e.c.CreateDraft(ctx, "label urgent review comments", "", core.PlanByAgent)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.c.Brief(d.DraftID)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Input.Skills) != 1 || b.Input.Skills[0].Ref != "triage@1" || !strings.HasPrefix(b.Input.Skills[0].Instructions, "# Triage") ||
		strings.Join(b.Input.Skills[0].Files, ",") != "SKILL.md,reference/notes.md,rules.json,scripts/label.py" {
		t.Fatalf("brief skills: %+v", b.Input.Skills)
	}
	if !strings.Contains(b.Guide, "sagitta.readSkillFile") {
		t.Fatal("guide does not explain readSkillFile")
	}

	// 3. Review shows what the code reads; the run reads the stored copy.
	d, err = e.c.SubmitDraft(d.DraftID, d.Revision, triageWorkflow("triage@1"), "Labels urgent comments.", nil)
	if err != nil {
		t.Fatal(err)
	}
	effects := strings.Join(d.Review.Effects, "\n")
	if strings.Join(d.Review.Skills, ",") != "triage@1" || d.Review.Steps[0].Effect != workflow.EffectRead ||
		!strings.Contains(effects, "label (read): read the files of skill triage@1, a copy of 4 files taken from "+skillDir) {
		t.Fatalf("review: %+v", d.Review)
	}
	_, reg, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		r := runOnce(t, e, reg.Task.ID)
		if out, _ := json.Marshal(r.Outputs); r.Status != runner.StatusSucceeded || !strings.Contains(string(out), `["blocker","asap"]`) {
			t.Fatalf("run: %s %s %s", r.Status, r.Error, out)
		}
	}

	// 4. The folder changes: adding it again makes version 2, and the task
	// keeps reading version 1.
	writeSkill(t, skillDir, map[string]string{"rules.json": `{"words": ["nit"]}`})
	v2, err := e.c.AddSkill(skillDir, "", "cli")
	if err != nil || !v2.Created || v2.Version != 2 {
		t.Fatalf("add changed: %+v %v", v2, err)
	}
	if old, err := e.c.SkillFile("triage", 1, "rules.json"); err != nil || !strings.Contains(old.Content, "blocker") {
		t.Fatalf("v1 file: %+v %v", old, err)
	}
	if avail, err := e.c.AvailableSkills(); err != nil || len(avail) != 0 {
		t.Fatalf("available with no skill folders: %+v %v", avail, err)
	}

	// 5. Removed: new workflows cannot pin it, the task still runs.
	if err := e.c.RemoveSkill("triage"); err != nil {
		t.Fatal(err)
	}
	if b, _ := e.c.Brief(d.DraftID); len(b.Input.Skills) != 0 {
		t.Fatalf("removed skill still in the brief: %+v", b.Input.Skills)
	}
	d2, err := e.c.CreateDraft(ctx, "label urgent comments again", "", core.PlanByAgent)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.c.SubmitDraft(d2.DraftID, d2.Revision, triageWorkflow("triage@2"), "Labels urgent comments.", nil)
	if err == nil || !strings.Contains(err.Error(), "skill triage was removed") {
		t.Fatalf("submit with removed skill: %v", err)
	}
	if _, err := e.c.SubmitDraft(d2.DraftID, d2.Revision, triageWorkflow("other@1"), "Labels.", nil); err == nil || !strings.Contains(err.Error(), `unknown skill "other@1"`) {
		t.Fatalf("submit with unknown skill: %v", err)
	}
	if runtime.GOOS == "darwin" {
		r := runOnce(t, e, reg.Task.ID)
		if out, _ := json.Marshal(r.Outputs); r.Status != runner.StatusSucceeded || !strings.Contains(string(out), `["blocker","asap"]`) {
			t.Fatalf("run after remove: %s %s %s", r.Status, r.Error, out)
		}
	}
	if err := e.c.RemoveSkill("triage"); !isCode(err, core.CodeNotFound) {
		t.Fatalf("remove twice: %v", err)
	}
}

// Code reads only the skills its step lists, and only stored paths.
func TestSkillFileDenied(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("code steps need platform isolation")
	}
	e := newEnv(t)
	dir := filepath.Join(t.TempDir(), "triage")
	writeSkill(t, dir, map[string]string{"SKILL.md": triageSkill, "rules.json": `{"words": []}`})
	if _, err := e.c.AddSkill(dir, "", "cli"); err != nil {
		t.Fatal(err)
	}
	src := `function main(input) {
  const out = [];
  for (const [s, p] of [["triage@1", "../../etc/hosts"], ["triage@1", "missing.txt"], ["triage@2", "rules.json"]]) {
    try { sagitta.readSkillFile(s, p); out.push("read"); } catch (e) { out.push(String(e)); }
  }
  return {errors: out};
}`
	def := workflow.Definition{Name: "probe", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "probe", Code: &workflow.CodeStep{Source: src,
			OutputSchema: json.RawMessage(`{"type":"object","properties":{"errors":{"type":"array"}}}`),
			Permissions:  coderun.Permissions{Skills: []string{"triage@1"}}}},
		{ID: "log", Op: "result.log", Input: map[string]json.RawMessage{"label": json.RawMessage(`"errors"`), "value": json.RawMessage(`{"$ref":"probe.errors"}`)}},
	}}
	d := agentDraft(t, e, "probe", "", def)
	_, reg, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	r := runOnce(t, e, reg.Task.ID)
	out, _ := json.Marshal(r.Outputs)
	for _, want := range []string{"leaves the skill folder", `has no file \"missing.txt\"`, "skill triage@2 is not in this step's permissions"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("run %s: outputs lack %q: %s", r.Status, want, out)
		}
	}
	if s := r.Steps[0]; len(s.Calls) != 3 || !s.Calls[2].Denied || s.Calls[2].Target != "triage@2:rules.json" {
		t.Fatalf("calls: %+v", s.Calls)
	}
}

// Skills installed for agent clients are listed with what is stored.
func TestAvailableSkills(t *testing.T) {
	agents := t.TempDir()
	e := newEnv(t)
	e.c = core.New(core.Config{Store: e.st, Ops: ops.Builtin(), Now: e.clock.Now, SkillDirs: []string{filepath.Join(agents, "claude"), filepath.Join(agents, "codex")}})
	triage := filepath.Join(agents, "claude", "triage")
	writeSkill(t, triage, map[string]string{"SKILL.md": triageSkill, "rules.json": "{}"})
	writeSkill(t, filepath.Join(agents, "claude", "Bad Name"), map[string]string{"SKILL.md": "---\ndescription: x\n---\n"})
	writeSkill(t, filepath.Join(agents, "codex", "nodesc"), map[string]string{"SKILL.md": "# no front matter\n"})
	if err := os.Symlink(triage, filepath.Join(agents, "codex", "triage")); err != nil {
		t.Fatal(err)
	}
	list := func() map[string]core.AvailableSkill {
		t.Helper()
		as, err := e.c.AvailableSkills()
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]core.AvailableSkill{}
		for _, a := range as {
			m[a.Name] = a
		}
		if len(as) != 3 || len(m) != 3 {
			t.Fatalf("available: %+v", as)
		}
		return m
	}
	m := list()
	if a := m["triage"]; a.Stored != "" || a.Add != "sagitta skill add "+triage {
		t.Fatalf("triage before add: %+v", a)
	}
	if !strings.Contains(m["Bad Name"].Problem, "--name") || m["nodesc"].Problem == "" || m["nodesc"].Add != "" {
		t.Fatalf("problems: %+v", m)
	}
	if _, err := e.c.AddSkill(triage, "", "cli"); err != nil {
		t.Fatal(err)
	}
	if a := list()["triage"]; a.Stored != "triage@1" || a.Changed || a.Add != "" {
		t.Fatalf("triage after add: %+v", a)
	}
	writeSkill(t, triage, map[string]string{"rules.json": `{"x": 1}`})
	if a := list()["triage"]; !a.Changed || a.Add == "" {
		t.Fatalf("triage after change: %+v", a)
	}
	if _, err := e.c.AddSkill(filepath.Join(agents, "claude", "Bad Name"), "", "cli"); !isCode(err, core.CodeInvalid) {
		t.Fatalf("bad name: %v", err)
	}
	if v, err := e.c.AddSkill(filepath.Join(agents, "claude", "Bad Name"), "bad-name", "cli"); err != nil || v.Ref() != "bad-name@1" {
		t.Fatalf("with --name: %+v %v", v, err)
	}
}
