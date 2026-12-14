package service_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
)

func TestModelEvaluationsValidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st})
	srv := httptest.NewServer(service.Handler(c))
	defer func() { srv.Close(); c.Wait(); st.Close() }()
	cl := srv.Client()

	status, body := requestJSON(t, cl, srv.URL, http.MethodPost, "/v1/model-evaluations", `{"fixtures":[]}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "at least one fixture") {
		t.Fatalf("no fixtures: %d %s", status, body)
	}

	status, body = requestJSON(t, cl, srv.URL, http.MethodPost, "/v1/model-evaluations",
		`{"type":"openai","fixtures":[{"name":"x","instructions":"i","expected":"e","match":"exact"}]}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "unsupported provider type") {
		t.Fatalf("unknown type: %d %s", status, body)
	}
}
