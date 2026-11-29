package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestOneTimeTriggerAcrossRestart(t *testing.T) {
	for _, tc := range []struct {
		name, policy, wantTrigger, wantStatus string
		delay                                 time.Duration
	}{
		{"on time", "", "schedule", runner.StatusSucceeded, time.Second},
		{"catch up", "catch_up_once", "catch_up", runner.StatusSucceeded, time.Hour},
		{"skip", "skip", "schedule", runner.StatusSkipped, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			clk := &clock{t: t0}
			e := start(t, dir, clk)
			at := t0.Add(5 * time.Minute)
			def := sleepWorkflow("once", 0, workflow.Trigger{Type: "at", At: at.Format(time.RFC3339), Missed: tc.policy})
			res, err := e.c.Create(def, "test")
			if err != nil || res.Task.NextFireAt == nil || !res.Task.NextFireAt.Equal(at) {
				t.Fatalf("registration: %+v, %v", res.Task, err)
			}
			e.tick()
			if len(e.runs(res.Task.ID)) != 0 {
				t.Fatal("timer fired early")
			}
			manual, err := e.c.RunNow(res.Task.ID)
			if err != nil || manual.Trigger != "manual" {
				t.Fatalf("manual run: %+v, %v", manual, err)
			}
			e.stop()

			clk.Set(at.Add(tc.delay))
			e = start(t, dir, clk)
			var ticks sync.WaitGroup
			for i := 0; i < 2; i++ {
				ticks.Add(1)
				go func() { defer ticks.Done(); e.c.Tick() }()
			}
			ticks.Wait()
			e.stop()

			e = start(t, dir, clk)
			e.tick()
			rs := e.runs(res.Task.ID)
			if len(rs) != 2 || rs[0].Trigger != "manual" || rs[1].Trigger != tc.wantTrigger ||
				rs[1].Status != tc.wantStatus || rs[1].ScheduledFor == nil || !rs[1].ScheduledFor.Equal(at) ||
				rs[1].ModelCalls != 0 {
				t.Fatalf("runs after second restart: %+v", rs)
			}
			if tc.policy == "skip" && !strings.Contains(rs[1].Reason, "missed") {
				t.Fatalf("missing skip reason: %+v", rs[1])
			}
			task, err := e.c.Get(res.Task.ID)
			if err != nil || task.NextFireAt != nil {
				t.Fatalf("one-time timer is still armed: %+v, %v", task, err)
			}
		})
	}
}

func TestOneTimeTriggerPauseAndEdit(t *testing.T) {
	e := newEnv(t)
	at := t0.Add(5 * time.Minute)
	def := sleepWorkflow("once", 0, workflow.Trigger{Type: "at", At: at.Format(time.RFC3339)})
	res, err := e.c.Create(def, "test")
	if err != nil {
		t.Fatal(err)
	}
	id := res.Task.ID
	if _, err := e.c.Pause(id); err != nil {
		t.Fatal(err)
	}
	task, err := e.c.Resume(id)
	if err != nil || task.NextFireAt == nil || !task.NextFireAt.Equal(at) {
		t.Fatalf("resume before timestamp: %+v, %v", task, err)
	}
	if _, err := e.c.Pause(id); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(at.Add(time.Minute))
	task, err = e.c.Resume(id)
	if err != nil || task.NextFireAt != nil {
		t.Fatalf("resume after timestamp: %+v, %v", task, err)
	}
	def.Trigger.Missed = "skip"
	res, err = e.c.Edit(id, def, "test")
	if err != nil || res.Task.NextFireAt != nil || res.Task.CurrentVersion != 1 {
		t.Fatalf("policy-only edit after timestamp: %+v, %v", res.Task, err)
	}
	e.tick()
	if len(e.runs(id)) != 0 {
		t.Fatal("paused timer was caught up")
	}
	def.Trigger.At = at.Add(2 * time.Minute).Format(time.RFC3339)
	res, err = e.c.Edit(id, def, "test")
	if err != nil || res.Task.NextFireAt == nil || res.Task.CurrentVersion != 1 {
		t.Fatalf("reschedule: %+v, %v", res.Task, err)
	}
	e.clock.Set(*res.Task.NextFireAt)
	e.tick()
	if len(e.runs(id)) != 1 {
		t.Fatal("rescheduled timer did not fire")
	}
}

func TestPlannerRepairsPastOneTimeTriggerAndRegisters(t *testing.T) {
	e := newDraftEnv(t)
	past := sleepWorkflow("once", 0, workflow.Trigger{Type: "at", At: t0.Add(-time.Hour).Format(time.RFC3339)})
	future := past
	future.Trigger.At = "2026-11-28T17:00:00+08:00"
	e.planner.Replies = []string{
		plannerReply(t, "ready", "Run once.", "", &past),
		plannerReply(t, "ready", "Run tomorrow at 5 PM in Shanghai.", "", &future),
	}
	d, err := e.c.CreateDraft(context.Background(), "Run this once tomorrow at 5 PM.", "", "")
	if err != nil || d.Definition == nil || d.Definition.Trigger != (workflow.Trigger{
		Type: "at", At: future.Trigger.At, Missed: "catch_up_once", Overlap: "skip",
	}) {
		t.Fatalf("draft: %+v, %v", d, err)
	}
	var retry planner.Input
	if err := json.Unmarshal(e.planner.Requests[1].Input, &retry); err != nil || len(retry.Errors) != 1 ||
		!strings.Contains(retry.Errors[0], "in the future") || retry.TimeZone != "Asia/Shanghai" || !retry.Now.Equal(t0) {
		t.Fatalf("retry input: %+v, %v", retry, err)
	}
	_, res, err := e.c.RegisterDraft(d.DraftID, d.Revision)
	if err != nil || res.Task.NextFireAt == nil || res.Task.NextFireAt.Format(time.RFC3339) != "2026-11-28T09:00:00Z" {
		t.Fatalf("register: %+v, %v", res, err)
	}
	e.clock.Set(*res.Task.NextFireAt)
	e.tick()
	rs := e.runs(res.Task.ID)
	if len(rs) != 1 || rs[0].Status != runner.StatusSucceeded || rs[0].ModelCalls != 0 ||
		len(e.planner.Requests) != 2 || len(e.runtime.Requests) != 0 {
		t.Fatalf("scheduled run: %+v", rs)
	}
}
