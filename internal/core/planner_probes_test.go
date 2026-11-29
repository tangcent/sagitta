package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/testutil"
)

func TestPlannerDiscoversAndProbesSkillAndMCP(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	skillDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: triage\ndescription: Triage incoming issues.\n---\nSelect a registered issue reader.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.AddSkill(skillDir, "", "test"); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := e.c.AddMCPServer(ctx, core.MCPServerConfig{Name: "tracker", Command: exe, Args: []string{testutil.FakeMCPArg, dir}}, "test"); err != nil {
		t.Fatal(err)
	}
	probe := func(kind, ref string) string {
		payload, _ := json.Marshal(planner.ProbeRequest{Kind: kind, Ref: ref})
		reply, _ := json.Marshal(map[string]any{
			"status": "probe", "probe_json": string(payload), "summary": "",
			"question": "", "options": []string{}, "workflow_json": "",
		})
		return string(reply)
	}
	const mcp = "mcp.tracker.list_issues@1"
	e.planner.Replies = []string{probe("skill", "triage@1"), probe("mcp", mcp), plannerReply(t, "needs_input", "", "Which project should I read?", nil)}
	d, err := e.c.CreateDraft(ctx, "Find outstanding issues", "", core.PlanByService)
	if err != nil || d.Planner.Calls != 3 {
		t.Fatalf("planning did not finish after probing: %+v, %v", d, err)
	}
	var first, last planner.Input
	if err := json.Unmarshal(e.planner.Requests[0].Input, &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Skills) != 1 || first.Skills[0].Ref != "triage@1" {
		t.Fatalf("expected stored skill in planning catalog: %+v", first.Skills)
	}
	if err := json.Unmarshal(e.planner.Requests[2].Input, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Probes) != 2 || last.Probes[0].Status != "available" || last.Probes[1].Ref != mcp || last.Probes[1].Status != "available" {
		t.Fatalf("unexpected probe results: %+v", last.Probes)
	}
	if calls := testutil.FakeMCPCalls(dir); len(calls) != 0 {
		t.Fatalf("a planning probe invoked an MCP tool: %+v", calls)
	}
}
