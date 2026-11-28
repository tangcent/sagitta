package core_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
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

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type env struct {
	t     *testing.T
	dir   string
	clock *clock
	fake  *model.Fake
	st    *store.Store
	c     *core.Core
}

// start opens (or reopens) the database in dir and builds a Core, like a
// service process starting.
func start(t *testing.T, dir string, clk *clock) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &model.Fake{Usage: model.Usage{InputTokens: 10, OutputTokens: 5, Known: true}}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Provider: fake, Now: clk.Now})
	if _, err := c.Recover(); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, dir: dir, clock: clk, fake: fake, st: st, c: c}
	t.Cleanup(func() { c.Wait(); st.Close() })
	return e
}

func (e *env) stop() { e.c.Wait(); e.st.Close() }

func (e *env) tick() { e.c.Tick(); e.c.Wait() }

func (e *env) runs(task string) []store.Run {
	e.t.Helper()
	rs, err := e.c.ListRuns(task, 100)
	if err != nil {
		e.t.Fatal(err)
	}
	// oldest first is easier to read in assertions
	for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
		rs[i], rs[j] = rs[j], rs[i]
	}
	return rs
}

var t0 = time.Date(2026, 11, 27, 10, 0, 30, 0, time.UTC)

func newEnv(t *testing.T) *env {
	return start(t, t.TempDir(), &clock{t: t0})
}

func sleepWorkflow(name string, seconds float64, trigger workflow.Trigger, extra ...workflow.Step) workflow.Definition {
	steps := append([]workflow.Step{}, extra...)
	steps = append(steps,
		workflow.Step{ID: "wait", Op: "util.sleep", Input: map[string]json.RawMessage{"seconds": json.RawMessage(jsonNum(seconds))}},
		workflow.Step{ID: "after", Op: "result.log", Input: map[string]json.RawMessage{"value": json.RawMessage(`"after"`)}},
	)
	return workflow.Definition{Name: name, Trigger: trigger, Steps: steps}
}

func jsonNum(f float64) string { b, _ := json.Marshal(f); return string(b) }

var every5 = workflow.Trigger{Type: "cron", Schedule: "*/5 * * * *"}

func TestScheduledRunsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	clk := &clock{t: t0}
	e := start(t, dir, clk)
	def, fx := testutil.ReviewRequests(t, dir)
	reg, err := e.c.Create(def, "test")
	if err != nil {
		t.Fatal(err)
	}
	id := reg.Task.ID
	// Asia/Shanghai has no DST, so */5 there lands on the same UTC minutes.
	if want := time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC); !reg.Task.NextFireAt.Equal(want) {
		t.Fatalf("next fire %s, want %s", reg.Task.NextFireAt, want)
	}

	e.tick() // not due yet
	if n := len(e.runs(id)); n != 0 {
		t.Fatalf("%d runs before due", n)
	}
	clk.Set(time.Date(2026, 11, 27, 10, 5, 1, 0, time.UTC))
	fx.Set(t, testutil.Explicit("r1"))
	e.tick()
	e.tick() // same minute again: no duplicate
	rs := e.runs(id)
	if len(rs) != 1 || rs[0].Status != runner.StatusSucceeded || rs[0].Trigger != "schedule" || rs[0].ModelCalls != 0 {
		t.Fatalf("first scheduled run: %+v", rs)
	}

	// Restart the service: a new process sees the same schedule and state.
	e.stop()
	e = start(t, dir, clk)
	clk.Set(time.Date(2026, 11, 27, 10, 10, 2, 0, time.UTC))
	fx.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))
	e.tick()
	rs = e.runs(id)
	if len(rs) != 2 || rs[1].Status != runner.StatusSucceeded || rs[1].ModelCalls != 1 {
		t.Fatalf("after restart: %+v", rs)
	}
	if rs[1].InputTokens == nil || *rs[1].InputTokens != 10 {
		t.Fatalf("usage not stored: %+v", rs[1])
	}
	run, _ := e.c.GetRun(rs[1].ID)
	if len(run.Outputs) != 1 || len(run.Steps) != 7 {
		t.Fatalf("run detail: outputs %v steps %d", run.Outputs, len(run.Steps))
	}
}

func TestMissedTriggersCatchUpOnce(t *testing.T) {
	e := newEnv(t)
	reg, _ := e.c.Create(sleepWorkflow("catchup", 0, every5), "test")
	// The service was down for an hour: twelve occurrences were missed.
	e.clock.Set(t0.Add(time.Hour + 2*time.Minute))
	e.tick()
	e.tick()
	rs := e.runs(reg.Task.ID)
	if len(rs) != 1 || rs[0].Trigger != "catch_up" || rs[0].Status != runner.StatusSucceeded {
		t.Fatalf("want one catch-up run, got %+v", rs)
	}
	task, _ := e.c.Get(reg.Task.ID)
	if !task.NextFireAt.After(e.clock.Now()) {
		t.Fatalf("next fire %s not in the future", task.NextFireAt)
	}
}

func TestMissedTriggersSkipPolicy(t *testing.T) {
	e := newEnv(t)
	trig := every5
	trig.Missed = "skip"
	reg, _ := e.c.Create(sleepWorkflow("skipper", 0, trig), "test")
	e.clock.Set(t0.Add(time.Hour + 2*time.Minute))
	e.tick()
	rs := e.runs(reg.Task.ID)
	if len(rs) != 1 || rs[0].Status != runner.StatusSkipped || !strings.Contains(rs[0].Reason, "missed") {
		t.Fatalf("want one skipped record, got %+v", rs)
	}
	// The next on-time trigger runs normally.
	task, _ := e.c.Get(reg.Task.ID)
	e.clock.Set(task.NextFireAt.Add(time.Second))
	e.tick()
	rs = e.runs(reg.Task.ID)
	if len(rs) != 2 || rs[1].Status != runner.StatusSucceeded || rs[1].Trigger != "schedule" {
		t.Fatalf("on-time run after skip: %+v", rs)
	}
}

func TestOverlapIsSkippedAndRecorded(t *testing.T) {
	e := newEnv(t)
	reg, _ := e.c.Create(sleepWorkflow("slow", 2, every5), "test")
	e.clock.Set(time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC))
	e.c.Tick() // starts a 2s run, don't wait
	e.clock.Set(time.Date(2026, 11, 27, 10, 10, 0, 0, time.UTC))
	e.c.Tick() // fires while the first is active
	manual, err := e.c.RunNow(reg.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if manual.Status != runner.StatusSkipped {
		t.Fatalf("manual run during active run: %s", manual.Status)
	}
	e.c.Wait()
	rs := e.runs(reg.Task.ID)
	if len(rs) != 3 || rs[0].Status != runner.StatusSucceeded || rs[1].Status != runner.StatusSkipped || !strings.Contains(rs[1].Reason, "still active") {
		t.Fatalf("overlap: %+v", rs)
	}
}

func TestPauseResumeCancelDeleteAreDistinct(t *testing.T) {
	e := newEnv(t)
	reg, _ := e.c.Create(sleepWorkflow("lifecycle", 5, every5), "test")
	id := reg.Task.ID

	// Pause: the trigger stops firing, the definition stays.
	if _, err := e.c.Pause(id); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(time.Date(2026, 11, 27, 10, 20, 0, 0, time.UTC))
	e.tick()
	if n := len(e.runs(id)); n != 0 {
		t.Fatalf("paused task ran %d times", n)
	}
	v, err := e.c.Get(id)
	if err != nil || v.Status != store.TaskPaused || len(v.Definition.Steps) != 2 {
		t.Fatalf("paused task: %+v %v", v, err)
	}

	// Resume: no catch-up for the paused period; next fire is in the future.
	v, _ = e.c.Resume(id)
	if v.Status != store.TaskActive || !v.NextFireAt.After(e.clock.Now()) {
		t.Fatalf("resume: %+v", v)
	}
	e.tick()
	if n := len(e.runs(id)); n != 0 {
		t.Fatalf("resume caught up %d runs", n)
	}

	// Cancel: stops the run; the schedule stays.
	run, err := e.c.RunNow(id)
	if err != nil || run.Status != runner.StatusRunning {
		t.Fatalf("run now: %+v %v", run, err)
	}
	waitStep(t, e, run.ID, "wait")
	if _, err := e.c.CancelRun(run.ID); err != nil {
		t.Fatal(err)
	}
	e.c.Wait()
	got, _ := e.c.GetRun(run.ID)
	if got.Status != runner.StatusCancelled || got.EffectStarted || !got.CancelRequested {
		t.Fatalf("cancelled run: %+v", got)
	}
	for _, s := range got.Steps {
		if s.ID == "after" {
			t.Fatal("a step after the cancellation ran")
		}
	}
	if v, _ := e.c.Get(id); v.Status != store.TaskActive || v.NextFireAt == nil {
		t.Fatalf("cancel changed the task: %+v", v)
	}
	if _, err := e.c.CancelRun(run.ID); !isCode(err, core.CodeNotActive) {
		t.Fatalf("second cancel: %v", err)
	}

	// Delete: definition and trigger go, history stays, the name is free.
	if _, err := e.c.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Get("lifecycle"); !isCode(err, core.CodeNotFound) {
		t.Fatalf("deleted task still found by name: %v", err)
	}
	if rs := e.runs(id); len(rs) != 1 || rs[0].ID != run.ID {
		t.Fatalf("history after delete: %+v", rs)
	}
	e.clock.Add(time.Hour)
	e.tick()
	if rs := e.runs(id); len(rs) != 1 {
		t.Fatal("deleted task fired")
	}
	if _, err := e.c.RunNow(id); !isCode(err, core.CodeNotFound) {
		t.Fatalf("run now on deleted task: %v", err)
	}
	if _, err := e.c.Create(sleepWorkflow("lifecycle", 0, every5), "test"); err != nil {
		t.Fatalf("name not reusable after delete: %v", err)
	}
}

func TestCancelReportsStartedWrite(t *testing.T) {
	e := newEnv(t)
	write := workflow.Step{ID: "notify", Op: "result.log", Input: map[string]json.RawMessage{"value": json.RawMessage(`"sent"`)}}
	reg, _ := e.c.Create(sleepWorkflow("writer", 5, workflow.Trigger{Type: "manual"}, write), "test")
	run, _ := e.c.RunNow(reg.Task.ID)
	waitStep(t, e, run.ID, "wait")
	e.c.CancelRun(run.ID)
	e.c.Wait()
	got, _ := e.c.GetRun(run.ID)
	if got.Status != runner.StatusCancelled || !got.EffectStarted {
		t.Fatalf("want cancelled with effect started: %+v", got)
	}
}

func TestInterruptedRunNotReplayed(t *testing.T) {
	dir := t.TempDir()
	clk := &clock{t: t0}
	e := start(t, dir, clk)
	write := workflow.Step{ID: "notify", Op: "result.log", Input: map[string]json.RawMessage{"value": json.RawMessage(`"sent"`)}}
	reg, _ := e.c.Create(sleepWorkflow("crashy", 30, every5, write), "test")
	id := reg.Task.ID

	// Simulate a process that claimed a run, finished the write step and
	// died during the sleep step, leaving the run marked running.
	at := time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC)
	run, ok, err := e.st.ClaimRun(store.Claim{TaskID: id, Trigger: "manual", ScheduledFor: &at, Now: at})
	if err != nil || !ok {
		t.Fatal(err)
	}
	e.st.RecordStep(run.ID, runner.StepRecord{Index: 0, ID: "notify", Uses: "result.log@1", Effect: workflow.EffectWrite, Status: runner.StatusSucceeded})
	e.st.RecordStep(run.ID, runner.StepRecord{Index: 1, ID: "wait", Uses: "util.sleep@1", Status: runner.StatusRunning})
	e.stop()

	// The next service start marks it interrupted and does not replay it.
	clk.Set(time.Date(2026, 11, 27, 10, 7, 0, 0, time.UTC))
	e = start(t, dir, clk)
	got, _ := e.c.GetRun(run.ID)
	if got.Status != store.RunInterrupted || !got.EffectStarted || !strings.Contains(got.Error, "may have occurred") {
		t.Fatalf("interrupted run: %+v", got)
	}
	if got.Steps[1].Status != store.RunInterrupted {
		t.Fatalf("mid-flight step: %+v", got.Steps[1])
	}
	if n := len(e.runs(id)); n != 1 {
		t.Fatalf("interrupted run replayed: %d runs", n)
	}
	// The interrupted run no longer blocks new runs: the 10:05 trigger,
	// missed while down, catches up once.
	e.c.Tick()
	rs := e.runs(id)
	if len(rs) != 2 || rs[1].Status != runner.StatusRunning || rs[1].Trigger != "catch_up" {
		t.Fatalf("after recovery: %+v", rs)
	}
	if _, err := e.c.CancelRun(rs[1].ID); err != nil {
		t.Fatal(err)
	}
}

func TestEditVersionsAndApprovals(t *testing.T) {
	e := newEnv(t)
	def := sleepWorkflow("editable", 2, every5)
	reg, _ := e.c.Create(def, "test")
	id := reg.Task.ID

	// Schedule-only edit keeps version 1 and its approval.
	def.Trigger.Schedule = "0 * * * *"
	res, err := e.c.Edit(id, def, "test")
	if err != nil || res.Change != "schedule_only" || res.Task.CurrentVersion != 1 {
		t.Fatalf("schedule edit: %+v %v", res, err)
	}
	if want := time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC); !res.Task.NextFireAt.Equal(want) {
		t.Fatalf("next fire %s, want %s", res.Task.NextFireAt, want)
	}

	// An active run keeps its version when the steps change underneath.
	run, _ := e.c.RunNow(id)
	def.Steps[0].Input["seconds"] = json.RawMessage(`0`)
	res, err = e.c.Edit(id, def, "test")
	if err != nil || res.Change != "new_version" || res.Task.CurrentVersion != 2 {
		t.Fatalf("step edit: %+v %v", res, err)
	}
	e.c.Wait()
	old, _ := e.c.GetRun(run.ID)
	if old.Version != 1 || old.Status != runner.StatusSucceeded {
		t.Fatalf("active run: %+v", old)
	}
	next, _ := e.c.RunNow(id)
	e.c.Wait()
	if got, _ := e.c.GetRun(next.ID); got.Version != 2 {
		t.Fatalf("new run used version %d", got.Version)
	}
}

func TestStateNotCommittedOnFailure(t *testing.T) {
	e := newEnv(t)
	def, fx := testutil.ReviewRequests(t, e.dir)
	def.Trigger = workflow.Trigger{Type: "manual"}
	reg, _ := e.c.Create(def, "test")
	fx.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))
	e.fake.Replies = []string{`bad`, `bad`}
	run, _ := e.c.RunNow(reg.Task.ID)
	e.c.Wait()
	if got, _ := e.c.GetRun(run.ID); got.Status != runner.StatusFailed || got.ModelCalls != 2 {
		t.Fatalf("failing run: %+v", got)
	}
	// Because nothing was committed, the next run sees both items as new.
	run, _ = e.c.RunNow(reg.Task.ID)
	e.c.Wait()
	got, _ := e.c.GetRun(run.ID)
	if got.Status != runner.StatusSucceeded || len(got.Outputs) != 2 {
		t.Fatalf("retry run: %+v", got)
	}
}

func waitStep(t *testing.T, e *env, runID, stepID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, _ := e.c.GetRun(runID)
		for _, s := range r.Steps {
			if s.ID == stepID && s.Status == runner.StatusRunning {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("step %s of run %s never started", stepID, runID)
}

func isCode(err error, code string) bool {
	var ce *core.Error
	return errors.As(err, &ce) && ce.Code == code
}
