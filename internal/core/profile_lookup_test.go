package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/store"
)

func TestHTMLText(t *testing.T) {
	page := `<html><head><style>.x{}</style><script>track()</script></head>
<body><h1>Models &amp; pricing</h1><p>claude-b is stable.</p><ul><li>Read only</li></ul></body></html>`
	text := htmlText(page)
	if strings.Contains(text, "track") || strings.Contains(text, ".x{}") {
		t.Fatalf("markup leaked into the text: %q", text)
	}
	if !strings.Contains(text, "Models & pricing") || !strings.Contains(text, "claude-b is stable.") || !strings.Contains(text, "Read only") {
		t.Fatalf("text = %q", text)
	}
}

func TestRefreshModelProfiles(t *testing.T) {
	var sawCredential bool
	docs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			sawCredential = true
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><script>track()</script><p>claude-b is stable and plans workflows.</p><p>claude-c supports structured output.</p></body></html>`)
	}))
	defer docs.Close()

	reply := fmt.Sprintf(`{"profiles":[
		{"model":"claude-a","lifecycle":"stable","source":%q},
		{"model":"claude-b","lifecycle":"stable","capabilities":["planning"],"pricing":[{"access":"api","currency":"USD","input_per_mtok":3,"output_per_mtok":15}],"source":%q},
		{"model":"claude-c","lifecycle":"general availability","capabilities":["structured-output"],"source":%q},
		{"model":"claude-z","source":%q},
		{"model":"claude-b","source":"https://unlisted.example"}
	]}`, docs.URL, docs.URL, docs.URL, docs.URL)
	fake := &model.Fake{Replies: []string{reply, reply}}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := New(Config{
		Store:   st,
		Planner: fake,
		Now:     func() time.Time { return now },
		ProfileSources: map[string][]ProfileSource{
			"anthropic": {{Title: "Test models", URL: docs.URL}},
		},
	})
	defer func() { c.Wait(); st.Close() }()

	if _, err := c.SetModelProfile(ModelProfile{
		ProviderType: "anthropic", Model: "claude-a", Source: "https://official.example", CheckedAt: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetModelProfile(ModelProfile{
		ProviderType: "anthropic", Model: "claude-c", Source: "https://official.example", CheckedAt: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	inventory := ProviderInventory{Accounts: []ProviderModels{{
		Provider: "work-account", Type: "anthropic",
		Models: []model.CatalogModel{{ID: "claude-a"}, {ID: "claude-b"}, {ID: "claude-c"}},
	}}}

	preview, err := c.refreshModelProfiles(t.Context(), inventory, ProfileRefreshOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Applied || len(preview.Proposed) != 2 {
		t.Fatalf("preview: %+v", preview)
	}
	byModel := map[string]ModelProfile{}
	for _, p := range preview.Proposed {
		byModel[p.Model] = p
	}
	if _, ok := byModel["claude-a"]; ok {
		t.Fatalf("a current profile was proposed again: %+v", preview.Proposed)
	}
	if p := byModel["claude-b"]; p.Status != ProfileCurrent || p.CheckedAt != "2026-12-13" || p.Source != docs.URL || len(p.Pricing) != 1 {
		t.Fatalf("claude-b: %+v", p)
	}
	if p := byModel["claude-c"]; p.Lifecycle != "" || len(p.Capabilities) != 1 || p.Capabilities[0] != "structured-output" {
		t.Fatalf("claude-c: %+v", p)
	}
	if len(preview.Skipped) != 1 || preview.Skipped[0] != "anthropic/claude-a" {
		t.Fatalf("skipped: %v", preview.Skipped)
	}
	if len(preview.Sources) != 1 || preview.Sources[0].URL != docs.URL {
		t.Fatalf("sources: %v", preview.Sources)
	}
	if len(preview.Errors) != 0 {
		t.Fatalf("errors: %v", preview.Errors)
	}
	if sawCredential {
		t.Fatal("the lookup sent credentials to an official page")
	}

	// The model only sees public model IDs and the fetched page text.
	if len(fake.Requests) != 1 {
		t.Fatalf("model calls: %d", len(fake.Requests))
	}
	input := string(fake.Requests[0].Input)
	for _, leaked := range []string{"work-account", "secret", "env:"} {
		if strings.Contains(input, leaked) {
			t.Fatalf("lookup input contains %q: %s", leaked, input)
		}
	}
	if !strings.Contains(input, "claude-b") || !strings.Contains(input, docs.URL) || !strings.Contains(input, "claude-b is stable") {
		t.Fatalf("lookup input: %s", input)
	}

	applied, err := c.refreshModelProfiles(t.Context(), inventory, ProfileRefreshOptions{Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	if !applied.Applied || len(applied.Proposed) != 2 {
		t.Fatalf("apply: %+v", applied)
	}
	profiles, err := c.ModelProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 3 || profiles[0].Status != ProfileCurrent || profiles[1].Status != ProfileCurrent || profiles[2].Status != ProfileCurrent {
		t.Fatalf("saved profiles: %+v", profiles)
	}

	// Everything is current now, so a new lookup has nothing to do and does
	// not call the model.
	again, err := c.refreshModelProfiles(t.Context(), inventory, ProfileRefreshOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Proposed) != 0 || len(again.Skipped) != 3 || len(fake.Requests) != 2 {
		t.Fatalf("second refresh: %+v calls=%d", again, len(fake.Requests))
	}
}

func TestRefreshRejectsUnknownProviderType(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(Config{Store: st})
	_, err = c.RefreshModelProfiles(t.Context(), ProfileRefreshOptions{ProviderType: "openai"})
	if err == nil || !strings.Contains(err.Error(), "unsupported provider type") {
		t.Fatalf("err = %v", err)
	}
}
