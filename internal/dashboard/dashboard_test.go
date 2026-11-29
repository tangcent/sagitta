package dashboard

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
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
	browse(http.MethodPost, origin+"/v1/web/disable", "", "", http.StatusNotFound)
	browse(http.MethodPost, origin+"/v1/tasks/"+task.ID+"/pause", "", "", http.StatusNotFound)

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
