package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/store"
)

func TestPlannerAPIKeySetup(t *testing.T) {
	const key = "fixture-planner-secret"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"claude-fixture","capabilities":{"structured_outputs":{"supported":true}}}],"has_more":false}`)
	}))
	defer api.Close()
	t.Setenv("ANTHROPIC_BASE_URL", api.URL)
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fake := &model.Fake{Replies: []string{`{"status":"needs_input","summary":"Choose a frequency.","question":"How often should this run?","options":["daily"],"workflow_json":""}`}}
	c := New(Config{Store: st, Ops: ops.Builtin(), Providers: map[string]model.Provider{"anthropic": fake}})
	ctx := t.Context()
	draft, err := c.CreateDraft(ctx, "Summarize the day.", "", PlanByService)
	if err != nil || !draft.NextAction.PlannerSetup {
		t.Fatalf("create: %+v, %v", draft, err)
	}
	if !strings.Contains(draft.NextAction.Message, "sagitta provider add <type> --planner") ||
		draft.NextAction.Call != fmt.Sprintf("sagitta draft retry-plan %s --revision %d", draft.DraftID, draft.Revision) {
		t.Fatalf("planner setup action must tell callers without a terminal how to set up: %+v", draft.NextAction)
	}
	const invalidKey = "invalid-fixture-secret"
	_, err = c.RetryDraftPlanWithSetup(ctx, draft.DraftID, draft.Revision, "key:anthropic", invalidKey)
	if err == nil || strings.Contains(err.Error(), invalidKey) {
		t.Fatalf("invalid key error: %v", err)
	}
	tokens, err := c.providerTokens()
	if err != nil || len(tokens) != 0 || fake.Calls() != 0 {
		t.Fatal("invalid key changed settings or reached the planner")
	}

	resumed, err := c.RetryDraftPlanWithSetup(ctx, draft.DraftID, draft.Revision, "key:anthropic", key)
	if err != nil || resumed.NextAction.PlannerSetup || resumed.DraftID != draft.DraftID ||
		resumed.NextAction.Message != "How often should this run?" || fake.Calls() != 1 {
		t.Fatalf("resume: %+v, %v", resumed, err)
	}
	ps, err := c.Providers()
	if err != nil || ps.Planner != "anthropic" || ps.Runtime != "" || len(ps.Routes.Runtime) != 0 {
		t.Fatal("expected an API planner and no runtime")
	}
	tokens, err = c.providerTokens()
	raw, jsonErr := json.Marshal(ps)
	if err != nil || jsonErr != nil || tokens["anthropic"] != key || strings.Contains(string(raw), key) {
		t.Fatal("expected the key to be stored separately from planner settings")
	}
}
