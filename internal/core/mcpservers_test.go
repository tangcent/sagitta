package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func trackerWorkflow(name, project string) workflow.Definition {
	return workflow.Definition{Name: name, Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "list", Op: "mcp.tracker.list_issues", Input: map[string]json.RawMessage{"project": raw(`"` + project + `"`)}},
		{ID: "log_count", Op: "result.log", Input: map[string]json.RawMessage{"label": raw(`"count"`), "value": raw(`{"$ref":"list.count"}`)}},
		{ID: "open", Op: "mcp.tracker.create_issue", Input: map[string]json.RawMessage{"project": raw(`"` + project + `"`), "title": raw(`"From Sagitta"`)}},
		{ID: "log_open", Op: "result.log", Input: map[string]json.RawMessage{"label": raw(`"opened"`), "value": raw(`{"$ref":"open.result"}`)}},
		{ID: "env", Op: "mcp.tracker.show_env"},
		{ID: "log_env", Op: "result.log", Input: map[string]json.RawMessage{"label": raw(`"env"`), "value": raw(`{"$ref":"env.text"}`)}},
	}}
}

// Outbound MCP tools: a registered server's tools join the catalog as
// pinned operations, review says what they may do, runs call them with
// only the declared environment, and a server that changes a tool, fails
// a call or is removed stops the run with the reason.
func TestMCPServerTools(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	exe, _ := os.Executable()
	fake := t.TempDir()
	t.Setenv("FAKE_SECRET_VAL", "tok-123")
	t.Setenv("SAGITTA_UNRELATED_SECRET", "do-not-pass")
	cfg := core.MCPServerConfig{Name: "tracker", Command: exe, Args: []string{testutil.FakeMCPArg, fake}, Env: map[string]string{"FAKE_TOKEN": "env:FAKE_SECRET_VAL"}}

	// 1. Review lists the tools without registering anything.
	rv, err := e.c.ReviewMCPServer(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	effects := map[string]workflow.Effect{}
	for _, s := range rv.Tools {
		effects[s.Name] = s.Effect
	}
	if rv.Version != 1 || effects["mcp.tracker.list_issues"] != workflow.EffectRead || effects["mcp.tracker.create_issue"] != workflow.EffectWrite || len(rv.Tools) != 3 {
		t.Fatalf("review: %+v", rv)
	}
	if ss, _ := e.c.ListMCPServers(); len(ss) != 0 {
		t.Fatal("review registered the server")
	}
	bad := cfg
	bad.Env = map[string]string{"FAKE_TOKEN": "tok-123"}
	if _, err := e.c.ReviewMCPServer(ctx, bad); !isCode(err, core.CodeInvalid) || !strings.Contains(err.Error(), "credential reference") {
		t.Fatalf("a credential value instead of a reference: %v", err)
	}
	missing := cfg
	missing.Command = "no-such-mcp-server-command"
	if _, err := e.c.ReviewMCPServer(ctx, missing); !isCode(err, core.CodeInvalid) {
		t.Fatalf("missing command: %v", err)
	}

	// 2. Adding registers version 1; adding the same again reuses it.
	sv, err := e.c.AddMCPServer(ctx, cfg, "cli")
	if err != nil || sv.Version != 1 || !sv.Created {
		t.Fatalf("add: %+v %v", sv, err)
	}
	if again, _ := e.c.AddMCPServer(ctx, cfg, "cli"); again.Version != 1 || again.Created {
		t.Fatalf("add again: %+v", again)
	}

	// 3. Review of a workflow shows the server, its command and its claims.
	norm, review, err := e.c.Review(trackerWorkflow("issues", "web"))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(review.Effects, "\n")
	if norm.Steps[0].Op != "mcp.tracker.list_issues@1" || review.Steps[0].Kind != "mcp" || review.Steps[0].Effect != workflow.EffectWrite ||
		!strings.Contains(all, `open (write): starts MCP server tracker v1 (`+exe+` fake-mcp `) ||
		!strings.Contains(all, `outside the code sandbox, and calls its tool "create-issue"; the server marks it destructive`) ||
		!strings.Contains(all, `calls its tool "list_issues"; the server marks it read-only`) {
		t.Fatalf("review:\n%s", all)
	}

	// 4. A run calls the tools. The server sees the declared variable and
	// basic ones, not the rest of the service's environment.
	reg, err := e.c.Create(trackerWorkflow("issues", "web"), "cli")
	if err != nil {
		t.Fatal(err)
	}
	r := runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusSucceeded || len(r.Outputs) != 3 || r.Steps[0].Effect != workflow.EffectWrite {
		t.Fatalf("run: %s %s %v", r.Status, r.Error, r.Outputs)
	}
	value := func(i int) any { return r.Outputs[i].(map[string]any)["value"] }
	if value(0) != 2.0 || value(1).(map[string]any)["id"] != "I-3" {
		t.Fatalf("outputs: %v", r.Outputs)
	}
	envText := value(2).(string)
	if !strings.Contains(envText, "FAKE_TOKEN") || !strings.Contains(envText, "token=tok-123") || strings.Contains(envText, "SAGITTA_UNRELATED_SECRET") || !strings.Contains(envText, "PATH") {
		t.Fatalf("server environment: %s", envText)
	}
	calls := testutil.FakeMCPCalls(fake)
	if len(calls) != 3 || calls[1]["tool"] != "create-issue" || calls[1]["arguments"].(map[string]any)["title"] != "From Sagitta" {
		t.Fatalf("calls: %v", calls)
	}

	// 5. The server changes a tool: the pinned task stops before calling
	// anything, and refreshing adds a version without moving the pin.
	os.WriteFile(filepath.Join(fake, "variant"), []byte("changed"), 0o600)
	r = runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusFailed || !strings.Contains(r.Error, `changed tool "list_issues" since version 1 was approved`) || len(testutil.FakeMCPCalls(fake)) != 3 {
		t.Fatalf("changed tool: %s %q", r.Status, r.Error)
	}
	v2, err := e.c.RefreshMCPServer(ctx, "tracker", "cli")
	if err != nil || v2.Version != 2 || !v2.Created {
		t.Fatalf("refresh: %+v %v", v2, err)
	}
	if r = runOnce(t, e, reg.Task.ID); r.Status != runner.StatusFailed {
		t.Fatal("the pinned task moved to the new server version")
	}
	if norm, _, _ := e.c.Review(trackerWorkflow("fresh", "web")); norm.Steps[0].Op != "mcp.tracker.list_issues@2" {
		t.Fatalf("new workflows get %s", norm.Steps[0].Op)
	}

	// 6. A tool error fails the run with the server's message.
	bad2, err := e.c.Create(trackerWorkflow("broken", "broken"), "cli")
	if err != nil {
		t.Fatal(err)
	}
	if r = runOnce(t, e, bad2.Task.ID); r.Status != runner.StatusFailed || !strings.Contains(r.Error, "reported an error: project broken does not exist") {
		t.Fatalf("tool error: %s %q", r.Status, r.Error)
	}

	// 7. The brief's catalog shows the tools to planners.
	d, _ := e.c.CreateDraft(ctx, "list my issues", "", core.PlanByAgent)
	b, _ := e.c.Brief(d.DraftID)
	found := false
	for _, op := range b.Input.Catalog {
		found = found || (op.Ref() == "mcp.tracker.list_issues@2" && op.MCP != nil && op.MCP.ReadOnlyHint && op.MCP.Command == "")
	}
	if !found {
		t.Fatal("the brief should show MCP tool metadata without launch details")
	}

	// 8. Removed: runs fail with the reason; new workflows are refused.
	if err := e.c.RemoveMCPServer("tracker"); err != nil {
		t.Fatal(err)
	}
	brief, err := e.c.Brief(d.DraftID)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range brief.Input.Catalog {
		if op.MCP != nil && op.MCP.Server == "tracker" {
			t.Fatalf("revoked operation remains discoverable: %s", op.Ref())
		}
	}
	if r = runOnce(t, e, bad2.Task.ID); r.Status != runner.StatusFailed || !strings.Contains(r.Error, "MCP server tracker was removed") {
		t.Fatalf("run after removal: %q", r.Error)
	}
	if _, _, err := e.c.Review(trackerWorkflow("after", "web")); err == nil || !strings.Contains(err.Error(), "which was removed") {
		t.Fatalf("review after removal: %v", err)
	}
	if err := e.c.RemoveMCPServer("tracker"); !isCode(err, core.CodeNotFound) {
		t.Fatalf("remove twice: %v", err)
	}
}
