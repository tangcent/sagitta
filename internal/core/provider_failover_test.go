package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/store"
)

type failingProvider struct {
	name  string
	err   error
	calls int
}

func (f *failingProvider) Name() string { return f.name }

func (f *failingProvider) Complete(context.Context, model.Request) (model.Response, error) {
	f.calls++
	return model.Response{}, f.err
}

func providerTestCore(t *testing.T, injected map[string]model.Provider) (*Core, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := New(Config{Store: st, Providers: injected, Now: func() time.Time { return time.Now() }})
	t.Cleanup(func() { c.Wait(); st.Close() })
	return c, st
}

func TestProviderFailoverOnDefaultRole(t *testing.T) {
	down := &failingProvider{name: "down", err: errors.New("primary is down")}
	backup := &model.Fake{Replies: []string{`{"ok":true}`}}
	c, _ := providerTestCore(t, map[string]model.Provider{"primary": down, "secondary": backup})
	for _, name := range []string{"primary", "secondary"} {
		if _, err := c.SetProvider(ProviderConfig{Name: name, Type: "deepseek", Token: "unused"}, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.SetProviderRoles("primary", "primary"); err != nil {
		t.Fatal(err)
	}
	req := model.Request{OutputSchema: json.RawMessage(`{"type":"object"}`)}
	resp, err := c.runtimeRouter().Complete(context.Background(), req)
	if err != nil || resp.Text != `{"ok":true}` {
		t.Fatalf("default runtime did not fail over: %q, %v", resp.Text, err)
	}
	if backup.Calls() != 1 || down.calls != 1 {
		t.Fatalf("calls: backup=%d primary=%d", backup.Calls(), down.calls)
	}
	planner, err := c.plannerProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := planner.Complete(context.Background(), req); err != nil {
		t.Fatalf("planner did not fail over: %v", err)
	}
	// A step that names a provider must not silently switch accounts.
	if _, err := c.runtimeRouter().Complete(context.Background(), model.Request{Provider: "primary", OutputSchema: req.OutputSchema}); err == nil {
		t.Fatal("explicit provider should not fail over")
	}
	if backup.Calls() != 2 {
		t.Fatalf("explicit provider used failover target: %d calls", backup.Calls())
	}
}

func TestMultipleProvidersAndRoles(t *testing.T) {
	c, st := providerTestCore(t, nil)
	first, err := c.SetProvider(ProviderConfig{Type: "deepseek", Token: "first-token"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.SetProvider(ProviderConfig{Type: "deepseek", Token: "second-token"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Providers[0].Name != "deepseek" || second.Providers[1].Name != "deepseek-2" {
		t.Fatalf("unexpected names: %+v", second.Providers)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "first-token") || strings.Contains(string(b), "second-token") {
		t.Fatalf("provider settings leaked tokens: %s", b)
	}
	var tokens map[string]string
	if _, err := st.GetSetting("provider_tokens", &tokens); err != nil {
		t.Fatal(err)
	}
	if tokens["deepseek"] != "first-token" || tokens["deepseek-2"] != "second-token" {
		t.Fatalf("tokens not stored separately: %+v", tokens)
	}
	check, err := c.Providers()
	if err != nil || !check.Providers[0].InlineCredential || !check.Providers[1].InlineCredential {
		t.Fatalf("inline credential flag missing: %+v, %v", check, err)
	}
	if _, err := c.SetProviderRoles("deepseek-2", "deepseek"); err != nil {
		t.Fatal(err)
	}
	ps, err := c.Providers()
	if err != nil || ps.Planner != "deepseek-2" || ps.Runtime != "deepseek" {
		t.Fatalf("roles not saved: %+v, %v", ps, err)
	}
	if _, err := c.SetProviderRoles("missing", ""); err == nil {
		t.Fatal("unknown planner should be rejected")
	}
	if _, err := c.SetProvider(ProviderConfig{Name: "local", Type: "codex"}, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetProviderRoles("local", ""); err == nil {
		t.Fatal("codex planner should be rejected")
	}
	if _, err := c.RemoveProvider("deepseek"); err != nil {
		t.Fatal(err)
	}
	ps, err = c.Providers()
	if err != nil || ps.Runtime != "" {
		t.Fatalf("removing runtime should clear the role: %+v, %v", ps, err)
	}
	if ps.Planner != "deepseek-2" {
		t.Fatalf("removing runtime changed planner: %+v", ps)
	}
}

func TestProviderFailoverStopsOnRejectedOrCancelled(t *testing.T) {
	rejected := &failingProvider{name: "bad", err: fmt.Errorf("deepseek API returned 400: too long: %w", model.ErrRequestRejected)}
	backup := &model.Fake{Replies: []string{`{"ok":true}`}}
	f := &failoverProvider{name: "bad", providers: []model.Provider{rejected, backup}}
	req := model.Request{OutputSchema: json.RawMessage(`{"type":"object"}`)}
	if _, err := f.Complete(context.Background(), req); !errors.Is(err, model.ErrRequestRejected) {
		t.Fatalf("rejected request: %v", err)
	}
	if backup.Calls() != 0 {
		t.Fatalf("a rejected request was sent to the next account")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	down := &failingProvider{name: "down", err: errors.New("request failed")}
	f = &failoverProvider{name: "down", providers: []model.Provider{down, backup}}
	if _, err := f.Complete(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call: %v", err)
	}
	if backup.Calls() != 0 {
		t.Fatalf("a cancelled call was sent to the next account")
	}
}

func TestSetProviderKeepsInlineToken(t *testing.T) {
	c, st := providerTestCore(t, nil)
	if _, err := c.AddProvider(ProviderConfig{Type: "deepseek", Token: "kept"}, false, false); err != nil {
		t.Fatal(err)
	}
	ps, err := c.SetProvider(ProviderConfig{Name: "deepseek", Type: "deepseek", Model: "deepseek-pro"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Providers[0].APIKeyRef != "" || !ps.Providers[0].InlineCredential || ps.Providers[0].Model != "deepseek-pro" {
		t.Fatalf("replace without a key dropped the token: %+v", ps.Providers[0])
	}
	var tokens map[string]string
	if _, err := st.GetSetting("provider_tokens", &tokens); err != nil || tokens["deepseek"] != "kept" {
		t.Fatalf("token after replace: %+v, %v", tokens, err)
	}
	ps, err = c.SetProvider(ProviderConfig{Name: "deepseek", Type: "deepseek", APIKeyRef: "env:OTHER"}, false, false)
	if err != nil || ps.Providers[0].InlineCredential {
		t.Fatalf("a key-ref should replace the inline token: %+v, %v", ps, err)
	}
	if _, err := c.AddProvider(ProviderConfig{Name: "deepseek", Type: "deepseek", Token: "t2"}, false, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("adding an existing name should conflict: %v", err)
	}
}

func TestClearProviderInlineToken(t *testing.T) {
	c, st := providerTestCore(t, nil)
	if _, err := c.AddProvider(ProviderConfig{Name: "claude", Type: "anthropic", Token: "stored"}, false, false); err != nil {
		t.Fatal(err)
	}
	ps, err := c.SetProvider(ProviderConfig{Name: "claude", Type: "anthropic", ClearToken: true}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Providers[0].InlineCredential || ps.Providers[0].APIKeyRef != "" {
		t.Fatalf("explicit clear kept the inline credential: %+v", ps.Providers[0])
	}
	var tokens map[string]string
	if _, err := st.GetSetting("provider_tokens", &tokens); err != nil || tokens["claude"] != "" {
		t.Fatalf("token after clear: %+v, %v", tokens, err)
	}
	// Clearing again stays a no-op instead of failing.
	if _, err := c.SetProvider(ProviderConfig{Name: "claude", Type: "anthropic", ClearToken: true}, false, false); err != nil {
		t.Fatal(err)
	}
	// A token and an explicit clear contradict each other.
	if _, err := c.SetProvider(ProviderConfig{Name: "claude", Type: "anthropic", Token: "new", ClearToken: true}, false, false); err == nil || !strings.Contains(err.Error(), "clear-token") {
		t.Fatalf("token with clear-token should be rejected: %v", err)
	}

	// DeepSeek falls back to its default environment reference after a clear.
	if _, err := c.AddProvider(ProviderConfig{Name: "ds", Type: "deepseek", Token: "stored"}, false, false); err != nil {
		t.Fatal(err)
	}
	ps, err = c.SetProvider(ProviderConfig{Name: "ds", Type: "deepseek", ClearToken: true}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var ds ProviderConfig
	for _, p := range ps.Providers {
		if p.Name == "ds" {
			ds = p
		}
	}
	if ds.InlineCredential || ds.APIKeyRef != model.DefaultDeepSeekKeyRef {
		t.Fatalf("deepseek clear did not fall back to the default ref: %+v", ds)
	}
}
