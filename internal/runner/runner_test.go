package runner_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

func setup(t *testing.T) (workflow.Definition, testutil.Fixture, *model.Fake, *runner.Runner) {
	t.Helper()
	def, fx := testutil.ReviewRequests(t, t.TempDir())
	norm, err := workflow.Validate(def, ops.Builtin())
	if err != nil {
		t.Fatal(err)
	}
	fake := &model.Fake{Usage: model.Usage{InputTokens: 120, OutputTokens: 30, Known: true}}
	return norm, fx, fake, &runner.Runner{Ops: ops.Builtin(), Provider: fake}
}

func step(res runner.Result, id string) runner.StepRecord {
	for _, s := range res.Steps {
		if s.ID == id {
			return s
		}
	}
	return runner.StepRecord{}
}

// The three cases from the implementation plan, plus a quiet follow-up run.
func TestFirstWorkflowModelCalls(t *testing.T) {
	def, fx, fake, r := setup(t)
	state := map[string]any{}

	// 1. No new items: zero model calls.
	res := r.Run(context.Background(), def, state)
	if res.Status != runner.StatusSucceeded || res.ModelCalls != 0 || len(res.Outputs) != 0 {
		t.Fatalf("empty source: %+v", res)
	}
	state = res.State

	// 2. An explicit request is handled by fixed steps: zero model calls.
	fx.Set(t, testutil.Explicit("r1"))
	res = r.Run(context.Background(), def, state)
	if res.Status != runner.StatusSucceeded || res.ModelCalls != 0 {
		t.Fatalf("explicit: status %s calls %d err %s", res.Status, res.ModelCalls, res.Error)
	}
	if len(res.Outputs) != 1 || step(res, "summarize").Status != runner.StatusSkipped {
		t.Fatalf("explicit: outputs %v, summarize %s", res.Outputs, step(res, "summarize").Status)
	}
	state = res.State

	// 3. An ambiguous comment invokes exactly one model call when the
	// first reply validates. The explicit request is not handled again.
	fx.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))
	res = r.Run(context.Background(), def, state)
	if res.Status != runner.StatusSucceeded || res.ModelCalls != 1 || fake.Calls() != 1 {
		t.Fatalf("ambiguous: status %s calls %d (fake %d) err %s", res.Status, res.ModelCalls, fake.Calls(), res.Error)
	}
	if step(res, "log_explicit").Status != runner.StatusSkipped {
		t.Fatal("explicit request handled twice")
	}
	if !res.UsageComplete || res.InputTokens != 120 || res.OutputTokens != 30 {
		t.Fatalf("usage not recorded: %+v", res)
	}
	if !strings.Contains(string(fake.Requests[0].Input), "c1") || strings.Contains(string(fake.Requests[0].Input), "r1") {
		t.Fatalf("model got the wrong input: %s", fake.Requests[0].Input)
	}
	state = res.State

	// 4. Nothing changed since: zero model calls.
	res = r.Run(context.Background(), def, state)
	if res.Status != runner.StatusSucceeded || res.ModelCalls != 0 || len(res.Outputs) != 0 {
		t.Fatalf("quiet rerun: %+v", res)
	}
	if fake.Calls() != 1 {
		t.Fatalf("fake called %d times in total", fake.Calls())
	}
}

func TestModelOutputRetriedOnceThenFails(t *testing.T) {
	def, fx, fake, r := setup(t)
	fx.Set(t, testutil.Ambiguous("c1"))

	// First reply invalid, second valid: succeeds after two calls, and the
	// retry carries the validation error.
	fake.Replies = []string{`{"summary": 5}`, `{"summary": "ok", "needs_action": true}`}
	res := r.Run(context.Background(), def, map[string]any{})
	if res.Status != runner.StatusSucceeded || res.ModelCalls != 2 {
		t.Fatalf("retry: %s calls %d err %s", res.Status, res.ModelCalls, res.Error)
	}
	if fake.Requests[1].ValidationError == "" {
		t.Fatal("retry did not include the validation error")
	}

	// Two invalid replies: the step fails, later steps never run, and no
	// state is returned for commit.
	fake.Replies = []string{`not json`, `{"summary": "x"}`}
	res = r.Run(context.Background(), def, map[string]any{})
	if res.Status != runner.StatusFailed || res.ModelCalls != 2 {
		t.Fatalf("double failure: %s calls %d", res.Status, res.ModelCalls)
	}
	if step(res, "log_summary").ID != "" || res.State != nil {
		t.Fatal("downstream step ran or state returned after a failed model step")
	}
}

func TestUnknownUsageIsNotZero(t *testing.T) {
	def, fx, fake, r := setup(t)
	fake.Usage = model.Usage{}
	fx.Set(t, testutil.Ambiguous("c1"))
	res := r.Run(context.Background(), def, map[string]any{})
	if res.Status != runner.StatusSucceeded || res.UsageComplete {
		t.Fatalf("usage should be unknown: %+v", res)
	}
	if s := step(res, "summarize"); s.UsageKnown || s.InputTokens != nil {
		t.Fatalf("step usage should be unknown: %+v", s)
	}
}

func TestNoProviderFailsModelStep(t *testing.T) {
	def, fx, _, r := setup(t)
	r.Provider = nil
	fx.Set(t, testutil.Ambiguous("c1"))
	res := r.Run(context.Background(), def, map[string]any{})
	if res.Status != runner.StatusFailed || !strings.Contains(res.Error, "no model provider") {
		t.Fatalf("got %s: %s", res.Status, res.Error)
	}
}

func TestCancelledContextStopsBeforeNextStep(t *testing.T) {
	def, _, _, r := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := r.Run(ctx, def, map[string]any{})
	if res.Status != runner.StatusCancelled || len(res.Steps) != 0 {
		t.Fatalf("got %s with %d steps", res.Status, len(res.Steps))
	}
}
