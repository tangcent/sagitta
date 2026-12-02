package dashboard

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestDashboardWorkflowEditing(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: func() time.Time {
		return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	}})
	defer c.Wait()
	b := newBrowser(c, "127.0.0.1:47659")
	const origin = "http://127.0.0.1:47659"
	var cookie *http.Cookie

	serve := func(req *http.Request, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", req.Method, req.URL.Path, rec.Code, want, rec.Body)
		}
		for _, text := range contains {
			if !strings.Contains(rec.Body.String(), text) {
				t.Fatalf("%s %s: missing %q in %s", req.Method, req.URL.Path, text, rec.Body)
			}
		}
		return rec
	}
	get := func(path string, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, origin+path, nil)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}
	post := func(path string, values url.Values, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}
	revisionOf := func(id string) string {
		t.Helper()
		d, err := c.GetDraft(id)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(d.Revision)
	}

	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	signIn := httptest.NewRecorder()
	b.server.Handler.ServeHTTP(signIn, httptest.NewRequest(http.MethodGet, link.String(), nil))
	cookies := signIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign-in cookies: %v", cookies)
	}
	cookie = cookies[0]

	// New routes stay behind the session and origin checks.
	unsigned := httptest.NewRequest(http.MethodPost, origin+"/drafts", nil)
	unsigned.Header.Set("Origin", origin)
	serve(unsigned, http.StatusUnauthorized, "Sign in to Sagitta")
	badOrigin := httptest.NewRequest(http.MethodPost, origin+"/drafts", strings.NewReader(url.Values{}.Encode()))
	badOrigin.Header.Set("Origin", "http://other.test")
	badOrigin.AddCookie(cookie)
	serve(badOrigin, http.StatusForbidden)

	get("/drafts", http.StatusOK, "Drafts", "New workflow", "No drafts yet")
	get("/drafts/new", http.StatusOK, "New workflow", "Workflow JSON", "Save and review", "result.log@1")

	invalid := url.Values{"request": {"a task"}, "workflow": {"{not json"}, "summary": {"a summary"}}
	post("/drafts", invalid, http.StatusBadRequest, "workflow JSON is invalid")

	valid := func(name, value string) url.Values {
		def := workflow.Definition{Name: name, Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
			{ID: "log", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`"` + value + `"`)}},
		}}
		data, err := json.MarshalIndent(def, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return url.Values{"request": {"create " + name}, "workflow": {string(data)}, "summary": {"A manual task that records a result."}}
	}
	created := post("/drafts", valid("first-task", "hello"), http.StatusSeeOther)
	location := created.Header().Get("Location")
	if !strings.HasPrefix(location, "/drafts/d_") {
		t.Fatalf("created draft location: %s", location)
	}
	draftID := strings.TrimPrefix(location, "/drafts/")
	revision := revisionOf(draftID)

	page := get(location, http.StatusOK, "Review workflow", "ready for review", "Register and approve", "result.log@1", "first-task")
	if strings.Contains(page.Body.String(), "Runtime model setup") {
		t.Fatal("workflow without model steps should not show runtime guidance")
	}
	get("/drafts", http.StatusOK, "A manual task that records a result.")

	// A stale revision cannot register or test a newer draft.
	stale := url.Values{"revision": {"1"}}
	post(location+"/register", stale, http.StatusConflict, "changed since that revision")
	post(location+"/test", stale, http.StatusConflict, "changed since that revision")

	tested := post(location+"/test", url.Values{"revision": {revision}}, http.StatusOK, "Test result", "succeeded", "hello")
	if !strings.Contains(tested.Body.String(), "0") {
		t.Fatal("test result should show model calls")
	}

	registered := post(location+"/register", url.Values{"revision": {revision}}, http.StatusSeeOther)
	taskPath := registered.Header().Get("Location")
	if !strings.HasPrefix(taskPath, "/tasks/") {
		t.Fatalf("registered task location: %s", taskPath)
	}
	taskID := strings.TrimPrefix(taskPath, "/tasks/")
	view, err := c.Get(taskID)
	if err != nil || view.Task.CurrentVersion != 1 || view.Definition.Name != "first-task" {
		t.Fatalf("registered task: %+v, %v", view, err)
	}

	// Editing an existing task prefills its approved definition.
	get(taskPath, http.StatusOK, "Edit workflow")
	editForm := get(taskPath+"/edit", http.StatusOK, "Edit workflow", "first-task", "result.log@1")
	if !strings.Contains(editForm.Body.String(), `name="revision" value="1"`) {
		t.Fatal("edit form must carry the approved revision")
	}
	changed := valid("second-task", "hello again")
	changed.Set("request", "Edit first-task from the dashboard")
	edited := post(taskPath+"/edit", changed, http.StatusSeeOther)
	editLocation := edited.Header().Get("Location")
	editID := strings.TrimPrefix(editLocation, "/drafts/")
	editRevision := revisionOf(editID)
	get(editLocation, http.StatusOK, "second-task", "first-task")
	post(editLocation+"/register", url.Values{"revision": {editRevision}}, http.StatusSeeOther)
	view, err = c.Get(taskID)
	if err != nil || view.Task.CurrentVersion != 2 || view.Definition.Name != "second-task" {
		t.Fatalf("edited task: %+v, %v", view, err)
	}

	// Registration is idempotent by revision: a second attempt is stale.
	post(editLocation+"/register", url.Values{"revision": {editRevision}}, http.StatusConflict, "changed since that revision")
}

func plannerReply(status, summary, question string, options []string, def *workflow.Definition) string {
	if options == nil {
		options = []string{}
	}
	var wf string
	if def != nil {
		data, err := json.Marshal(def)
		if err != nil {
			panic(err)
		}
		wf = string(data)
	}
	data, err := json.Marshal(map[string]any{"status": status, "summary": summary, "question": question, "options": options, "workflow_json": wf})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestDashboardNaturalLanguagePlanning(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	def := workflow.Definition{Name: "planned-task", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "normalize", Op: "text.normalize_label"},
		{ID: "log", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`{"$ref":"normalize.label"}`)}},
	}}
	// The first plan asks a question, the second proposes a workflow and tool.
	var ready map[string]any
	err = json.Unmarshal([]byte(plannerReply("ready", "A manual task that records a result.", "", nil, &def)), &ready)
	if err != nil {
		t.Fatal(err)
	}
	proposed, err := json.Marshal([]tools.Def{{
		Name: "text.normalize_label", Description: "Normalize a label.",
		Source:       "function main(input) { return {label: 'reviews'}; }",
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"label":{"type":"string"}}}`),
	}})
	if err != nil {
		t.Fatal(err)
	}
	ready["tools_json"] = string(proposed)
	reply, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	planner := &model.Fake{Replies: []string{
		plannerReply("needs_input", "", "Which label should the result use?", []string{"reviews"}, nil),
		string(reply),
	}}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Planner: planner, Provider: &model.Fake{}, Now: func() time.Time {
		return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	}})
	defer c.Wait()
	b := newBrowser(c, "127.0.0.1:47659")
	const origin = "http://127.0.0.1:47659"
	var cookie *http.Cookie

	serve := func(req *http.Request, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", req.Method, req.URL.Path, rec.Code, want, rec.Body)
		}
		for _, text := range contains {
			if !strings.Contains(rec.Body.String(), text) {
				t.Fatalf("%s %s: missing %q in %s", req.Method, req.URL.Path, text, rec.Body)
			}
		}
		return rec
	}
	post := func(path string, values url.Values, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}
	get := func(path string, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, origin+path, nil)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}

	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	signIn := httptest.NewRecorder()
	b.server.Handler.ServeHTTP(signIn, httptest.NewRequest(http.MethodGet, link.String(), nil))
	cookies := signIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign-in cookies: %v", cookies)
	}
	cookie = cookies[0]

	get("/drafts/new", http.StatusOK, "Describe the task in plain words", "Plan workflow", "Edit workflow JSON")
	post("/drafts/plan", url.Values{"request": {""}}, http.StatusBadRequest, "describe the task in plain words")
	created := post("/drafts/plan", url.Values{"request": {"Every five minutes, check for new reviews and log them."}}, http.StatusSeeOther)
	location := created.Header().Get("Location")
	draftID := strings.TrimPrefix(location, "/drafts/")
	view, err := c.GetDraft(draftID)
	if err != nil || view.State != store.DraftNeedsInput {
		t.Fatalf("planned draft: %+v, %v", view, err)
	}
	get(location, http.StatusOK, "needs input", "Planner needs an answer", "Which label should the result use?", "Send answer")

	// The option button answers the planner; the next reply is a workflow.
	// A selected option takes precedence over text in the answer box.
	answer := url.Values{"revision": {strconv.Itoa(view.Revision)}, "option": {"reviews"}, "answer": {"typed note"}}
	post(location+"/answer", answer, http.StatusSeeOther)
	view, err = c.GetDraft(draftID)
	if err != nil || view.State != store.DraftReadyForReview || view.Definition == nil || view.Definition.Name != "planned-task" {
		t.Fatalf("answered draft: %+v, %v", view, err)
	}
	var answered []string
	for _, turn := range view.Conversation {
		if turn.Role == "user" {
			answered = append(answered, turn.Text)
		}
	}
	if len(answered) < 2 || answered[len(answered)-1] != "reviews" {
		t.Fatalf("the chosen option should be the answer: %q", answered)
	}
	get(location, http.StatusOK, "ready for review", "planned-task", "Register and approve", "Test workflow",
		"Proposed reusable tools", "text.normalize_label@1", "function main(input)", "Registration publishes this version.")
	edited, err := json.Marshal(view.Definition)
	if err != nil {
		t.Fatal(err)
	}
	post(location+"/submit", url.Values{
		"revision": {strconv.Itoa(view.Revision)}, "workflow": {string(edited)}, "summary": {"Edited the summary."},
	}, http.StatusSeeOther)
	view, err = c.GetDraft(draftID)
	if err != nil || len(view.Tools) != 1 {
		t.Fatalf("manual edit lost the proposed tool: %+v, %v", view.Tools, err)
	}
	post(location+"/answer", url.Values{"revision": {"1"}, "answer": {"stale"}}, http.StatusConflict, "changed since that revision")

	registered := post(location+"/register", url.Values{"revision": {strconv.Itoa(view.Revision)}}, http.StatusSeeOther)
	taskPath := registered.Header().Get("Location")
	taskView, err := c.Get(strings.TrimPrefix(taskPath, "/tasks/"))
	if err != nil || taskView.Definition.Name != "planned-task" {
		t.Fatalf("registered planned task: %+v, %v", taskView, err)
	}

	// The edit entry also has a plain-words form.
	get(taskPath+"/edit", http.StatusOK, "Describe the task in plain words", "Edit workflow JSON")
}

func TestDashboardProviderSetupAndRetry(t *testing.T) {
	t.Run("single planner", func(t *testing.T) { testDashboardProviderSetup(t, false) })
	t.Run("route preview", func(t *testing.T) { testDashboardProviderSetup(t, true) })
}

func testDashboardProviderSetup(t *testing.T, useRoutes bool) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t.Setenv("SAGITTA_TEST_RUNTIME_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	codex := filepath.Join(dir, "codex")
	if err := os.WriteFile(codex, []byte(`#!/bin/sh
case "$1" in
login) test -f "$0.signed-in" ;;
app-server)
  read -r request
  printf '%s\n' '{"id":1,"result":{}}'
  read -r request
  read -r request
  printf '%s\n' '{"id":2,"result":{"data":[{"model":"codex-fixture"}]}}'
  ;;
*) exit 1 ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	def := workflow.Definition{
		Name: "planned-task", Trigger: workflow.Trigger{Type: "manual"},
		Steps: []workflow.Step{
			{ID: "log", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`"planned"`)}},
			{ID: "conditional", When: &workflow.Condition{Ref: "log.logged", Is: "false"}, Model: &workflow.ModelStep{
				Instructions: "Summarize the input.",
				OutputSchema: json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string"}}}`),
			}},
		},
	}
	plan := plannerReply("ready", "A manual task with a conditional model step.", "", nil, &def)
	proposal := `{"planner":[{"provider":"codex","model":"codex-fixture"}],"runtime":[{"provider":"codex","model":"codex-fixture"}],"reason":"Use the available account."}`
	fake := &model.Fake{Replies: []string{plan}}
	if useRoutes {
		fake.Replies = []string{proposal, proposal, proposal, plan}
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), CLIDirs: []string{dir}, Providers: map[string]model.Provider{"codex": fake}})
	defer c.Wait()
	const origin = "http://127.0.0.1:47659"
	b := newBrowser(c, "127.0.0.1:47659")

	signIn := httptest.NewRecorder()
	b.server.Handler.ServeHTTP(signIn, httptest.NewRequest(http.MethodGet, b.issueLink(), nil))
	cookie := signIn.Result().Cookies()[0]
	request := func(method, path string, values url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(values.Encode()))
		req.AddCookie(cookie)
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec
	}

	const original = "Summarize my day when there is something new."
	created := request(http.MethodPost, "/drafts/plan", url.Values{"request": {original}}, http.StatusSeeOther)
	path := created.Header().Get("Location")
	draftID := strings.TrimPrefix(path, "/drafts/")
	load := func() core.DraftView {
		t.Helper()
		draft, err := c.GetDraft(draftID)
		if err != nil {
			t.Fatal(err)
		}
		return draft
	}
	revision := func(d core.DraftView) url.Values {
		return url.Values{"revision": {strconv.Itoa(d.Revision)}}
	}
	waiting := load()
	if waiting.State != store.DraftNeedsInput || !waiting.NextAction.PlannerSetup || waiting.Request != original {
		t.Fatalf("draft without planner: %+v", waiting)
	}
	page := request(http.MethodGet, path, nil, http.StatusOK).Body.String()
	for _, expected := range []string{"Choose a model to plan this workflow", "codex login", "Add an API key", original} {
		if !strings.Contains(page, expected) {
			t.Fatalf("planner setup page missing %q", expected)
		}
	}
	if strings.Contains(page, "Planner needs an answer") {
		t.Fatal("missing planner is displayed as a question")
	}
	if useRoutes {
		missing := revision(waiting)
		missing.Set("action", "preview")
		page := request(http.MethodPost, path+"/provider-routes", missing, http.StatusBadRequest).Body.String()
		if !strings.Contains(page, "After signing in to Codex, discover accounts again.") ||
			!strings.Contains(page, "To plan this draft with an API key") || fake.Calls() != 0 {
			t.Fatal("missing accounts should offer separate sign-in and API-key recovery paths")
		}
	}
	request(http.MethodPost, path+"/retry-plan", revision(waiting), http.StatusSeeOther)
	again := load()
	if !again.NextAction.PlannerSetup || len(again.Conversation) != 1 || fake.Calls() != 0 {
		t.Fatalf("retry without configuration changed the request: %+v", again)
	}

	if _, err := c.SetProvider(core.ProviderConfig{Name: "runtime", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_RUNTIME_KEY"}, false, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codex+".signed-in", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	page = request(http.MethodGet, path, nil, http.StatusOK).Body.String()
	if !strings.Contains(page, "Use Codex to plan this workflow") {
		t.Fatal("sign-in did not refresh the Codex offer")
	}
	before, err := c.Providers()
	if err != nil || len(before.Routes.Planner) != 0 || len(before.Providers) != 1 || fake.Calls() != 0 {
		t.Fatalf("discovery modified providers or called the model: %+v, %v", before, err)
	}
	stale := revision(waiting)
	stale.Set("planner", "codex")
	request(http.MethodPost, path+"/retry-plan", stale, http.StatusConflict)
	var retried *httptest.ResponseRecorder
	wantCalls := 1
	if useRoutes {
		action := revision(again)
		action.Set("action", "discover")
		page = request(http.MethodPost, path+"/provider-routes", action, http.StatusOK).Body.String()
		if !strings.Contains(page, "Discovered accounts") || !strings.Contains(page, "codex-fixture") || fake.Calls() != 0 {
			t.Fatal("discovery should show model IDs without invoking a model")
		}
		action.Set("action", "apply")
		request(http.MethodPost, path+"/provider-routes", action, http.StatusConflict)
		action.Set("action", "preview")
		previewID := func() string {
			t.Helper()
			page := request(http.MethodPost, path+"/provider-routes", action, http.StatusOK).Body.String()
			if !strings.Contains(page, "Planning order") || !strings.Contains(page, "Runtime order") || !strings.Contains(page, "Use the available account.") {
				t.Fatal("preview should show both orders and the reason")
			}
			_, tail, ok := strings.Cut(page, `name="preview" value="`)
			token, _, _ := strings.Cut(tail, `"`)
			if !ok || token == "" {
				t.Fatal("preview ID is missing")
			}
			return token
		}
		older, current := previewID(), previewID()
		unchanged, err := c.Providers()
		if err != nil || len(unchanged.Routes.Planner) != 0 || len(unchanged.Routes.Runtime) != 0 || load().Revision != again.Revision {
			t.Fatalf("preview saved settings or advanced the draft: %+v, %v", unchanged, err)
		}
		action.Set("action", "apply")
		action.Set("preview", older)
		request(http.MethodPost, path+"/provider-routes", action, http.StatusConflict)
		stale := revision(waiting)
		stale.Set("action", "apply")
		stale.Set("preview", current)
		request(http.MethodPost, path+"/provider-routes", stale, http.StatusConflict)
		action.Set("preview", current)
		if _, err := c.SetProvider(core.ProviderConfig{Name: "another-runtime", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_RUNTIME_KEY"}, false, true); err != nil {
			t.Fatal(err)
		}
		page = request(http.MethodPost, path+"/provider-routes", action, http.StatusConflict).Body.String()
		if !strings.Contains(page, "Provider settings changed. Preview routes again") || fake.Calls() != 2 {
			t.Fatal("changed settings should require a fresh preview without calling the planner")
		}
		action.Set("action", "preview")
		current = previewID()
		action.Set("action", "apply")
		action.Set("preview", current)
		retried = request(http.MethodPost, path+"/provider-routes", action, http.StatusSeeOther)
		wantCalls = 4
	} else {
		accepted := revision(again)
		accepted.Set("planner", "codex")
		retried = request(http.MethodPost, path+"/retry-plan", accepted, http.StatusSeeOther)
	}
	if retried.Header().Get("Location") != path {
		t.Fatalf("retry redirected away from the original draft: %s", retried.Header().Get("Location"))
	}
	ready := load()
	after, err := c.Providers()
	target := model.Selection{Provider: "codex", Model: "codex-fixture"}
	if err != nil || len(after.Routes.Planner) != 1 || after.Routes.Planner[0] != target {
		t.Fatalf("unexpected settings after setup: %+v, %v", after, err)
	}
	if ready.State != store.DraftReadyForReview || ready.NextAction.PlannerSetup || ready.Definition == nil || ready.Definition.Name != def.Name {
		t.Fatalf("retried draft: %+v", ready)
	}
	if useRoutes {
		if len(after.Routes.Runtime) != 1 || after.Routes.Runtime[0] != target {
			t.Fatalf("runtime route did not match the preview: %+v", after.Routes)
		}
	} else if after.Runtime != before.Runtime || len(after.Routes.Runtime) != 0 {
		t.Fatalf("single-planner setup changed runtime settings: %+v", after)
	}
	if fake.Calls() != wantCalls {
		t.Fatalf("model calls: %d, want %d", fake.Calls(), wantCalls)
	}
	var input planner.Input
	if err := json.Unmarshal(fake.Requests[wantCalls-1].Input, &input); err != nil || input.Request != original || len(input.Conversation) != 0 {
		t.Fatalf("retried planner input: %+v, %v", input, err)
	}

	page = request(http.MethodGet, path, nil, http.StatusOK).Body.String()
	if !useRoutes && (!strings.Contains(page, "Model steps use <strong>runtime</strong>") || !strings.Contains(page, "Runtime model setup") || !strings.Contains(page, "SAGITTA_TEST_RUNTIME_KEY") ||
		strings.Index(page, "Runtime model setup") > strings.Index(page, "Test workflow")) {
		t.Fatal("missing runtime setup should be shown before the test action")
	}
	page = request(http.MethodPost, path+"/test", revision(ready), http.StatusOK).Body.String()
	if !strings.Contains(page, "Test result") || !strings.Contains(page, "succeeded") || fake.Calls() != wantCalls {
		t.Fatal("trial should succeed with no additional model calls")
	}
}

func TestDashboardWorkflowGraphAndSteps(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := core.New(core.Config{Store: st, Ops: ops.Builtin()})
	defer c.Wait()
	b := newBrowser(c, "127.0.0.1:47659")
	const origin = "http://" + "127.0.0.1:47659"
	var cookie *http.Cookie
	var draftID string

	serve := func(req *http.Request, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", req.Method, req.URL.Path, rec.Code, want, rec.Body)
		}
		for _, text := range contains {
			if !strings.Contains(rec.Body.String(), text) {
				t.Fatalf("%s %s: missing %q in %s", req.Method, req.URL.Path, text, rec.Body)
			}
		}
		return rec
	}
	get := func(path string, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, origin+path, nil)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}
	post := func(path string, values url.Values, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.AddCookie(cookie)
		return serve(req, want, contains...)
	}
	current := func() core.DraftView {
		t.Helper()
		d, err := c.GetDraft(draftID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	stepValues := func(d core.DraftView) url.Values {
		t.Helper()
		v := url.Values{"revision": {strconv.Itoa(d.Revision)}, "summary": {d.Summary}}
		for i, s := range d.Definition.Steps {
			prefix := fmt.Sprintf("step_%d_", i)
			v.Set(prefix+"id", s.ID)
			v.Set(prefix+"timeout", strconv.Itoa(s.TimeoutSeconds))
			if s.When != nil {
				v.Set(prefix+"when_ref", s.When.Ref)
				v.Set(prefix+"when_is", s.When.Is)
			}
			keys := make([]string, 0, len(s.Input))
			for key := range s.Input {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			v.Set(prefix+"input_count", strconv.Itoa(len(keys)))
			for j, key := range keys {
				v.Set(fmt.Sprintf("%sinput_%d_key", prefix, j), key)
				v.Set(fmt.Sprintf("%sinput_%d_value", prefix, j), string(s.Input[key]))
			}
		}
		return v
	}

	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	signIn := httptest.NewRecorder()
	b.server.Handler.ServeHTTP(signIn, httptest.NewRequest(http.MethodGet, link.String(), nil))
	cookies := signIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign-in cookies: %v", cookies)
	}
	cookie = cookies[0]

	def := workflow.Definition{
		Name:    "graph-task",
		Trigger: workflow.Trigger{Type: "manual"},
		Steps: []workflow.Step{
			{ID: "fetch", Op: "list.filter@1", Input: map[string]json.RawMessage{
				"items":  json.RawMessage(`[]`),
				"field":  json.RawMessage(`"id"`),
				"equals": json.RawMessage(`"a"`),
			}},
			{ID: "log", Op: "result.log@1", Input: map[string]json.RawMessage{
				"value": json.RawMessage(`{"$ref":"fetch.items"}`),
			}, When: &workflow.Condition{Ref: "fetch.count", Is: "nonempty"}},
		},
	}
	data, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	created := post("/drafts", url.Values{
		"request": {"build a graph task"}, "workflow": {string(data)}, "summary": {"A two-step task with a dependency."},
	}, http.StatusSeeOther)
	draftID = strings.TrimPrefix(created.Header().Get("Location"), "/drafts/")
	location := "/drafts/" + draftID

	// The graph is the main view; the JSON editor stays collapsed below it.
	page := get(location, http.StatusOK, "Workflow graph", "<svg", "step-fetch", "Edit steps", "Edit workflow JSON", "fetch", "log")
	body := page.Body.String()
	graphAt, jsonAt := strings.Index(body, "Workflow graph"), strings.Index(body, "Edit workflow JSON")
	if graphAt < 0 || jsonAt < 0 || graphAt > jsonAt {
		t.Fatalf("graph should come before the JSON editor: graph=%d json=%d", graphAt, jsonAt)
	}

	// Step fields are edited through the form, not by pasting the whole JSON.
	v := stepValues(current())
	v.Set("step_1_id", "note")
	v.Set("step_1_input_0_value", `"written by the form"`)
	v.Set("step_1_when_ref", "")
	v.Set("step_1_when_is", "")
	v.Set("step_1_timeout", "12")
	v.Set("summary", "Edited steps in the browser.")
	post(location+"/steps", v, http.StatusSeeOther)
	d := current()
	if d.Definition.Steps[1].ID != "note" || string(d.Definition.Steps[1].Input["value"]) != `"written by the form"` || d.Definition.Steps[1].TimeoutSeconds != 12 {
		t.Fatalf("step edit was not applied: %+v", d.Definition.Steps[1])
	}
	if d.Definition.Steps[1].When != nil {
		t.Fatal("condition should be cleared")
	}

	// Structural actions reshape the form without changing the draft until save.
	beforeStructure := current().Revision
	v = stepValues(current())
	v.Set("action", "add")
	post(location+"/steps", v, http.StatusOK, `id="step-step_1"`)

	v = stepValues(current())
	v.Set("move_up", "1")
	moved := post(location+"/steps", v, http.StatusOK)
	note, fetch := strings.Index(moved.Body.String(), `id="step-note"`), strings.Index(moved.Body.String(), `id="step-fetch"`)
	if note < 0 || fetch < 0 || note > fetch {
		t.Fatalf("move up did not reorder the form: note=%d fetch=%d", note, fetch)
	}

	v = stepValues(current())
	v.Set("add_input", "1")
	post(location+"/steps", v, http.StatusOK, `value="new_field"`)

	v = stepValues(current())
	v.Set("step_1_input_count", "2")
	v.Set("step_1_input_1_key", "new_field")
	v.Set("step_1_input_1_value", `""`)
	v.Set("remove_input", "1:1")
	removedInput := post(location+"/steps", v, http.StatusOK)
	if strings.Contains(removedInput.Body.String(), `value="new_field"`) {
		t.Fatal("remove input still shows the field")
	}

	v = stepValues(current())
	v.Set("remove_step", "1")
	removedStep := post(location+"/steps", v, http.StatusOK)
	if got := strings.Count(removedStep.Body.String(), `class="panel step-editor"`); got != 1 {
		t.Fatalf("remove step left %d editors", got)
	}
	if got := current().Revision; got != beforeStructure {
		t.Fatal("structural edits changed the draft before save")
	}
	// Save is the only step action that advances the review revision.
	beforeSave := current().Revision
	post(location+"/steps", stepValues(current()), http.StatusSeeOther)
	if got := current(); got.Revision <= beforeSave || got.State != store.DraftReadyForReview {
		t.Fatalf("save did not submit the draft: %+v", got)
	}

	// Invalid input JSON and stale revisions never change the draft.
	before := current().Revision
	v = stepValues(current())
	v.Set("step_0_input_2_value", "{oops")
	post(location+"/steps", v, http.StatusBadRequest, "not valid JSON")
	if got := current(); got.Revision != before {
		t.Fatal("invalid input JSON changed the draft")
	}
	v = stepValues(current())
	v.Set("revision", "1")
	post(location+"/steps", v, http.StatusConflict, "changed since that revision")

	unsigned := httptest.NewRequest(http.MethodPost, origin+location+"/steps", strings.NewReader(url.Values{}.Encode()))
	unsigned.Header.Set("Origin", origin)
	serve(unsigned, http.StatusUnauthorized, "Sign in to Sagitta")
	badOrigin := httptest.NewRequest(http.MethodPost, origin+location+"/steps", strings.NewReader(url.Values{}.Encode()))
	badOrigin.Header.Set("Origin", "http://other.test")
	badOrigin.AddCookie(cookie)
	serve(badOrigin, http.StatusForbidden)
}

// stepsFormValues reads the steps form out of a rendered draft page the way
// a browser would submit it: every named input, textarea and selected option.
func stepsFormValues(t *testing.T, page string) url.Values {
	t.Helper()
	start := strings.Index(page, `<form class="steps"`)
	if start < 0 {
		t.Fatalf("no steps form in page: %s", page)
	}
	end := strings.Index(page[start:], "</form>")
	form := page[start : start+end]
	values := url.Values{}
	attr := func(tag, name string) (string, bool) {
		m := regexp.MustCompile(`\s` + name + `="([^"]*)"`).FindStringSubmatch(tag)
		if m == nil {
			return "", false
		}
		return html.UnescapeString(m[1]), true
	}
	for _, tag := range regexp.MustCompile(`<input[^>]*>`).FindAllString(form, -1) {
		if name, ok := attr(tag, "name"); ok {
			value, _ := attr(tag, "value")
			values.Add(name, value)
		}
	}
	for _, m := range regexp.MustCompile(`(?s)<textarea[^>]*name="([^"]*)"[^>]*>(.*?)</textarea>`).FindAllStringSubmatch(form, -1) {
		values.Add(m[1], html.UnescapeString(m[2]))
	}
	for _, m := range regexp.MustCompile(`(?s)<select[^>]*name="([^"]*)"[^>]*>(.*?)</select>`).FindAllStringSubmatch(form, -1) {
		chosen := ""
		if o := regexp.MustCompile(`<option value="([^"]*)" selected>`).FindStringSubmatch(m[2]); o != nil {
			chosen = html.UnescapeString(o[1])
		}
		values.Add(m[1], chosen)
	}
	return values
}

// TestDashboardStepEditorRoundTrip posts the form each page renders, as a
// browser does, so reshaping the form and then saving is covered end to end.
func TestDashboardStepEditorRoundTrip(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := core.New(core.Config{Store: st, Ops: ops.Builtin()})
	defer c.Wait()
	b := newBrowser(c, "127.0.0.1:47659")
	const origin = "http://127.0.0.1:47659"
	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	signIn := httptest.NewRecorder()
	b.server.Handler.ServeHTTP(signIn, httptest.NewRequest(http.MethodGet, link.String(), nil))
	cookie := signIn.Result().Cookies()[0]
	serve := func(method, path string, values url.Values, want int, contains ...string) string {
		t.Helper()
		var req *http.Request
		if method == http.MethodGet {
			req = httptest.NewRequest(method, origin+path, nil)
		} else {
			req = httptest.NewRequest(method, origin+path, strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		for _, text := range contains {
			if !strings.Contains(rec.Body.String(), text) {
				t.Fatalf("%s %s: missing %q in %s", method, path, text, rec.Body)
			}
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			return loc
		}
		return rec.Body.String()
	}
	draftCount := func() int {
		t.Helper()
		list, err := c.ListDrafts(50)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	// A workflow the review rejects leaves one draft, and the retry form on
	// that page updates it instead of starting another.
	bad := `{"name":"round-trip","trigger":{"type":"manual"},"steps":[{"id":"x","op":"no.such@1"}]}`
	page := serve(http.MethodPost, "/drafts", url.Values{"request": {"round trip"}, "workflow": {bad}, "summary": {"Two steps."}}, http.StatusBadRequest, "Edit workflow JSON")
	if got := draftCount(); got != 1 {
		t.Fatalf("a rejected workflow left %d drafts", got)
	}
	m := regexp.MustCompile(`action="(/drafts/[^"/]+/submit)"`).FindStringSubmatch(page)
	rev := regexp.MustCompile(`name="revision" value="(\d+)"`).FindStringSubmatch(page)
	if m == nil || rev == nil {
		t.Fatalf("rejected workflow page has no retry form: %s", page)
	}
	def := workflow.Definition{Name: "round-trip", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "fetch", Op: "list.filter@1", Input: map[string]json.RawMessage{
			"items": json.RawMessage(`[]`), "field": json.RawMessage(`"id"`), "equals": json.RawMessage(`"a"`),
		}},
		{ID: "log", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`"hi"`)}},
	}}
	data, _ := json.Marshal(def)
	location := strings.TrimSuffix(serve(http.MethodPost, m[1], url.Values{"revision": {rev[1]}, "request": {"round trip"}, "workflow": {string(data)}, "summary": {"Two steps."}}, http.StatusSeeOther), "/submit")
	if got := draftCount(); got != 1 {
		t.Fatalf("the retry started another draft: %d drafts", got)
	}
	current := func() core.DraftView {
		t.Helper()
		d, err := c.GetDraft(strings.TrimPrefix(location, "/drafts/"))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	ops := func() []string {
		var out []string
		for _, s := range current().Definition.Steps {
			out = append(out, s.ID+"="+s.Op)
		}
		return out
	}
	expect := func(want ...string) {
		t.Helper()
		if got := ops(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("steps: got %v want %v", got, want)
		}
	}

	// Graph nodes link to the editors on the same page.
	page = serve(http.MethodGet, location, nil, http.StatusOK, `href="#step-fetch"`)
	if strings.Contains(page, `target="_blank"`) {
		t.Fatal("graph links should stay on the page")
	}

	// Move up, then save: each step keeps its own op.
	v := stepsFormValues(t, page)
	v.Set("move_up", "1")
	v = stepsFormValues(t, serve(http.MethodPost, location+"/steps", v, http.StatusOK))
	serve(http.MethodPost, location+"/steps", v, http.StatusSeeOther)
	expect("log=result.log@1", "fetch=list.filter@1")

	// Add a step, then save: the new step is kept.
	v = stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK))
	v.Set("action", "add")
	v = stepsFormValues(t, serve(http.MethodPost, location+"/steps", v, http.StatusOK))
	v.Set("action", "save")
	serve(http.MethodPost, location+"/steps", v, http.StatusSeeOther)
	expect("log=result.log@1", "fetch=list.filter@1", "step_1=result.log@1")

	// Remove the first step, move the new one up, then save.
	v = stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK))
	v.Set("remove_step", "0")
	v = stepsFormValues(t, serve(http.MethodPost, location+"/steps", v, http.StatusOK))
	v.Set("move_up", "1")
	v = stepsFormValues(t, serve(http.MethodPost, location+"/steps", v, http.StatusOK))
	serve(http.MethodPost, location+"/steps", v, http.StatusSeeOther)
	expect("step_1=result.log@1", "fetch=list.filter@1")

	// Remove input works on a key renamed in the same post.
	v = stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK))
	v.Set("step_0_input_0_key", "renamed")
	v.Set("remove_input", "0:0")
	page = serve(http.MethodPost, location+"/steps", v, http.StatusOK)
	if strings.Contains(page, `value="renamed"`) {
		t.Fatal("remove input left the renamed key")
	}

	// A validation error keeps everything else the user typed.
	v = stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK))
	v.Set("step_0_id", "renamed_step")
	v.Set("step_1_input_0_value", "{oops")
	page = serve(http.MethodPost, location+"/steps", v, http.StatusBadRequest, "not valid JSON", `value="renamed_step"`, "{oops")

	// A rejected JSON edit still leaves a working step editor and graph.
	d := current()
	page = serve(http.MethodPost, location+"/submit", url.Values{"revision": {strconv.Itoa(d.Revision)}, "workflow": {"{oops"}, "summary": {"x"}}, http.StatusBadRequest,
		"workflow JSON is invalid", `action="`+location+`/steps"`, "<svg")
	if strings.Contains(page, `action="/drafts//steps"`) {
		t.Fatal("steps form lost its draft")
	}

	// Rows rendered from an older revision are not applied to a newer draft.
	old := stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK))
	serve(http.MethodPost, location+"/steps", stepsFormValues(t, serve(http.MethodGet, location, nil, http.StatusOK)), http.StatusSeeOther)
	old.Set("move_up", "1")
	serve(http.MethodPost, location+"/steps", old, http.StatusConflict, "changed since that revision")
}

func TestMermaidNodeIDsDoNotCollide(t *testing.T) {
	def := &workflow.Definition{Steps: []workflow.Step{{ID: "n1", Op: "result.log@1"}, {ID: "end", Op: "result.log@1"}}}
	src := mermaidSource(def, nil)
	if a, b := mermaidNodeID("n1", 0), mermaidNodeID("end", 1); a == b || !strings.Contains(src, a+"[") || !strings.Contains(src, b+"[") {
		t.Fatalf("node ids %q and %q in:\n%s", a, b, src)
	}
	if svg := renderWorkflowDiagram(def, nil); svg == "" {
		t.Fatal("diagram with a reserved step ID did not render")
	}
}
