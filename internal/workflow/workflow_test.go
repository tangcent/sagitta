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

func codeDef(code string) workflow.Definition {
	var d workflow.Definition
	if err := json.Unmarshal([]byte(`{"name":"c","trigger":{"type":"manual"},"steps":[`+code+`,
		{"id":"log","op":"result.log","input":{"label":"n","value":{"$ref":"calc.count"}}}]}`), &d); err != nil {
		panic(err)
	}
	return d
}

const goodCode = `{"id":"calc","code":{"source":"function main(input) {\n  return {count: 1};\n}","output_schema":{"type":"object","properties":{"count":{"type":"number"}}},"permissions":{"hosts":["api.github.com"],"ops":["state.mark_seen@1"]}}}`

func TestCodeStepValidatesAndReviews(t *testing.T) {
	cat := ops.Builtin()
	norm, err := workflow.Validate(codeDef(goodCode), cat)
	if err != nil {
		t.Fatal(err)
	}
	rev := workflow.BuildReview(norm, cat)
	s := rev.Steps[0]
	// The strongest effect wins: mark_seen changes state.
	if s.Kind != "code" || s.Uses != "code (3 lines)" || s.Effect != workflow.EffectState {
		t.Fatalf("review step: %+v", s)
	}
	if len(rev.Code) != 1 || !strings.Contains(rev.Code[0].Source, "function main") {
		t.Fatalf("review code: %+v", rev.Code)
	}
	joined := strings.Join(rev.Effects, "\n")
	for _, want := range []string{"calc (read): fetch GET/HEAD https://api.github.com", "calc (state): call state.mark_seen@1 with any input"} {
		if !strings.Contains(joined, want) {
			t.Errorf("effects missing %q:\n%s", want, joined)
		}
	}

	// Write hosts make it a write step.
	w := strings.Replace(goodCode, `"hosts"`, `"write_hosts"`, 1)
	wn, err := workflow.Validate(codeDef(w), cat)
	if err != nil || workflow.BuildReview(wn, cat).Steps[0].Effect != workflow.EffectWrite {
		t.Fatalf("write host effect: %v", err)
	}

	// Approval covers source and permissions.
	h := workflow.ContentHash(norm)
	for name, variant := range map[string]string{
		"source":      strings.Replace(goodCode, "count: 1", "count: 2", 1),
		"permissions": strings.Replace(goodCode, "api.github.com", "api.example.com", 1),
	} {
		v, err := workflow.Validate(codeDef(variant), cat)
		if err != nil {
			t.Fatal(err)
		}
		if workflow.ContentHash(v) == h {
			t.Errorf("changing the %s kept the content hash", name)
		}
	}
}

func TestCodeStepProblems(t *testing.T) {
	cat := ops.Builtin()
	for want, code := range map[string]string{
		"does not parse":                strings.Replace(goodCode, "return {count: 1};", "return {count: ;", 1),
		"must define function main":     strings.Replace(goodCode, "function main(input)", "function run(input)", 1),
		"must be an absolute":           strings.Replace(goodCode, `"hosts":["api.github.com"]`, `"read_paths":["rel"]`, 1),
		"must be a lowercase host":      strings.Replace(goodCode, "api.github.com", "https://api.github.com", 1),
		"must pin a version":            strings.Replace(goodCode, "state.mark_seen@1", "state.mark_seen", 1),
		"unknown operation":             strings.Replace(goodCode, "state.mark_seen@1", "state.nope@1", 1),
		"exactly one of op, model":      strings.Replace(goodCode, `"code":`, `"op":"list.filter","code":`, 1),
		"object schema with properties": strings.Replace(goodCode, `"properties":{"count":{"type":"number"}}`, `"properties":{}`, 1),
	} {
		_, err := workflow.Validate(codeDef(code), cat)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	// A code output referenced with the wrong type is caught.
	bad := codeDef(goodCode)
	bad.Steps[1] = workflow.Step{ID: "f", Op: "list.filter", Input: map[string]json.RawMessage{"items": json.RawMessage(`{"$ref":"calc.count"}`), "field": json.RawMessage(`"k"`), "equals": json.RawMessage(`"v"`)}}
	if _, err := workflow.Validate(bad, cat); err == nil || !strings.Contains(err.Error(), "expects list but calc.count is number") {
		t.Errorf("output type: %v", err)
	}
	// Validation does not change the caller's definition.
	d := codeDef(strings.Replace(goodCode, "state.mark_seen@1", "state.mark_seen@1", 1))
	before := d.Steps[0].Code.Permissions.Ops[0]
	workflow.Validate(d, cat)
	if d.Steps[0].Code.Permissions.Ops[0] != before {
		t.Error("Validate modified its input")
	}
}
