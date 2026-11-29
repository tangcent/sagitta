package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestPollNewPRsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clk := &clock{t: t0}
	gh := testutil.NewFakeGH(t)
	gh.SignIn()
	set := func(value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(gh.Dir, "api.json"), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set(`{"items":[{"id":101,"title":"Existing PR"}]}`)
	start := func() (*core.Core, *store.Store, *model.Fake, *model.Fake) {
		t.Helper()
		st, err := store.Open(filepath.Join(dir, "sagitta.db"))
		if err != nil {
			t.Fatal(err)
		}
		rt := &model.Fake{}
		pl := &model.Fake{}
		c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: clk.Now, Provider: rt, Planner: pl, CLIDirs: []string{gh.Dir}})
		if _, err := c.Recover(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Wait(); st.Close() })
		return c, st, pl, rt
	}
	c, st, pl, rt := start()
	def := workflow.Definition{
		Name: "new-prs",
		Trigger: workflow.Trigger{Type: "poll", Poll: &workflow.Poll{IntervalSeconds: 60, TimeoutSeconds: 2, Check: workflow.Step{
			Code: &workflow.CodeStep{
				Source: `function main(input) {
					const result = sagitta.op("cli.gh.command@1", {args: ["api", "search/issues?q=is%3Apr"]}).result;
					return {cursor: result.cursor || "baseline", items: result.items.map(pr => ({id: String(pr.id), payload: {title: pr.title, previous_cursor: input.cursor}}))};
				}`,
				OutputSchema: json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object"}},"cursor":{"type":"string"}},"required":["items","cursor"]}`),
			},
			Input: map[string]json.RawMessage{"cursor": json.RawMessage(`{"$ref":"poll_state.cursor"}`)},
		}}},
		Steps: []workflow.Step{{
			ID: "record", Op: "result.log@1",
			Input: map[string]json.RawMessage{"value": json.RawMessage(`{"$ref":"trigger_event.items"}`)},
			When:  &workflow.Condition{Ref: "trigger_event.items", Is: "nonempty"},
		}},
	}
	def.Trigger.Poll.Check.Code.Permissions.Ops = []string{"cli.gh.command@1"}
	const probe = `{"status":"probe","summary":"","question":"","options":[],"workflow_json":"","probe_json":"{\"kind\":\"cli\",\"ref\":\"gh\",\"args\":[\"api\",\"search/issues?q=is%3Apr\"]}"}`
	pl.Replies = []string{probe, plannerReply(t, "ready", "Check for new pull requests and log their titles.", "", &def)}
	d, err := c.CreateDraft(ctx, "When a new PR appears, record its title locally.", "", core.PlanByService)
	if err != nil || d.Definition == nil || d.Definition.Trigger.Type != "poll" || pl.Calls() != 2 {
		t.Fatalf("poll draft: %+v, %v", d, err)
	}
	_, result, err := c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	id := result.Task.ID
	check := func(want int) []store.Run {
		t.Helper()
		c.Tick()
		c.Wait()
		rs, err := c.ListRuns(id, 10)
		if err != nil || len(rs) != want || rt.Calls() != 0 {
			t.Fatalf("want %d runs and zero model calls: %+v, %v, calls %d", want, rs, err, rt.Calls())
		}
		return rs
	}
	check(0) // baseline existing PRs
	clk.Add(time.Minute)
	check(0)
	if pl.Calls() != 2 {
		t.Fatal("the background check called the planner")
	}
	st.Close()
	c, _, pl, rt = start()
	set(`{"cursor":"page-2","items":[{"id":101,"title":"Existing PR"},{"id":102,"title":"New PR"}]}`)
	clk.Add(time.Minute)
	runs := check(1)
	r := runs[0]
	if r.Trigger != "poll" || r.Status != runner.StatusSucceeded || len(r.EventItems) != 1 ||
		r.EventItems[0].ID != "102" || r.EventItems[0].Payload["title"] != "New PR" ||
		r.EventItems[0].Payload["previous_cursor"] != "baseline" {
		t.Fatalf("new PR and persisted cursor: %+v", r)
	}
	clk.Add(time.Minute)
	check(1)
	if !strings.Contains(strings.Join(gh.Calls(), "\n"), "api --method=GET") || pl.Calls() != 0 || len(gh.Merges()) != 0 {
		t.Fatal("expected read-only gh calls and no planner after restart")
	}
}

func TestPollRejectsModelsAndWrites(t *testing.T) {
	e := newEnv(t)
	for _, check := range []workflow.Step{
		{Model: &workflow.ModelStep{}},
		{Op: "result.log@1"},
		{Code: &workflow.CodeStep{Source: "function main() { return {items: []}; }", OutputSchema: json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object"}}}}`)}},
	} {
		if check.Op != "" {
			check.Input = map[string]json.RawMessage{"value": json.RawMessage(`"never write"`)}
		}
		if check.Code != nil {
			check.Code.Permissions.WriteHosts = []string{"example.test"}
		}
		def := sleepWorkflow("invalid", 0, workflow.Trigger{Type: "poll", Poll: &workflow.Poll{IntervalSeconds: 60, Check: check}})
		if _, err := e.c.Create(def, "test"); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("accepted non-read-only check: %+v, %v", check, err)
		}
	}
}

func TestPollTimeoutLeavesCursorUntouchedAndRetries(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := ops.Builtin()
	calls := 0
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{
		Name: "fixture.check", Version: "1", Effect: workflow.EffectRead,
		Outputs: map[string]workflow.Type{"items": workflow.TypeList},
	}, Run: func(ctx context.Context, _ *ops.Env, _ map[string]any) (map[string]any, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return map[string]any{"items": []any{map[string]any{"id": "new"}}}, nil
	}})
	clk := &clock{t: t0}
	c := core.New(core.Config{Store: st, Ops: reg, Now: clk.Now})
	result, err := c.Create(sleepWorkflow("poll-timeout", 0, workflow.Trigger{Type: "poll", Poll: &workflow.Poll{
		IntervalSeconds: 1, TimeoutSeconds: 1, EmitInitial: true, Check: workflow.Step{Op: "fixture.check@1"},
	}}), "test")
	if err != nil {
		t.Fatal(err)
	}
	id := result.Task.ID
	c.Tick()
	c.Wait()
	if runs, err := c.ListRuns(id, 10); err != nil || len(runs) != 0 || calls != 1 {
		t.Fatalf("timeout produced a run: %+v, %v, checks %d", runs, err, calls)
	}
	c.Tick()
	c.Wait()
	if calls != 1 {
		t.Fatal("timeout caused an immediate retry")
	}
	clk.Add(time.Second)
	c.Tick()
	c.Wait()
	if runs, err := c.ListRuns(id, 10); err != nil || len(runs) != 1 || calls != 2 {
		t.Fatalf("next check did not complete: %+v, %v, checks %d", runs, err, calls)
	}
}
