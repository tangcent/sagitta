package service_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
)

func TestModelProfilesOverHTTP(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Now: func() time.Time {
		return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	}})
	srv := httptest.NewServer(service.Handler(c))
	defer func() { srv.Close(); c.Wait(); st.Close() }()
	cl := srv.Client()

	status, body := requestJSON(t, cl, srv.URL, http.MethodPut, "/v1/model-profiles", `{"provider_type":"anthropic","model":"claude-sonnet-4-5","lifecycle":"stable","capabilities":["planning"],"source":"https://docs.anthropic.com/models","checked_at":"2026-12-01"}`)
	if status != http.StatusOK || !strings.Contains(body, `"status":"current"`) || !strings.Contains(body, `"claude-sonnet-4-5"`) {
		t.Fatalf("set profile: %d %s", status, body)
	}

	status, body = requestJSON(t, cl, srv.URL, http.MethodGet, "/v1/model-profiles", "")
	if status != http.StatusOK || !strings.Contains(body, `"planning"`) {
		t.Fatalf("list profiles: %d %s", status, body)
	}

	status, body = requestJSON(t, cl, srv.URL, http.MethodPut, "/v1/model-profiles", `{"provider_type":"openai","model":"gpt-5"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid type: %d %s", status, body)
	}

	status, body = requestJSON(t, cl, srv.URL, http.MethodDelete, "/v1/model-profiles?type=anthropic&model=claude-sonnet-4-5", "")
	if status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("remove profile: %d %s", status, body)
	}
	status, _ = requestJSON(t, cl, srv.URL, http.MethodDelete, "/v1/model-profiles?type=anthropic&model=claude-sonnet-4-5", "")
	if status != http.StatusNotFound {
		t.Fatalf("second remove: %d", status)
	}
}

func TestModelProfilesRefreshValidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st})
	srv := httptest.NewServer(service.Handler(c))
	defer func() { srv.Close(); c.Wait(); st.Close() }()
	cl := srv.Client()

	status, body := requestJSON(t, cl, srv.URL, http.MethodPost, "/v1/model-profiles/refresh", `{"type":"openai"}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "unsupported provider type") {
		t.Fatalf("refresh: %d %s", status, body)
	}
}
