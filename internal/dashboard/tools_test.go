package dashboard

import (
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

const (
	managementHost   = "127.0.0.1:47659"
	managementOrigin = "http://" + managementHost
	managementCSP    = "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
)

type dashboardHarness struct {
	t      *testing.T
	c      *core.Core
	b      *browser
	cookie *http.Cookie
	origin string
}

func newDashboardHarness(t *testing.T) *dashboardHarness {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: func() time.Time {
		return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	}})
	t.Cleanup(func() {
		c.Wait()
		_ = st.Close()
	})
	b := newBrowser(c, managementHost)
	h := &dashboardHarness{t: t, c: c, b: b, origin: managementOrigin}
	link, err := url.Parse(b.issueLink())
	if err != nil {
		t.Fatal(err)
	}
	res := h.expect(httptest.NewRequest(http.MethodGet, link.String(), nil), http.StatusSeeOther)
	cookies := res.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign-in cookies: %v", cookies)
	}
	h.cookie = cookies[0]
	return h
}

func (h *dashboardHarness) request(method, path string, values url.Values) *http.Request {
	h.t.Helper()
	var body io.Reader
	if values != nil {
		body = strings.NewReader(values.Encode())
	}
	req := httptest.NewRequest(method, h.origin+path, body)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", h.origin)
	}
	return req
}

func (h *dashboardHarness) signedRequest(method, path string, values url.Values) *http.Request {
	h.t.Helper()
	req := h.request(method, path, values)
	req.AddCookie(h.cookie)
	return req
}

func (h *dashboardHarness) get(path string, want int, contains ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.expect(h.signedRequest(http.MethodGet, path, nil), want, contains...)
}

func (h *dashboardHarness) post(path string, values url.Values, want int, contains ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.expect(h.signedRequest(http.MethodPost, path, values), want, contains...)
}

func (h *dashboardHarness) expect(req *http.Request, want int, contains ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	res := httptest.NewRecorder()
	h.b.server.Handler.ServeHTTP(res, req)
	if res.Code != want {
		h.t.Fatalf("%s %s: got %d want %d: %s", req.Method, req.URL.Path, res.Code, want, res.Body)
	}
	body := res.Body.String()
	for _, text := range contains {
		if !strings.Contains(body, text) {
			h.t.Fatalf("%s %s: missing %q in %s", req.Method, req.URL.Path, text, body)
		}
	}
	return res
}

func toolDefinitionJSON(t *testing.T, name, description string) string {
	t.Helper()
	data, err := json.MarshalIndent(tools.Def{
		Name:         name,
		Description:  description,
		Inputs:       map[string]workflow.Param{},
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"label":{"type":"string"}}}`),
		Source:       "function main(input) { return {label: 'ok'}; }",
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertManagementSameOrigin(t *testing.T, h *dashboardHarness, paths []string) {
	t.Helper()
	cases := []struct {
		label   string
		host    string
		origins []string
	}{
		{label: "missing origin"},
		{label: "null origin", origins: []string{"null"}},
		{label: "different origin", origins: []string{"http://other.test"}},
		{label: "different scheme", origins: []string{"https://" + managementHost}},
		{label: "multiple origins", origins: []string{managementOrigin, managementOrigin}},
		{label: "different host", host: "other.test", origins: []string{managementOrigin}},
	}
	for _, path := range paths {
		for _, tc := range cases {
			t.Run(path+" "+tc.label, func(t *testing.T) {
				req := h.signedRequest(http.MethodPost, path, url.Values{})
				req.Header.Del("Origin")
				if tc.host != "" {
					req.Host = tc.host
				}
				for _, value := range tc.origins {
					req.Header.Add("Origin", value)
				}
				h.expect(req, http.StatusForbidden)
			})
		}
	}
}

func TestToolCatalogPage(t *testing.T) {
	h := newDashboardHarness(t)
	h.expect(h.request(http.MethodGet, "/tools", nil), http.StatusUnauthorized, "Sign in to Sagitta")
	page := h.get("/tools", http.StatusOK, "Tools", "No tools published yet.", `action="/tools"`,
		`name="action" value="review"`, `name="action" value="publish"`)
	if strings.Contains(page.Body.String(), "<tbody>") {
		t.Fatal("empty tool catalog rendered a table row")
	}
	if got := page.Header().Get("Content-Security-Policy"); got != managementCSP {
		t.Fatalf("CSP: %q", got)
	}
	if got := page.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control: %q", got)
	}
}

func TestToolReviewAndPublish(t *testing.T) {
	h := newDashboardHarness(t)
	definition := toolDefinitionJSON(t, "fixture.normalize", "Normalize a label.")
	values := url.Values{"definition": {definition}}

	before, err := h.c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	review := h.post("/tools", url.Values{"definition": {definition}, "action": {"review"}}, http.StatusOK,
		"Review", "Ref", "Effect", "ContentHash", "fixture.normalize@1")
	if !strings.Contains(html.UnescapeString(review.Body.String()), definition) {
		t.Fatal("review page did not keep the submitted definition")
	}
	after, err := h.c.ListTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("review published a tool: %d -> %d", len(before), len(after))
	}

	unknown := strings.Replace(definition, `"name"`, `"unexpected":1,"name"`, 1)
	h.post("/tools", url.Values{"definition": {unknown}, "action": {"review"}}, http.StatusBadRequest, "tool JSON is invalid")
	h.post("/tools", url.Values{"definition": {"{not json"}, "action": {"publish"}}, http.StatusBadRequest, "tool JSON is invalid")

	published := h.post("/tools", valuesWithAction(values, "publish"), http.StatusOK, "Published tool fixture.normalize@1", "Back to tools")
	if !strings.Contains(published.Body.String(), "fixture.normalize") {
		t.Fatal("published tool was not listed on the page")
	}
	tool, err := h.c.GetTool("fixture.normalize@1")
	if err != nil || tool.ApprovedBy != "cli" {
		t.Fatalf("published tool: %+v, %v", tool, err)
	}
	h.post("/tools", valuesWithAction(values, "publish"), http.StatusOK, "nothing new was published")
	all, err := h.c.ListTools()
	if err != nil || len(all) != 1 {
		t.Fatalf("tool versions: %d, %v", len(all), err)
	}

	// A rejected definition still shows the published catalog.
	rejected := h.post("/tools", url.Values{"definition": {"{not json"}, "action": {"publish"}}, http.StatusBadRequest, "tool JSON is invalid")
	if !strings.Contains(rejected.Body.String(), "fixture.normalize") {
		t.Fatal("rejected submission hid the published catalog")
	}
	if strings.Contains(rejected.Body.String(), "No tools published yet.") {
		t.Fatal("rejected submission rendered the empty catalog state")
	}
}

func TestToolCatalogSafety(t *testing.T) {
	h := newDashboardHarness(t)
	h.post("/tools", url.Values{
		"definition": {toolDefinitionJSON(t, "fixture.escaped", "<script>tool</script>")},
		"action":     {"publish"},
	}, http.StatusOK, "Published tool fixture.escaped@1")

	page := h.get("/tools", http.StatusOK, "&lt;script&gt;tool&lt;/script&gt;")
	if strings.Contains(page.Body.String(), "<script>tool</script>") || strings.Contains(page.Body.String(), "<script") {
		t.Fatal("tool text was rendered as markup")
	}
	if strings.Contains(page.Body.String(), "Delete tool") || strings.Contains(page.Body.String(), `href="/tools/`) {
		t.Fatal("tool catalog exposed a delete action or detail link")
	}
	h.expect(h.request(http.MethodPost, "/tools", url.Values{"definition": {"{}"}, "action": {"review"}}),
		http.StatusUnauthorized, "Sign in to Sagitta")
	assertManagementSameOrigin(t, h, []string{"/tools"})
}

func assertPasswordInputsEmpty(t *testing.T, page string) {
	t.Helper()
	for _, tag := range strings.Split(page, "<input") {
		end := strings.Index(tag, ">")
		if end < 0 {
			continue
		}
		attr := tag[:end]
		if strings.Contains(attr, `type="password"`) && strings.Contains(attr, "value=") {
			t.Fatalf("password input rendered a stored value: %s", attr)
		}
	}
}

func valuesWithAction(values url.Values, action string) url.Values {
	out := url.Values{}
	for key, items := range values {
		out[key] = append([]string(nil), items...)
	}
	out.Set("action", action)
	return out
}
