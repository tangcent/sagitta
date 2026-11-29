package service_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
)

func requestJSON(t *testing.T, client *http.Client, base, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func TestProviderAddAndRolesOverHTTP(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st})
	srv := httptest.NewServer(service.Handler(c))
	defer func() { srv.Close(); c.Wait(); st.Close() }()
	cl := srv.Client()

	for _, want := range []string{"deepseek", "deepseek-2"} {
		status, body := requestJSON(t, cl, srv.URL, http.MethodPost, "/v1/providers", `{"type":"deepseek","token":"secret-token"}`)
		if status != http.StatusOK || strings.Contains(body, "secret-token") {
			t.Fatalf("add provider: %d %s", status, body)
		}
		var ps core.ProviderSettings
		if err := json.Unmarshal([]byte(body), &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Providers) == 0 || ps.Providers[len(ps.Providers)-1].Name != want {
			t.Fatalf("unexpected name in %s", body)
		}
	}
	status, body := requestJSON(t, cl, srv.URL, http.MethodPut, "/v1/providers/roles", `{"planner":"deepseek-2","runtime":"deepseek"}`)
	if status != http.StatusOK {
		t.Fatalf("set roles: %d %s", status, body)
	}
	status, body = requestJSON(t, cl, srv.URL, http.MethodGet, "/v1/providers", "")
	if status != http.StatusOK || !strings.Contains(body, `"planner":"deepseek-2"`) || !strings.Contains(body, `"runtime":"deepseek"`) {
		t.Fatalf("roles not persisted: %d %s", status, body)
	}
	status, _ = requestJSON(t, cl, srv.URL, http.MethodPut, "/v1/providers/roles", `{"planner":"missing","runtime":"deepseek"}`)
	if status != http.StatusNotFound {
		t.Fatalf("unknown planner status: %d", status)
	}
}
