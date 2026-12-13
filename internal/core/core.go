// Package core is Sagitta Core: task lifecycle operations, the scheduler
// and run execution, on top of the store and runner. Every client (CLI,
// and later the web dashboard and desktop app) goes through these methods.
package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/trigger"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Error codes returned to clients.
const (
	CodeInvalid   = "invalid"
	CodeNotFound  = "not_found"
	CodeConflict  = "conflict"
	CodeNotActive = "not_active"
)

// Error is a client-facing error with a stable code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Current any    `json:"current,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// CodeStale means the caller's draft revision is out of date; Current
// carries the draft as it is now.
const CodeStale = "stale_revision"

func errf(code, format string, a ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

func wrapStore(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return errf(CodeNotFound, "%s not found", what)
	case errors.Is(err, store.ErrConflict):
		return errf(CodeConflict, "%s", err.Error())
	}
	return err
}

// Config configures a Core.
type Config struct {
	EventSources []planner.EventSource
	Store        *store.Store
	Ops          *ops.Registry
	// Provider, if set, is the default runtime provider and takes
	// precedence over the configured one (serve --model fake, tests).
	Provider model.Provider
	// Planner, if set, replaces the configured planner provider (tests).
	Planner model.Provider
	// Providers are extra named providers available to model steps.
	Providers map[string]model.Provider
	// TimeZone is the local zone the planner defaults to.
	TimeZone string
	Now      func() time.Time
	// Grace is how late a trigger may be handled and still count as on time
	// rather than missed. Default one minute.
	Grace time.Duration
	// Logf receives operational log lines (never credentials).
	Logf func(format string, a ...any)
	// Code configures the isolated code runtime (tests set the worker and
	// HTTP client).
	Code coderun.Config
	// Catalog is what Sagitta can offer to install when a draft needs a
	// capability that is missing (serve passes catalog.Curated).
	Catalog []catalog.Entry
	// CLIDirs are folders searched first for curated command-line
	// programs such as gh (tests).
	CLIDirs []string
	// ProfileSources replaces the official pages the model profile lookup
	// reads, so tests can point at local servers.
	ProfileSources map[string][]ProfileSource
	// SkillDirs are the agent skills folders `skill list --available`
	// looks in. Nil means the known clients' folders in the home folder.
	SkillDirs []string
}

// Core coordinates tasks and runs.
type Core struct {
	cfg                Config
	pmu                sync.Mutex
	built              map[string]builtProvider
	providerSettingsMu sync.Mutex
	modelProfileMu     sync.Mutex
	providerUI         providerUI
	providerInit       *pendingProviderInit
	draftProviderInit  *draftProviderInit
	mu                 sync.Mutex
	active             map[string]context.CancelFunc
	wg                 sync.WaitGroup
	tmu                sync.Mutex
	reg                *ops.Registry
	scheduleMu         sync.Mutex // Serializes timer claims and task edits, pauses and resumes.
	polling            map[string]bool
}

// New creates a Core. Call Recover before starting the scheduler.
func New(cfg Config) *Core {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Grace == 0 {
		cfg.Grace = time.Minute
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Core{cfg: cfg, active: map[string]context.CancelFunc{}, polling: map[string]bool{}}
}

func (c *Core) now() time.Time { return c.cfg.Now().UTC() }

// Ops returns the operation catalog, including published tools.
func (c *Core) Ops() ([]workflow.OpSpec, error) {
	reg, err := c.registry()
	if err != nil {
		return nil, err
	}
	return reg.List(), nil
}

// Recover marks runs left over from a previous process as interrupted.
func (c *Core) Recover() ([]string, error) {
	ids, err := c.cfg.Store.RecoverInterrupted(c.now())
	for _, id := range ids {
		c.cfg.Logf("run %s marked interrupted after restart", id)
	}
	return ids, err
}

// Review validates a definition and describes it without storing anything.
func (c *Core) Review(def workflow.Definition) (workflow.Definition, workflow.Review, error) {
	reg, err := c.registry()
	if err != nil {
		return def, workflow.Review{}, err
	}
	return reviewWith(def, reg)
}

func reviewWith(def workflow.Definition, reg *ops.Registry) (workflow.Definition, workflow.Review, error) {
	norm, err := workflow.Validate(def, reg)
	if err != nil {
		return norm, workflow.Review{}, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	return norm, workflow.BuildReview(norm, reg), nil
}

// TaskView is a task with its current definition.
type TaskView struct {
	store.Task
	Definition  workflow.Definition `json:"definition"`
	ContentHash string              `json:"content_hash"`
	ApprovedAt  time.Time           `json:"approved_at"`
	Active      []string            `json:"active_runs"`
}

// RegisterResult is returned by Create and Edit.
type RegisterResult struct {
	Task   TaskView        `json:"task"`
	Review workflow.Review `json:"review"`
	// Change is "created", "new_version" or "schedule_only".
	Change string `json:"change"`
}

// Create registers a new task. Registering approves its first version.
func (c *Core) Create(def workflow.Definition, approvedBy string) (RegisterResult, error) {
	norm, review, err := c.Review(def)
	if err != nil {
		return RegisterResult{}, err
	}
	now := c.now()
	next, err := trigger.FirstFire(norm.Trigger, now)
	if err != nil {
		return RegisterResult{}, errf(CodeInvalid, "%v", err)
	}
	t := store.Task{ID: store.NewID("t_"), Name: norm.Name, Status: store.TaskActive, CurrentVersion: 1,
		Trigger: norm.Trigger, NextFireAt: next, CreatedAt: now, UpdatedAt: now}
	if err := c.cfg.Store.CreateTask(t, norm, review.ContentHash, approvedBy); err != nil {
		return RegisterResult{}, wrapStore(err, "task")
	}
	view, err := c.Get(t.ID)
	return RegisterResult{Task: view, Review: review, Change: "created"}, err
}

// Edit replaces a task's definition. If the runnable content (steps and
// pinned operation versions) is unchanged, only the name and schedule
// change and the existing approval is kept. Otherwise a new version is
// created and approved; runs already in progress keep their version.
func (c *Core) Edit(ref string, def workflow.Definition, approvedBy string) (RegisterResult, error) {
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	t, err := c.cfg.Store.GetTask(ref)
	if err != nil || t.Status == store.TaskDeleted {
		return RegisterResult{}, errf(CodeNotFound, "task %q not found", ref)
	}
	cur, err := c.cfg.Store.GetVersion(t.ID, t.CurrentVersion)
	if err != nil {
		return RegisterResult{}, err
	}
	norm, review, err := c.Review(def)
	if err != nil {
		return RegisterResult{}, err
	}
	now := c.now()
	if trigger.Reconfigured(t.Trigger, norm.Trigger) {
		t.NextFireAt, err = trigger.FirstFire(norm.Trigger, now)
		if err != nil {
			return RegisterResult{}, errf(CodeInvalid, "%v", err)
		}
		if t.Status == store.TaskPaused && norm.Trigger.Type != "at" {
			t.NextFireAt = nil
		}
	}
	t.Name, t.Trigger = norm.Name, norm.Trigger
	change := "schedule_only"
	if review.ContentHash == cur.ContentHash {
		err = c.cfg.Store.UpdateSchedule(t, norm, now)
	} else {
		change = "new_version"
		_, err = c.cfg.Store.AddVersion(t, norm, review.ContentHash, approvedBy, now)
	}
	if err != nil {
		return RegisterResult{}, wrapStore(err, "task")
	}
	// Cursors and item IDs of a source the trigger no longer uses are never read again.
	if err := c.cfg.Store.PruneSources(t.ID, sourceKey(t.Trigger)); err != nil {
		c.cfg.Logf("task %s: prune sources: %v", t.ID, err)
	}
	view, err := c.Get(t.ID)
	return RegisterResult{Task: view, Review: review, Change: change}, err
}

// Get returns a task by ID or name.
func (c *Core) Get(ref string) (TaskView, error) {
	t, err := c.cfg.Store.GetTask(ref)
	if err != nil {
		return TaskView{}, wrapStore(err, fmt.Sprintf("task %q", ref))
	}
	v, err := c.cfg.Store.GetVersion(t.ID, t.CurrentVersion)
	if err != nil {
		return TaskView{}, err
	}
	view := TaskView{Task: t, Definition: v.Definition, ContentHash: v.ContentHash, ApprovedAt: v.ApprovedAt, Active: []string{}}
	runs, err := c.cfg.Store.ListRuns(t.ID, 20)
	if err != nil {
		return view, err
	}
	for _, r := range runs {
		if r.Status == runner.StatusRunning {
			view.Active = append(view.Active, r.ID)
		}
	}
	return view, nil
}

// List lists tasks.
func (c *Core) List(includeDeleted bool) ([]store.Task, error) {
	return c.cfg.Store.ListTasks(includeDeleted)
}

func (c *Core) liveTask(ref string) (store.Task, error) {
	t, err := c.cfg.Store.GetTask(ref)
	if err != nil || t.Status == store.TaskDeleted {
		return t, errf(CodeNotFound, "task %q not found", ref)
	}
	return t, nil
}

// Pause disables a task's trigger. The definition, state and history stay.
func (c *Core) Pause(ref string) (TaskView, error) {
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	t, err := c.liveTask(ref)
	if err != nil {
		return TaskView{}, err
	}
	var pending *time.Time
	if t.Trigger.Type == "at" {
		pending = t.NextFireAt
	}
	if err := c.cfg.Store.SetStatus(t.ID, store.TaskPaused, pending, c.now()); err != nil {
		return TaskView{}, wrapStore(err, "task")
	}
	return c.Get(t.ID)
}

// Resume re-enables a paused task. Triggers that fell due while it was
// paused are not caught up.
func (c *Core) Resume(ref string) (TaskView, error) {
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	t, err := c.liveTask(ref)
	if err != nil {
		return TaskView{}, err
	}
	if t.Status == store.TaskActive {
		return c.Get(t.ID)
	}
	now := c.now()
	var next *time.Time
	if t.Trigger.Type == "at" {
		if t.NextFireAt != nil && t.NextFireAt.After(now) {
			next = t.NextFireAt
		}
	} else if next, err = trigger.FirstFire(t.Trigger, now); err != nil {
		return TaskView{}, err
	}
	if err := c.cfg.Store.SetStatus(t.ID, store.TaskActive, next, now); err != nil {
		return TaskView{}, wrapStore(err, "task")
	}
	return c.Get(t.ID)
}

// Delete removes a task's definition and trigger. Its run history stays
// readable. A run already in progress finishes on its version.
func (c *Core) Delete(ref string) (store.Task, error) {
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	t, err := c.liveTask(ref)
	if err != nil {
		return t, err
	}
	if err := c.cfg.Store.SetStatus(t.ID, store.TaskDeleted, nil, c.now()); err != nil {
		return t, wrapStore(err, "task")
	}
	if err := c.cfg.Store.PruneSources(t.ID, ""); err != nil {
		c.cfg.Logf("task %s: prune sources: %v", t.ID, err)
	}
	return c.cfg.Store.GetTask(t.ID)
}

// RunNow starts a manual run. The overlap policy applies: if a run is
// active, the request is recorded as skipped.
func (c *Core) RunNow(ref string) (store.Run, error) {
	t, err := c.liveTask(ref)
	if err != nil {
		return store.Run{}, err
	}
	now := c.now()
	return c.acceptTrigger(t, trigger.Event{TaskID: t.ID, Kind: "manual", OccurredAt: now, Occurrences: 1}, now)
}

// CancelRun requests cancellation of an active run. Later steps do not
// start; the run's record says whether a write step had already begun.
func (c *Core) CancelRun(id string) (store.Run, error) {
	run, err := c.cfg.Store.GetRun(id)
	if err != nil {
		return run, wrapStore(err, fmt.Sprintf("run %q", id))
	}
	c.mu.Lock()
	cancel, ok := c.active[id]
	c.mu.Unlock()
	if !ok || run.Status != runner.StatusRunning {
		return run, errf(CodeNotActive, "run %s is not active (status %s)", id, run.Status)
	}
	if err := c.cfg.Store.MarkCancelRequested(id); err != nil {
		return run, err
	}
	cancel()
	run.CancelRequested = true
	return run, nil
}

// GetRun returns one run with its steps.
func (c *Core) GetRun(id string) (store.Run, error) {
	r, err := c.cfg.Store.GetRun(id)
	return r, wrapStore(err, fmt.Sprintf("run %q", id))
}

// ListRuns lists runs, optionally for one task (by ID or live name; a
// deleted task's history is listed by ID).
func (c *Core) ListRuns(taskRef string, limit int) ([]store.Run, error) {
	id := ""
	if taskRef != "" {
		t, err := c.cfg.Store.GetTask(taskRef)
		if err != nil {
			return nil, wrapStore(err, fmt.Sprintf("task %q", taskRef))
		}
		id = t.ID
	}
	return c.cfg.Store.ListRuns(id, limit)
}

// WaitRun blocks until the run is no longer running or ctx ends.
func (c *Core) WaitRun(ctx context.Context, id string) (store.Run, error) {
	for {
		r, err := c.GetRun(id)
		if err != nil || r.Status != runner.StatusRunning {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Tick fires every due trigger. The scheduler loop calls it periodically;
// tests call it with a controlled clock.
func (c *Core) Tick() { c.tick(context.Background()) }

func (c *Core) tick(ctx context.Context) {
	now := c.now()
	if n, err := c.cfg.Store.ExpireDrafts(now.Add(-DraftTTL), now); err != nil {
		c.cfg.Logf("drafts: %v", err)
	} else if n > 0 {
		c.cfg.Logf("expired %d draft(s) untouched for %s", n, DraftTTL)
	}
	c.scheduleMu.Lock()
	defer c.scheduleMu.Unlock()
	now = c.now()
	due, err := c.cfg.Store.DueTasks(now)
	if err != nil {
		c.cfg.Logf("scheduler: %v", err)
		return
	}
	for _, t := range due {
		if t.Trigger.Type == "poll" && t.Trigger.Poll != nil {
			c.startPoll(ctx, t)
			continue
		}
		event, err := trigger.Due(t.ID, t.Trigger, *t.NextFireAt, now)
		if err == nil {
			_, err = c.acceptTrigger(t, event, now)
		}
		if err != nil {
			c.cfg.Logf("scheduler: task %s: %v", t.ID, err)
		}
	}
	c.drainEvents(now)
}

// acceptTrigger applies manager policy and dispatches the claimed version
// through the same execution path for manual and timer events.
func (c *Core) acceptTrigger(t store.Task, event trigger.Event, now time.Time) (store.Run, error) {
	claim := store.Claim{TaskID: event.TaskID, ExpectedNext: event.ExpectedNext, NewNext: event.Next,
		ScheduledFor: &event.OccurredAt, Now: now, Trigger: "schedule"}
	missed := event.Occurrences
	switch {
	case event.SourceKey != "":
		claim.Trigger = event.Kind
		claim.Observation = &store.Observation{SourceKey: event.SourceKey, Items: event.Items,
			Cursor: event.Cursor, Baseline: event.Baseline}
		claim.SourceVersion = t.CurrentVersion
		missed = 0
	case event.Kind == "manual":
		claim.Trigger = "manual"
		missed = 0
	case now.Sub(event.OccurredAt) <= c.cfg.Grace:
		missed--
	case t.Trigger.Missed == "skip":
		claim.SkipReason = fmt.Sprintf("missed %d trigger(s) while the service was not running; policy is skip", missed)
	default:
		claim.Trigger = "catch_up"
	}
	run, claimed, err := c.cfg.Store.ClaimRun(claim)
	if err != nil || !claimed {
		return run, wrapStore(err, "task")
	}
	run.TaskName = t.Name
	if missed > 0 && run.Status == runner.StatusRunning {
		c.cfg.Logf("task %s: %d missed trigger(s) handled by run %s", t.ID, missed, run.ID)
	}
	if run.Status == runner.StatusRunning {
		c.start(run)
	} else if event.Kind != "manual" {
		c.cfg.Logf("task %s: trigger skipped: %s", t.ID, run.Reason)
	}
	return run, nil
}

func (c *Core) start(run store.Run) {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.active[run.ID] = cancel
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() {
			c.mu.Lock()
			delete(c.active, run.ID)
			c.mu.Unlock()
			cancel()
		}()
		c.execute(ctx, run)
	}()
}

func (c *Core) execute(ctx context.Context, run store.Run) {
	fail := func(err error) {
		res := runner.Result{Status: runner.StatusFailed, Error: err.Error(), UsageComplete: true, Outputs: []any{}}
		if ferr := c.cfg.Store.FinishRun(run, res, c.now()); ferr != nil {
			c.cfg.Logf("run %s: %v", run.ID, ferr)
		}
	}
	v, err := c.cfg.Store.GetVersion(run.TaskID, run.Version)
	if err != nil {
		fail(fmt.Errorf("load version %d: %w", run.Version, err))
		return
	}
	state, err := c.cfg.Store.LoadState(run.TaskID)
	if err != nil {
		fail(fmt.Errorf("load task state: %w", err))
		return
	}
	reg, err := c.registry()
	if err != nil {
		fail(fmt.Errorf("load operation catalog: %w", err))
		return
	}
	r := &runner.Runner{
		Ops:        reg,
		Code:       c.codeConfig(),
		Provider:   c.runtimeRouter(),
		RetryDelay: 500 * time.Millisecond,
		Now:        c.now,
		Progress: func(rec runner.StepRecord) {
			if err := c.cfg.Store.RecordStep(run.ID, rec); err != nil {
				c.cfg.Logf("run %s: record step: %v", run.ID, err)
			}
		},
	}
	var inputs map[string]map[string]any
	if v.Definition.Trigger.Type == "poll" || v.Definition.Trigger.Type == "listener" {
		inputs = eventInputs(run.EventItems)
	}
	res := r.RunWithInputs(ctx, v.Definition, state, inputs)
	if err := c.cfg.Store.FinishRun(run, res, c.now()); err != nil {
		c.cfg.Logf("run %s: finish: %v", run.ID, err)
		return
	}
	usage := "unknown"
	if res.UsageComplete {
		usage = fmt.Sprintf("%d in / %d out", res.InputTokens, res.OutputTokens)
	}
	c.cfg.Logf("run %s (task %s v%d, %s): %s; model calls %d; tokens %s", run.ID, run.TaskID, run.Version, run.Trigger, res.Status, res.ModelCalls, usage)
}

// Shutdown waits for active runs to finish until ctx ends. Runs still going
// when the process exits are marked interrupted on the next start.
func (c *Core) Shutdown(ctx context.Context) {
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Wait blocks until all runs started so far have finished (for tests).
func (c *Core) Wait() { c.wg.Wait() }

// RunScheduler calls Tick every interval until ctx ends.
func (c *Core) RunScheduler(ctx context.Context, interval time.Duration) {
	c.tick(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.tick(ctx)
		}
	}
}
