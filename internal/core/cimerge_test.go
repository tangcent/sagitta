package core_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

func passed(names ...string) []testutil.CheckRun {
	var out []testutil.CheckRun
	for _, n := range names {
		out = append(out, testutil.CheckRun{Name: n, Status: "completed", Conclusion: "success"})
	}
	return out
}

// The stage 3 CI-polling and merge example, against a fake GitHub: it waits
// for pending checks, reports a failing head commit once, never merges a
// commit whose checks it did not see pass (head change), merges at the
// right commit, and does nothing once merged. No run makes a model call.
func TestCIMergeExample(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("tools run in the code runtime, which needs platform isolation")
	}
	gh := testutil.NewFakeGitHub(t, "acme/app", 42, "aaa1111")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, Code: coderun.Config{HTTPClient: gh.Client()}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}

	signIn(t, c, gh)
	wfRaw, statusRaw, mergeRaw := testutil.CIMerge(t, gh)
	var def workflow.Definition
	var status, merge tools.Def
	for raw, v := range map[string]any{string(wfRaw): &def, string(statusRaw): &status, string(mergeRaw): &merge} {
		if err := json.Unmarshal([]byte(raw), v); err != nil {
			t.Fatal(err)
		}
	}

	// Planned in an agent session: the workflow proposes both tools.
	d := agentDraft(t, e, "merge acme/app#42 once CI passes", "", def, status, merge)
	if len(d.Tools) != 2 {
		t.Fatalf("proposed tools: %+v", d.Tools)
	}
	if d.Tools[0].Review.Effect != workflow.EffectRead || d.Tools[1].Review.Effect != workflow.EffectWrite {
		t.Fatalf("tool effects: %s, %s", d.Tools[0].Review.Effect, d.Tools[1].Review.Effect)
	}
	effects := strings.Join(d.Review.Effects, "\n")
	if !strings.Contains(effects, "merge (write): fetch any method https://"+gh.Host()+" (through github.merge@1)") ||
		!strings.Contains(effects, "status (read): fetch GET/HEAD https://"+gh.Host()+" (through github.pr_status@1)") {
		t.Fatalf("workflow review effects:\n%s", effects)
	}
	_, reg, err := c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil {
		t.Fatal(err)
	}
	task := reg.Task.ID

	run := func(wantLogs int) store.Run {
		t.Helper()
		r := runOnce(t, e, task)
		if r.Status != runner.StatusSucceeded || r.ModelCalls != 0 {
			t.Fatalf("run: %s %s, %d model calls", r.Status, r.Error, r.ModelCalls)
		}
		if len(r.Outputs) != wantLogs {
			t.Fatalf("run logged %d results, want %d: %v", len(r.Outputs), wantLogs, r.Outputs)
		}
		return r
	}
	label := func(r store.Run, i int) string { return r.Outputs[i].(map[string]any)["label"].(string) }

	// 1. No checks yet, then one still running: wait, no merge.
	run(0)
	gh.SetChecks("aaa1111", testutil.CheckRun{Name: "test", Status: "in_progress"}, passed("lint")[0])
	run(0)

	// 2. A check fails: reported once, not on every poll; no merge.
	gh.SetChecks("aaa1111", testutil.CheckRun{Name: "test", Status: "completed", Conclusion: "failure"}, passed("lint")[0])
	r := run(1)
	if label(r, 0) != "checks failed" || !strings.Contains(mustJSON(r.Outputs[0]), `"failed_checks":["test"]`) {
		t.Fatalf("failure report: %v", r.Outputs)
	}
	run(0)

	// 3. A fix is pushed and passes, but another push lands between reading
	// the checks and merging. The merge at the checked commit is refused,
	// and the workflow reports it instead of failing.
	gh.Push("bbb2222")
	gh.SetChecks("bbb2222", passed("test", "lint")...)
	gh.PushAfterNextStatus("ccc3333")
	r = run(1)
	if res := r.Outputs[0].(map[string]any)["value"].(map[string]any); label(r, 0) != "merge" || res["merged"] != false || !strings.Contains(res["reason"].(string), "head commit changed") {
		t.Fatalf("head change: %v", r.Outputs)
	}
	if m := gh.Merges(); len(m) != 1 || m[0].SHA != "bbb2222" || m[0].Status != 409 || gh.Merged() {
		t.Fatalf("merge calls after head change: %+v", m)
	}

	// 4. The new head has no checks yet: nothing happens until they pass.
	run(0)
	gh.SetChecks("ccc3333", passed("test", "lint")...)
	r = run(1)
	if res := r.Outputs[0].(map[string]any)["value"].(map[string]any); res["merged"] != true {
		t.Fatalf("merge: %v", r.Outputs)
	}
	if m := gh.Merges(); len(m) != 2 || m[1].SHA != "ccc3333" || m[1].Method != "rebase" || !gh.Merged() {
		t.Fatalf("merge calls: %+v", m)
	}
	// The run history shows the write and its target.
	var mergeStep runner.StepRecord
	for _, s := range r.Steps {
		if s.ID == "merge" {
			mergeStep = s
		}
	}
	if mergeStep.Effect != workflow.EffectWrite || len(mergeStep.Calls) != 1 || !strings.HasSuffix(mergeStep.Calls[0].Target, "/pulls/42/merge") {
		t.Fatalf("merge step record: %+v", mergeStep)
	}

	// 5. Once merged, polls do nothing.
	run(0)
	run(0)
	if len(gh.Merges()) != 2 {
		t.Fatalf("merged again: %+v", gh.Merges())
	}

	// 6. An API failure fails the run without merging or changing state.
	gh.FailGets(1)
	failed := runOnce(t, e, task)
	if failed.Status != runner.StatusFailed || !strings.Contains(failed.Error, "returned 500") || len(gh.Merges()) != 2 {
		t.Fatalf("API failure: %s %q", failed.Status, failed.Error)
	}
}

// signIn makes the fake require a token and connects GitHub with it.
func signIn(t *testing.T, c *core.Core, gh *testutil.FakeGitHub) {
	t.Helper()
	t.Setenv("SAGITTA_TEST_GITHUB_TOKEN", "ghp_test_secret")
	gh.RequireToken("ghp_test_secret")
	v, err := c.SetConnection(context.Background(), core.ConnectionConfig{Name: "github", KeyRef: "env:SAGITTA_TEST_GITHUB_TOKEN", Host: gh.Host()})
	if err != nil || v.Status != core.ConnSignedIn {
		t.Fatalf("sign in: %+v %v", v, err)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A failing GitHub read before any merge leaves the reported-failure state
// alone, so the next good run still reports the failure exactly once.
func TestCIMergeStateOnlyOnSuccess(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("tools run in the code runtime, which needs platform isolation")
	}
	gh := testutil.NewFakeGitHub(t, "acme/app", 7, "fff0000")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, Code: coderun.Config{HTTPClient: gh.Client()}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}
	signIn(t, c, gh)
	wfRaw, statusRaw, mergeRaw := testutil.CIMerge(t, gh)
	for _, raw := range [][]byte{statusRaw, mergeRaw} {
		var td tools.Def
		json.Unmarshal(raw, &td)
		if _, _, err := c.CreateTool(td, "cli"); err != nil {
			t.Fatal(err)
		}
	}
	var def workflow.Definition
	json.Unmarshal(wfRaw, &def)
	reg, err := c.Create(def, "cli")
	if err != nil {
		t.Fatal(err)
	}
	gh.SetChecks("fff0000", testutil.CheckRun{Name: "test", Status: "completed", Conclusion: "timed_out"})
	gh.FailGets(1)
	if r := runOnce(t, e, reg.Task.ID); r.Status != runner.StatusFailed {
		t.Fatalf("want a failed run, got %s", r.Status)
	}
	if r := runOnce(t, e, reg.Task.ID); len(r.Outputs) != 1 || r.Outputs[0].(map[string]any)["label"] != "checks failed" {
		t.Fatalf("failure not reported after recovery: %v", r.Outputs)
	}
}
