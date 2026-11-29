package core_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/workflow"
)

func TestProviderSetupGuidance(t *testing.T) {
	dir := t.TempDir()
	codex := filepath.Join(dir, "codex")
	marker := codex + ".signed-out"
	if err := os.WriteFile(codex, []byte("#!/bin/sh\n[ ! -f \"$0.signed-out\" ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	clock := &clock{t: t0}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), CLIDirs: []string{dir}, Now: clock.Now})
	check := func(name string, passive bool) core.ProviderGuidance {
		t.Helper()
		g, err := c.ModelProviderGuidance(t.Context(), name, passive)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}

	offer := check("", true)
	if offer.Message == "" || offer.CodexPath != codex || offer.Revision == "" {
		t.Fatalf("missing setup offer: %+v", offer)
	}
	if again := check("", true); again.Message != "" {
		t.Fatalf("repeated passive hint: %+v", again)
	}
	if named := check("pinned", false); named.Message == "" || named.CodexPath != "" {
		t.Fatalf("offered to switch a pinned provider: %+v", named)
	}
	if ps, err := c.Providers(); err != nil || ps.Runtime != "" || len(ps.Providers) != 0 {
		t.Fatalf("checking modified settings: %+v, %v", ps, err)
	}
	if ps, err := c.UseCodex(t.Context(), offer); err != nil || ps.Runtime != "codex" {
		t.Fatalf("accepting offer: %+v, %v", ps, err)
	}
	if _, err := c.UseCodex(t.Context(), offer); !isCode(err, core.CodeConflict) {
		t.Fatalf("stale offer accepted: %v", err)
	}
	if g := check("", false); g.Message != "" {
		t.Fatalf("configured provider is unavailable: %+v", g)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if g := check("", false); g.Message != "" {
		t.Fatalf("cache expired early: %+v", g)
	}
	clock.Add(31 * time.Second)
	if g := check("", true); !strings.Contains(g.Message, "codex login") || g.CodexPath != "" {
		t.Fatalf("missing sign-in feedback: %+v", g)
	}
	if g := check("", true); g.Message != "" {
		t.Fatalf("repeated sign-in hint: %+v", g)
	}
}

func TestProviderGuidanceTracksAPIRejectionWithoutProbing(t *testing.T) {
	var calls, status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if code := status.Load(); code != http.StatusOK {
			http.Error(w, "body-with-private-details", int(code))
			return
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"value\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer api.Close()
	t.Setenv("SAGITTA_GUIDANCE_TEST_KEY", "synthetic")
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := core.New(core.Config{Store: st, Ops: ops.Builtin()})
	defer c.Wait()
	if _, err := c.SetProvider(core.ProviderConfig{Name: "ds", Type: "deepseek", APIKeyRef: "env:SAGITTA_GUIDANCE_TEST_KEY", BaseURL: api.URL}, false, true); err != nil {
		t.Fatal(err)
	}
	check := func() string {
		t.Helper()
		g, err := c.ModelProviderGuidance(t.Context(), "ds", false)
		if err != nil {
			t.Fatal(err)
		}
		return g.Message
	}
	if got := check(); got != "" || calls.Load() != 0 {
		t.Fatalf("provider check made a remote request: %q, %d", got, calls.Load())
	}
	task, err := c.Create(workflow.Definition{Name: "guidance", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "ask", Model: &workflow.ModelStep{Instructions: "test", OutputSchema: json.RawMessage(`{"type":"object","properties":{"value":{"type":"boolean"}}}`)}},
	}}, "cli")
	if err != nil {
		t.Fatal(err)
	}
	run := func() store.Run {
		t.Helper()
		r, err := c.RunNow(task.Task.ID)
		if err != nil {
			t.Fatal(err)
		}
		finished, err := c.WaitRun(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return finished
	}
	if r := run(); r.Status != "failed" || check() != "" {
		t.Fatalf("temporary outage became a credential failure: %+v", r)
	}
	status.Store(http.StatusUnauthorized)
	if r := run(); r.Status != "failed" || strings.Contains(r.Error, "body-with-private-details") {
		t.Fatalf("authentication details leaked or run succeeded: %+v", r)
	}
	if got := check(); !strings.Contains(got, "HTTP 401") {
		t.Fatalf("missing credential guidance: %q", got)
	}
	status.Store(http.StatusOK)
	if r := run(); r.Status != "succeeded" || check() != "" {
		t.Fatalf("provider recovery: %+v", r)
	}
}
