package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/workflow"
)

// The test binary is also the code worker.
func TestMain(m *testing.M) {
	if coderun.IsWorker() {
		if err := coderun.Worker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func codeWorkflow(t *testing.T, source string, perms coderun.Permissions, schemaJSON string) workflow.Definition {
	t.Helper()
	d := workflow.Definition{Name: "code", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "pull", Code: &workflow.CodeStep{Source: source, Permissions: perms, OutputSchema: json.RawMessage(schemaJSON)},
			Input: map[string]json.RawMessage{"base": json.RawMessage(`"` + "x" + `"`)}},
		{ID: "log", Op: "result.log", When: &workflow.Condition{Ref: "pull.fresh", Is: "nonempty"},
			Input: map[string]json.RawMessage{"label": json.RawMessage(`"new"`), "value": json.RawMessage(`{"$ref":"pull.fresh"}`)}},
	}}
	norm, err := workflow.Validate(d, ops.Builtin())
	if err != nil {
		t.Fatal(err)
	}
	return norm
}

const freshSchema = `{"type":"object","required":["fresh"],"properties":{"fresh":{"type":"array"}}}`

// A code step fetches from its declared host, uses registered operations
// that share the run's state and results, and is skipped work-free when
// nothing is new. A denied call it catches is still recorded.
func TestCodeStepRuns(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("code steps need platform isolation")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"id":"p1","title":"one"},{"id":"p2","title":"two"}]`))
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	src := `function main(input) {
  const items = JSON.parse(sagitta.fetch("` + srv.URL + `/pulls").body);
  try { sagitta.fetch("` + srv.URL + `/pulls", {method: "POST", body: "{}"}); } catch (e) { console.log("expected:", e.message); }
  const fresh = sagitta.op("state.filter_unseen@1", {items: items, key: "id", set: "pulls"}).items;
  sagitta.op("state.mark_seen@1", {items: fresh, key: "id", set: "pulls"});
  return {fresh: fresh};
}`
	def := codeWorkflow(t, src, coderun.Permissions{Hosts: []string{host}, Ops: []string{"state.filter_unseen@1", "state.mark_seen@1"}}, freshSchema)
	r := &runner.Runner{Ops: ops.Builtin(), Code: coderun.Config{HTTPClient: srv.Client()}}

	res := r.Run(context.Background(), def, nil)
	if res.Status != runner.StatusSucceeded || len(res.Outputs) != 1 || res.ModelCalls != 0 {
		t.Fatalf("first run: %+v", res)
	}
	pull := step(res, "pull")
	if pull.Uses != "code" || pull.Effect != workflow.EffectState || len(pull.Calls) != 4 || !pull.Calls[1].Denied || !strings.Contains(pull.Calls[1].Error, "read-only") {
		t.Fatalf("code step record: %+v", pull)
	}
	if len(pull.Logs) != 1 || !strings.HasPrefix(pull.Logs[0], "expected: permission denied") {
		t.Fatalf("logs: %q", pull.Logs)
	}
	// State written through operations is committed with the run.
	res2 := r.Run(context.Background(), def, res.State)
	if res2.Status != runner.StatusSucceeded || len(res2.Outputs) != 0 || step(res2, "log").Status != runner.StatusSkipped {
		t.Fatalf("second run: %+v", res2)
	}
}

func TestCodeStepFailures(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("code steps need platform isolation")
	}
	r := &runner.Runner{Ops: ops.Builtin()}
	for name, c := range map[string]struct {
		src, want string
		perms     coderun.Permissions
	}{
		"uncaught denial": {`function main() { sagitta.readFile("/etc/hosts"); return {fresh: []}; }`, "permission denied: path /etc/hosts", coderun.Permissions{}},
		"wrong output":    {`function main() { return {fresh: "no"}; }`, "does not match output_schema", coderun.Permissions{}},
		"undeclared op":   {`function main() { sagitta.op("result.log@1", {label: "x", value: 1}); return {fresh: []}; }`, "permission denied: operation result.log@1", coderun.Permissions{}},
	} {
		t.Run(name, func(t *testing.T) {
			def := codeWorkflow(t, c.src, c.perms, freshSchema)
			res := r.Run(context.Background(), def, map[string]any{"keep": true})
			if res.Status != runner.StatusFailed || !strings.Contains(res.Error, c.want) || res.State != nil || len(res.Outputs) != 0 {
				t.Fatalf("got status %s error %q state %v outputs %v", res.Status, res.Error, res.State, res.Outputs)
			}
			if name != "wrong output" && len(step(res, "pull").Denials()) != 1 {
				t.Fatalf("denial not recorded: %+v", step(res, "pull").Calls)
			}
		})
	}
}
