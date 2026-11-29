package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/trigger"
	"github.com/tangcent/sagitta/internal/workflow"
)

// DraftTTL is how long an untouched draft lives.
const DraftTTL = 14 * 24 * time.Hour

// planTimeout bounds one planning step, including retries.
const planTimeout = 5 * time.Minute

// NextAction tells a caller what to do with a draft next.
type NextAction struct {
	// Type is plan, install, choose, sign_in, review or none.
	Type    string   `json:"type"`
	Message string   `json:"message"`
	Options []string `json:"options,omitempty"`
	// PlannerSetup identifies a missing planner configuration.
	PlannerSetup bool   `json:"planner_setup,omitempty"`
	URL          string `json:"url,omitempty"`
	// Call is the CLI command that submits the answer.
	Call string `json:"call,omitempty"`
	// Connections lists, for sign_in, each integration to sign in to,
	// why, and how.
	Connections []ConnectionNeed `json:"connections,omitempty"`
	// Install describes, for install, what would be installed, why, and
	// the commands for each place it can go.
	Install *InstallNeed `json:"install,omitempty"`
	// Candidates are, for a choose between installable entries, what each
	// one is.
	Candidates []catalog.Summary `json:"candidates,omitempty"`
	// Decline is the command that declines an installation.
	Decline string `json:"decline,omitempty"`
}

// DraftView is the response for every draft operation. Its first five
// fields are the shape documented in docs/task-creation.md.
type DraftView struct {
	RuntimeProviders []string             `json:"runtime_providers,omitempty"`
	ProviderGuidance []ProviderGuidance   `json:"provider_guidance,omitempty"`
	DraftID          string               `json:"draft_id"`
	Revision         int                  `json:"revision"`
	State            string               `json:"state"`
	NextAction       NextAction           `json:"next_action"`
	Summary          string               `json:"summary"`
	TaskID           string               `json:"task_id,omitempty"`
	Request          string               `json:"request"`
	PlannedBy        string               `json:"planned_by"`
	Review           *workflow.Review     `json:"review,omitempty"`
	Definition       *workflow.Definition `json:"definition,omitempty"`
	Tools            []ToolProposal       `json:"tools,omitempty"`
	Conversation     []store.Turn         `json:"conversation"`
	Planner          store.PlannerUsage   `json:"planner"`
	Error            string               `json:"error,omitempty"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
	ExpiresAt        *time.Time           `json:"expires_at,omitempty"`
}

func viewDraft(d store.Draft) DraftView {
	v := DraftView{DraftID: d.ID, Revision: d.Revision, State: d.State, Summary: d.Body.Summary, TaskID: d.TaskID,
		Request: d.Body.Request, PlannedBy: d.Body.PlannedBy, Conversation: d.Body.Conversation, Planner: d.Body.Planner, Error: d.Body.Error,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	if v.Conversation == nil {
		v.Conversation = []store.Turn{}
	}
	_ = json.Unmarshal(d.Body.NextAction, &v.NextAction)
	if needsPlannerSetup(d) {
		v.NextAction = NextAction{Type: "choose", PlannerSetup: true,
			Message: "Choose a model account to plan this workflow: open this draft in the Sagitta dashboard, " +
				"or run `sagitta provider add <type> --planner`, then run the call below to continue.",
			Call: fmt.Sprintf("sagitta draft retry-plan %s --revision %d", d.ID, d.Revision)}
	}
	if v.NextAction.Type == "" {
		v.NextAction.Type = "none"
	}
	if len(d.Body.Review) > 0 {
		var r workflow.Review
		if json.Unmarshal(d.Body.Review, &r) == nil {
			v.Review = &r
		}
	}
	if len(d.Body.Tools) > 0 {
		_ = json.Unmarshal(d.Body.Tools, &v.Tools)
	}
	if len(d.Body.Definition) > 0 {
		var def workflow.Definition
		if json.Unmarshal(d.Body.Definition, &def) == nil {
			v.Definition = &def
		}
	}
	if d.State != store.DraftRegistered && d.State != store.DraftExpired {
		e := d.UpdatedAt.Add(DraftTTL)
		v.ExpiresAt = &e
	}
	return v
}

func (c *Core) staleErr(id string) error {
	cur, err := c.GetDraft(id)
	if err != nil {
		return err
	}
	return &Error{Code: CodeStale, Message: fmt.Sprintf("draft %s changed since that revision; it is now at revision %d (%s)", id, cur.Revision, cur.State), Current: cur}
}

// Planner modes for CreateDraft.
const (
	PlanByService = "service"
	PlanByAgent   = "agent"
)

// CreateDraft starts a draft from a request. With taskRef, the draft edits
// that task, starting from its current version. mode chooses who plans:
// "service" calls the configured planner provider; "agent" leaves planning
// to the calling agent session, which reads the brief and submits the
// workflow. An empty mode uses the service planner when one is configured
// and the agent otherwise.
func (c *Core) CreateDraft(ctx context.Context, request, taskRef, mode string) (DraftView, error) {
	if strings.TrimSpace(request) == "" {
		return DraftView{}, errf(CodeInvalid, "request is required")
	}
	if mode == "" {
		mode = PlanByAgent
		if ok, err := c.plannerConfigured(); err != nil {
			return DraftView{}, err
		} else if ok {
			mode = PlanByService
		}
	}
	if mode != PlanByService && mode != PlanByAgent {
		return DraftView{}, errf(CodeInvalid, "planner must be %q or %q", PlanByService, PlanByAgent)
	}
	now := c.now()
	d := store.Draft{ID: store.NewID("d_"), Revision: 1, State: store.DraftPlanning, CreatedAt: now, UpdatedAt: now,
		Body: store.DraftBody{Request: request, PlannedBy: mode, Conversation: []store.Turn{{Role: "user", Text: request, At: now}}, Planner: store.PlannerUsage{UsageComplete: true}}}
	if taskRef != "" {
		t, err := c.liveTask(taskRef)
		if err != nil {
			return DraftView{}, err
		}
		d.TaskID, d.Body.BaseVersion = t.ID, t.CurrentVersion
	}
	if mode == PlanByAgent {
		awaitAgent(&d, d.Revision)
	}
	if err := c.cfg.Store.InsertDraft(d); err != nil {
		return DraftView{}, err
	}
	if mode == PlanByAgent {
		return viewDraft(d), nil
	}
	return c.planDraft(ctx, d)
}

// awaitAgent marks an agent-planned draft as waiting for the workflow. rev
// is the revision the draft will have once stored.
func awaitAgent(d *store.Draft, rev int) {
	d.State = store.DraftNeedsInput
	d.Body.NextAction, _ = json.Marshal(NextAction{Type: "plan",
		Message: fmt.Sprintf("Plan this task in your agent session: read the brief with `sagitta draft brief %s`, write the workflow, then submit it.", d.ID),
		Call:    fmt.Sprintf("sagitta draft submit %s --revision %d -f <workflow.json> --summary <summary>", d.ID, rev)})
}

// AgentBrief is what an agent session needs to plan a draft itself.
type AgentBrief struct {
	DraftID  string        `json:"draft_id"`
	Revision int           `json:"revision"`
	Guide    string        `json:"guide"`
	Input    planner.Input `json:"input"`
	Submit   string        `json:"submit"`
	// Installable lists capabilities Sagitta can offer to install. Ask for
	// one with Require when the catalog has nothing that covers a need.
	Installable []catalog.Summary `json:"installable"`
	Require     string            `json:"require"`
}

// Brief returns the planning brief for a draft.
func (c *Core) Brief(id string) (AgentBrief, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return AgentBrief{}, err
	}
	in, err := c.plannerInput(d)
	if err != nil {
		return AgentBrief{}, err
	}
	b := AgentBrief{DraftID: d.ID, Revision: d.Revision, Guide: planner.AgentIntro + planner.Guide + agentInstallGuide, Input: in,
		Submit:      fmt.Sprintf("sagitta draft submit %s --revision %d -f <workflow.json> --summary <summary>", d.ID, d.Revision),
		Require:     fmt.Sprintf("sagitta draft require %s --revision %d --capability=<name or capability> --reason=<why the task needs it>", d.ID, d.Revision),
		Installable: []catalog.Summary{}}
	for _, e := range c.installable() {
		b.Installable = append(b.Installable, e.Summary())
	}
	return b, nil
}

// SubmitDraft accepts a workflow planned outside the service (by an agent
// session) for the draft. It is validated like planner output; on success
// the draft is ready for review.
func (c *Core) SubmitDraft(id string, revision int, def workflow.Definition, summary string, proposed []tools.Def) (DraftView, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	if d.Revision != revision {
		return DraftView{}, c.staleErr(id)
	}
	switch d.State {
	case store.DraftNeedsInput, store.DraftReadyForReview:
	default:
		return DraftView{}, errf(CodeInvalid, "draft %s is %s; a workflow can be submitted only while it needs input or is ready for review", id, d.State)
	}
	if strings.TrimSpace(summary) == "" {
		return DraftView{}, errf(CodeInvalid, "a summary is required: two or three plain sentences for the person approving the task")
	}
	norm, review, props, err := c.reviewDraftProposal(d, def, proposed)
	if err != nil {
		return DraftView{}, err
	}
	now := c.now()
	next := revision + 1
	d.Body.Tools = encodeDraftTools(props)
	d.State, d.UpdatedAt, d.Body.Summary, d.Body.Error, d.Body.PlannedBy = store.DraftReadyForReview, now, summary, "", PlanByAgent
	d.Body.Definition, _ = json.Marshal(norm)
	d.Body.Review, _ = json.Marshal(review)
	d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "agent", Text: summary, At: now})
	d.Body.NextAction, _ = json.Marshal(NextAction{Type: "review",
		Message: "Review the trigger, steps and effects. Register to approve this version, test it first, or submit a revised workflow.",
		Call:    fmt.Sprintf("sagitta draft register %s --revision %d", d.ID, next)})
	if err := c.requireSignIn(&d, review, next); err != nil {
		return DraftView{}, err
	}
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(id)
		}
		return DraftView{}, err
	}
	c.cfg.Logf("draft %s: workflow submitted by agent session", d.ID)
	return viewDraft(d), nil
}

// Match the persisted error so drafts saved before planner setup guidance can resume too.
func needsPlannerSetup(d store.Draft) bool {
	return d.State == store.DraftNeedsInput && d.Body.PlannedBy == PlanByService && d.Body.Error == plannerNotConfigured
}

// RetryDraftPlan resumes a service draft after planner configuration without
// adding a user turn.
func (c *Core) RetryDraftPlan(ctx context.Context, id string, revision int) (DraftView, error) {
	return c.continueDraftPlan(ctx, id, revision, "")
}

// AnswerDraft adds the user's answer (or a requested change) to the draft
// and plans again. revision must be the one the caller last saw.
func (c *Core) AnswerDraft(ctx context.Context, id string, revision int, text string) (DraftView, error) {
	if strings.TrimSpace(text) == "" {
		return DraftView{}, errf(CodeInvalid, "answer text is required")
	}
	return c.continueDraftPlan(ctx, id, revision, text)
}

func (c *Core) continueDraftPlan(ctx context.Context, id string, revision int, text string) (DraftView, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	if d.Revision != revision {
		return DraftView{}, c.staleErr(id)
	}
	switch d.State {
	case store.DraftExpired:
		return DraftView{}, errf(CodeInvalid, "draft %s expired; start a new one", id)
	case store.DraftRegistered:
		return DraftView{}, errf(CodeInvalid, "draft %s is already registered; start a new draft with --task %s to change the task", id, d.TaskID)
	case store.DraftPlanning:
		return DraftView{}, c.staleErr(id)
	}
	if text == "" && !needsPlannerSetup(d) {
		return DraftView{}, errf(CodeInvalid, "draft %s is not waiting for planner setup", id)
	}
	now := c.now()
	d.State, d.UpdatedAt, d.Body.Error = store.DraftPlanning, now, ""
	if text != "" {
		d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "user", Text: text, At: now})
	}
	agent := d.Body.PlannedBy == PlanByAgent
	if agent {
		// The answer is recorded for the agent, which sees it in the brief.
		awaitAgent(&d, revision+1)
	}
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(id)
		}
		return DraftView{}, err
	}
	if agent {
		return viewDraft(d), nil
	}
	return c.planDraft(ctx, d)
}

// planDraft runs the planner for a draft already stored in state planning
// and stores the outcome. Planning finishes even if the caller goes away.
func (c *Core) planDraft(ctx context.Context, d store.Draft) (DraftView, error) {
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), planTimeout)
	defer cancel()
	expected := d.Revision
	next := expected + 1
	setAction := func(a NextAction) { d.Body.NextAction, _ = json.Marshal(a) }

	res, review, proposed, err := c.runPlanner(pctx, d)
	d.Body.Planner.Calls += res.Usage.Calls
	if res.Usage.ModelUsed != (model.Selection{}) {
		d.Body.Planner.ModelUsed = res.Usage.ModelUsed
	}
	d.Body.Planner.InputTokens += res.Usage.InputTokens
	d.Body.Planner.OutputTokens += res.Usage.OutputTokens
	if res.Usage.Calls > 0 && !res.Usage.UsageComplete {
		d.Body.Planner.UsageComplete = false
	}
	now := c.now()
	d.UpdatedAt = now
	answer := fmt.Sprintf("sagitta draft answer %s --revision %d --text <answer>", d.ID, next)
	switch {
	case err != nil:
		d.State, d.Body.Error = store.DraftNeedsInput, err.Error()
		setAction(NextAction{Type: "choose", Message: "Planning failed: " + err.Error() + ". Answer to try again, or rephrase the request.", Options: []string{"retry"}, Call: answer})
	case res.Status == "needs_input":
		d.State = store.DraftNeedsInput
		if res.Summary != "" {
			d.Body.Summary = res.Summary
		}
		d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "planner", Text: res.Question, At: now})
		setAction(NextAction{Type: "choose", Message: res.Question, Options: res.Options, Call: answer})
	default:
		def := res.Definition
		d.Body.Tools = encodeDraftTools(proposed)
		d.State, d.Body.Summary = store.DraftReadyForReview, res.Summary
		d.Body.Definition, _ = json.Marshal(def)
		d.Body.Review, _ = json.Marshal(review)
		d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "planner", Text: res.Summary, At: now})
		setAction(NextAction{Type: "review",
			Message: "Review the trigger, steps and effects. Register to approve this version, test it first, or answer with a change.",
			Call:    fmt.Sprintf("sagitta draft register %s --revision %d", d.ID, next)})
		if err := c.requireSignIn(&d, review, next); err != nil {
			return DraftView{}, err
		}
	}
	usage := "unknown"
	if res.Usage.UsageComplete {
		usage = fmt.Sprintf("%d in / %d out", res.Usage.InputTokens, res.Usage.OutputTokens)
	}
	c.cfg.Logf("draft %s: planned (%s); planner calls %d; tokens %s", d.ID, d.State, res.Usage.Calls, usage)
	if uerr := c.cfg.Store.UpdateDraft(&d, expected); uerr != nil {
		if errors.Is(uerr, store.ErrStale) {
			return DraftView{}, c.staleErr(d.ID)
		}
		return DraftView{}, uerr
	}
	return viewDraft(d), nil
}

func encodeDraftTools(proposed []ToolProposal) json.RawMessage {
	if len(proposed) == 0 {
		return nil
	}
	raw, _ := json.Marshal(proposed)
	return raw
}

// reviewDraftProposal gives both planners draft authority. The registry
// extended with proposed tools is local to validation and review.
func (c *Core) reviewDraftProposal(d store.Draft, def workflow.Definition, proposed []tools.Def) (workflow.Definition, workflow.Review, []ToolProposal, error) {
	reg, props, err := c.propose(proposed)
	if err != nil {
		return workflow.Definition{}, workflow.Review{}, nil, err
	}
	norm, review, err := reviewWith(def, reg)
	if err != nil {
		return norm, review, props, err
	}
	if err := c.checkDraftTrigger(d, norm.Trigger); err != nil {
		return norm, review, props, err
	}
	if len(props) == 0 {
		return norm, review, props, nil
	}
	// Keep only proposals the workflow or another used proposal depends on.
	used := make(map[string]bool)
	for _, ref := range review.Dependencies {
		used[ref] = true
	}
	keep := make([]bool, len(props))
	for i := len(props) - 1; i >= 0; i-- {
		if used[props[i].Review.Ref] {
			keep[i] = true
			for _, ref := range props[i].Def.Permissions.Ops {
				used[ref] = true
			}
		}
	}
	out := props[:0]
	for i, prop := range props {
		if keep[i] {
			out = append(out, prop)
		}
	}
	return norm, review, out, nil
}

// checkDraftTrigger catches a past one-time date before review or tool publication.
func (c *Core) checkDraftTrigger(d store.Draft, t workflow.Trigger) error {
	if t.Type != "at" {
		return nil
	}
	if d.TaskID != "" {
		task, err := c.liveTask(d.TaskID)
		if err != nil {
			return err
		}
		if !trigger.Reconfigured(task.Trigger, t) {
			return nil
		}
	}
	if _, err := trigger.FirstFire(t, c.now()); err != nil {
		return errf(CodeInvalid, "%v", err)
	}
	return nil
}

func (c *Core) runPlanner(ctx context.Context, d store.Draft) (planner.Result, workflow.Review, []ToolProposal, error) {
	prov, err := c.plannerProvider()
	if err != nil {
		return planner.Result{Usage: planner.Usage{UsageComplete: true}}, workflow.Review{}, nil, err
	}
	in, err := c.plannerInput(d)
	if err != nil {
		return planner.Result{}, workflow.Review{}, nil, err
	}
	var review workflow.Review
	var proposed []ToolProposal
	p := &planner.Planner{Provider: prov, Probe: c.probePlannerCapability, ValidateProposal: func(def workflow.Definition, defs []tools.Def) (workflow.Definition, error) {
		norm, checkedReview, checkedTools, err := c.reviewDraftProposal(d, def, defs)
		if err == nil {
			review, proposed = checkedReview, checkedTools
		}
		return norm, err
	}}
	result, err := p.Plan(ctx, in)
	return result, review, proposed, err
}

func (c *Core) plannerInput(d store.Draft) (planner.Input, error) {
	sources, err := c.Sources()
	if err != nil {
		return planner.Input{}, err
	}
	reg, err := c.registry()
	if err != nil {
		return planner.Input{}, err
	}
	sk, err := c.plannerSkills()
	if err != nil {
		return planner.Input{}, err
	}
	in := planner.Input{Request: d.Body.Request, Sources: sources, EventSources: c.cfg.EventSources, Skills: sk, TimeZone: c.cfg.TimeZone, Now: c.now()}
	for _, entry := range c.installable() {
		in.Installable = append(in.Installable, entry.Summary())
	}
	connections, err := c.Connections()
	if err != nil {
		return planner.Input{}, err
	}
	for _, connection := range connections {
		in.Connections = append(in.Connections, planner.ConnectionHint{Name: connection.Name, Title: connection.Title, Host: connection.Host})
	}
	if in.TimeZone == "" {
		in.TimeZone = "UTC"
	}
	for _, t := range d.Body.Conversation[1:] {
		in.Conversation = append(in.Conversation, planner.Turn{Role: t.Role, Text: t.Text})
	}
	if len(d.Body.Definition) > 0 {
		// Continue from the last reviewed draft, including draft-only tools
		// that the revised workflow still needs.
		var prev workflow.Definition
		if err := json.Unmarshal(d.Body.Definition, &prev); err != nil {
			return planner.Input{}, err
		}
		in.CurrentWorkflow = &prev
		stored, err := readDraftToolProposals(d)
		if err != nil {
			return planner.Input{}, err
		}
		in.CurrentTools = toolDefinitions(stored)
	} else if d.TaskID != "" {
		v, err := c.cfg.Store.GetVersion(d.TaskID, d.Body.BaseVersion)
		if err != nil {
			return planner.Input{}, err
		}
		in.CurrentWorkflow = &v.Definition
	}
	in.Catalog = planningOperations(reg, pinnedOperations(in.CurrentWorkflow))
	return in, nil
}

func (c *Core) loadDraft(id string) (store.Draft, error) {
	d, err := c.cfg.Store.GetDraft(id)
	if err != nil {
		return d, wrapStore(err, fmt.Sprintf("draft %q", id))
	}
	if d.State != store.DraftRegistered && d.State != store.DraftExpired && c.now().Sub(d.UpdatedAt) > DraftTTL {
		if _, err := c.cfg.Store.ExpireDrafts(c.now().Add(-DraftTTL), c.now()); err != nil {
			return d, err
		}
		return c.loadDraft(id)
	}
	return d, nil
}

// GetDraft returns a draft.
func (c *Core) GetDraft(id string) (DraftView, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	return viewDraft(d), nil
}

// ListDrafts lists recent drafts.
func (c *Core) ListDrafts(limit int) ([]DraftView, error) {
	now := c.now()
	if _, err := c.cfg.Store.ExpireDrafts(now.Add(-DraftTTL), now); err != nil {
		return nil, err
	}
	ds, err := c.cfg.Store.ListDrafts(limit)
	if err != nil {
		return nil, err
	}
	out := make([]DraftView, len(ds))
	for i, d := range ds {
		out[i] = viewDraft(d)
	}
	return out, nil
}

// RegisterDraft registers the reviewed workflow, which approves that
// version. For an edit draft it goes through Edit, so a schedule-only
// change keeps the task's existing approval.
func (c *Core) RegisterDraft(id string, revision int) (DraftView, *RegisterResult, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, nil, err
	}
	if d.Revision != revision {
		return DraftView{}, nil, c.staleErr(id)
	}
	if d.State != store.DraftReadyForReview {
		return DraftView{}, nil, errf(CodeInvalid, "draft %s is %s, not ready_for_review", id, d.State)
	}
	var def workflow.Definition
	if err := json.Unmarshal(d.Body.Definition, &def); err != nil {
		return DraftView{}, nil, err
	}
	if err := c.checkDraftTrigger(d, def.Trigger); err != nil {
		return viewDraft(d), nil, err
	}
	var review workflow.Review
	_ = json.Unmarshal(d.Body.Review, &review)
	blocked := d
	if err := c.requireSignIn(&blocked, review, revision+1); err != nil {
		return DraftView{}, nil, err
	}
	if blocked.State == store.DraftNeedsInput {
		// A connection was removed or stopped working after review.
		blocked.UpdatedAt = c.now()
		if err := c.cfg.Store.UpdateDraft(&blocked, revision); err != nil {
			if errors.Is(err, store.ErrStale) {
				return DraftView{}, nil, c.staleErr(id)
			}
			return DraftView{}, nil, err
		}
		v := viewDraft(blocked)
		return v, nil, &Error{Code: CodeSignIn, Message: v.NextAction.Message, Current: v}
	}
	// Claim the draft first so two clients cannot both register it.
	claimed := d
	claimed.State, claimed.UpdatedAt = store.DraftRegistered, c.now()
	claimed.Body.NextAction, _ = json.Marshal(NextAction{Type: "none", Message: "Registered."})
	if err := c.cfg.Store.UpdateDraft(&claimed, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, nil, c.staleErr(id)
		}
		return DraftView{}, nil, err
	}
	var res RegisterResult
	err = c.publishDraftTools(d)
	if err == nil && d.TaskID != "" {
		res, err = c.Edit(d.TaskID, def, "draft:"+id)
	} else if err == nil {
		res, err = c.Create(def, "draft:"+id)
	}
	if err != nil {
		// Give the draft back so the user can fix the problem and retry.
		back := claimed
		back.State, back.UpdatedAt, back.Body.Error = store.DraftReadyForReview, c.now(), err.Error()
		back.Body.NextAction, _ = json.Marshal(NextAction{Type: "review", Message: "Registration failed: " + err.Error() + ". Answer with a change, then register again.",
			Call: fmt.Sprintf("sagitta draft answer %s --revision %d --text <change>", id, claimed.Revision+1)})
		if uerr := c.cfg.Store.UpdateDraft(&back, claimed.Revision); uerr != nil {
			c.cfg.Logf("draft %s: restore after failed registration: %v", id, uerr)
		}
		return viewDraft(back), nil, err
	}
	claimed.TaskID = res.Task.ID
	claimed.Body.NextAction, _ = json.Marshal(NextAction{Type: "none", Message: fmt.Sprintf("Registered as task %s, version %d.", res.Task.ID, res.Task.CurrentVersion)})
	if err := c.cfg.Store.UpdateDraft(&claimed, claimed.Revision); err != nil {
		c.cfg.Logf("draft %s: record task id: %v", id, err)
	}
	return viewDraft(claimed), &res, nil
}

// CodeDraftTestWrites means a test requires confirmation of its external effects.
const CodeDraftTestWrites = "write_confirmation_required"

// DraftTestOptions controls a single draft test run. A write-capable test
// requires the revision of the workflow the caller reviewed.
type DraftTestOptions struct {
	Revision    int  `json:"revision,omitempty"`
	AllowWrites bool `json:"allow_writes,omitempty"`
}

// TestDraft runs a draft once without allowing external writes.
func (c *Core) TestDraft(ctx context.Context, id string) (runner.Result, error) {
	return c.TestDraftWithOptions(ctx, id, DraftTestOptions{})
}

// TestDraftWithOptions starts from empty task state and stores no run.
// Model steps still call the runtime provider.
func (c *Core) TestDraftWithOptions(ctx context.Context, id string, opts DraftTestOptions) (runner.Result, error) {
	if opts.Revision < 0 || (opts.AllowWrites && opts.Revision == 0) {
		return runner.Result{}, errf(CodeInvalid, "a positive revision is required to allow writes in a draft test")
	}
	d, err := c.loadDraft(id)
	if err != nil {
		return runner.Result{}, err
	}
	if opts.Revision != 0 && opts.Revision != d.Revision {
		return runner.Result{}, c.staleErr(id)
	}
	if opts.AllowWrites && d.State != store.DraftReadyForReview {
		return runner.Result{}, errf(CodeInvalid, "draft %s is %s; test writes require a draft ready for review", id, d.State)
	}
	if len(d.Body.Definition) == 0 {
		return runner.Result{}, errf(CodeInvalid, "draft %s has no workflow yet (state %s)", id, d.State)
	}
	var def workflow.Definition
	if err := json.Unmarshal(d.Body.Definition, &def); err != nil {
		return runner.Result{}, err
	}
	reg, _, err := c.draftTools(d)
	if err != nil {
		return runner.Result{}, err
	}
	if !opts.AllowWrites {
		if steps := draftTestWriteSteps(def, reg); len(steps) > 0 {
			return runner.Result{}, errf(CodeDraftTestWrites,
				"draft test did not run: steps %s can write outside Sagitta; review the effects, then pass --allow-writes --revision %d to run them",
				strings.Join(steps, ", "), d.Revision)
		}
	}
	r := &runner.Runner{Ops: reg, Code: c.codeConfig(), Provider: c.runtimeRouter(), RetryDelay: 500 * time.Millisecond, Now: c.now}
	var inputs map[string]map[string]any
	switch def.Trigger.Type {
	case "poll":
		items, _, err := c.checkPoll(ctx, *def.Trigger.Poll, "", reg)
		if err != nil {
			return runner.Result{}, err
		}
		inputs = eventInputs(items)
	case "listener":
		inputs = eventInputs(nil)
	}
	res := r.RunWithInputs(ctx, def, nil, inputs)
	res.State = nil
	return res, nil
}

func draftTestWriteSteps(def workflow.Definition, reg *ops.Registry) []string {
	checked := map[string]bool{}
	var mayWrite func(string) bool
	codeMayWrite := func(p coderun.Permissions) bool {
		if len(p.WriteHosts) > 0 {
			return true
		}
		for _, ref := range p.Ops {
			if mayWrite(ref) {
				return true
			}
		}
		return false
	}
	mayWrite = func(ref string) bool {
		if blocked, ok := checked[ref]; ok {
			return blocked
		}
		name, version := workflow.SplitOp(ref)
		spec, ok := reg.Lookup(name, version)
		if !ok {
			return true
		}
		if spec.Tool != nil {
			checked[ref] = true // Fail closed on a cyclic dependency.
			checked[ref] = codeMayWrite(spec.Tool.Permissions)
			return checked[ref]
		}
		// result.log emits into this test's ephemeral result only.
		if spec.Ref() == "result.log@1" {
			return false
		}
		switch spec.ExecutionEffect() {
		case workflow.EffectNone, workflow.EffectRead, workflow.EffectState:
			return false
		default:
			return true
		}
	}
	var steps []string
	for _, step := range def.Steps {
		switch {
		case step.Code != nil:
			if codeMayWrite(step.Code.Permissions) {
				steps = append(steps, step.ID)
			}
		case step.Model == nil:
			if mayWrite(step.Op) {
				steps = append(steps, step.ID)
			}
		}
	}
	return steps
}

func toolDefinitions(proposals []ToolProposal) []tools.Def {
	defs := make([]tools.Def, len(proposals))
	for i, p := range proposals {
		defs[i] = p.Def
	}
	return defs
}

func readDraftToolProposals(d store.Draft) ([]ToolProposal, error) {
	var stored []ToolProposal
	if len(d.Body.Tools) == 0 {
		return nil, nil
	}
	err := json.Unmarshal(d.Body.Tools, &stored)
	return stored, err
}

// draftTools re-checks a draft's proposed tools against the current
// catalog and returns the catalog extended with them.
func (c *Core) draftTools(d store.Draft) (*ops.Registry, []ToolProposal, error) {
	stored, err := readDraftToolProposals(d)
	if err != nil {
		return nil, nil, err
	}
	ext, props, err := c.propose(toolDefinitions(stored))
	if err != nil {
		return nil, nil, err
	}
	for i := range props {
		if props[i].Version != stored[i].Version || props[i].Existing != stored[i].Existing {
			return nil, nil, errf(CodeConflict, "tool %s changed since this draft was reviewed (it would now be version %d); submit the workflow again to review it", props[i].Def.Name, props[i].Version)
		}
	}
	return ext, props, nil
}

// publishDraftTools publishes a draft's new tool versions, approved by the
// draft, before its workflow is registered.
func (c *Core) publishDraftTools(d store.Draft) error {
	_, props, err := c.draftTools(d)
	if err != nil {
		return err
	}
	for _, p := range props {
		if _, _, err := c.publish(p, "draft:"+d.ID); err != nil {
			return err
		}
	}
	return nil
}

// CodeSignIn is returned when a draft cannot be registered until the user
// signs in to a connection it uses.
const CodeSignIn = "sign_in_required"

// requireSignIn checks the connections a reviewed workflow uses. If any is
// not signed in, the draft needs input with a sign_in action at revision
// next instead of the review action already set.
func (c *Core) requireSignIn(d *store.Draft, review workflow.Review, next int) error {
	if len(review.Connections) == 0 && len(review.CLIs) == 0 {
		return nil
	}
	needs, err := c.connectionNeeds(context.Background(), review.Connections)
	if err != nil {
		return err
	}
	needs = append(needs, c.cliNeeds(context.Background(), review.CLIs)...)
	if len(needs) == 0 {
		return nil
	}
	d.State = store.DraftNeedsInput
	d.Body.NextAction, _ = json.Marshal(signInAction(d.ID, next, needs))
	return nil
}

// RecheckDraft checks again the connections a draft is waiting for, after
// the user has signed in. When all are signed in the draft is ready for
// review again. If nothing changed, the draft and its revision stay as
// they were.
func (c *Core) RecheckDraft(id string, revision int) (DraftView, error) {
	return c.RecheckDraftWith(id, revision, "")
}

// RecheckDraftWith is RecheckDraft with a hint for an install action: the
// path where the caller found the program on its own PATH.
func (c *Core) RecheckDraftWith(id string, revision int, programHint string) (DraftView, error) {
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	if d.Revision != revision {
		return DraftView{}, c.staleErr(id)
	}
	var cur NextAction
	_ = json.Unmarshal(d.Body.NextAction, &cur)
	if d.State == store.DraftNeedsInput && cur.Type == "install" {
		return c.recheckInstall(d, cur, programHint)
	}
	if d.State != store.DraftNeedsInput || cur.Type != "sign_in" {
		return DraftView{}, errf(CodeInvalid, "draft %s is not waiting for a sign-in or an installation (state %s, next action %s)", id, d.State, cur.Type)
	}
	var review workflow.Review
	if err := json.Unmarshal(d.Body.Review, &review); err != nil {
		return DraftView{}, err
	}
	next := revision + 1
	d.State = store.DraftReadyForReview
	d.Body.NextAction, _ = json.Marshal(NextAction{Type: "review",
		Message: "Signed in. Review the trigger, steps and effects. Register to approve this version, test it first, or submit a revised workflow.",
		Call:    fmt.Sprintf("sagitta draft register %s --revision %d", d.ID, next)})
	if err := c.requireSignIn(&d, review, next); err != nil {
		return DraftView{}, err
	}
	if d.State == store.DraftNeedsInput {
		var now NextAction
		_ = json.Unmarshal(d.Body.NextAction, &now)
		if sameNeeds(now.Connections, cur.Connections) {
			return c.GetDraft(id)
		}
	}
	d.UpdatedAt = c.now()
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(id)
		}
		return DraftView{}, err
	}
	c.cfg.Logf("draft %s: connections rechecked (%s)", d.ID, d.State)
	return viewDraft(d), nil
}

func sameNeeds(a, b []ConnectionNeed) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
