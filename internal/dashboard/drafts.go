package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
	mermaid "github.com/zkrebbekx/go-mermaid"
)

const (
	draftLimit   = 50
	maxFormBytes = 2 << 20
	// maxFormSteps bounds the rows one steps form may post.
	maxFormSteps = 200
	// slowWriteTimeout replaces the server's write timeout for requests that
	// wait on the planner or a draft test. It covers core's five-minute
	// planning bound with room to render the page.
	slowWriteTimeout = 6 * time.Minute
	starterWorkflow  = `{
  "name": "my-task",
  "description": "What this task does.",
  "trigger": { "type": "manual" },
  "steps": [
    { "id": "log", "op": "result.log@1", "input": { "value": "hello from Sagitta" } }
  ]
}`
)

type draftForm struct {
	Title             string
	Action            string
	PlanAction        string
	DraftID           string
	Revision          int
	Request           string
	RequestReadOnly   bool
	Workflow          string
	Summary           string
	ProviderInventory *core.ProviderInventory
	ProviderPreview   *core.ProviderInitialization
	ProviderPreviewID string
	Error             string
	Back              string
}

type draftPage struct {
	PlannerSetup core.PlannerSetup
	Draft        core.DraftView
	Form         draftForm
	Steps        stepsForm
	Graph        template.HTML
	Test         *runner.Result
}

type stepsForm struct {
	DraftID  string
	Revision int
	Summary  string
	Steps    []stepForm
}

type stepForm struct {
	Index int
	// Source is the step's position in the stored definition, or -1 for a
	// step added in the form. A later post rebuilds each row from it, so a
	// reshaped form keeps every step's op, model or code.
	Source   int
	ID       string
	Uses     string
	Kind     string
	Advanced bool
	Timeout  int
	WhenRef  string
	WhenIs   string
	Inputs   []inputForm
}

type inputForm struct {
	StepIndex int
	Index     int
	Key       string
	Value     string
}

func (b *browser) drafts(w http.ResponseWriter, _ *http.Request) {
	list, err := b.core.ListDrafts(draftLimit)
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "drafts", "Drafts", list)
}

func (b *browser) newDraft(w http.ResponseWriter, _ *http.Request) {
	b.renderForm(w, http.StatusOK, "New workflow", draftForm{
		Action: "/drafts", PlanAction: "/drafts/plan", Workflow: starterWorkflow,
	})
}

// planDraft starts a draft from plain words and lets the service planner
// write the workflow. The draft records the result, so planning continues
// even if the browser goes away.
func (b *browser) planDraft(w http.ResponseWriter, r *http.Request) {
	b.plan(w, r, "", "New workflow", draftForm{
		Action: "/drafts", PlanAction: "/drafts/plan", Workflow: starterWorkflow,
	})
}

func (b *browser) planEdit(w http.ResponseWriter, r *http.Request) {
	task, err := b.core.Get(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	def, err := json.MarshalIndent(task.Definition, "", "  ")
	if err != nil {
		pageError(w, err)
		return
	}
	id := url.PathEscape(task.Task.ID)
	b.plan(w, r, task.Task.ID, "Edit workflow", draftForm{
		Action: "/tasks/" + id + "/edit", PlanAction: "/tasks/" + id + "/plan",
		Revision: task.Task.CurrentVersion, Workflow: string(def), Back: taskPath(task.Task.ID),
	})
}

func (b *browser) plan(w http.ResponseWriter, r *http.Request, taskRef, title string, form draftForm) {
	values, err := formValues(w, r)
	if err != nil {
		b.formFailure(w, http.StatusBadRequest, title, form, err)
		return
	}
	request := strings.TrimSpace(values.Get("request"))
	form = formWithRequest(form, values)
	if request == "" {
		b.formFailure(w, http.StatusBadRequest, title, form, errors.New("describe the task in plain words"))
		return
	}
	allowSlowWrite(w)
	d, err := b.core.CreateDraft(r.Context(), request, taskRef, core.PlanByService)
	if err != nil {
		b.formFailure(w, draftStatus(err), title, form, err)
		return
	}
	http.Redirect(w, r, draftPath(d.DraftID), http.StatusSeeOther)
}

func formWithRequest(form draftForm, values url.Values) draftForm {
	form.Request = values.Get("request")
	return form
}

// allowSlowWrite lifts the server's short write timeout for a request that
// waits on the planner or a draft test, so the response still reaches the
// browser when the work takes longer than a page load.
func allowSlowWrite(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(slowWriteTimeout))
}

func (b *browser) createDraft(w http.ResponseWriter, r *http.Request) {
	b.createFromJSON(w, r, "", "New workflow", "/drafts")
}

// createFromJSON starts a draft from hand-written workflow JSON. Input the
// form can check itself is checked before a draft exists. When the review
// still rejects the workflow, the page continues on the draft just created,
// so a retry updates that draft instead of starting another.
func (b *browser) createFromJSON(w http.ResponseWriter, r *http.Request, taskRef, title, action string) {
	values, err := formValues(w, r)
	if err != nil {
		b.formFailure(w, http.StatusBadRequest, title, draftForm{Action: action}, err)
		return
	}
	form := draftForm{Action: action, Request: values.Get("request"), Workflow: values.Get("workflow"), Summary: values.Get("summary")}
	if taskRef != "" {
		form.PlanAction, form.Back = "/tasks/"+url.PathEscape(taskRef)+"/plan", taskPath(taskRef)
	} else {
		form.PlanAction = "/drafts/plan"
	}
	def, err := decodeWorkflow(form.Workflow)
	if err == nil && strings.TrimSpace(form.Request) == "" {
		err = errors.New("describe what this task should do")
	}
	if err == nil && strings.TrimSpace(form.Summary) == "" {
		err = errors.New("a summary is required: two or three plain sentences for the person approving the task")
	}
	if err != nil {
		b.formFailure(w, http.StatusBadRequest, title, form, err)
		return
	}
	d, err := b.core.CreateDraft(r.Context(), form.Request, taskRef, core.PlanByAgent)
	if err != nil {
		b.formFailure(w, draftStatus(err), title, form, err)
		return
	}
	updated, err := b.core.SubmitDraft(d.DraftID, d.Revision, def, form.Summary, nil)
	if err != nil {
		retry := draftFormFrom(d)
		retry.Workflow, retry.Summary = form.Workflow, form.Summary
		b.renderDraftError(w, r, d, retry, err)
		return
	}
	http.Redirect(w, r, draftPath(updated.DraftID), http.StatusSeeOther)
}

func (b *browser) editTask(w http.ResponseWriter, r *http.Request) {
	task, err := b.core.Get(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	def, err := json.MarshalIndent(task.Definition, "", "  ")
	if err != nil {
		pageError(w, err)
		return
	}
	back := taskPath(task.Task.ID)
	b.renderForm(w, http.StatusOK, "Edit workflow", draftForm{
		Action:     "/tasks/" + url.PathEscape(task.Task.ID) + "/edit",
		PlanAction: "/tasks/" + url.PathEscape(task.Task.ID) + "/plan",
		Revision:   task.Task.CurrentVersion,
		Request:    "Edit " + task.Task.Name + " from the dashboard",
		Workflow:   string(def),
		Back:       back,
	})
}

func (b *browser) createEditDraft(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	b.createFromJSON(w, r, id, "Edit workflow", "/tasks/"+url.PathEscape(id)+"/edit")
}

func (b *browser) draft(w http.ResponseWriter, r *http.Request) {
	d, err := b.core.GetDraft(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	b.renderDraft(w, r, http.StatusOK, d, draftFormFrom(d), nil)
}

func (b *browser) submitDraftForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	d, err := b.core.GetDraft(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	form := draftFormFrom(d)
	form.Request = values.Get("request")
	form.Workflow = values.Get("workflow")
	form.Summary = values.Get("summary")
	def, err := decodeWorkflow(form.Workflow)
	if err != nil {
		b.renderFormError(w, r, d, form, err)
		return
	}
	updated, err := b.submitDraftEdits(d, revision, def, form.Summary)
	if err != nil {
		b.renderDraftError(w, r, d, form, err)
		return
	}
	http.Redirect(w, r, draftPath(updated.DraftID), http.StatusSeeOther)
}

func (b *browser) submitDraftEdits(d core.DraftView, revision int, def workflow.Definition, summary string) (core.DraftView, error) {
	proposed := make([]tools.Def, 0, len(d.Tools))
	for _, tool := range d.Tools {
		proposed = append(proposed, tool.Def)
	}
	return b.core.SubmitDraft(d.DraftID, revision, def, summary, proposed)
}

func (b *browser) answerDraftForm(w http.ResponseWriter, r *http.Request) {
	b.continueDraftPlanForm(w, r, false)
}

func (b *browser) retryDraftPlanForm(w http.ResponseWriter, r *http.Request) {
	b.continueDraftPlanForm(w, r, true)
}

func (b *browser) continueDraftPlanForm(w http.ResponseWriter, r *http.Request, retry bool) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	allowSlowWrite(w)
	if retry {
		option := r.PostForm.Get("planner")
		if option == "key" {
			option += ":" + r.PostForm.Get("provider_type")
		}
		_, err = b.core.RetryDraftPlanWithSetup(r.Context(), id, revision, option, r.PostForm.Get("api_key"))
	} else {
		// A selected option takes precedence over the text box.
		text := strings.TrimSpace(values.Get("option"))
		if text == "" {
			text = strings.TrimSpace(values.Get("answer"))
		}
		if text == "" {
			err = &core.Error{Code: core.CodeInvalid, Message: "Write an answer or choose an option."}
		} else {
			_, err = b.core.AnswerDraft(r.Context(), id, revision, text)
		}
	}
	if err != nil {
		d, getErr := b.core.GetDraft(id)
		if getErr != nil {
			pageError(w, getErr)
			return
		}
		b.renderDraftError(w, r, d, draftFormFrom(d), err)
		return
	}
	http.Redirect(w, r, draftPath(id), http.StatusSeeOther)
}

func (b *browser) useCodexRuntimeForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	draft, err := b.core.GetDraft(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	if draft.Revision == revision {
		for _, offer := range b.core.DraftProviderGuidance(r.Context(), draft) {
			if offer.CodexPath == "" || offer.Revision != r.PostForm.Get("provider_revision") {
				continue
			}
			allowSlowWrite(w)
			if _, err := b.core.UseCodex(r.Context(), offer); err != nil {
				b.renderDraftError(w, r, draft, draftFormFrom(draft), err)
				return
			}
			http.Redirect(w, r, draftPath(draft.DraftID), http.StatusSeeOther)
			return
		}
	}
	b.renderDraftError(w, r, draft, draftFormFrom(draft),
		&core.Error{Code: core.CodeConflict, Message: "The draft or runtime settings changed. Review them and try again."})
}

func (b *browser) testDraftForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	allowWrites := values.Get("allow_writes") != ""
	opts := core.DraftTestOptions{Revision: revision, AllowWrites: allowWrites}
	allowSlowWrite(w)
	result, err := b.core.TestDraftWithOptions(r.Context(), r.PathValue("id"), opts)
	d, getErr := b.core.GetDraft(r.PathValue("id"))
	if getErr != nil {
		pageError(w, getErr)
		return
	}
	form := draftFormFrom(d)
	if err != nil {
		var coreErr *core.Error
		if errors.As(err, &coreErr) && coreErr.Code == core.CodeDraftTestWrites {
			form.Error = "This test was blocked because steps can write outside Sagitta. Review the effects above, then use Test with writes."
		} else {
			form.Error = err.Error()
		}
		b.renderDraft(w, r, draftStatus(err), d, form, nil)
		return
	}
	b.renderDraft(w, r, http.StatusOK, d, form, &result)
}

func (b *browser) registerDraftForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	d, result, err := b.core.RegisterDraft(r.PathValue("id"), revision)
	if err != nil {
		if d.DraftID == "" {
			current, getErr := b.core.GetDraft(r.PathValue("id"))
			if getErr != nil {
				pageError(w, getErr)
				return
			}
			d = current
		}
		form := draftFormFrom(d)
		form.Error = err.Error()
		b.renderDraft(w, r, draftStatus(err), d, form, nil)
		return
	}
	if result == nil {
		b.renderDraft(w, r, http.StatusConflict, d, draftFormFrom(d), nil)
		return
	}
	http.Redirect(w, r, taskPath(result.Task.ID), http.StatusSeeOther)
}

func (b *browser) renderForm(w http.ResponseWriter, status int, title string, form draftForm) {
	form.Title = title
	render(w, status, "draft-form", title, form)
}

func (b *browser) formFailure(w http.ResponseWriter, status int, title string, form draftForm, err error) {
	form.Title = title
	form.Error = err.Error()
	render(w, status, "draft-form", title, form)
}

func (b *browser) renderDraft(w http.ResponseWriter, r *http.Request, status int, d core.DraftView, form draftForm, result *runner.Result) {
	b.core.AddDraftProviderReview(r.Context(), &d)
	def := d.Definition
	var setup core.PlannerSetup
	if d.NextAction.PlannerSetup {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		setup, _ = b.core.DiscoverPlannerSetup(ctx)
	}
	render(w, status, "draft", "Review workflow", draftPage{
		PlannerSetup: setup,
		Draft:        d,
		Form:         form,
		Steps:        buildStepsForm(d, def, nil),
		Graph:        renderWorkflowDiagram(def, d.Review),
		Test:         result,
	})
}

func (b *browser) renderFormError(w http.ResponseWriter, r *http.Request, d core.DraftView, form draftForm, err error) {
	form.Error = err.Error()
	b.renderDraft(w, r, http.StatusBadRequest, d, form, nil)
}

func (b *browser) renderDraftError(w http.ResponseWriter, r *http.Request, d core.DraftView, form draftForm, err error) {
	form.Error = err.Error()
	b.renderDraft(w, r, draftStatus(err), d, form, nil)
}

func (b *browser) revisionFailure(w http.ResponseWriter, r *http.Request, status int, err error) {
	render(w, status, "error", "Form unavailable", err.Error())
}

func draftFormFrom(d core.DraftView) draftForm {
	form := draftForm{Action: draftPath(d.DraftID) + "/submit", DraftID: d.DraftID, Revision: d.Revision, Request: d.Request, RequestReadOnly: true, Back: draftPath(d.DraftID)}
	if d.Definition != nil {
		if data, err := json.MarshalIndent(d.Definition, "", "  "); err == nil {
			form.Workflow = string(data)
		}
	}
	form.Summary = d.Summary
	return form
}

func decodeWorkflow(text string) (workflow.Definition, error) {
	var def workflow.Definition
	if err := json.Unmarshal([]byte(text), &def); err != nil {
		return workflow.Definition{}, fmt.Errorf("workflow JSON is invalid: %w", err)
	}
	return def, nil
}

func formValues(w http.ResponseWriter, r *http.Request) (url.Values, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		return nil, fmt.Errorf("form is too large or invalid: %w", err)
	}
	return r.Form, nil
}

func formRevision(values url.Values) (int, error) {
	revision, err := strconv.Atoi(strings.TrimSpace(values.Get("revision")))
	if err != nil || revision <= 0 {
		return 0, errors.New("a positive revision is required")
	}
	return revision, nil
}

func draftStatus(err error) int {
	var coreErr *core.Error
	if errors.As(err, &coreErr) {
		switch coreErr.Code {
		case core.CodeNotActive, core.CodeStale, core.CodeConflict, core.CodeSignIn, core.CodeDraftTestWrites:
			return http.StatusConflict
		case core.CodeNotFound:
			return http.StatusNotFound
		case core.CodeInvalid:
			return http.StatusBadRequest
		}
	}
	return http.StatusInternalServerError
}

func draftPath(id string) string { return "/drafts/" + url.PathEscape(id) }

func taskPath(id string) string { return "/tasks/" + url.PathEscape(id) }

// renderWorkflowDiagram renders a static SVG from the reviewed definition.
// go-mermaid emits SVG presentation attributes rather than inline CSS, so the
// result is safe to embed under the dashboard's strict content security
// policy. Nodes link to the matching step editor on the same page.
func renderWorkflowDiagram(def *workflow.Definition, review *workflow.Review) template.HTML {
	if def == nil || len(def.Steps) == 0 {
		return ""
	}
	svg, err := mermaid.Render(mermaidSource(def, review),
		mermaid.WithTheme(mermaid.Neutral),
		mermaid.WithTransparentBackground(),
		mermaid.WithSpacing(60, 70),
	)
	if err != nil {
		return ""
	}
	// go-mermaid opens every node link in a new tab. These links jump to a
	// step editor on the same page, so drop the target.
	svg = bytes.ReplaceAll(svg, []byte(` target="_blank"`), nil)
	return template.HTML(svg)
}

func mermaidSource(def *workflow.Definition, review *workflow.Review) string {
	effects := map[string]string{}
	if review != nil {
		for _, s := range review.Steps {
			effects[s.ID] = string(s.Effect)
		}
	}
	nodes := make([]string, len(def.Steps))
	for i, s := range def.Steps {
		nodes[i] = mermaidNodeID(s.ID, i)
	}

	var b strings.Builder
	b.WriteString("graph TD\n")
	for i, s := range def.Steps {
		label := sanitizeMermaidLabel(s.ID + " - " + stepUses(s))
		if effect := effects[s.ID]; effect != "" && effect != "none" {
			label += " - " + effect
		}
		fmt.Fprintf(&b, "  %s[%s]\n", nodes[i], label)
	}
	for i, s := range def.Steps {
		keys := make([]string, 0, len(s.Input))
		for key := range s.Input {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		seen := map[string]bool{}
		for _, key := range keys {
			ref, isRef, err := workflow.ParseRef(s.Input[key])
			if err != nil || !isRef {
				continue
			}
			from := mermaidNodeFor(def, nodes, ref.Step)
			if from == "" || from == nodes[i] {
				continue
			}
			edge := from + "|" + key + "|" + nodes[i]
			if !seen[edge] {
				seen[edge] = true
				fmt.Fprintf(&b, "  %s -->|%s| %s\n", from, sanitizeMermaidLabel(key), nodes[i])
			}
		}
		if s.When != nil {
			parts := strings.SplitN(s.When.Ref, ".", 2)
			if len(parts) != 2 {
				continue
			}
			from := mermaidNodeFor(def, nodes, parts[0])
			if from != "" && from != nodes[i] {
				fmt.Fprintf(&b, "  %s -->|when| %s\n", from, nodes[i])
			}
		}
	}
	for i, s := range def.Steps {
		fmt.Fprintf(&b, "  click %s href \"#step-%s\"\n", nodes[i], url.PathEscape(s.ID))
	}
	return b.String()
}

func mermaidNodeFor(def *workflow.Definition, nodes []string, id string) string {
	for i, s := range def.Steps {
		if s.ID == id {
			return nodes[i]
		}
	}
	return ""
}

// mermaidNodeID names a step's graph node. Valid step IDs get an "s_"
// prefix, which no Mermaid keyword has; anything else falls back to "n" and
// its position. The two forms cannot collide.
func mermaidNodeID(id string, i int) string {
	if len(id) == 0 || len(id) > 64 || id[0] < 'a' || id[0] > 'z' {
		return fmt.Sprintf("n%d", i)
	}
	for j := 1; j < len(id); j++ {
		c := id[j]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return fmt.Sprintf("n%d", i)
		}
	}
	return "s_" + id
}

func sanitizeMermaidLabel(label string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range label {
		keep := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == ' ' || r == '-' || r == '_' || r == '.' || r == '@' || r == ':'
		if !keep {
			r = ' '
		}
		if r == ' ' {
			if lastSpace {
				continue
			}
			lastSpace = true
		} else {
			lastSpace = false
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func stepUses(s workflow.Step) string {
	switch {
	case s.Op != "":
		return s.Op
	case s.Model != nil:
		return "model"
	case s.Code != nil:
		return "code"
	default:
		return "unknown"
	}
}

// buildStepsForm lays out the step editor for def. sources gives each step's
// position in the stored definition (-1 for a step added in the form); nil
// means def is the stored definition itself.
func buildStepsForm(d core.DraftView, def *workflow.Definition, sources []int) stepsForm {
	form := stepsForm{DraftID: d.DraftID, Revision: d.Revision, Summary: d.Summary}
	if def == nil {
		return form
	}
	for i, s := range def.Steps {
		source := i
		if sources != nil {
			source = sources[i]
		}
		step := stepForm{
			Index: i, Source: source, ID: s.ID, Uses: stepUses(s), Kind: stepUses(s),
			Advanced: s.Model != nil || s.Code != nil, Timeout: s.TimeoutSeconds,
		}
		if s.When != nil {
			step.WhenRef, step.WhenIs = s.When.Ref, s.When.Is
		}
		keys := make([]string, 0, len(s.Input))
		for key := range s.Input {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for j, key := range keys {
			step.Inputs = append(step.Inputs, inputForm{StepIndex: i, Index: j, Key: key, Value: string(s.Input[key])})
		}
		form.Steps = append(form.Steps, step)
	}
	return form
}

// editDraftSteps applies a step-level edit to the draft and submits the
// rebuilt definition through the same review path as the CLI and JSON editor.
func (b *browser) editDraftSteps(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	d, err := b.core.GetDraft(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	form := draftFormFrom(d)
	// Rows name their place in the definition the form was rendered from.
	// Against a newer draft they would land on other steps, so stop here.
	if revision != d.Revision {
		form.Error = fmt.Sprintf("Draft %s changed since that revision; it is now at revision %d. Your step edits were not applied: reload the page and make them again.", d.DraftID, d.Revision)
		b.renderDraft(w, r, http.StatusConflict, d, form, nil)
		return
	}
	form.Summary = strings.TrimSpace(values.Get("summary"))
	if form.Summary == "" {
		form.Summary = d.Summary
	}
	if form.Summary == "" {
		form.Summary = "Updated workflow steps from the dashboard."
	}
	def, sources, err := definitionFromValues(d, values)
	if def.Steps == nil {
		// Nothing could be rebuilt; show the stored steps.
		form.Error = err.Error()
		b.renderDraft(w, r, http.StatusBadRequest, d, form, nil)
		return
	}
	// Adding a row or moving a step only reshapes the form. It must not run
	// validation yet: the user may still need to fill in the new input. Only
	// an explicit save submits the definition for review.
	if structuralEdit(values) {
		b.renderEditedDraft(w, r, http.StatusOK, d, form, &def, sources)
		return
	}
	if err != nil {
		form.Error = err.Error()
		b.renderEditedDraft(w, r, http.StatusBadRequest, d, form, &def, sources)
		return
	}
	updated, err := b.submitDraftEdits(d, revision, def, form.Summary)
	if err != nil {
		form.Error = err.Error()
		b.renderEditedDraft(w, r, draftStatus(err), d, form, &def, sources)
		return
	}
	http.Redirect(w, r, draftPath(updated.DraftID), http.StatusSeeOther)
}

func structuralEdit(values url.Values) bool {
	if values.Get("action") == "add" {
		return true
	}
	for _, name := range []string{"add_input", "remove_input", "move_up", "move_down", "remove_step"} {
		if values.Get(name) != "" {
			return true
		}
	}
	return false
}

func (b *browser) renderEditedDraft(w http.ResponseWriter, r *http.Request, status int, d core.DraftView, form draftForm, def *workflow.Definition, sources []int) {
	steps := buildStepsForm(d, def, sources)
	steps.Summary = form.Summary
	b.core.AddDraftProviderReview(r.Context(), &d)
	render(w, status, "draft", "Review workflow", draftPage{
		Draft: d,
		Form:  form,
		Steps: steps,
		Graph: renderWorkflowDiagram(def, d.Review),
	})
}

// definitionFromValues rebuilds the definition from a posted steps form.
// Each row starts from the stored step its source field names, so op,
// model, code and permissions follow the row however the form was
// reshaped, then takes the form's fields and the requested row action.
//
// It returns the rows it rebuilt together with the first problem it found,
// so a page that reports the problem still shows everything the user typed.
// Steps is nil only when no rows could be rebuilt at all.
func definitionFromValues(d core.DraftView, values url.Values) (workflow.Definition, []int, error) {
	if d.Definition == nil {
		return workflow.Definition{}, nil, errors.New("this draft has no workflow to edit")
	}
	def := *d.Definition
	def.Steps = nil
	stored := d.Definition.Steps
	var firstErr error
	fail := func(format string, args ...any) {
		if firstErr == nil {
			firstErr = fmt.Errorf(format, args...)
		}
	}

	count := len(stored)
	if v := strings.TrimSpace(values.Get("step_count")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxFormSteps {
			return def, nil, errors.New("the steps form is invalid; reload the page")
		}
		count = n
	}
	removeStep, removeInput := -1, -1
	if v := values.Get("remove_input"); v != "" {
		parts := strings.SplitN(v, ":", 2)
		step, err1 := strconv.Atoi(parts[0])
		input, err2 := -1, error(nil)
		if len(parts) == 2 {
			input, err2 = strconv.Atoi(parts[1])
		}
		if err1 != nil || err2 != nil || len(parts) != 2 || step < 0 || step >= count {
			return def, nil, errors.New("invalid input to remove")
		}
		removeStep, removeInput = step, input
	}

	steps := make([]workflow.Step, count)
	sources := make([]int, count)
	for i := range steps {
		prefix := fmt.Sprintf("step_%d_", i)
		source := i
		if v := strings.TrimSpace(values.Get(prefix + "source")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return def, nil, errors.New("the steps form is invalid; reload the page")
			}
			source = n
		}
		if source >= 0 && source < len(stored) {
			steps[i] = stored[source]
		} else {
			source = -1
			steps[i] = newFormStep()
		}
		sources[i] = source

		steps[i].ID = strings.TrimSpace(values.Get(prefix + "id"))
		timeout, _ := strconv.Atoi(strings.TrimSpace(values.Get(prefix + "timeout")))
		if timeout < 0 {
			timeout = 0
		}
		steps[i].TimeoutSeconds = timeout

		ref := strings.TrimSpace(values.Get(prefix + "when_ref"))
		is := values.Get(prefix + "when_is")
		if ref == "" {
			steps[i].When = nil
		} else {
			if is == "" {
				fail("step %d: choose when the condition holds", i+1)
			}
			steps[i].When = &workflow.Condition{Ref: ref, Is: is}
		}

		n, _ := strconv.Atoi(values.Get(prefix + "input_count"))
		if n < 0 {
			n = 0
		}
		inputs := make(map[string]json.RawMessage, n)
		for j := 0; j < n; j++ {
			if i == removeStep && j == removeInput {
				continue
			}
			key := strings.TrimSpace(values.Get(fmt.Sprintf("%sinput_%d_key", prefix, j)))
			value := strings.TrimSpace(values.Get(fmt.Sprintf("%sinput_%d_value", prefix, j)))
			if key == "" {
				fail("step %d: input %d needs a key", i+1, j+1)
			} else if _, dup := inputs[key]; dup {
				fail("step %d: input %q appears twice", i+1, key)
			}
			if !json.Valid([]byte(value)) {
				fail("step %d: input %q is not valid JSON", i+1, key)
			}
			// An invalid value is kept as typed so the page can show it
			// again; a definition with an error is never submitted.
			inputs[key] = json.RawMessage(value)
		}
		steps[i].Input = inputs
	}

	if v := values.Get("add_input"); v != "" {
		idx, err := strconv.Atoi(v)
		if err != nil || idx < 0 || idx >= len(steps) {
			return def, nil, errors.New("invalid step for a new input")
		}
		key := "new_field"
		for n := 2; ; n++ {
			if _, exists := steps[idx].Input[key]; !exists {
				break
			}
			key = fmt.Sprintf("new_field_%d", n)
		}
		steps[idx].Input[key] = json.RawMessage(`""`)
	}
	swap := func(a, b int) {
		steps[a], steps[b] = steps[b], steps[a]
		sources[a], sources[b] = sources[b], sources[a]
	}
	if v := values.Get("move_up"); v != "" {
		idx, err := strconv.Atoi(v)
		if err != nil || idx <= 0 || idx >= len(steps) {
			return def, nil, errors.New("invalid step to move up")
		}
		swap(idx, idx-1)
	}
	if v := values.Get("move_down"); v != "" {
		idx, err := strconv.Atoi(v)
		if err != nil || idx < 0 || idx >= len(steps)-1 {
			return def, nil, errors.New("invalid step to move down")
		}
		swap(idx, idx+1)
	}
	if v := values.Get("remove_step"); v != "" {
		idx, err := strconv.Atoi(v)
		if err != nil || idx < 0 || idx >= len(steps) {
			return def, nil, errors.New("invalid step to remove")
		}
		steps = append(steps[:idx], steps[idx+1:]...)
		sources = append(sources[:idx], sources[idx+1:]...)
	}
	if values.Get("action") == "add" {
		step := newFormStep()
		step.ID = nextStepID(steps)
		step.Input = map[string]json.RawMessage{"value": json.RawMessage(`"new value"`)}
		steps = append(steps, step)
		sources = append(sources, -1)
	}
	if len(steps) == 0 {
		return def, nil, errors.New("a workflow needs at least one step")
	}
	def.Steps = steps
	return def, sources, firstErr
}

// newFormStep is the step a row added in the form starts from.
func newFormStep() workflow.Step {
	return workflow.Step{Op: "result.log@1"}
}

func nextStepID(steps []workflow.Step) string {
	used := make(map[string]bool, len(steps))
	for _, s := range steps {
		used[s.ID] = true
	}
	for i := 1; ; i++ {
		id := fmt.Sprintf("step_%d", i)
		if !used[id] {
			return id
		}
	}
}
