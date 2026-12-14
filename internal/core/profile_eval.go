package core

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/model"
)

const (
	evaluationModelLimit   = 8
	evaluationFixtureLimit = 20
	evaluationCallTimeout  = 60 * time.Second
)

// EvaluationFixture is one deterministic check a model runs without network
// access: the same instructions and input, and a matchable expected reply.
type EvaluationFixture struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
	Input        string `json:"input"`
	Expected     string `json:"expected"`
	Match        string `json:"match"` // exact, contains or json
}

// EvaluationFixtureResult records one fixture run.
type EvaluationFixtureResult struct {
	Name      string `json:"name"`
	Passed    bool   `json:"passed"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// EvaluationCost is a price for one model's runs, in one currency.
type EvaluationCost struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

// ModelEvaluation is one account model compared on the fixtures. Costs stay
// unknown when usage or documented pricing is missing.
type ModelEvaluation struct {
	Provider      string                    `json:"provider"`
	Type          string                    `json:"type"`
	Model         string                    `json:"model"`
	ProfileStatus string                    `json:"profile_status,omitempty"`
	Passed        int                       `json:"passed"`
	Total         int                       `json:"total"`
	AvgLatencyMS  int64                     `json:"avg_latency_ms"`
	Cost          *EvaluationCost           `json:"cost,omitempty"`
	Error         string                    `json:"error,omitempty"`
	Fixtures      []EvaluationFixtureResult `json:"fixtures,omitempty"`
}

// ModelEvaluationReport separates shortlist evidence from confirmatory
// results: fixtures only shortlist models, and real task runs remain the
// confirmation step.
type ModelEvaluationReport struct {
	GeneratedAt string            `json:"generated_at"`
	Evidence    string            `json:"evidence"`
	Notes       []string          `json:"notes,omitempty"`
	Fixtures    []string          `json:"fixtures"`
	Models      []ModelEvaluation `json:"models"`
}

// ModelEvaluationOptions limits which eligible models run and which fixtures
// they use.
type ModelEvaluationOptions struct {
	ProviderType string
	Model        string
	Fixtures     []EvaluationFixture
}

var evaluationMatches = map[string]bool{"exact": true, "contains": true, "json": true}

// EvaluateModels compares eligible account models on the same fixtures and
// reports quality, latency, errors and documented cost. It never writes task
// state and never asks for confirmation.
func (c *Core) EvaluateModels(ctx context.Context, opts ModelEvaluationOptions) (ModelEvaluationReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if opts.ProviderType != "" && !providerTypes[opts.ProviderType] {
		return ModelEvaluationReport{}, errf(CodeInvalid, "unsupported provider type %q (supported: anthropic, deepseek, codex)", opts.ProviderType)
	}
	fixtures, err := normalizeEvaluationFixtures(opts.Fixtures)
	if err != nil {
		return ModelEvaluationReport{}, err
	}
	inventory, err := c.DiscoverProviderModels(ctx)
	if err != nil {
		return ModelEvaluationReport{}, err
	}
	return c.evaluateModels(ctx, inventory, fixtures, opts)
}

// evaluateModels separates account discovery from the runs so tests can use a
// fixed inventory.
func (c *Core) evaluateModels(ctx context.Context, inventory ProviderInventory, fixtures []EvaluationFixture, opts ModelEvaluationOptions) (ModelEvaluationReport, error) {
	settings, err := c.Providers()
	if err != nil {
		return ModelEvaluationReport{}, err
	}
	configs := map[string]ProviderConfig{}
	for _, pc := range settings.Providers {
		configs[pc.Name] = pc
	}
	profiles, err := c.ModelProfiles()
	if err != nil {
		return ModelEvaluationReport{}, err
	}
	byModel := map[string]ModelProfile{}
	for _, p := range profiles {
		byModel[p.ProviderType+"/"+p.Model] = p
	}

	report := ModelEvaluationReport{
		GeneratedAt: c.now().Format(time.RFC3339),
		Evidence:    "shortlist",
		Fixtures:    fixtureNames(fixtures),
		Models:      []ModelEvaluation{},
	}
	type candidate struct {
		provider     string
		providerType string
		model        string
	}
	var candidates []candidate
	seen := map[string]bool{}
	for _, account := range inventory.Accounts {
		if opts.ProviderType != "" && account.Type != opts.ProviderType {
			continue
		}
		for _, m := range account.Models {
			if opts.Model != "" && m.ID != opts.Model {
				continue
			}
			key := account.Provider + "/" + account.Type + "/" + m.ID
			if seen[key] {
				continue
			}
			if _, ok := configs[account.Provider]; !ok {
				continue
			}
			seen[key] = true
			candidates = append(candidates, candidate{account.Provider, account.Type, m.ID})
		}
	}
	if len(candidates) == 0 {
		return ModelEvaluationReport{}, errf(CodeInvalid, "no eligible models matched; check `sagitta model profile check`")
	}
	if len(candidates) > evaluationModelLimit {
		report.Notes = append(report.Notes, fmt.Sprintf("only the first %d models are compared", evaluationModelLimit))
		candidates = candidates[:evaluationModelLimit]
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].providerType != candidates[j].providerType {
			return candidates[i].providerType < candidates[j].providerType
		}
		if candidates[i].provider != candidates[j].provider {
			return candidates[i].provider < candidates[j].provider
		}
		return candidates[i].model < candidates[j].model
	})

	for _, candidate := range candidates {
		result := ModelEvaluation{
			Provider: candidate.provider,
			Type:     candidate.providerType,
			Model:    candidate.model,
			Total:    len(fixtures),
			Fixtures: make([]EvaluationFixtureResult, 0, len(fixtures)),
		}
		if profile, ok := byModel[candidate.providerType+"/"+candidate.model]; ok {
			result.ProfileStatus = profile.Status
		} else {
			result.ProfileStatus = ProfileUnknown
		}
		provider, err := c.providerModel(configs[candidate.provider], candidate.model)
		if err != nil {
			result.Error = err.Error()
			report.Models = append(report.Models, result)
			continue
		}
		var latencyTotal int64
		var inputTokens, outputTokens int64
		usageKnown := true
		hadError := false
		for _, fixture := range fixtures {
			if err := ctx.Err(); err != nil {
				hadError = true
				result.Fixtures = append(result.Fixtures, EvaluationFixtureResult{Name: fixture.Name, Error: err.Error()})
				continue
			}
			callCtx, callCancel := context.WithTimeout(ctx, evaluationCallTimeout)
			started := time.Now()
			resp, callErr := provider.Complete(callCtx, model.Request{Instructions: fixture.Instructions, Input: []byte(fixture.Input)})
			callCancel()
			elapsed := time.Since(started).Milliseconds()
			item := EvaluationFixtureResult{Name: fixture.Name, LatencyMS: elapsed}
			if callErr != nil {
				hadError = true
				item.Error = callErr.Error()
				result.Fixtures = append(result.Fixtures, item)
				continue
			}
			item.Passed = evaluationPassed(fixture, resp.Text)
			if item.Passed {
				result.Passed++
			}
			latencyTotal += elapsed
			if resp.Usage.Known {
				inputTokens += int64(resp.Usage.InputTokens)
				outputTokens += int64(resp.Usage.OutputTokens)
			} else {
				usageKnown = false
			}
			result.Fixtures = append(result.Fixtures, item)
		}
		if result.Total > 0 {
			result.AvgLatencyMS = latencyTotal / int64(result.Total)
		}
		if usageKnown && !hadError && result.Total > 0 {
			access := "api"
			if candidate.providerType == "codex" {
				access = "cli"
			}
			if profile, ok := byModel[candidate.providerType+"/"+candidate.model]; ok {
				result.Cost = evaluationCost(profile, access, inputTokens, outputTokens)
			}
		}
		report.Models = append(report.Models, result)
	}
	return report, nil
}

// evaluationPassed applies a fixture's deterministic check to one reply.
func evaluationPassed(fixture EvaluationFixture, reply string) bool {
	switch fixture.Match {
	case "exact":
		return strings.TrimSpace(reply) == fixture.Expected
	case "contains":
		return strings.Contains(reply, fixture.Expected)
	case "json":
		var got, want any
		if json.Unmarshal([]byte(reply), &got) != nil || json.Unmarshal([]byte(fixture.Expected), &want) != nil {
			return false
		}
		return reflect.DeepEqual(got, want)
	}
	return false
}

// evaluationCost prices known token usage with the profile's matching access
// method, or leaves the cost unknown.
func evaluationCost(profile ModelProfile, access string, inputTokens, outputTokens int64) *EvaluationCost {
	for _, price := range profile.Pricing {
		if price.Access != access || price.Currency == "" {
			continue
		}
		return &EvaluationCost{
			Currency: price.Currency,
			Amount:   float64(inputTokens)/1_000_000*price.InputPerMTok + float64(outputTokens)/1_000_000*price.OutputPerMTok,
		}
	}
	return nil
}

func normalizeEvaluationFixtures(fixtures []EvaluationFixture) ([]EvaluationFixture, error) {
	if len(fixtures) == 0 {
		return nil, errf(CodeInvalid, "evaluation needs at least one fixture")
	}
	if len(fixtures) > evaluationFixtureLimit {
		return nil, errf(CodeInvalid, "evaluation accepts at most %d fixtures", evaluationFixtureLimit)
	}
	names := map[string]bool{}
	normalized := make([]EvaluationFixture, 0, len(fixtures))
	for i, fixture := range fixtures {
		fixture.Name = strings.TrimSpace(fixture.Name)
		if fixture.Name == "" {
			fixture.Name = fmt.Sprintf("fixture-%d", i+1)
		}
		switch {
		case names[fixture.Name]:
			return nil, errf(CodeInvalid, "fixture name %q is used twice", fixture.Name)
		case !evaluationMatches[fixture.Match]:
			return nil, errf(CodeInvalid, "fixture %q match must be exact, contains or json", fixture.Name)
		case strings.TrimSpace(fixture.Instructions) == "":
			return nil, errf(CodeInvalid, "fixture %q needs instructions", fixture.Name)
		case fixture.Expected == "":
			return nil, errf(CodeInvalid, "fixture %q needs an expected reply", fixture.Name)
		}
		names[fixture.Name] = true
		normalized = append(normalized, fixture)
	}
	return normalized, nil
}

func fixtureNames(fixtures []EvaluationFixture) []string {
	names := make([]string, 0, len(fixtures))
	for _, fixture := range fixtures {
		names = append(names, fixture.Name)
	}
	return names
}
