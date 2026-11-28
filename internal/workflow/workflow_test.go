package workflow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestExampleValidatesAndPinsOps(t *testing.T) {
	def, _ := testutil.ReviewRequests(t, t.TempDir())
	norm, err := workflow.Validate(def, ops.Builtin())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range norm.Steps {
		if s.Op != "" && !strings.Contains(s.Op, "@") {
			t.Errorf("step %s: op %q not pinned", s.ID, s.Op)
		}
	}
	if norm.Trigger.Overlap != "skip" || norm.Trigger.Missed != "catch_up_once" {
		t.Errorf("defaults not filled: %+v", norm.Trigger)
	}
	rev := workflow.BuildReview(norm, ops.Builtin())
	if rev.ModelSteps != 1 {
		t.Errorf("model steps = %d", rev.ModelSteps)
	}
	if len(rev.Effects) == 0 {
		t.Error("review lists no effects")
	}
}

func TestContentHashIgnoresSchedule(t *testing.T) {
	def, _ := testutil.ReviewRequests(t, t.TempDir())
	a, _ := workflow.Validate(def, ops.Builtin())
	def.Trigger.Schedule = "0 * * * *"
	def.Name = "renamed"
	b, _ := workflow.Validate(def, ops.Builtin())
	if workflow.ContentHash(a) != workflow.ContentHash(b) {
		t.Fatal("schedule or name change altered the content hash")
	}
	def.Steps[0].TimeoutSeconds = 30
	c, _ := workflow.Validate(def, ops.Builtin())
	if workflow.ContentHash(a) == workflow.ContentHash(c) {
		t.Fatal("step change did not alter the content hash")
	}
}

func TestValidationErrors(t *testing.T) {
	ref := func(s string) json.RawMessage { return json.RawMessage(`{"$ref":"` + s + `"}`) }
	lit := func(s string) json.RawMessage { return json.RawMessage(s) }
	manual := workflow.Trigger{Type: "manual"}
	cases := []struct {
		name string
		def  workflow.Definition
		want string
	}{
		{"unknown op", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{{ID: "a", Op: "nope"}}}, "unknown operation"},
		{"unknown version", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{{ID: "a", Op: "util.sleep@9", Input: map[string]json.RawMessage{"seconds": lit("1")}}}}, "unknown operation"},
		{"missing input", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{{ID: "a", Op: "util.sleep"}}}, "missing required input"},
		{"forward ref", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{
			{ID: "a", Op: "list.filter", Input: map[string]json.RawMessage{"items": ref("b.items"), "field": lit(`"k"`), "equals": lit("1")}},
			{ID: "b", Op: "fixture.read_items", Input: map[string]json.RawMessage{"path": lit(`"/x"`)}},
		}}, "not an earlier step"},
		{"type mismatch", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{
			{ID: "a", Op: "fixture.read_items", Input: map[string]json.RawMessage{"path": lit(`"/x"`)}},
			{ID: "b", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": ref("a.items")}},
		}}, "expects number but a.items is list"},
		{"literal only", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{
			{ID: "a", Op: "fixture.read_items", Input: map[string]json.RawMessage{"path": lit(`"/x"`)}},
			{ID: "b", Op: "fixture.read_items", Input: map[string]json.RawMessage{"path": ref("a.items")}},
		}}, "must be a literal"},
		{"bad cron", workflow.Definition{Name: "x", Trigger: workflow.Trigger{Type: "cron", Schedule: "* *"}, Steps: []workflow.Step{{ID: "a", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": lit("1")}}}}, "5 fields"},
		{"bad zone", workflow.Definition{Name: "x", Trigger: workflow.Trigger{Type: "cron", Schedule: "* * * * *", Timezone: "Nowhere/Land"}, Steps: []workflow.Step{{ID: "a", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": lit("1")}}}}, "unknown time zone"},
		{"bad schema", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{{ID: "a", Model: &workflow.ModelStep{Instructions: "x", OutputSchema: lit(`{"type":"object","properties":{"a":{"type":"string","pattern":"x"}}}`)}}}}, "unsupported schema keyword"},
		{"duplicate id", workflow.Definition{Name: "x", Trigger: manual, Steps: []workflow.Step{
			{ID: "a", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": lit("1")}},
			{ID: "a", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": lit("1")}},
		}}, "duplicate step id"},
	}
	for _, c := range cases {
		_, err := workflow.Validate(c.def, ops.Builtin())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", c.name, err, c.want)
		}
	}
}
