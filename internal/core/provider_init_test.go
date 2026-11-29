package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/store"
)

func TestProviderInitializationAndCrossProviderRouting(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("SAGITTA_TEST_CLAUDE_KEY", "fixture-only")
	opus := model.Selection{Provider: "claude", Model: "claude-opus-fixture"}
	sonnet := model.Selection{Provider: "claude", Model: "claude-sonnet-fixture"}
	sol := model.Selection{Provider: "codex", Model: "codex-sol-fixture"}
	astra := model.Selection{Provider: "codex", Model: "codex-astra-fixture"}
	want := ProviderRoutes{Planner: []model.Selection{opus, astra}, Runtime: []model.Selection{sol, sonnet}}
	proposal, err := json.Marshal(struct {
		ProviderRoutes
		Reason string `json:"reason"`
	}{want, "Use different models for complex planning and routine execution."})
	if err != nil {
		t.Fatal(err)
	}

	var claudeMode atomic.Int64
	var opusCalls, sonnetCalls atomic.Int64
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"claude-opus-fixture","display_name":"Opus","capabilities":{"structured_outputs":{"supported":true}}},{"id":"claude-sonnet-fixture","display_name":"Sonnet","capabilities":{"structured_outputs":{"supported":true}}},{"id":"unsupported","capabilities":{"structured_outputs":{"supported":false}}}],"has_more":false}`)
		case "/v1/messages":
			var req struct{ Model string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			reply := string(proposal)
			if req.Model == opus.Model {
				opusCalls.Add(1)
				switch claudeMode.Load() {
				case 429:
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"fixture limit"}}`)
					return
				case 400:
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"fixture rejection"}}`)
					return
				}
			} else if req.Model == sonnet.Model {
				sonnetCalls.Add(1)
				reply = `{"value":"claude sonnet"}`
			} else {
				t.Errorf("unexpected Claude model %q", req.Model)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_test", "model": req.Model, "role": "assistant", "type": "message",
				"stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 4, "output_tokens": 2},
				"content": []map[string]string{{"type": "text", "text": reply}},
			})
		default:
			t.Errorf("unexpected Claude route %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer claude.Close()

	dir := t.TempDir()
	codexPath := filepath.Join(dir, "codex")
	codex := `#!/bin/sh
set -eu
if [ "$1" = login ]; then
    test ! -f "$0.signed-out"
    exit
fi
if [ "$1" = app-server ]; then
    read -r handshake
    case "$handshake" in *'"method":"initialize"'*) ;; *) exit 80;; esac
    printf '%s\n' '{"id":1,"result":{}}'
    read -r ready
    case "$ready" in *'"method":"initialized"'*) ;; *) exit 81;; esac
    read -r first
    case "$first" in *'"method":"model/list"'*) ;; *) exit 82;; esac
    printf '%s\n' '{"method":"unrelated/event","params":{}}'
    printf '%s\n' '{"id":2,"result":{"data":[{"model":"codex-astra-fixture","displayName":"Astra"}],"nextCursor":"page2"}}'
    read -r second
    case "$second" in *'"cursor":"page2"'*) ;; *) exit 83;; esac
    printf '%s\n' '{"id":3,"result":{"data":[{"model":"codex-sol-fixture"},{"model":"hidden","hidden":true}],"nextCursor":null}}'
    exit
fi
cat >/dev/null
case " $* " in
  *" --model=codex-astra-fixture "*) reply='{"type":"item.completed","item":{"type":"agent_message","text":"{\"json\":\"{\\\"value\\\":\\\"codex astra\\\"}\"}"}}' ;;
  *" --model=codex-sol-fixture "*) reply='{"type":"item.completed","item":{"type":"agent_message","text":"{\"json\":\"{\\\"value\\\":\\\"codex sol\\\"}\"}"}}' ;;
  *) exit 84 ;;
esac
printf '%s\n' "$reply" '{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":3}}'
`
	if err := os.WriteFile(codexPath, []byte(codex), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(Config{Store: st, Ops: ops.Builtin(), CLIDirs: []string{dir}})
	if _, err := c.SetProvider(ProviderConfig{Name: "claude", Type: "anthropic", APIKeyRef: "env:SAGITTA_TEST_CLAUDE_KEY", BaseURL: claude.URL}, false, false); err != nil {
		t.Fatal(err)
	}

	preview, err := c.InitializeProviders(t.Context(), false)
	if err != nil || preview.Applied || preview.Bootstrap != opus || !reflect.DeepEqual(preview.Routes, want) {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	if len(preview.Inventory.Clients) != 2 || preview.Inventory.Clients[0].UnattendedRuntime != "not_integrated" ||
		len(preview.Inventory.Accounts) != 2 || len(preview.Inventory.Accounts[0].Models) != 3 || len(preview.Inventory.Accounts[1].Models) != 2 {
		t.Fatalf("inventory: %+v", preview.Inventory)
	}
	ps, err := c.Providers()
	if err != nil || len(ps.Providers) != 1 || len(ps.Routes.Planner) != 0 {
		t.Fatalf("preview changed settings: %+v, %v", ps, err)
	}
	applied, err := c.InitializeProviders(t.Context(), true)
	if err != nil || !applied.Applied || !reflect.DeepEqual(applied.Routes, want) {
		t.Fatalf("apply: %+v, %v", applied, err)
	}
	ps, err = c.Providers()
	// Apply saves the previewed proposal instead of asking the model again.
	if err != nil || len(ps.Providers) != 2 || !reflect.DeepEqual(ps.Routes, want) || opusCalls.Load() != 1 {
		t.Fatalf("saved routes: %+v, %v", ps, err)
	}
	runtime := c.runtimeRouter()
	req := model.Request{Instructions: "Return a value.", OutputSchema: []byte(`{"type":"object"}`)}
	first, err := runtime.Complete(t.Context(), req)
	if err != nil || first.Selection != sol || !strings.Contains(first.Text, "codex sol") {
		t.Fatalf("runtime primary: %+v, %v", first, err)
	}
	planner, err := c.plannerProvider()
	if err != nil {
		t.Fatal(err)
	}
	claudeMode.Store(429)
	backup, err := planner.Complete(t.Context(), req)
	if err != nil || backup.Selection != astra || !strings.Contains(backup.Text, "codex astra") {
		t.Fatalf("planner fallback: %+v, %v", backup, err)
	}
	claudeMode.Store(400)
	if _, err := planner.Complete(t.Context(), req); !errors.Is(err, model.ErrRequestRejected) {
		t.Fatalf("rejected request was routed to another provider: %v", err)
	}
	if err := os.WriteFile(codexPath+".signed-out", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err = runtime.Complete(t.Context(), req)
	if err != nil || backup.Selection != sonnet || sonnetCalls.Load() != 1 {
		t.Fatalf("runtime fallback: %+v, %v", backup, err)
	}
	req.Provider = "codex"
	if _, err := runtime.Complete(t.Context(), req); err == nil || sonnetCalls.Load() != 1 {
		t.Fatalf("explicit provider used the default fallback: %v", err)
	}
}

func TestProviderProposalRejectsUnavailableTargets(t *testing.T) {
	ps := ProviderSettings{Providers: []ProviderConfig{{Name: "claude", Type: "anthropic"}, {Name: "codex", Type: "codex"}}}
	claude := routingCandidate{Selection: model.Selection{Provider: "claude", Model: "opus"}, Type: "anthropic"}
	codex := routingCandidate{Selection: model.Selection{Provider: "codex", Model: "sol"}, Type: "codex"}
	candidates := []routingCandidate{claude, codex}
	valid := []model.Selection{claude.Selection, codex.Selection}
	for _, bad := range [][]model.Selection{
		{{Provider: "claude", Model: "invented"}, codex.Selection},
		{claude.Selection},
		{claude.Selection, codex.Selection, claude.Selection},
	} {
		if err := validateProposedRoutes(ProviderRoutes{Planner: valid, Runtime: bad}, ps, candidates); err == nil {
			t.Fatalf("accepted bad route: %+v", bad)
		}
	}
}

func TestProviderInitApplyGeneratesWithoutMatchingPreview(t *testing.T) {
	c, _ := routingPlannerCore(t)
	if _, err := c.InitializeProviders(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	// Settings changed after the preview: apply must not save the stale one.
	if _, err := c.SetProvider(ProviderConfig{Name: "extra", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_DS_KEY"}, false, false); err != nil {
		t.Fatal(err)
	}
	applied, err := c.InitializeProviders(t.Context(), true)
	if err != nil || !applied.Applied {
		t.Fatalf("apply: %+v, %v", applied, err)
	}
	if c.providerInit != nil {
		t.Fatal("apply left a pending preview")
	}
}

func TestRoutingPlannerTriesNextAccountAfterRejection(t *testing.T) {
	c, rejecting := routingPlannerCore(t)
	result, err := c.InitializeProviders(t.Context(), false)
	if err != nil || result.Bootstrap.Provider != "good" || rejecting.calls != 1 {
		t.Fatalf("routing planner: %+v, %v (rejecting calls %d)", result, err, rejecting.calls)
	}
}

// routingPlannerCore has two DeepSeek accounts: "bad" rejects every request
// and ranks first, "good" returns a valid proposal.
func routingPlannerCore(t *testing.T) (*Core, *failingProvider) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("SAGITTA_TEST_DS_KEY", "fixture-only")
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"deepseek-v4-pro","object":"model"}]}`)
	}))
	t.Cleanup(catalog.Close)
	rejecting := &failingProvider{name: "bad", err: fmt.Errorf("fixture: %w", model.ErrRequestRejected)}
	target := []model.Selection{{Provider: "good", Model: "deepseek-v4-pro"}}
	reply, err := json.Marshal(map[string]any{"planner": target, "runtime": target, "reason": "Only one account answers."})
	if err != nil {
		t.Fatal(err)
	}
	good := &model.Fake{Replies: []string{string(reply), string(reply), string(reply)}}
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// A signed-out Codex keeps a real local sign-in out of the inventory.
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := New(Config{Store: st, Ops: ops.Builtin(), CLIDirs: []string{dir}, Providers: map[string]model.Provider{"bad": rejecting, "good": good}})
	for _, name := range []string{"bad", "good"} {
		if _, err := c.SetProvider(ProviderConfig{Name: name, Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_DS_KEY", BaseURL: catalog.URL}, false, false); err != nil {
			t.Fatal(err)
		}
	}
	return c, rejecting
}

func TestChangingProviderTypeDropsItsRouteTargets(t *testing.T) {
	t.Setenv("SAGITTA_TEST_KEY", "fixture-only")
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(Config{Store: st, Ops: ops.Builtin()})
	for _, p := range []ProviderConfig{{Name: "one", Type: "anthropic", APIKeyRef: "env:SAGITTA_TEST_KEY"}, {Name: "two", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_KEY"}} {
		if _, err := c.SetProvider(p, false, false); err != nil {
			t.Fatal(err)
		}
	}
	route := []model.Selection{{Provider: "one", Model: "claude-opus-x"}, {Provider: "two", Model: "deepseek-flash"}}
	if _, err := c.SetProviderRoutes(ProviderRoutes{Planner: route, Runtime: route}); err != nil {
		t.Fatal(err)
	}
	// Same type keeps the route; a new type drops the account's targets.
	if ps, err := c.SetProvider(ProviderConfig{Name: "two", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_KEY", Effort: "low"}, false, false); err != nil || len(ps.Routes.Runtime) != 2 {
		t.Fatalf("same-type update: %+v, %v", ps.Routes, err)
	}
	ps, err := c.SetProvider(ProviderConfig{Name: "one", Type: "deepseek", APIKeyRef: "env:SAGITTA_TEST_KEY"}, false, false)
	want := []model.Selection{{Provider: "two", Model: "deepseek-flash"}}
	if err != nil || !reflect.DeepEqual(ps.Routes.Planner, want) || !reflect.DeepEqual(ps.Routes.Runtime, want) {
		t.Fatalf("type change: %+v, %v", ps.Routes, err)
	}
}
