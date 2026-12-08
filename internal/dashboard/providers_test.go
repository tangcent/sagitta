package dashboard

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
)

func findProvider(t *testing.T, ps core.ProviderSettings, name string) core.ProviderConfig {
	t.Helper()
	for _, p := range ps.Providers {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("provider %q not found in %+v", name, ps.Providers)
	return core.ProviderConfig{}
}

func TestProviderCatalogPage(t *testing.T) {
	h := newDashboardHarness(t)
	h.get("/providers", http.StatusOK, "Providers", "No model providers configured.")

	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name:  "claude",
		Type:  "anthropic",
		Model: "claude-fixture",
		Token: "secret-inline-value",
	}, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name:      "keyed",
		Type:      "deepseek",
		Model:     "deepseek-fixture",
		APIKeyRef: "env:TEST_KEY",
	}, false, false); err != nil {
		t.Fatal(err)
	}

	page := h.get("/providers", http.StatusOK, "claude", "(inline token)", "runtime", "env:TEST_KEY")
	if strings.Contains(page.Body.String(), "secret-inline-value") || strings.Contains(page.Body.String(), `value="secret-inline-value"`) {
		t.Fatal("inline token was echoed on the provider page")
	}
	assertPasswordInputsEmpty(t, page.Body.String())
}

func TestProviderAddForm(t *testing.T) {
	h := newDashboardHarness(t)
	h.post("/providers", url.Values{
		"type": {"deepseek"}, "key_ref": {"env:DS_KEY"}, "model": {"deepseek-fixture"}, "runtime": {"on"},
	}, http.StatusOK, "Provider added.", "env:DS_KEY")
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	added := findProvider(t, ps, "deepseek")
	if added.APIKeyRef != "env:DS_KEY" || ps.Runtime != "deepseek" {
		t.Fatalf("added provider: %+v, roles: %s/%s", added, ps.Planner, ps.Runtime)
	}

	second := newDashboardHarness(t)
	page := second.post("/providers", url.Values{
		"name": {"token-provider"}, "type": {"anthropic"}, "model": {"claude-fixture"}, "token": {"secret-add-value"},
	}, http.StatusOK, "Provider added.")
	if strings.Contains(page.Body.String(), "secret-add-value") {
		t.Fatal("inline token was echoed after add")
	}
	ps, err = second.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	if !findProvider(t, ps, "token-provider").InlineCredential {
		t.Fatal("added inline credential flag is missing")
	}

	invalid := second.post("/providers", url.Values{
		"type": {"anthropic"}, "effort": {"bogus"}, "model": {"claude-fixture"}, "key_ref": {"env:BAD"},
	}, http.StatusBadRequest, "effort must be", `value="bogus"`, "env:BAD")
	assertPasswordInputsEmpty(t, invalid.Body.String())
}

func TestProviderEditForm(t *testing.T) {
	h := newDashboardHarness(t)
	const secret = "secret-inline-value"
	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name:  "claude",
		Type:  "anthropic",
		Model: "claude-fixture",
		Token: secret,
	}, false, true); err != nil {
		t.Fatal(err)
	}

	page := h.post("/providers/claude/edit", url.Values{
		"edit_claude_type": {"anthropic"}, "edit_claude_model": {"claude-new"},
	}, http.StatusOK, "Provider updated.")
	if strings.Contains(page.Body.String(), secret) {
		t.Fatal("edit response echoed the stored inline token")
	}
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	provider := findProvider(t, ps, "claude")
	if provider.Model != "claude-new" || !provider.InlineCredential {
		t.Fatalf("edited provider lost its inline credential: %+v", provider)
	}

	page = h.post("/providers/claude/edit", url.Values{
		"edit_claude_type": {"anthropic"}, "edit_claude_model": {"claude-new"}, "edit_claude_key_ref": {"env:NEW_KEY"},
	}, http.StatusOK, "Provider updated.", "env:NEW_KEY")
	if strings.Contains(page.Body.String(), "(inline token)") {
		t.Fatal("key-ref edit kept the inline credential indicator")
	}
	ps, err = h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	provider = findProvider(t, ps, "claude")
	if provider.APIKeyRef != "env:NEW_KEY" || provider.InlineCredential {
		t.Fatalf("key-ref edit did not replace the inline token: %+v", provider)
	}

	h.post("/providers/missing/edit", url.Values{"edit_missing_type": {"anthropic"}}, http.StatusNotFound, "not found", "Providers")
}

func TestProviderEditClearsInlineToken(t *testing.T) {
	h := newDashboardHarness(t)
	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name:  "claude",
		Type:  "anthropic",
		Model: "claude-fixture",
		Token: "secret-inline-value",
	}, false, true); err != nil {
		t.Fatal(err)
	}

	page := h.post("/providers/claude/edit", url.Values{
		"edit_claude_type": {"anthropic"}, "edit_claude_model": {"claude-fixture"}, "edit_claude_clear_token": {"on"},
	}, http.StatusOK, "Provider updated.")
	if strings.Contains(page.Body.String(), "(inline token)") {
		t.Fatal("cleared inline credential is still listed")
	}
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	provider := findProvider(t, ps, "claude")
	if provider.InlineCredential || provider.APIKeyRef != "" || provider.Model != "claude-fixture" {
		t.Fatalf("clear changed other settings: %+v", provider)
	}

	h.post("/providers/claude/edit", url.Values{
		"edit_claude_type": {"anthropic"}, "edit_claude_token": {"new-token"}, "edit_claude_clear_token": {"on"},
	}, http.StatusBadRequest, "clear-token")
	ps, err = h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	if findProvider(t, ps, "claude").InlineCredential {
		t.Fatal("rejected edit stored a token")
	}
}

func TestProviderEditKeepsRoutesUnlessTheRoleChanges(t *testing.T) {
	h := newDashboardHarness(t)
	for _, name := range []string{"claude", "fallback"} {
		if _, err := h.c.SetProvider(core.ProviderConfig{
			Name: name, Type: "anthropic", Model: "claude-fixture", APIKeyRef: "env:" + strings.ToUpper(name) + "_KEY",
		}, true, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.SetProviderRoles("claude", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.SetProviderRoutes(core.ProviderRoutes{
		Planner: []model.Selection{{Provider: "claude", Model: "planner-model"}},
		Runtime: []model.Selection{{Provider: "claude", Model: "runtime-model"}},
	}); err != nil {
		t.Fatal(err)
	}

	// The edit form re-sends the prefilled role checkboxes. Editing the model
	// alone must not clear the ordered routes.
	h.post("/providers/claude/edit", url.Values{
		"edit_claude_type": {"anthropic"}, "edit_claude_model": {"claude-new"},
		"edit_claude_planner": {"on"}, "edit_claude_runtime": {"on"},
	}, http.StatusOK, "Provider updated.")
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	if ps.Planner != "claude" || ps.Runtime != "claude" ||
		len(ps.Routes.Planner) != 1 || len(ps.Routes.Runtime) != 1 {
		t.Fatalf("editing an unrelated field cleared roles or routes: %+v", ps)
	}

	// Making another provider the planner still resets the planner routes.
	h.post("/providers/fallback/edit", url.Values{
		"edit_fallback_type": {"anthropic"}, "edit_fallback_model": {"claude-fixture"},
		"edit_fallback_planner": {"on"},
	}, http.StatusOK, "Provider updated.")
	ps, err = h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	if ps.Planner != "fallback" || len(ps.Routes.Planner) != 0 || len(ps.Routes.Runtime) != 1 {
		t.Fatalf("planner change did not reset its routes: %+v", ps)
	}
}

func TestProviderRemoveForm(t *testing.T) {
	h := newDashboardHarness(t)
	for _, name := range []string{"claude", "fallback"} {
		if _, err := h.c.SetProvider(core.ProviderConfig{
			Name: name, Type: "anthropic", Model: "claude-fixture", APIKeyRef: "env:" + strings.ToUpper(name) + "_KEY",
		}, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.SetProviderRoles("claude", "fallback"); err != nil {
		t.Fatal(err)
	}
	routes := core.ProviderRoutes{
		Planner: []model.Selection{{Provider: "claude", Model: "p1"}},
		Runtime: []model.Selection{{Provider: "claude", Model: "r1"}},
	}
	if _, err := h.c.SetProviderRoutes(routes); err != nil {
		t.Fatal(err)
	}

	page := h.post("/providers/claude/remove", nil, http.StatusOK, "Provider removed.")
	if strings.Contains(page.Body.String(), "Apply routes and continue planning") {
		t.Fatal("remove triggered a role wizard")
	}
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps.Providers {
		if p.Name == "claude" {
			t.Fatal("removed provider is still listed")
		}
	}
	if ps.Planner != "" || ps.Runtime != "fallback" || len(ps.Routes.Planner) != 0 || len(ps.Routes.Runtime) != 0 {
		t.Fatalf("remove did not clear roles and routes: %+v", ps)
	}
	h.post("/providers/missing/remove", nil, http.StatusNotFound, "not found", "Providers")
}

func TestProviderRoutesAndRolesForms(t *testing.T) {
	h := newDashboardHarness(t)
	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name: "claude", Type: "anthropic", Model: "claude-fixture", APIKeyRef: "env:CLAUDE_KEY",
	}, false, true); err != nil {
		t.Fatal(err)
	}
	routes := url.Values{
		"planner_count":      {"1"},
		"planner_0_provider": {"claude"},
		"planner_0_model":    {"m1"},
		"runtime_count":      {"1"},
		"runtime_0_provider": {"claude"},
		"runtime_0_model":    {"m2"},
	}
	page := h.post("/providers/routes", routes, http.StatusOK, "Model routes saved.")
	if strings.Contains(page.Body.String(), "Discovered accounts") || strings.Contains(page.Body.String(), "Proposed model routes") {
		t.Fatal("routes form entered the draft discovery flow")
	}
	ps, err := h.c.Providers()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.Routes.Planner) != 1 || ps.Routes.Planner[0] != (model.Selection{Provider: "claude", Model: "m1"}) ||
		len(ps.Routes.Runtime) != 1 || ps.Routes.Runtime[0] != (model.Selection{Provider: "claude", Model: "m2"}) {
		t.Fatalf("saved routes: %+v", ps.Routes)
	}

	empty := url.Values{"planner_count": {"1"}, "runtime_count": {"1"}}
	h.post("/providers/routes", empty, http.StatusOK, "Model routes saved.")
	ps, err = h.c.Providers()
	if err != nil || len(ps.Routes.Planner) != 0 || len(ps.Routes.Runtime) != 0 {
		t.Fatalf("empty rows were not skipped: %+v, %v", ps.Routes, err)
	}

	invalid := url.Values{
		"planner_count": {"1"}, "planner_0_provider": {"ghost"}, "planner_0_model": {"m1"},
		"runtime_count": {"1"},
	}
	page = h.post("/providers/routes", invalid, http.StatusBadRequest, "not configured", `value="ghost"`)
	if !strings.Contains(page.Body.String(), `value="m1"`) {
		t.Fatal("invalid routes form lost the submitted order")
	}

	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name: "deepseek", Type: "deepseek", Model: "deepseek-fixture", APIKeyRef: "env:DS_KEY",
	}, false, false); err != nil {
		t.Fatal(err)
	}
	h.post("/providers/roles", url.Values{"planner": {"claude"}, "runtime": {"deepseek"}}, http.StatusOK, "Default roles saved.")
	ps, err = h.c.Providers()
	if err != nil || ps.Planner != "claude" || ps.Runtime != "deepseek" {
		t.Fatalf("saved roles: %s/%s, %v", ps.Planner, ps.Runtime, err)
	}
	h.post("/providers/roles", url.Values{"planner": {"ghost"}, "runtime": {"deepseek"}}, http.StatusNotFound, "not found", "claude", "deepseek")
}

func TestProviderCatalogSecurity(t *testing.T) {
	h := newDashboardHarness(t)
	if _, err := h.c.SetProvider(core.ProviderConfig{
		Name:  "claude",
		Type:  "anthropic",
		Model: "claude-fixture",
		Token: "secret-inline-value",
	}, false, true); err != nil {
		t.Fatal(err)
	}
	h.expect(h.request(http.MethodGet, "/providers", nil), http.StatusUnauthorized, "Sign in to Sagitta")

	paths := []string{"/providers", "/providers/routes", "/providers/roles", "/providers/claude/edit", "/providers/claude/remove"}
	for _, path := range paths {
		h.expect(h.request(http.MethodPost, path, url.Values{}), http.StatusUnauthorized, "Sign in to Sagitta")
	}
	assertManagementSameOrigin(t, h, paths)

	page := h.get("/providers", http.StatusOK)
	if got := page.Header().Get("Content-Security-Policy"); got != managementCSP {
		t.Fatalf("CSP: %q", got)
	}
	if got := page.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control: %q", got)
	}
	if strings.Contains(page.Body.String(), "<script") || strings.Contains(page.Body.String(), "secret-inline-value") {
		t.Fatal("provider page contains a script or an inline token")
	}
}
