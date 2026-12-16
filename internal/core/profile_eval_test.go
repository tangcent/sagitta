package core

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/store"
)

func TestEvaluateModels(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	st, err := store.Open(filepath.Join(t.TempDir(), "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &model.Fake{
		Replies: []string{"fix", `{"status":"ok"}`, "hello there", "feat", `{"status":"no"}`, "say hello"},
		Usage:   model.Usage{InputTokens: 1_000_000, OutputTokens: 500_000, Known: true},
	}
	c := New(Config{
		Store:     st,
		Now:       func() time.Time { return now },
		Providers: map[string]model.Provider{"work": fake},
	})
	defer func() { c.Wait(); st.Close() }()
	if _, err := c.SetProvider(ProviderConfig{Name: "work", Type: "anthropic", Model: "claude-a"}, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetModelProfile(ModelProfile{
		ProviderType: "anthropic", Model: "claude-a",
		Pricing: []ModelPrice{{Access: "api", Currency: "USD", InputPerMTok: 1, OutputPerMTok: 2}},
		Source:  "https://example.com", CheckedAt: "2026-12-01",
	}); err != nil {
		t.Fatal(err)
	}
	inventory := ProviderInventory{Accounts: []ProviderModels{{
		Provider: "work", Type: "anthropic",
		Models: []model.CatalogModel{{ID: "claude-a"}, {ID: "claude-b"}},
	}}}
	fixtures := []EvaluationFixture{
		{Name: "type", Instructions: "Name the commit type.", Input: "fix(cli): parser", Expected: "fix", Match: "exact"},
		{Name: "json", Instructions: "Reply with JSON.", Input: "status", Expected: `{"status":"ok"}`, Match: "json"},
		{Name: "contains", Instructions: "Say hello.", Input: "greet", Expected: "hello", Match: "contains"},
	}

	report, err := c.evaluateModels(t.Context(), inventory, fixtures, ModelEvaluationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Evidence != "shortlist" || len(report.Fixtures) != 3 || len(report.Models) != 2 {
		t.Fatalf("report: %+v", report)
	}
	first := report.Models[0]
	if first.Model != "claude-a" || first.Passed != 3 || first.Total != 3 || first.ProfileStatus != ProfileCurrent {
		t.Fatalf("first model: %+v", first)
	}
	// 3 calls at 1 USD per million input and 2 USD per million output.
	if first.Cost == nil || first.Cost.Currency != "USD" || first.Cost.Amount != 6 {
		t.Fatalf("cost: %+v", first.Cost)
	}
	second := report.Models[1]
	if second.Model != "claude-b" || second.Passed != 1 || second.Total != 3 || second.ProfileStatus != ProfileUnknown {
		t.Fatalf("second model: %+v", second)
	}
	if second.Cost != nil {
		t.Fatalf("cost without a profile: %+v", second.Cost)
	}
	if len(second.Fixtures) != 3 || second.Fixtures[0].Passed || second.Fixtures[1].Passed || !second.Fixtures[2].Passed {
		t.Fatalf("fixture results: %+v", second.Fixtures)
	}
	if fake.Calls() != 6 {
		t.Fatalf("model calls: %d", fake.Calls())
	}
	if got := string(fake.Requests[0].Input); got != "fix(cli): parser" || fake.Requests[0].Instructions != "Name the commit type." {
		t.Fatalf("first request: %+v", fake.Requests[0])
	}

	filtered := ModelEvaluationOptions{ProviderType: "deepseek"}
	if _, err := c.evaluateModels(t.Context(), inventory, fixtures, filtered); err == nil || !strings.Contains(err.Error(), "no eligible models") {
		t.Fatalf("filtered evaluation: %v", err)
	}
}

func TestEvaluationPassed(t *testing.T) {
	cases := []struct {
		name    string
		fixture EvaluationFixture
		reply   string
		want    bool
	}{
		{"exact", EvaluationFixture{Expected: "fix", Match: "exact"}, " fix \n", true},
		{"exact differs", EvaluationFixture{Expected: "fix", Match: "exact"}, "feat", false},
		{"contains", EvaluationFixture{Expected: "hello", Match: "contains"}, "say hello there", true},
		{"contains missing", EvaluationFixture{Expected: "hello", Match: "contains"}, "goodbye", false},
		{"json same", EvaluationFixture{Expected: `{"a":1,"b":2}`, Match: "json"}, `{"b":2,"a":1}`, true},
		{"json differs", EvaluationFixture{Expected: `{"a":1}`, Match: "json"}, `{"a":2}`, false},
		{"json invalid", EvaluationFixture{Expected: `{"a":1}`, Match: "json"}, `not json`, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := evaluationPassed(tt.fixture, tt.reply); got != tt.want {
				t.Fatalf("evaluationPassed = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNormalizeEvaluationFixtures(t *testing.T) {
	if _, err := normalizeEvaluationFixtures(nil); err == nil {
		t.Fatal("empty fixtures were accepted")
	}
	dup := []EvaluationFixture{
		{Name: "same", Instructions: "i", Expected: "e", Match: "exact"},
		{Name: "same", Instructions: "i", Expected: "e", Match: "exact"},
	}
	if _, err := normalizeEvaluationFixtures(dup); err == nil {
		t.Fatal("duplicate names were accepted")
	}
	badMatch := []EvaluationFixture{{Name: "x", Instructions: "i", Expected: "e", Match: "regex"}}
	if _, err := normalizeEvaluationFixtures(badMatch); err == nil {
		t.Fatal("unknown match was accepted")
	}
	unnamed := []EvaluationFixture{{Instructions: "i", Expected: "e", Match: "exact"}}
	got, err := normalizeEvaluationFixtures(unnamed)
	if err != nil || got[0].Name != "fixture-1" {
		t.Fatalf("unnamed fixture: %+v, %v", got, err)
	}
}
