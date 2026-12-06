package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestDashboardShowsScheduledRuns(t *testing.T) {
	home := t.TempDir()
	st, err := store.Open(filepath.Join(home, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 11, 28, 16, 4, 0, 0, time.UTC)
	provider := &model.Fake{Usage: model.Usage{InputTokens: 100, OutputTokens: 20, Known: true}}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Provider: provider, Now: func() time.Time { return now }})
	defer c.Wait()

	fixture, err := filepath.Abs("../../examples/review-requests/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := os.ReadFile("../../examples/review-requests/workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	var def workflow.Definition
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(definition), "__FIXTURE__", fixture)), &def); err != nil {
		t.Fatal(err)
	}
	def.Trigger.Timezone = "UTC"
	def.Description = "<script>fixture</script>"
	registered, err := c.Create(def, "test")
	if err != nil {
		t.Fatal(err)
	}
	task := registered.Task
	now = now.Add(time.Minute)
	c.Tick()
	c.Wait()
	runs, err := c.ListRuns(task.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].ModelCalls != 1 || runs[0].Version != task.CurrentVersion {
		t.Fatalf("scheduled fixture runs: %+v, %v", runs, err)
	}

	d := New(c, home, "127.0.0.1:0")
	defer d.Close()
	control := d.LocalControl(service.Handler(c))
	localRequest := func(method, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		control.ServeHTTP(res, httptest.NewRequest(method, path, nil))
		if res.Code != want {
			t.Fatalf("control %s %s: got %d want %d: %s", method, path, res.Code, want, res.Body)
		}
		return res
	}
	if err := d.Restore(); err != nil || d.browser != nil {
		t.Fatalf("fresh home should have no browser listener: %v", err)
	}
	localRequest(http.MethodPost, "/v1/web/open", http.StatusConflict)
	var link map[string]string
	res := localRequest(http.MethodPost, "/v1/web/enable", http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	login, err := url.Parse(link["url"])
	if err != nil || login.Query().Get("token") == "" {
		t.Fatalf("invalid sign-in link: %v", err)
	}
	origin := "http://" + login.Host
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	browse := func(method, address, host, requestOrigin string, want int, fragments ...string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d: %s (%v)", method, req.URL.Path, resp.StatusCode, want, data, err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(data), fragment) {
				t.Fatalf("%s: missing %q in %s", req.URL.Path, fragment, data)
			}
		}
		if strings.Contains(string(data), "<script>fixture</script>") {
			t.Fatal("task description was rendered as markup")
		}
		return resp
	}
	browse(http.MethodGet, origin+"/", "", "", http.StatusUnauthorized, "Sign in to Sagitta")
	browse(http.MethodGet, origin+"/", "unrelated.test", "", http.StatusForbidden)
	browse(http.MethodGet, origin+"/", "", "https://unrelated.test", http.StatusForbidden)
	browse(http.MethodHead, login.String(), "", "", http.StatusMethodNotAllowed)
	loginResponse := browse(http.MethodGet, login.String(), "", "", http.StatusSeeOther)
	cookies := loginResponse.Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode ||
		loginResponse.Header.Get("Location") != "/" || loginResponse.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("sign-in must set a protected cookie and remove the token from the URL")
	}
	browse(http.MethodGet, login.String(), "", "", http.StatusUnauthorized, "already been used")
	browse(http.MethodGet, origin+"/", "", "", http.StatusOK, task.Name, "v1")
	browse(http.MethodGet, origin+"/tasks/"+task.ID, "", "", http.StatusOK, task.Name, "&lt;script&gt;fixture&lt;/script&gt;")
	browse(http.MethodGet, origin+"/runs", "", "", http.StatusOK, runs[0].ID)
	browse(http.MethodGet, origin+"/runs/"+runs[0].ID, "", "", http.StatusOK, "100 / 20", "succeeded")
	browse(http.MethodGet, origin+"/runs/missing", "", "", http.StatusNotFound)
	browse(http.MethodPost, origin+"/v1/web/disable", "", origin, http.StatusNotFound)
	browse(http.MethodPost, origin+"/v1/tasks/"+task.ID+"/pause", "", origin, http.StatusNotFound)

	d.Close()
	if err := d.Restore(); err != nil || d.browser == nil {
		t.Fatalf("enabled dashboard not restored: %v", err)
	}
	browse(http.MethodGet, "http://"+d.browser.host+"/", "", "", http.StatusUnauthorized)
	localRequest(http.MethodPost, "/v1/web/disable", http.StatusOK)
	if err := d.Restore(); err != nil || d.browser != nil {
		t.Fatalf("disabled dashboard was restored: %v", err)
	}
}

func TestDashboardTaskControls(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	opsRegistry := ops.Builtin()
	opsRegistry.Register(ops.Op{
		OpSpec: workflow.OpSpec{Name: "fixture.wait", Version: "1", Effect: workflow.EffectNone},
		Run: func(ctx context.Context, _ *ops.Env, _ map[string]any) (map[string]any, error) {
			close(started)
			select {
			case <-ctx.Done():
				close(cancelled)
				<-release
				return nil, ctx.Err()
			case <-release:
				return nil, nil
			}
		},
	})
	now := time.Date(2026, 11, 28, 16, 4, 0, 0, time.UTC)
	c := core.New(core.Config{Store: st, Ops: opsRegistry, Now: func() time.Time { return now }})
	defer func() { finish(); c.Wait() }()
	registered, err := c.Create(workflow.Definition{
		Name: "fixture-task", Trigger: workflow.Trigger{Type: "cron", Schedule: "*/5 * * * *", Timezone: "UTC"},
		Steps: []workflow.Step{{ID: "wait", Op: "fixture.wait@1"}},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:47659"
	const origin = "http://" + host
	b := newBrowser(c, host)
	taskID := registered.Task.ID
	taskPath := "/tasks/" + taskID

	request := func(method, path string) *http.Request {
		return httptest.NewRequest(method, origin+path, nil)
	}
	serve := func(req *http.Request, want int, contains ...string) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		b.server.Handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", req.Method, req.URL.Path, resp.Code, want, resp.Body)
		}
		for _, text := range contains {
			if !strings.Contains(resp.Body.String(), text) {
				t.Fatalf("%s %s: missing %q in %s", req.Method, req.URL.Path, text, resp.Body)
			}
		}
		return resp
	}
	unsigned := request(http.MethodPost, taskPath+"/pause")
	unsigned.Header.Set("Origin", origin)
	serve(unsigned, http.StatusUnauthorized, "Sign in to Sagitta")
	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	signIn := serve(request(http.MethodGet, link.RequestURI()), http.StatusSeeOther)
	cookies := signIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign-in cookies: %v", cookies)
	}
	signed := func(method, path string) *http.Request {
		req := request(method, path)
		req.AddCookie(cookies[0])
		return req
	}
	submit := func(path string) *http.Request {
		req := signed(http.MethodPost, path)
		req.Header.Set("Origin", origin)
		return req
	}
	at := now.Add(time.Hour).Format(time.RFC3339)
	once, err := c.Create(workflow.Definition{
		Name: "once", Trigger: workflow.Trigger{Type: "at", At: at},
		Steps: []workflow.Step{{ID: "record", Op: "result.log@1", Input: map[string]json.RawMessage{"value": json.RawMessage(`"once"`)}}},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	oncePath := "/tasks/" + once.Task.ID
	serve(signed(http.MethodGet, "/"), http.StatusOK, "Once at", at)
	serve(signed(http.MethodGet, oncePath), http.StatusOK, "Once at", at, "Pause schedule")
	serve(submit(oncePath+"/pause"), http.StatusSeeOther)
	serve(signed(http.MethodGet, oncePath), http.StatusOK, "Paused", "Resume schedule")
	serve(submit(oncePath+"/resume"), http.StatusSeeOther)
	serve(signed(http.MethodGet, oncePath), http.StatusOK, "Once at", "Pause schedule")

	serve(signed(http.MethodGet, taskPath+"/pause"), http.StatusMethodNotAllowed)
	for _, tc := range []struct {
		label   string
		host    string
		origins []string
	}{
		{label: "missing origin"},
		{label: "null origin", origins: []string{"null"}},
		{label: "different origin", origins: []string{"http://other.test"}},
		{label: "different scheme", origins: []string{"https://" + host}},
		{label: "multiple origins", origins: []string{origin, origin}},
		{label: "different host", host: "other.test", origins: []string{origin}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			req := signed(http.MethodPost, taskPath+"/pause")
			if tc.host != "" {
				req.Host = tc.host
			}
			for _, value := range tc.origins {
				req.Header.Add("Origin", value)
			}
			serve(req, http.StatusForbidden)
		})
	}
	page := serve(signed(http.MethodGet, taskPath), http.StatusOK, "Pause schedule", "Run approved workflow now", "current approved version", "active")
	if page.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("task forms must preserve the same-origin Origin header")
	}
	pause := serve(submit(taskPath+"/pause"), http.StatusSeeOther)
	if pause.Header().Get("Location") != taskPath {
		t.Fatalf("pause redirect: %s", pause.Header().Get("Location"))
	}
	serve(signed(http.MethodGet, taskPath), http.StatusOK, "Resume schedule", "paused")
	task, err := c.Get(taskID)
	if err != nil || task.Task.Status != store.TaskPaused || task.Task.NextFireAt != nil || task.Task.CurrentVersion != registered.Task.CurrentVersion {
		t.Fatalf("paused task: %+v, %v", task.Task, err)
	}

	kickoff := serve(submit(taskPath+"/run"), http.StatusSeeOther)
	runPath := kickoff.Header().Get("Location")
	if !strings.HasPrefix(runPath, "/runs/") {
		t.Fatalf("run redirect: %s", runPath)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("manual run did not start")
	}
	serve(signed(http.MethodGet, runPath), http.StatusOK, "running", "Cancel run", "manual", "v1")
	overlap := serve(submit(taskPath+"/run"), http.StatusSeeOther)
	serve(signed(http.MethodGet, overlap.Header().Get("Location")), http.StatusOK, "skipped", "still active")
	cancel := serve(submit(runPath+"/cancel"), http.StatusSeeOther)
	if cancel.Header().Get("Location") != runPath {
		t.Fatalf("cancel redirect: %s", cancel.Header().Get("Location"))
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not receive cancellation")
	}
	page = serve(signed(http.MethodGet, runPath), http.StatusOK, "Cancellation requested.", "Refresh status")
	if strings.Contains(page.Body.String(), "Cancel run") {
		t.Fatal("cancel button still visible while cancellation is pending")
	}
	finish()
	c.Wait()
	run, err := c.GetRun(strings.TrimPrefix(runPath, "/runs/"))
	if err != nil || run.Status != runner.StatusCancelled || !run.CancelRequested || run.Version != registered.Task.CurrentVersion {
		t.Fatalf("cancelled run: %+v, %v", run, err)
	}
	serve(submit(runPath+"/cancel"), http.StatusConflict, "This run is no longer active.", runPath)
	serve(submit(taskPath+"/resume"), http.StatusSeeOther)
	serve(signed(http.MethodGet, taskPath), http.StatusOK, "Pause schedule", "active")
	task, err = c.Get(taskID)
	if err != nil || task.Task.Status != store.TaskActive || task.Task.NextFireAt == nil || !task.Task.NextFireAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("resumed task: %+v, %v", task.Task, err)
	}
}

func TestStartReportsPortConflict(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	d := &Dashboard{address: occupied.Addr().String()}
	err = d.start()
	if err == nil {
		t.Fatal("expected a port conflict")
	}
	for _, want := range []string{occupied.Addr().String(), "lsof", "sTCP:LISTEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("start error %q does not mention %q", err, want)
		}
	}
}

func TestDashboardManagementNavigation(t *testing.T) {
	h := newDashboardHarness(t)
	toolsPage := h.get("/tools", http.StatusOK,
		`href="/tools" aria-current="page"`, `href="/"`, `href="/drafts"`, `href="/runs"`)
	if strings.Contains(toolsPage.Body.String(), `href="/providers" aria-current="page"`) {
		t.Fatal("tools page marked Providers as current")
	}
	providersPage := h.get("/providers", http.StatusOK,
		`href="/providers" aria-current="page"`, `href="/"`, `href="/drafts"`, `href="/runs"`)
	if strings.Contains(providersPage.Body.String(), `href="/tools" aria-current="page"`) {
		t.Fatal("providers page marked Tools as current")
	}
	signIn := h.expect(h.request(http.MethodGet, "/signin?token=used", nil), http.StatusUnauthorized, "Sign in to Sagitta")
	if strings.Contains(signIn.Body.String(), "<nav>") {
		t.Fatal("sign-in page rendered the dashboard navigation")
	}
	for _, body := range []string{toolsPage.Body.String(), providersPage.Body.String()} {
		if strings.Contains(body, "<script") {
			t.Fatal("a management page rendered a script")
		}
	}
}

func TestDashboardManagementSecurityMatrix(t *testing.T) {
	h := newDashboardHarness(t)
	for _, path := range []string{"/tools", "/providers"} {
		h.expect(h.request(http.MethodGet, path, nil), http.StatusUnauthorized, "Sign in to Sagitta")
	}
	paths := []string{
		"/tools", "/providers", "/providers/routes", "/providers/roles",
		"/providers/claude/edit", "/providers/claude/remove",
	}
	for _, path := range paths {
		h.expect(h.request(http.MethodPost, path, url.Values{}), http.StatusUnauthorized, "Sign in to Sagitta")
	}
	assertManagementSameOrigin(t, h, paths)
}

func TestOpenStartsEnabledDashboard(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "web.enabled"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := New(nil, home, "127.0.0.1:0")
	defer d.Close()
	res := httptest.NewRecorder()
	d.LocalControl(http.NotFoundHandler()).ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/web/open", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("open: got %d: %s", res.Code, res.Body)
	}
	var link map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &link); err != nil || link["url"] == "" {
		t.Fatalf("invalid link: %v, %v", link, err)
	}
}
