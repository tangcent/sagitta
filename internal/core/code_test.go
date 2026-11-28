package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

// The test binary is also the code worker.
func TestMain(m *testing.M) {
	testutil.RunFakeMCPIfAsked()
	if coderun.IsWorker() {
		if err := coderun.Worker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// An agent-planned draft with a code step: the review shows the code and
// what it may reach, and the run history keeps every host call.
func TestCodeStepThroughDraft(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("code steps need platform isolation")
	}
	e := newEnv(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	data := filepath.Join(dir, "count.txt")
	os.WriteFile(data, []byte("a\nb\nc\n"), 0o600)
	src := `function main(input) {
  const lines = sagitta.readFile(input.path).trim().split("\n");
  try { sagitta.readFile("/etc/hosts"); } catch (e) {}
  return {lines: lines.length};
}`
	def := workflow.Definition{Name: "count-lines", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "count", Code: &workflow.CodeStep{Source: src, OutputSchema: json.RawMessage(`{"type":"object","properties":{"lines":{"type":"number"}}}`),
			Permissions: coderun.Permissions{ReadPaths: []string{data}}},
			Input: map[string]json.RawMessage{"path": json.RawMessage(`"` + data + `"`)}},
		{ID: "log", Op: "result.log", Input: map[string]json.RawMessage{"label": json.RawMessage(`"lines"`), "value": json.RawMessage(`{"$ref":"count.lines"}`)}},
	}}
	d, err := e.c.CreateDraft(ctx, "count the lines in my file", "", "agent")
	if err != nil {
		t.Fatal(err)
	}
	d, err = e.c.SubmitDraft(d.DraftID, d.Revision, def, "Counts the lines in count.txt and logs the number.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Review.Code) != 1 || d.Review.Steps[0].Effect != workflow.EffectRead || !strings.Contains(strings.Join(d.Review.Effects, "\n"), "read files in "+data) {
		t.Fatalf("review: %+v", d.Review)
	}
	_, reg, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.c.RunNow(reg.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.c.Wait()
	got, err := e.c.GetRun(run.ID)
	if err != nil || got.Status != runner.StatusSucceeded {
		t.Fatalf("run: %+v %v", got, err)
	}
	s := got.Steps[0]
	if len(s.Calls) != 2 || s.Calls[0].Denied || !s.Calls[1].Denied || s.Calls[1].Target != "/etc/hosts" {
		t.Fatalf("stored calls: %+v", s.Calls)
	}
	if b, _ := json.Marshal(got.Outputs); !strings.Contains(string(b), `"value":3`) {
		t.Fatalf("outputs: %s", b)
	}
}
