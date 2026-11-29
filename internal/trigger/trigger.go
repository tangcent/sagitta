// Package trigger produces occurrences without consulting workflow versions
// or executing workflows.
package trigger

import (
	"fmt"
	"reflect"
	"time"

	"github.com/tangcent/sagitta/internal/cron"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Event is an occurrence delivered to the task manager. For timers,
// ExpectedNext identifies the persisted occurrence from which the source
// calculated this event. Manual occurrences have no timer to advance.
type Event struct {
	TaskID       string
	Kind         string
	OccurredAt   time.Time
	ExpectedNext *time.Time
	Next         *time.Time
	Occurrences  int
	SourceKey    string
	Items        []workflow.EventItem
	Cursor       *string
	Baseline     bool
}

// FirstFire determines the next time when a timer is configured or resumed.
func FirstFire(t workflow.Trigger, now time.Time) (*time.Time, error) {
	switch t.Type {
	case "poll":
		now = now.Truncate(time.Millisecond)
		return &now, nil
	case "at":
		at, err := t.AtTime()
		if err != nil {
			return nil, err
		}
		if !at.After(now) {
			return nil, fmt.Errorf("a one-time trigger must be scheduled in the future")
		}
		at = at.UTC()
		return &at, nil
	case "cron":
		s, err := cron.Parse(t.Schedule, t.Timezone)
		if err != nil {
			return nil, err
		}
		return nextCron(s, now), nil
	default:
		return nil, nil
	}
}

// Reconfigured reports whether an edit needs to replace the pending timer.
// Changing the missed policy or the displayed offset of an at trigger
// preserves the occurrence, including a timer that is already consumed.
func Reconfigured(before, after workflow.Trigger) bool {
	if before.Type == "at" && after.Type == "at" {
		oldAt, _ := before.AtTime()
		newAt, _ := after.AtTime()
		return !oldAt.Equal(newAt)
	}
	return !reflect.DeepEqual(before, after)
}

// Due builds an event from a persisted timer due at or before now.
func Due(taskID string, t workflow.Trigger, due, now time.Time) (Event, error) {
	e := Event{TaskID: taskID, Kind: t.Type, OccurredAt: due.UTC(), ExpectedNext: &due, Occurrences: 1}
	switch t.Type {
	case "at":
		return e, nil
	case "cron":
		s, err := cron.Parse(t.Schedule, t.Timezone)
		if err != nil {
			return Event{}, err
		}
		e.Next = nextCron(s, e.OccurredAt)
		for i := 0; i < 1_000_000 && e.Next != nil && !e.Next.After(now); i++ {
			e.OccurredAt = *e.Next
			e.Occurrences++
			e.Next = nextCron(s, e.OccurredAt)
		}
		return e, nil
	default:
		return Event{}, fmt.Errorf("trigger %q has no timer", t.Type)
	}
}

func nextCron(s *cron.Schedule, after time.Time) *time.Time {
	n := s.Next(after)
	if n.IsZero() {
		return nil
	}
	n = n.UTC()
	return &n
}
