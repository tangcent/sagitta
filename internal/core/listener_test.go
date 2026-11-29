package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestListenerPersistsEventIDsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	clk := &clock{t: t0}
	e := start(t, dir, clk)
	def := workflow.Definition{
		Name: "local-events", Trigger: workflow.Trigger{Type: "listener", Source: "fixture"},
		Steps: []workflow.Step{{ID: "record", Op: "result.log@1", Input: map[string]json.RawMessage{
			"value": json.RawMessage(`{"$ref":"trigger_event.items"}`),
		}}},
	}
	result, err := e.c.Create(def, "test")
	if err != nil || result.Task.NextFireAt != nil {
		t.Fatalf("listener task: %+v, %v", result.Task, err)
	}
	id := result.Task.ID
	item := workflow.EventItem{ID: "event-1", Payload: map[string]any{"title": "New PR"}}
	if _, err := e.c.ReceiveEvent(id, "other", item); !isCode(err, core.CodeInvalid) {
		t.Fatalf("wrong source: %v", err)
	}
	first, err := e.c.ReceiveEvent(id, "fixture", item)
	if err != nil || first.Status != "accepted" || first.Run == nil {
		t.Fatalf("first delivery: %+v, %v", first, err)
	}
	e.stop()

	e = start(t, dir, clk)
	duplicate, err := e.c.ReceiveEvent(id, "fixture", item)
	if err != nil || duplicate.Status != "duplicate" || duplicate.Run != nil {
		t.Fatalf("duplicate after restart: %+v, %v", duplicate, err)
	}
	runs := e.runs(id)
	if len(runs) != 1 || runs[0].Trigger != "listener" || runs[0].Status != runner.StatusSucceeded ||
		runs[0].ModelCalls != 0 || len(runs[0].EventItems) != 1 || runs[0].EventItems[0].Payload["title"] != "New PR" {
		t.Fatalf("listener history: %+v", runs)
	}
	if _, err := e.c.Pause(id); err != nil {
		t.Fatal(err)
	}
	item.ID = "event-2"
	if _, err := e.c.ReceiveEvent(id, "fixture", item); !isCode(err, core.CodeNotActive) {
		t.Fatalf("paused listener: %v", err)
	}
	if _, err := e.c.Resume(id); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Second)
	if second, err := e.c.ReceiveEvent(id, "fixture", item); err != nil || second.Status != "accepted" {
		t.Fatalf("event after resume: %+v, %v", second, err)
	}
	e.c.Wait()
	if runs := e.runs(id); len(runs) != 2 {
		t.Fatalf("runs after resume: %+v", runs)
	}
}

func listenerDef(name string, steps ...workflow.Step) workflow.Definition {
	return workflow.Definition{Name: name, Trigger: workflow.Trigger{Type: "listener", Source: "fixture"}, Steps: steps}
}

func TestListenerQueuesEventsDuringActiveRun(t *testing.T) {
	e := newEnv(t)
	result, err := e.c.Create(sleepWorkflow("queued-events", 0.3, workflow.Trigger{Type: "listener", Source: "fixture"}), "test")
	if err != nil {
		t.Fatal(err)
	}
	id := result.Task.ID
	first, err := e.c.ReceiveEvent(id, "fixture", workflow.EventItem{ID: "event-1"})
	if err != nil || first.Status != "accepted" {
		t.Fatalf("first event: %+v, %v", first, err)
	}
	second, err := e.c.ReceiveEvent(id, "fixture", workflow.EventItem{ID: "event-2", Payload: map[string]any{"n": 2.0}})
	if err != nil || second.Status != "queued" || second.Run != nil {
		t.Fatalf("event during an active run: %+v, %v", second, err)
	}
	if again, err := e.c.ReceiveEvent(id, "fixture", workflow.EventItem{ID: "event-2"}); err != nil || again.Status != "duplicate" {
		t.Fatalf("redelivered queued event: %+v, %v", again, err)
	}
	e.c.Wait()
	e.tick()
	e.tick()
	runs := e.runs(id)
	if len(runs) != 2 || runs[1].Status != runner.StatusSucceeded || runs[1].Trigger != "listener" ||
		len(runs[1].EventItems) != 1 || runs[1].EventItems[0].ID != "event-2" || runs[1].EventItems[0].Payload["n"] != 2.0 {
		t.Fatalf("queued event run: %+v", runs)
	}
}

func TestFailedEventRunsRetryOnlyBeforeWrites(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := ops.Builtin()
	failures := 0
	flaky := func(context.Context, *ops.Env, map[string]any) (map[string]any, error) {
		if failures > 0 {
			failures--
			return nil, errors.New("upstream unavailable")
		}
		return map[string]any{}, nil
	}
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{Name: "fixture.read", Version: "1", Effect: workflow.EffectRead}, Run: flaky})
	reg.Register(ops.Op{OpSpec: workflow.OpSpec{Name: "fixture.write", Version: "1", Effect: workflow.EffectWrite}, Run: flaky})
	c := core.New(core.Config{Store: st, Ops: reg, Now: (&clock{t: t0}).Now})
	tick := func() { c.Tick(); c.Wait() }
	statuses := func(id string) []string {
		t.Helper()
		rs, err := c.ListRuns(id, 20)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(rs))
		for i, r := range rs {
			out[len(rs)-1-i] = r.Status + ":" + r.EventItems[0].ID
		}
		return out
	}

	read, err := c.Create(listenerDef("read-events", workflow.Step{ID: "fetch", Op: "fixture.read@1"}), "test")
	if err != nil {
		t.Fatal(err)
	}
	failures = 1
	if _, err := c.ReceiveEvent(read.Task.ID, "fixture", workflow.EventItem{ID: "transient"}); err != nil {
		t.Fatal(err)
	}
	c.Wait()
	tick()
	if got := strings.Join(statuses(read.Task.ID), ","); got != "failed:transient,succeeded:transient" {
		t.Fatalf("transient failure was not retried: %s", got)
	}
	failures = 100
	if _, err := c.ReceiveEvent(read.Task.ID, "fixture", workflow.EventItem{ID: "broken"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		c.Wait()
		tick()
	}
	if got := statuses(read.Task.ID); len(got) != 2+store.MaxEventAttempts {
		t.Fatalf("retries are not bounded: %v", got)
	}

	write, err := c.Create(listenerDef("write-events", workflow.Step{ID: "post", Op: "fixture.write@1"}), "test")
	if err != nil {
		t.Fatal(err)
	}
	failures = 1
	if _, err := c.ReceiveEvent(write.Task.ID, "fixture", workflow.EventItem{ID: "posted"}); err != nil {
		t.Fatal(err)
	}
	c.Wait()
	tick()
	if got := strings.Join(statuses(write.Task.ID), ","); got != "failed:posted" {
		t.Fatalf("a run whose write step began was replayed: %s", got)
	}
}

func TestEditingListenerSourceDropsOldEventIDs(t *testing.T) {
	e := newEnv(t)
	def := listenerDef("edited-source", workflow.Step{ID: "record", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`"seen"`)}})
	result, err := e.c.Create(def, "test")
	if err != nil {
		t.Fatal(err)
	}
	id := result.Task.ID
	if _, err := e.c.ReceiveEvent(id, "fixture", workflow.EventItem{ID: "event-1"}); err != nil {
		t.Fatal(err)
	}
	e.c.Wait()
	def.Trigger.Source = "renamed"
	if _, err := e.c.Edit(id, def, "test"); err != nil {
		t.Fatal(err)
	}
	if known, err := e.st.SourceItemKnown(id, "listener:fixture", "event-1"); err != nil || known {
		t.Fatalf("old source IDs kept after edit: %v, %v", known, err)
	}
	if _, err := e.c.Delete(id); err != nil {
		t.Fatal(err)
	}
}
