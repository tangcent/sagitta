package core

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/trigger"
	"github.com/tangcent/sagitta/internal/workflow"
)

// EventReceipt reports whether a listener event started a run, is queued
// behind an active run, or was already received.
type EventReceipt struct {
	Status string     `json:"status"`
	Run    *store.Run `json:"run,omitempty"`
}

// ReceiveEvent delivers an event from a local producer through the same
// manager path as a poll or timer. An event that arrives during an active
// run is queued and starts a run after that one finishes.
func (c *Core) ReceiveEvent(ref, source string, item workflow.EventItem) (EventReceipt, error) {
	if !validEventID(item.ID) {
		return EventReceipt{}, errf(CodeInvalid, "event ID must be nonempty and at most %d bytes", maxEventID)
	}
	if data, err := json.Marshal(item); err != nil || len(data) > maxEventBytes {
		return EventReceipt{}, errf(CodeInvalid, "event must be JSON and at most %d bytes", maxEventBytes)
	}
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	t, err := c.liveTask(ref)
	if err != nil {
		return EventReceipt{}, err
	}
	if t.Trigger.Type != "listener" || source != t.Trigger.Source {
		return EventReceipt{}, errf(CodeInvalid, "task does not listen to this source")
	}
	if t.Status != store.TaskActive {
		return EventReceipt{}, errf(CodeNotActive, "listener is paused")
	}
	key := sourceKey(t.Trigger)
	known, err := c.cfg.Store.SourceItemKnown(t.ID, key, item.ID)
	if err != nil {
		return EventReceipt{}, err
	}
	if known {
		return EventReceipt{Status: "duplicate"}, nil
	}
	now := c.now()
	e := trigger.Event{TaskID: t.ID, Kind: "listener", OccurredAt: now,
		SourceKey: key, Items: []workflow.EventItem{item}}
	run, err := c.acceptTrigger(t, e, now)
	switch {
	case err != nil:
		return EventReceipt{}, err
	case run.ID == "":
		return EventReceipt{Status: "queued"}, nil
	default:
		return EventReceipt{Status: "accepted", Run: &run}, nil
	}
}

// DeliverSourceEvent fans out an authenticated bridge event to active listeners
// for that source. A retry can safely visit tasks which already accepted it.
// A task paused, deleted or reconfigured during the fan-out is skipped.
func (c *Core) DeliverSourceEvent(source string, item workflow.EventItem) error {
	tasks, err := c.List(false)
	if err != nil {
		return err
	}
	var deliveryErrors error
	for _, task := range tasks {
		if task.Status != store.TaskActive || task.Trigger.Type != "listener" || task.Trigger.Source != source {
			continue
		}
		_, err := c.ReceiveEvent(task.ID, source, item)
		var ce *Error
		if errors.As(err, &ce) && (ce.Code == CodeNotFound || ce.Code == CodeNotActive || ce.Code == CodeInvalid) {
			continue
		}
		if err != nil {
			deliveryErrors = errors.Join(deliveryErrors, err)
		}
	}
	return deliveryErrors
}

// sourceKey names the source whose cursor and item IDs a trigger owns. A poll
// check change starts a new source; interval and timeout changes do not.
func sourceKey(t workflow.Trigger) string {
	switch {
	case t.Type == "listener":
		return "listener:" + t.Source
	case t.Type == "poll" && t.Poll != nil:
		return "poll:" + workflow.ContentHash(workflow.Definition{Trigger: t})
	}
	return ""
}

// drainEvents starts runs for queued items once a task has no active run.
// Called under scheduleMu.
func (c *Core) drainEvents(now time.Time) {
	ids, err := c.cfg.Store.PendingEventTasks()
	if err != nil {
		c.cfg.Logf("scheduler: queued events: %v", err)
		return
	}
	for _, id := range ids {
		t, err := c.cfg.Store.GetTask(id)
		if err != nil {
			c.cfg.Logf("scheduler: task %s: %v", id, err)
			continue
		}
		key := sourceKey(t.Trigger)
		// Items left under a source the trigger no longer uses never run.
		if err := c.cfg.Store.PruneSources(t.ID, key); err != nil {
			c.cfg.Logf("scheduler: task %s: prune sources: %v", id, err)
			continue
		}
		if key == "" {
			continue
		}
		e := trigger.Event{TaskID: t.ID, Kind: t.Trigger.Type, OccurredAt: now, SourceKey: key}
		if _, err := c.acceptTrigger(t, e, now); err != nil {
			c.cfg.Logf("scheduler: task %s: queued events: %v", id, err)
		}
	}
}
