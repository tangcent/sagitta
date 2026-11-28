package planner_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
)

func reply(status, summary, question, wf string) string {
	b, _ := json.Marshal(map[string]any{"status": status, "summary": summary, "question": question, "options": []string{}, "workflow_json": wf})
	return string(b)
}

const goodWF = `{"name":"t","trigger":{"type":"manual"},"steps":[{"id":"wait","op":"util.sleep","input":{"seconds":0}}]}`

func TestRetriesInvalidWorkflowWithErrors(t *testing.T) {
	bad := `{"name":"t","trigger":{"type":"manual"},"steps":[{"id":"wait","op":"util.nap"}]}`
	fake := &model.Fake{Replies: []string{reply("ready", "s", "", bad), reply("ready", "Sleeps.", "", goodWF)}, Usage: model.Usage{InputTokens: 100, OutputTokens: 50, Known: true}}
	p := &planner.Planner{Provider: fake, Catalog: ops.Builtin()}
	res, err := p.Plan(context.Background(), planner.Input{Request: "sleep", Catalog: ops.Builtin().List()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ready" || res.Definition.Steps[0].Op != "util.sleep@1" || res.Usage.Calls != 2 || res.Usage.InputTokens != 200 {
		t.Fatalf("result: %+v", res)
	}
	var second planner.Input
	_ = json.Unmarshal(fake.Requests[1].Input, &second)
	if len(second.Errors) == 0 || !strings.Contains(second.Errors[0], "unknown operation") {
		t.Fatalf("retry did not carry errors: %+v", second.Errors)
	}
	if fake.Requests[0].Instructions != planner.Instructions {
		t.Fatal("system prompt is not the fixed instructions")
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	fake := &model.Fake{Replies: []string{"nope", "nope", "nope", "unused"}}
	p := &planner.Planner{Provider: fake, Catalog: ops.Builtin()}
	res, err := p.Plan(context.Background(), planner.Input{Request: "x"})
	if err == nil || res.Usage.Calls != planner.MaxAttempts || res.Usage.UsageComplete {
		t.Fatalf("got %v %+v", err, res)
	}
}

func TestNeedsInput(t *testing.T) {
	fake := &model.Fake{Replies: []string{reply("needs_input", "", "Which source?", "")}}
	p := &planner.Planner{Provider: fake, Catalog: ops.Builtin()}
	res, err := p.Plan(context.Background(), planner.Input{Request: "x"})
	if err != nil || res.Status != "needs_input" || res.Question != "Which source?" {
		t.Fatalf("got %v %+v", err, res)
	}
}
