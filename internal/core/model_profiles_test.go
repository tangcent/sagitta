package core_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/store"
)

func newModelProfileCore(t *testing.T) (*core.Core, *store.Store, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Now: func() time.Time { return now }})
	t.Cleanup(func() { c.Wait(); st.Close() })
	return c, st, now
}

func TestModelProfileStore(t *testing.T) {
	c, _, _ := newModelProfileCore(t)

	profiles, err := c.ModelProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Fatalf("expected no profiles, got %v", profiles)
	}

	profiles, err = c.SetModelProfile(core.ModelProfile{
		ProviderType: "anthropic",
		Model:        "claude-sonnet-4-5",
		Lifecycle:    "stable",
		Capabilities: []string{"planning", " planning ", "structured-output"},
		Pricing:      []core.ModelPrice{{Access: "api", Currency: "USD", InputPerMTok: 3, OutputPerMTok: 15}},
		Source:       "https://docs.anthropic.com/models",
		CheckedAt:    "2026-12-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 {
		t.Fatalf("expected one profile, got %v", profiles)
	}
	profile := profiles[0]
	if profile.Status != core.ProfileCurrent {
		t.Fatalf("status = %q, want current", profile.Status)
	}
	if profile.CheckedAt != "2026-12-01" {
		t.Fatalf("checked_at = %q", profile.CheckedAt)
	}
	if len(profile.Capabilities) != 2 || profile.Capabilities[0] != "planning" || profile.Capabilities[1] != "structured-output" {
		t.Fatalf("capabilities = %v", profile.Capabilities)
	}

	// Replacing the same provider type and model keeps one entry.
	profiles, err = c.SetModelProfile(core.ModelProfile{ProviderType: "anthropic", Model: "claude-sonnet-4-5"})
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].Status != core.ProfileUnknown {
		t.Fatalf("replace: %v", profiles)
	}

	// Facts checked longer ago than the window are stale.
	if _, err := c.SetModelProfile(core.ModelProfile{
		ProviderType: "deepseek", Model: "deepseek-chat", Source: "https://api-docs.deepseek.com", CheckedAt: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	profiles, err = c.ModelProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 || profiles[1].Model != "deepseek-chat" || profiles[1].Status != core.ProfileStale {
		t.Fatalf("stale profile: %v", profiles)
	}

	profiles, err = c.RemoveModelProfile("deepseek", "deepseek-chat")
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].Model != "claude-sonnet-4-5" {
		t.Fatalf("remove: %v", profiles)
	}

	_, err = c.RemoveModelProfile("deepseek", "deepseek-chat")
	var coreErr *core.Error
	if !errors.As(err, &coreErr) || coreErr.Code != core.CodeNotFound {
		t.Fatalf("second remove = %v, want not found", err)
	}
}

func TestModelProfileValidation(t *testing.T) {
	c, _, _ := newModelProfileCore(t)

	cases := []struct {
		name    string
		profile core.ModelProfile
	}{
		{"unknown provider type", core.ModelProfile{ProviderType: "openai", Model: "gpt-5"}},
		{"missing model", core.ModelProfile{ProviderType: "anthropic"}},
		{"model with a space", core.ModelProfile{ProviderType: "anthropic", Model: "claude sonnet"}},
		{"unknown lifecycle", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Lifecycle: "beta"}},
		{"checked without source", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", CheckedAt: "2026-12-01"}},
		{"checked in the future", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Source: "https://example.com", CheckedAt: "2027-01-01"}},
		{"checked date format", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Source: "https://example.com", CheckedAt: "12/01/2026"}},
		{"unknown access method", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Pricing: []core.ModelPrice{{Access: "oauth"}}}},
		{"negative price", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Pricing: []core.ModelPrice{{Access: "api", Currency: "USD", InputPerMTok: -1}}}},
		{"price without currency", core.ModelProfile{ProviderType: "anthropic", Model: "claude-x", Pricing: []core.ModelPrice{{Access: "api", InputPerMTok: 1}}}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.SetModelProfile(tt.profile)
			var coreErr *core.Error
			if !errors.As(err, &coreErr) || coreErr.Code != core.CodeInvalid {
				t.Fatalf("err = %v, want invalid", err)
			}
		})
	}

	profiles, err := c.ModelProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Fatalf("invalid profiles were saved: %v", profiles)
	}
}
