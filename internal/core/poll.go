package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/trigger"
	"github.com/tangcent/sagitta/internal/workflow"
)

const (
	maxPollWorkers = 4
	maxEventItems  = 1000
	maxEventBytes  = 1 << 20
	maxEventID     = 512
	maxPollCursor  = 4096
)

// startPoll is called under scheduleMu. Network work runs outside that lock
// so a slow source cannot stall timers, task edits or other sources.
func (c *Core) startPoll(ctx context.Context, t store.Task) {
	if len(c.polling) >= maxPollWorkers || c.polling[t.ID] {
		return
	}
	c.polling[t.ID] = true
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() {
			c.scheduleMu.Lock()
			delete(c.polling, t.ID)
			c.scheduleMu.Unlock()
		}()
		c.poll(ctx, t)
	}()
}

func (c *Core) poll(ctx context.Context, t store.Task) {
	p := *t.Trigger.Poll
	key := sourceKey(t.Trigger)
	cursor, _, err := c.cfg.Store.SourceCursor(t.ID, key)
	var items []workflow.EventItem
	var nextCursor *string
	if err == nil {
		var reg *ops.Registry
		reg, err = c.registry()
		if err == nil {
			items, nextCursor, err = c.checkPoll(ctx, p, cursor, reg)
		}
	}
	if ctx.Err() != nil {
		return
	}

	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	current, readErr := c.cfg.Store.GetTask(t.ID)
	if readErr != nil || current.Status != store.TaskActive || current.NextFireAt == nil ||
		!current.NextFireAt.Equal(*t.NextFireAt) || current.CurrentVersion != t.CurrentVersion ||
		trigger.Reconfigured(t.Trigger, current.Trigger) {
		return
	}
	now := c.now()
	next := now.Add(time.Duration(p.IntervalSeconds) * time.Second)
	if err != nil {
		c.cfg.Logf("poll task %s: %v", t.ID, err)
		if err := c.cfg.Store.AdvancePoll(t.ID, *t.NextFireAt, next); err != nil {
			c.cfg.Logf("poll task %s: advance timer: %v", t.ID, err)
		}
		return
	}
	e := trigger.Event{TaskID: t.ID, Kind: "poll", OccurredAt: now, ExpectedNext: t.NextFireAt,
		Next: &next, SourceKey: key, Items: items, Cursor: nextCursor, Baseline: !p.EmitInitial}
	if _, err := c.acceptTrigger(t, e, now); err != nil {
		c.cfg.Logf("poll task %s: %v", t.ID, err)
	}
}

func (c *Core) checkPoll(ctx context.Context, p workflow.Poll, cursor string, reg *ops.Registry) ([]workflow.EventItem, *string, error) {
	p, err := workflow.ValidatePoll(p, reg)
	if err != nil {
		return nil, nil, err
	}
	timeout := time.Duration(p.TimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r := &runner.Runner{Ops: reg, Code: c.codeConfig(), Now: c.now}
	result := r.RunWithInputs(ctx, workflow.Definition{Steps: []workflow.Step{p.Check}}, nil,
		map[string]map[string]any{workflow.PollState: {"cursor": cursor}})
	if ctx.Err() != nil {
		return nil, nil, fmt.Errorf("read-only check ended before completion: %w", ctx.Err())
	}
	if result.Status != runner.StatusSucceeded {
		// The source error can contain response or credential details.
		return nil, nil, fmt.Errorf("read-only check failed")
	}
	out := result.Steps[0].Output
	raw, err := json.Marshal(out["items"])
	if err != nil || len(raw) > maxEventBytes {
		return nil, nil, fmt.Errorf("check items are invalid or exceed %d bytes", maxEventBytes)
	}
	var items []workflow.EventItem
	if err := json.Unmarshal(raw, &items); err != nil || items == nil || len(items) > maxEventItems {
		return nil, nil, fmt.Errorf("check must return an items array with at most %d items", maxEventItems)
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !validEventID(item.ID) || seen[item.ID] {
			return nil, nil, fmt.Errorf("check returned a missing, invalid or duplicate item ID")
		}
		seen[item.ID] = true
	}
	var next *string
	if value, ok := out["cursor"]; ok {
		s, ok := value.(string)
		if !ok || len(s) > maxPollCursor {
			return nil, nil, fmt.Errorf("check cursor must be a string of at most %d bytes", maxPollCursor)
		}
		next = &s
	}
	return items, next, nil
}

func validEventID(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= maxEventID
}

func eventInputs(items []workflow.EventItem) map[string]map[string]any {
	values := make([]any, 0, len(items))
	for _, item := range items {
		values = append(values, map[string]any{"id": item.ID, "payload": item.Payload})
	}
	return map[string]map[string]any{workflow.TriggerEvent: {"items": values}}
}
