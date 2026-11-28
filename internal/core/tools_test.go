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
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

func countTool(dir, body string) tools.Def {
	return tools.Def{
		Name:         "text.count_lines",
		Description:  "Count the non-empty lines of a text file.",
		Inputs:       map[string]workflow.Param{"path": {Type: workflow.TypeString, Required: true}},
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"lines":{"type":"number"}}}`),
		Source:       "function main(input) {\n  const n = sagitta.readFile(input.path).split(\"\\n\").filter(l => l !== \"\").length;\n  return {lines: " + body + "};\n}",
		Permissions:  coderun.Permissions{ReadPaths: []string{dir}},
	}
}

func countWorkflow(name, op, path string) workflow.Definition {
	return workflow.Definition{Name: name, Trigger: workflow.Trigger{Type: "cron", Schedule: "0 9 * * *", Timezone: "UTC"}, Steps: []workflow.Step{
		{ID: "count", Op: op, Input: map[string]json.RawMessage{"path": json.RawMessage(`"` + path + `"`)}},
		{ID: "log", Op: "result.log", Input: map[string]json.RawMessage{"label": json.RawMessage(`"lines"`), "value": json.RawMessage(`{"$ref":"count.lines"}`)}},
	}}
}

func agentDraft(t *testing.T, e *env, request, task string, def workflow.Definition, proposed ...tools.Def) core.DraftView {
	t.Helper()
	d, err := e.c.CreateDraft(context.Background(), request, task, core.PlanByAgent)
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.c.SubmitDraft(d.DraftID, d.Revision, def, "A summary.", proposed)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func runOnce(t *testing.T, e *env, task string) store.Run {
	t.Helper()
	r, err := e.c.RunNow(task)
	if err != nil {
		t.Fatal(err)
	}
	e.c.Wait()
	got, err := e.c.GetRun(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func loggedLines(t *testing.T, r store.Run) float64 {
	t.Helper()
	if r.Status != runner.StatusSucceeded || len(r.Outputs) != 1 {
		t.Fatalf("run %s: %s %s outputs %v", r.ID, r.Status, r.Error, r.Outputs)
	}
	return r.Outputs[0].(map[string]any)["value"].(float64)
}

// The stage 3 exit criterion: Sagitta creates a reusable tool from one
// workflow, another workflow reuses that version, and edits preserve
// existing version pins.
func TestReusableToolLifecycle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("tools run in the code runtime, which needs platform isolation")
	}
	e := newEnv(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	file := filepath.Join(dir, "notes.txt")
	os.WriteFile(file, []byte("a\nb\n\nc\n"), 0o600)

	// 1. A draft proposes the tool with the workflow that first uses it,
	// referring to it by bare name. Review shows both; nothing is
	// published before registration.
	d := agentDraft(t, e, "count lines in my notes daily", "", countWorkflow("notes", "text.count_lines", file), countTool(dir, "n"))
	if len(d.Tools) != 1 || d.Tools[0].Version != 1 || d.Tools[0].Existing || d.Definition.Steps[0].Op != "text.count_lines@1" {
		t.Fatalf("draft: tools %+v, step %q", d.Tools, d.Definition.Steps[0].Op)
	}
	if !strings.Contains(strings.Join(d.Review.Effects, "\n"), "read files in "+dir+" (through text.count_lines@1)") || d.Review.Steps[0].Kind != "tool" {
		t.Fatalf("workflow review: %+v", d.Review)
	}
	if ts, _ := e.c.ListTools(); len(ts) != 0 {
		t.Fatalf("published before registration: %+v", ts)
	}
	if res, err := e.c.TestDraft(context.Background(), d.DraftID); err != nil || res.Status != runner.StatusSucceeded {
		t.Fatalf("test run with a proposed tool: %+v %v", res, err)
	}
	_, regA, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := e.c.GetTool("text.count_lines")
	if err != nil || tool.Version != 1 || tool.ApprovedBy != "draft:"+d.DraftID {
		t.Fatalf("published tool: %+v %v", tool, err)
	}
	if got := loggedLines(t, runOnce(t, e, regA.Task.ID)); got != 3 {
		t.Fatalf("notes run counted %v", got)
	}
	// The tool's file read is kept with the step that called it.
	if r := runOnce(t, e, regA.Task.ID); len(r.Steps[0].Calls) != 1 || r.Steps[0].Calls[0].Kind != "read_file" {
		t.Fatalf("tool calls not recorded: %+v", r.Steps[0])
	}

	// 2. A later draft finds the tool in the brief's catalog and reuses
	// that version without proposing anything.
	d2, err := e.c.CreateDraft(context.Background(), "count lines in my notes weekly", "", core.PlanByAgent)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := e.c.Brief(d2.DraftID)
	found := false
	for _, op := range b.Input.Catalog {
		found = found || (op.Ref() == "text.count_lines@1" && op.Tool != nil && op.Description != "")
	}
	if !found {
		t.Fatal("the tool is not in the brief's catalog")
	}
	d2, err = e.c.SubmitDraft(d2.DraftID, d2.Revision, countWorkflow("weekly", "text.count_lines@1", file), "Weekly count.", nil)
	if err != nil || len(d2.Tools) != 0 {
		t.Fatalf("reuse: %+v %v", d2.Tools, err)
	}
	_, regB, err := e.c.RegisterDraft(d2.DraftID, d2.Revision)
	if err != nil {
		t.Fatal(err)
	}

	// 3. A new version is published. Existing workflows keep version 1.
	v2, created, err := e.c.CreateTool(countTool(dir, "n * 100"), "cli")
	if err != nil || !created || v2.Version != 2 {
		t.Fatalf("v2: %+v %v %v", v2, created, err)
	}
	if again, created, _ := e.c.CreateTool(countTool(dir, "n * 100"), "cli"); created || again.Version != 2 {
		t.Fatalf("identical content published again: %+v", again)
	}
	if got := loggedLines(t, runOnce(t, e, regB.Task.ID)); got != 3 {
		t.Fatalf("weekly run used the new version: %v", got)
	}

	// 4. A schedule-only edit of the first task keeps its pin and its
	// approval.
	edit := countWorkflow("notes", "text.count_lines@1", file)
	edit.Trigger.Schedule = "0 18 * * *"
	de := agentDraft(t, e, "run it in the evening instead", regA.Task.ID, edit)
	_, res, err := e.c.RegisterDraft(de.DraftID, de.Revision)
	if err != nil || res.Change != "schedule_only" {
		t.Fatalf("schedule edit: %+v %v", res, err)
	}
	view, _ := e.c.Get(regA.Task.ID)
	if view.Definition.Steps[0].Op != "text.count_lines@1" || loggedLines(t, runOnce(t, e, regA.Task.ID)) != 3 {
		t.Fatalf("edit lost the pin: %q", view.Definition.Steps[0].Op)
	}

	// 5. A new workflow naming the tool without a version gets the latest.
	norm, _, err := e.c.Review(countWorkflow("fresh", "text.count_lines", file))
	if err != nil || norm.Steps[0].Op != "text.count_lines@2" {
		t.Fatalf("unversioned reference: %q %v", norm.Steps[0].Op, err)
	}

	// 6. The catalog survives a restart.
	c2 := core.New(core.Config{Store: e.st, Ops: ops.Builtin()})
	specs, err := c2.Ops()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range specs {
		if s.Name == "text.count_lines" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("after restart, %d versions of the tool", n)
	}
}

func TestToolProposalProblems(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "x.txt")

	builtin := countTool(dir, "n")
	builtin.Name = "list.filter"
	if _, _, err := e.c.ReviewTool(builtin); err == nil || !strings.Contains(err.Error(), "invalid tool:") || !strings.Contains(err.Error(), "is a built-in operation") {
		t.Fatalf("builtin name: %v", err)
	}
	bad := countTool(dir, "n")
	bad.Name, bad.Description = "nogroup", ""
	_, _, err := e.c.ReviewTool(bad)
	if err == nil || !strings.Contains(err.Error(), "group.name") || !strings.Contains(err.Error(), "description is required") {
		t.Fatalf("name and description: %v", err)
	}
	writes := countTool(dir, "n")
	writes.Permissions.WriteHosts, writes.SafeToRepeat = []string{"hooks.example.com"}, true
	if _, _, err := e.c.ReviewTool(writes); err == nil || !strings.Contains(err.Error(), "safe_to_repeat") {
		t.Fatalf("safe_to_repeat on a writer: %v", err)
	}

	// Someone publishes the same tool name while a draft waits: the draft
	// cannot register a version it did not review.
	d := agentDraft(t, e, "count", "", countWorkflow("c", "text.count_lines", file), countTool(dir, "n"))
	if _, _, err := e.c.CreateTool(countTool(dir, "n + 1"), "cli"); err != nil {
		t.Fatal(err)
	}
	back, _, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if !isCode(err, core.CodeConflict) || back.State != store.DraftReadyForReview {
		t.Fatalf("stale tool proposal: %v, draft %s", err, back.State)
	}
	if ts, _ := e.c.ListTools(); len(ts) != 1 {
		t.Fatalf("the stale proposal was published: %d versions", len(ts))
	}
}
