package core_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

func plannerReply(t *testing.T, status, summary, question string, def *workflow.Definition) string {
	t.Helper()
	wf := ""
	if def != nil {
		b, _ := json.Marshal(def)
		wf = string(b)
	}
	b, _ := json.Marshal(map[string]any{"status": status, "summary": summary, "question": question, "options": []string{"reviews"}, "workflow_json": wf})
	return string(b)
}

type draftEnv struct {
	*env
	planner *model.Fake
	runtime *model.Fake
}

func newDraftEnv(t *testing.T) *draftEnv {
	dir := t.TempDir()
	clk := &clock{t: t0}
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	pl := &model.Fake{Usage: model.Usage{InputTokens: 900, OutputTokens: 300, Known: true}}
	rt := &model.Fake{Usage: model.Usage{InputTokens: 10, OutputTokens: 5, Known: true}}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Provider: rt, Planner: pl, Now: clk.Now, TimeZone: "Asia/Shanghai"})
	t.Cleanup(func() { c.Wait(); st.Close() })
	return &draftEnv{env: &env{t: t, dir: dir, clock: clk, fake: rt, st: st, c: c}, planner: pl, runtime: rt}
}

func TestDraftExternalWritesRequireReviewedRevision(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	readCalls, writeCalls := 0, 0
	reg := ops.Builtin()
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{Name: "test.read", Version: "1", Effect: workflow.EffectRead},
		Run: func(context.Context, *ops.Env, map[string]any) (map[string]any, error) {
			readCalls++
			return nil, nil
		}})
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{Name: "test.write", Version: "1", Effect: workflow.EffectWrite},
		Run: func(context.Context, *ops.Env, map[string]any) (map[string]any, error) {
			writeCalls++
			return nil, nil
		}})
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{
		Name: "mcp.test.read", Version: "1", Effect: workflow.EffectRead,
		MCP: &workflow.MCPInfo{Server: "test", ServerVersion: 1, ReadOnlyHint: true},
	}, Run: func(context.Context, *ops.Env, map[string]any) (map[string]any, error) {
		t.Fatal("a draft test launched an MCP operation")
		return nil, nil
	}})
	c := core.New(core.Config{Store: st, Ops: reg})
	e := &env{c: c}

	schema := json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`)
	code := workflow.CodeStep{Source: "function main(input) { return {ok: true}; }", OutputSchema: schema}
	inner := tools.Def{Name: "test.inner", Description: "Use a write operation.", Source: code.Source, OutputSchema: schema,
		Permissions: coderun.Permissions{Ops: []string{"test.write@1"}}}
	outer := tools.Def{Name: "test.outer", Description: "Use the inner tool.", Source: code.Source, OutputSchema: schema,
		Permissions: coderun.Permissions{Ops: []string{"test.inner@1"}}}
	netCode := code
	netCode.Permissions.WriteHosts = []string{"example.test"}
	callsWrite := code
	callsWrite.Permissions.Ops = []string{"test.write@1"}
	callsMCP := code
	callsMCP.Permissions.Ops = []string{"mcp.test.read@1"}
	for _, tc := range []struct {
		name     string
		step     workflow.Step
		proposed []tools.Def
	}{
		{name: "direct write", step: workflow.Step{Op: "test.write@1"}},
		{name: "code HTTPS write permission", step: workflow.Step{Code: &netCode}},
		{name: "code calls a write op", step: workflow.Step{Code: &callsWrite}},
		{name: "proposed tool calls a tool with write permission", step: workflow.Step{Op: "test.outer@1"}, proposed: []tools.Def{inner, outer}},
		{name: "direct MCP read claim", step: workflow.Step{Op: "mcp.test.read@1"}},
		{name: "code invokes a tool with an MCP read claim", step: workflow.Step{Code: &callsMCP}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.step.ID = "effect"
			def := workflow.Definition{Name: "guard", Trigger: workflow.Trigger{Type: "manual"},
				Steps: []workflow.Step{{ID: "read", Op: "test.read@1"}, tc.step}}
			d := agentDraft(t, e, "Test workflow effects.", "", def, tc.proposed...)
			_, err := c.TestDraft(ctx, d.DraftID)
			if !isCode(err, core.CodeDraftTestWrites) || !strings.Contains(err.Error(), "effect") {
				t.Fatalf("default test: %v", err)
			}
			if readCalls != 0 || writeCalls != 0 {
				t.Fatalf("denial ran steps: reads=%d writes=%d", readCalls, writeCalls)
			}
		})
	}

	def := workflow.Definition{Name: "with-opt-in", Trigger: workflow.Trigger{Type: "manual"},
		Steps: []workflow.Step{{ID: "write", Op: "test.write@1"}}}
	d := agentDraft(t, e, "Run one write.", "", def)
	if _, err := c.TestDraftWithOptions(ctx, d.DraftID, core.DraftTestOptions{AllowWrites: true}); !isCode(err, core.CodeInvalid) {
		t.Fatalf("missing revision: %v", err)
	}
	if _, err := c.TestDraftWithOptions(ctx, d.DraftID, core.DraftTestOptions{AllowWrites: true, Revision: d.Revision - 1}); !isCode(err, core.CodeStale) {
		t.Fatalf("stale confirmation: %v", err)
	}
	if writeCalls != 0 {
		t.Fatalf("invalid confirmation ran %d writes", writeCalls)
	}
	res, err := c.TestDraftWithOptions(ctx, d.DraftID, core.DraftTestOptions{AllowWrites: true, Revision: d.Revision})
	if err != nil || res.Status != runner.StatusSucceeded || writeCalls != 1 || !res.EffectStarted {
		t.Fatalf("confirmed test: status=%s writes=%d started=%v error=%v", res.Status, writeCalls, res.EffectStarted, err)
	}
	if _, err := c.TestDraft(ctx, d.DraftID); !isCode(err, core.CodeDraftTestWrites) || writeCalls != 1 {
		t.Fatalf("confirmation carried over: writes=%d error=%v", writeCalls, err)
	}
	if runs, err := c.ListRuns("", 10); err != nil || len(runs) != 0 {
		t.Fatalf("draft test stored run history: %+v %v", runs, err)
	}
}

// The stage 2 exit criterion: the first workflow from a natural-language
// request, reviewed before registration, with the zero-call and model-call
// paths, and scheduled runs that never call the planner.
func TestFirstWorkflowFromRequest(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	def, fx := testutil.ReviewRequests(t, e.dir)
	if _, err := e.c.AddSource(planner.Source{Name: "reviews", Path: fx.Path, Description: "review requests"}); err != nil {
		t.Fatal(err)
	}
	e.planner.Replies = []string{
		plannerReply(t, "needs_input", "", "Which source should I check?", nil),
		plannerReply(t, "ready", "Every five minutes, checks reviews, logs explicit requests and summarizes ambiguous comments.", "", &def),
	}

	d, err := e.c.CreateDraft(ctx, "Every five minutes, check my configured source for new review requests. Log explicit requests directly, summarize ambiguous comments, and remember what was handled.", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != store.DraftNeedsInput || d.NextAction.Type != "choose" || d.Revision != 2 || !strings.Contains(d.NextAction.Call, "--revision 2") {
		t.Fatalf("first planning: %+v", d)
	}
	// The planner saw the registered source and the local zone.
	var in planner.Input
	_ = json.Unmarshal(e.planner.Requests[0].Input, &in)
	if len(in.Sources) != 1 || in.Sources[0].Path != fx.Path || in.TimeZone != "Asia/Shanghai" || len(in.Catalog) == 0 {
		t.Fatalf("planner input: %+v", in)
	}

	// A stale revision is rejected and returns the current draft.
	_, err = e.c.AnswerDraft(ctx, d.DraftID, 1, "reviews")
	if !isCode(err, core.CodeStale) {
		t.Fatalf("stale answer: %v", err)
	}
	if ce := err.(*core.Error); ce.Current.(core.DraftView).Revision != 2 {
		t.Fatalf("stale error lacks current draft: %+v", ce.Current)
	}

	d, err = e.c.AnswerDraft(ctx, d.DraftID, 2, "reviews")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != store.DraftReadyForReview || d.NextAction.Type != "review" || d.Review == nil || d.Revision != 4 {
		t.Fatalf("ready: %+v", d)
	}
	if d.Review.ModelSteps != 1 || !strings.Contains(d.Review.Trigger, "*/5") || len(d.Review.Effects) == 0 {
		t.Fatalf("review: %+v", d.Review)
	}
	if d.Planner.Calls != 2 || d.Planner.InputTokens != 1800 {
		t.Fatalf("planner usage: %+v", d.Planner)
	}

	// Test-run before registering: nothing is stored.
	fx.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))
	tr, err := e.c.TestDraft(ctx, d.DraftID)
	if err != nil || tr.Status != runner.StatusSucceeded || tr.ModelCalls != 1 {
		t.Fatalf("test run: %+v %v", tr, err)
	}
	if ts, _ := e.c.List(false); len(ts) != 0 {
		t.Fatal("test run registered a task")
	}

	dv, reg, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if dv.State != store.DraftRegistered || reg.Task.ID == "" || dv.TaskID != reg.Task.ID {
		t.Fatalf("register: %+v %+v", dv, reg)
	}
	if _, _, err := e.c.RegisterDraft(d.DraftID, d.Revision); !isCode(err, core.CodeStale) {
		t.Fatalf("second registration: %v", err)
	}
	v, _ := e.st.GetVersion(reg.Task.ID, 1)
	if v.ApprovedBy != "draft:"+d.DraftID {
		t.Fatalf("approval not recorded against the draft: %q", v.ApprovedBy)
	}

	// Scheduled runs: one model call for the ambiguous comment, then zero.
	// The planner is never called again.
	plannerCalls := e.planner.Calls()
	runtimeBefore := e.runtime.Calls()
	e.clock.Set(time.Date(2026, 11, 27, 10, 5, 1, 0, time.UTC))
	e.tick()
	e.clock.Set(time.Date(2026, 11, 27, 10, 10, 1, 0, time.UTC))
	e.tick()
	rs := e.runs(reg.Task.ID)
	if len(rs) != 2 || rs[0].ModelCalls != 1 || rs[1].ModelCalls != 0 || rs[0].Status != runner.StatusSucceeded {
		t.Fatalf("scheduled runs: %+v", rs)
	}
	if e.planner.Calls() != plannerCalls {
		t.Fatalf("a scheduled run called the planner (%d -> %d)", plannerCalls, e.planner.Calls())
	}
	if e.runtime.Calls() != runtimeBefore+1 {
		t.Fatalf("runtime calls %d -> %d", runtimeBefore, e.runtime.Calls())
	}
}

func TestServicePlannerProposesDraftOnlyTool(t *testing.T) {
	ctx := context.Background()
	e := newDraftEnv(t)
	def := workflow.Definition{Name: "normalize-label", Trigger: every5, Steps: []workflow.Step{{ID: "normalize", Op: "text.normalize_label"}}}
	tool := tools.Def{
		Name: "text.normalize_label", Description: "Normalize a label.",
		Source:       "function main(input) { return {label: 'review'}; }",
		OutputSchema: raw(`{"type":"object","properties":{"label":{"type":"string"}}}`),
	}
	wf, _ := json.Marshal(def)
	proposed, _ := json.Marshal([]tools.Def{tool})
	reply, _ := json.Marshal(map[string]any{
		"status": "ready", "summary": "Normalize the label every five minutes.", "question": "", "options": []string{},
		"workflow_json": string(wf), "tools_json": string(proposed),
	})
	e.planner.Replies = []string{
		plannerReply(t, "ready", "Missing the proposed tool.", "", &def),
		string(reply),
		string(reply),
	}
	draft, err := e.c.CreateDraft(ctx, "normalize the label", "", core.PlanByService)
	if err != nil || draft.State != store.DraftReadyForReview || len(draft.Tools) != 1 || draft.Definition.Steps[0].Op != "text.normalize_label@1" {
		t.Fatalf("draft: %+v, %v", draft, err)
	}
	var retry planner.Input
	if err := json.Unmarshal(e.planner.Requests[1].Input, &retry); err != nil || len(retry.Errors) == 0 || !strings.Contains(retry.Errors[0], "text.normalize_label") {
		t.Fatalf("invalid proposal feedback: %+v, %v", retry.Errors, err)
	}
	if published, err := e.c.ListTools(); err != nil || len(published) != 0 {
		t.Fatalf("planner published a tool before approval: %+v, %v", published, err)
	}

	draft, err = e.c.AnswerDraft(ctx, draft.DraftID, draft.Revision, "Keep the same operation.")
	if err != nil || len(draft.Tools) != 1 {
		t.Fatalf("revised draft: %+v, %v", draft, err)
	}
	var revision planner.Input
	if err := json.Unmarshal(e.planner.Requests[2].Input, &revision); err != nil || len(revision.CurrentTools) != 1 || revision.CurrentTools[0].Name != tool.Name {
		t.Fatalf("draft tool missing from revision: %+v, %v", revision.CurrentTools, err)
	}
	_, registered, err := e.c.RegisterDraft(draft.DraftID, draft.Revision)
	if err != nil || registered == nil {
		t.Fatalf("register: %+v, %v", registered, err)
	}
	published, err := e.c.GetTool(tool.Name)
	if err != nil || published.ApprovedBy != "draft:"+draft.DraftID {
		t.Fatalf("published tool: %+v, %v", published, err)
	}
}

func TestApprovedWorkflowNeedsRuntimeOnlyWhenModelStepIsReached(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clock := &clock{t: t0}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: clock.Now})
	e := &env{t: t, dir: dir, clock: clock, st: st, c: c}
	t.Cleanup(c.Wait)
	def, fixture := testutil.ReviewRequests(t, dir)
	draft := agentDraft(t, e, "log review requests", "", def)
	_, registered, err := c.RegisterDraft(draft.DraftID, draft.Revision)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Set(t, testutil.Explicit("r1"))
	clock.Set(time.Date(2026, 11, 27, 10, 5, 1, 0, time.UTC))
	e.tick()
	fixture.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))
	clock.Set(time.Date(2026, 11, 27, 10, 10, 1, 0, time.UTC))
	e.tick()

	runs := e.runs(registered.Task.ID)
	if len(runs) != 2 || runs[0].Status != runner.StatusSucceeded || runs[0].ModelCalls != 0 || len(runs[0].Outputs) != 1 {
		t.Fatalf("deterministic path without a runtime provider: %+v", runs)
	}
	if runs[1].Status != runner.StatusFailed || !strings.Contains(runs[1].Error, "step summarize:") || !strings.Contains(runs[1].Error, "no model provider is configured") {
		t.Fatalf("model step without a runtime provider: %+v", runs[1])
	}
}

func TestEditDraftKeepsApprovalForScheduleChange(t *testing.T) {
	e := newDraftEnv(t)
	ctx := context.Background()
	def := sleepWorkflow("editable", 0, every5)
	reg, _ := e.c.Create(def, "cli")
	norm, _ := workflow.Validate(def, ops.Builtin())
	hourly := norm
	hourly.Trigger.Schedule = "0 * * * *"
	e.planner.Replies = []string{plannerReply(t, "ready", "Now runs hourly.", "", &hourly)}

	d, err := e.c.CreateDraft(ctx, "run it hourly instead", "editable", "")
	if err != nil || d.State != store.DraftReadyForReview || d.TaskID != reg.Task.ID {
		t.Fatalf("edit draft: %+v %v", d, err)
	}
	var in planner.Input
	_ = json.Unmarshal(e.planner.Requests[0].Input, &in)
	if in.CurrentWorkflow == nil || in.CurrentWorkflow.Steps[0].Op != "util.sleep@1" {
		t.Fatalf("planner did not see the current workflow: %+v", in.CurrentWorkflow)
	}
	_, res, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil || res.Change != "schedule_only" || res.Task.CurrentVersion != 1 {
		t.Fatalf("register edit: %+v %v", res, err)
	}
}

func TestDraftExpiresAfter14Days(t *testing.T) {
	e := newDraftEnv(t)
	e.planner.Replies = []string{plannerReply(t, "needs_input", "", "Which source?", nil)}
	d, _ := e.c.CreateDraft(context.Background(), "do a thing", "", "")
	e.clock.Add(13 * 24 * time.Hour)
	if got, _ := e.c.GetDraft(d.DraftID); got.State != store.DraftNeedsInput {
		t.Fatalf("expired early: %s", got.State)
	}
	e.clock.Add(2 * 24 * time.Hour)
	e.c.Tick()
	got, _ := e.c.GetDraft(d.DraftID)
	if got.State != store.DraftExpired || got.Revision != d.Revision+1 {
		t.Fatalf("not expired: %+v", got)
	}
	if _, err := e.c.AnswerDraft(context.Background(), d.DraftID, got.Revision, "x"); !isCode(err, core.CodeInvalid) {
		t.Fatalf("answer on expired draft: %v", err)
	}
}

func TestPlannerFailureLeavesDraftAnswerable(t *testing.T) {
	e := newDraftEnv(t)
	e.planner.Replies = []string{"junk", "junk", "junk", plannerReply(t, "needs_input", "", "Which source?", nil)}
	d, err := e.c.CreateDraft(context.Background(), "do a thing", "", "")
	if err != nil || d.State != store.DraftNeedsInput || d.Error == "" || d.NextAction.Options[0] != "retry" {
		t.Fatalf("failed planning: %+v %v", d, err)
	}
	d, err = e.c.AnswerDraft(context.Background(), d.DraftID, d.Revision, "retry")
	if err != nil || d.Error != "" || d.NextAction.Message != "Which source?" || d.Planner.Calls != 4 {
		t.Fatalf("retry: %+v %v", d, err)
	}
}

func TestServicePlannerNotConfigured(t *testing.T) {
	e := newEnv(t) // no planner provider, no settings
	d, err := e.c.CreateDraft(context.Background(), "do a thing", "", core.PlanByService)
	if err != nil || d.State != store.DraftNeedsInput || !strings.Contains(d.Error, "sagitta provider add") {
		t.Fatalf("got %+v %v", d, err)
	}
}

// Without a planner provider, the calling agent session plans: it reads
// the brief, submits the workflow, and Sagitta validates and reviews it.
func TestAgentPlannedDraft(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	def, fx := testutil.ReviewRequests(t, e.dir)
	if _, err := e.c.AddSource(planner.Source{Name: "reviews", Path: fx.Path}); err != nil {
		t.Fatal(err)
	}
	d, err := e.c.CreateDraft(ctx, "log new review requests every five minutes", "", "")
	if err != nil || d.PlannedBy != core.PlanByAgent || d.State != store.DraftNeedsInput || d.NextAction.Type != "plan" || d.Revision != 1 || !strings.Contains(d.NextAction.Call, "--revision 1") {
		t.Fatalf("create: %+v %v", d, err)
	}
	b, err := e.c.Brief(d.DraftID)
	if err != nil || b.Revision != d.Revision || !strings.Contains(b.Guide, "## Workflow format") || b.Input.Request == "" || len(b.Input.Catalog) == 0 || len(b.Input.Sources) != 1 {
		t.Fatalf("brief: %+v %v", b, err)
	}
	// The user's answer is recorded for the agent; no planner is called.
	d, err = e.c.AnswerDraft(ctx, d.DraftID, d.Revision, "only explicit requests")
	if err != nil || d.State != store.DraftNeedsInput || d.NextAction.Type != "plan" || d.Revision != 2 || !strings.Contains(d.NextAction.Call, "--revision 2") {
		t.Fatalf("answer: %+v %v", d, err)
	}
	if b, _ = e.c.Brief(d.DraftID); len(b.Input.Conversation) != 1 {
		t.Fatalf("answer missing from brief: %+v", b.Input.Conversation)
	}
	bad := def
	bad.Steps = append([]workflow.Step{{ID: "x", Op: "nope@1"}}, def.Steps...)
	if _, err := e.c.SubmitDraft(d.DraftID, d.Revision, bad, "s", nil); !isCode(err, core.CodeInvalid) {
		t.Fatalf("invalid workflow accepted: %v", err)
	}
	if _, err := e.c.SubmitDraft(d.DraftID, d.Revision, def, "", nil); !isCode(err, core.CodeInvalid) {
		t.Fatalf("missing summary accepted: %v", err)
	}
	if _, err := e.c.SubmitDraft(d.DraftID, d.Revision-1, def, "s", nil); !isCode(err, core.CodeStale) {
		t.Fatalf("stale submit: %v", err)
	}
	d, err = e.c.SubmitDraft(d.DraftID, d.Revision, def, "Logs new review requests every five minutes.", nil)
	if err != nil || d.State != store.DraftReadyForReview || d.Review == nil || d.NextAction.Type != "review" || d.Planner.Calls != 0 {
		t.Fatalf("submit: %+v %v", d, err)
	}
	_, res, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil || res.Task.Name != def.Name {
		t.Fatalf("register: %+v %v", res, err)
	}
}

func TestProviderSettings(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}
	ps, err := e.c.SetProvider(core.ProviderConfig{Name: "claude", APIKeyRef: "env:SAGITTA_NOT_SET"}, false, false)
	if err != nil || ps.Planner != "" || ps.Runtime != "claude" || ps.Providers[0].Model != model.DefaultAnthropicModel {
		t.Fatalf("first provider: %+v %v", ps, err)
	}
	if _, err := e.c.SetProvider(core.ProviderConfig{Name: "claude", APIKeyRef: "sk-live-secret"}, false, false); !isCode(err, core.CodeInvalid) {
		t.Fatalf("a raw key was accepted as a reference: %v", err)
	}
	ps, err = e.c.SetProvider(core.ProviderConfig{Name: "ds", Type: "deepseek"}, false, true)
	if err != nil || ps.Runtime != "ds" || ps.Providers[1].Model != model.DefaultDeepSeekModel || ps.Providers[1].APIKeyRef != model.DefaultDeepSeekKeyRef {
		t.Fatalf("deepseek provider: %+v %v", ps, err)
	}
	if _, err := e.c.SetProvider(core.ProviderConfig{Name: "ds", Type: "deepseek", Effort: "xhigh"}, false, false); !isCode(err, core.CodeInvalid) {
		t.Fatalf("anthropic effort accepted for deepseek: %v", err)
	}
	codex := core.ProviderConfig{Name: "local", Type: "codex", CLIPath: filepath.Join(dir, "codex")}
	if _, err := e.c.SetProvider(codex, true, false); !isCode(err, core.CodeInvalid) {
		t.Fatalf("runtime-only provider accepted for planning: %v", err)
	}
	withKey := codex
	withKey.APIKeyRef = "env:SAGITTA_UNEXPECTED_KEY"
	if _, err := e.c.SetProvider(withKey, false, false); !isCode(err, core.CodeInvalid) {
		t.Fatalf("key reference accepted for Codex: %v", err)
	}
	ps, err = e.c.SetProvider(codex, false, false)
	if err != nil || ps.Runtime != "ds" || ps.Providers[2] != codex {
		t.Fatalf("configuring Codex changed the current default: %+v %v", ps, err)
	}
	if _, err := e.c.SetProvider(core.ProviderConfig{Name: "claude", APIKeyRef: "env:SAGITTA_NOT_SET"}, false, true); err != nil {
		t.Fatal(err)
	}
	// A model step resolves the configured provider; a missing credential
	// fails the step naming only the reference.
	run, _ := e.c.Create(workflow.Definition{Name: "m", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "ask", Model: &workflow.ModelStep{Instructions: "x", OutputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)}},
	}}, "cli")
	r, _ := e.c.RunNow(run.Task.ID)
	e.c.Wait()
	got, _ := e.c.GetRun(r.ID)
	if got.Status != runner.StatusFailed || !strings.Contains(got.Error, "env:SAGITTA_NOT_SET") {
		t.Fatalf("run with missing credential: %+v", got)
	}
}
