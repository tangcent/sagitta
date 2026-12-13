package core

import (
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/model"
)

// A saved profile never makes a model available: eligibility comes from the
// account inventory, and missing profiles are reported separately.
func TestBuildModelProfileReport(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	profiles := []ModelProfile{
		{ProviderType: "anthropic", Model: "claude-a", Status: ProfileCurrent},
		{ProviderType: "anthropic", Model: "claude-retired", Status: ProfileUnknown},
		{ProviderType: "codex", Model: "gpt-5.2-codex", Status: ProfileStale},
	}
	inventory := ProviderInventory{Accounts: []ProviderModels{
		{Provider: "work", Type: "anthropic", Models: []model.CatalogModel{{ID: "claude-a"}, {ID: "claude-b"}}},
		{Provider: "personal", Type: "codex", Models: []model.CatalogModel{{ID: "gpt-5.2-codex"}}},
	}}

	report := buildModelProfileReport(profiles, inventory, now)
	if len(report.Profiles) != 3 {
		t.Fatalf("profiles: %v", report.Profiles)
	}
	wantEligible := map[string]bool{
		"anthropic/claude-a":       true,
		"anthropic/claude-retired": false,
		"codex/gpt-5.2-codex":      true,
	}
	for _, view := range report.Profiles {
		key := view.ProviderType + "/" + view.Model
		if view.Eligible != wantEligible[key] {
			t.Fatalf("%s eligible = %v, want %v", key, view.Eligible, wantEligible[key])
		}
	}
	if len(report.Missing) != 1 || report.Missing[0].Provider != "work" || report.Missing[0].Model != "claude-b" {
		t.Fatalf("missing: %v", report.Missing)
	}
	if len(report.Accounts) != 2 || report.GeneratedAt != "2026-12-13T12:00:00Z" {
		t.Fatalf("report: %+v", report)
	}
}
