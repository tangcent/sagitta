package core

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"
)

const settingModelProfiles = "model_profiles"

const profileDateLayout = "2006-01-02"

// ModelProfileStaleAfter is how long a checked profile stays current. Older
// facts are reported as stale so routing does not treat them as verified.
const ModelProfileStaleAfter = 90 * 24 * time.Hour

// Profile status values. A profile without a checked date keeps its facts
// unknown instead of guessing.
const (
	ProfileCurrent = "current"
	ProfileStale   = "stale"
	ProfileUnknown = "unknown"
)

var modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

var profileLifecycles = map[string]bool{"": true, "stable": true, "preview": true, "deprecated": true}

var profileAccessMethods = map[string]bool{"api": true, "cli": true, "subscription": true}

var providerTypes = map[string]bool{"anthropic": true, "deepseek": true, "codex": true}

// ModelPrice records one documented access method's price or allowance.
type ModelPrice struct {
	Access        string  `json:"access"` // api, cli or subscription
	Currency      string  `json:"currency,omitempty"`
	InputPerMTok  float64 `json:"input_per_mtok,omitempty"`
	OutputPerMTok float64 `json:"output_per_mtok,omitempty"`
	Allowance     string  `json:"allowance,omitempty"`
	Source        string  `json:"source,omitempty"`
}

// ModelProfile holds documented facts about one exact model of one provider
// type, keyed by that pair. Empty fields mean unknown, and Status is derived
// on read from CheckedAt.
type ModelProfile struct {
	ProviderType string       `json:"provider_type"`
	Model        string       `json:"model"`
	Lifecycle    string       `json:"lifecycle,omitempty"` // stable, preview or deprecated
	Capabilities []string     `json:"capabilities,omitempty"`
	Pricing      []ModelPrice `json:"pricing,omitempty"`
	Source       string       `json:"source,omitempty"`
	CheckedAt    string       `json:"checked_at,omitempty"` // YYYY-MM-DD
	Status       string       `json:"status,omitempty"`
}

// ModelProfileView adds whether any account of the same type offers the exact
// model. Routing must only use eligible profiles, so a saved profile can
// never introduce a model the account cannot call.
type ModelProfileView struct {
	ModelProfile
	Eligible bool `json:"eligible"`
}

// MissingModelProfile is an account model without a saved profile.
type MissingModelProfile struct {
	Provider string `json:"provider"`
	Type     string `json:"type"`
	Model    string `json:"model"`
}

// ModelProfileReport compares saved profiles with what the accounts report.
type ModelProfileReport struct {
	GeneratedAt string                `json:"generated_at"`
	Profiles    []ModelProfileView    `json:"profiles"`
	Missing     []MissingModelProfile `json:"missing"`
	Accounts    []ProviderModels      `json:"accounts"`
}

// ModelProfiles returns saved profiles sorted by provider type and model,
// with Status derived from the checked date.
func (c *Core) ModelProfiles() ([]ModelProfile, error) {
	profiles, err := c.storedModelProfiles()
	if err != nil {
		return nil, err
	}
	now := c.now()
	for i := range profiles {
		profiles[i].Status = modelProfileStatus(profiles[i], now)
	}
	return profiles, nil
}

func (c *Core) storedModelProfiles() ([]ModelProfile, error) {
	var profiles []ModelProfile
	if _, err := c.cfg.Store.GetSetting(settingModelProfiles, &profiles); err != nil {
		return nil, err
	}
	if profiles == nil {
		profiles = []ModelProfile{}
	}
	sort.Slice(profiles, func(i, j int) bool {
		if profiles[i].ProviderType != profiles[j].ProviderType {
			return profiles[i].ProviderType < profiles[j].ProviderType
		}
		return profiles[i].Model < profiles[j].Model
	})
	return profiles, nil
}

// SetModelProfile adds or replaces one profile. Saved facts stay separate
// from provider accounts and credentials.
func (c *Core) SetModelProfile(p ModelProfile) ([]ModelProfile, error) {
	c.modelProfileMu.Lock()
	defer c.modelProfileMu.Unlock()
	normalized, err := normalizeModelProfile(p, c.now())
	if err != nil {
		return nil, err
	}
	profiles, err := c.storedModelProfiles()
	if err != nil {
		return nil, err
	}
	replaced := false
	for i := range profiles {
		if profiles[i].ProviderType == normalized.ProviderType && profiles[i].Model == normalized.Model {
			profiles[i], replaced = normalized, true
		}
	}
	if !replaced {
		profiles = append(profiles, normalized)
	}
	if err := c.cfg.Store.PutSettings(map[string]any{settingModelProfiles: profiles}, c.now()); err != nil {
		return nil, err
	}
	return c.ModelProfiles()
}

// RemoveModelProfile deletes the profile for one provider type and exact
// model ID.
func (c *Core) RemoveModelProfile(providerType, modelID string) ([]ModelProfile, error) {
	c.modelProfileMu.Lock()
	defer c.modelProfileMu.Unlock()
	profiles, err := c.storedModelProfiles()
	if err != nil {
		return nil, err
	}
	kept := profiles[:0]
	found := false
	for _, p := range profiles {
		if p.ProviderType == providerType && p.Model == modelID {
			found = true
			continue
		}
		kept = append(kept, p)
	}
	if !found {
		return profiles, errf(CodeNotFound, "model profile %s/%s not found", providerType, modelID)
	}
	if err := c.cfg.Store.PutSettings(map[string]any{settingModelProfiles: kept}, c.now()); err != nil {
		return nil, err
	}
	return c.ModelProfiles()
}

// CheckModelProfiles compares saved profiles with the models the configured
// accounts report. It reads account catalogs, which may call the providers.
func (c *Core) CheckModelProfiles(ctx context.Context) (ModelProfileReport, error) {
	profiles, err := c.ModelProfiles()
	if err != nil {
		return ModelProfileReport{}, err
	}
	inventory, err := c.DiscoverProviderModels(ctx)
	if err != nil {
		return ModelProfileReport{}, err
	}
	return buildModelProfileReport(profiles, inventory, c.now()), nil
}

// buildModelProfileReport joins profiles with the account inventory without
// reading accounts again, so routing and tests share one join.
func buildModelProfileReport(profiles []ModelProfile, inventory ProviderInventory, now time.Time) ModelProfileReport {
	report := ModelProfileReport{
		GeneratedAt: now.Format(time.RFC3339),
		Profiles:    make([]ModelProfileView, 0, len(profiles)),
		Missing:     []MissingModelProfile{},
		Accounts:    inventory.Accounts,
	}
	if report.Accounts == nil {
		report.Accounts = []ProviderModels{}
	}
	available := map[string]map[string]bool{}
	for _, account := range inventory.Accounts {
		if available[account.Type] == nil {
			available[account.Type] = map[string]bool{}
		}
		for _, m := range account.Models {
			available[account.Type][m.ID] = true
		}
	}
	known := map[string]bool{}
	for _, p := range profiles {
		known[p.ProviderType+"/"+p.Model] = true
		report.Profiles = append(report.Profiles, ModelProfileView{
			ModelProfile: p,
			Eligible:     available[p.ProviderType][p.Model],
		})
	}
	for _, account := range inventory.Accounts {
		for _, m := range account.Models {
			if known[account.Type+"/"+m.ID] {
				continue
			}
			report.Missing = append(report.Missing, MissingModelProfile{Provider: account.Provider, Type: account.Type, Model: m.ID})
		}
	}
	sort.Slice(report.Missing, func(i, j int) bool {
		if report.Missing[i].Provider != report.Missing[j].Provider {
			return report.Missing[i].Provider < report.Missing[j].Provider
		}
		return report.Missing[i].Model < report.Missing[j].Model
	})
	return report
}

// normalizeModelProfile trims and validates one profile. A checked profile
// must name its source so the facts can be rechecked later.
func normalizeModelProfile(p ModelProfile, now time.Time) (ModelProfile, error) {
	p.ProviderType = strings.TrimSpace(p.ProviderType)
	p.Model = strings.TrimSpace(p.Model)
	if !providerTypes[p.ProviderType] {
		return ModelProfile{}, errf(CodeInvalid, "unsupported provider type %q (supported: anthropic, deepseek, codex)", p.ProviderType)
	}
	if !modelIDPattern.MatchString(p.Model) {
		return ModelProfile{}, errf(CodeInvalid, "model must be the exact model ID of up to 128 characters")
	}
	if !profileLifecycles[p.Lifecycle] {
		return ModelProfile{}, errf(CodeInvalid, "lifecycle must be stable, preview or deprecated")
	}
	var capabilities []string
	seen := map[string]bool{}
	for _, capability := range p.Capabilities {
		capability = strings.TrimSpace(capability)
		switch {
		case capability == "":
			continue
		case len(capability) > 64:
			return ModelProfile{}, errf(CodeInvalid, "capability %q is longer than 64 characters", capability)
		case seen[capability]:
			continue
		}
		seen[capability] = true
		capabilities = append(capabilities, capability)
	}
	p.Capabilities = capabilities
	if p.CheckedAt != "" {
		checked, err := time.Parse(profileDateLayout, p.CheckedAt)
		if err != nil {
			return ModelProfile{}, errf(CodeInvalid, "checked date must be YYYY-MM-DD")
		}
		if checked.After(now) {
			return ModelProfile{}, errf(CodeInvalid, "checked date cannot be in the future")
		}
		if strings.TrimSpace(p.Source) == "" {
			return ModelProfile{}, errf(CodeInvalid, "a checked profile needs a source")
		}
	}
	for i := range p.Pricing {
		price := &p.Pricing[i]
		if !profileAccessMethods[price.Access] {
			return ModelProfile{}, errf(CodeInvalid, "price access must be api, cli or subscription")
		}
		if price.InputPerMTok < 0 || price.OutputPerMTok < 0 {
			return ModelProfile{}, errf(CodeInvalid, "prices cannot be negative")
		}
		if (price.InputPerMTok > 0 || price.OutputPerMTok > 0) && price.Currency == "" {
			return ModelProfile{}, errf(CodeInvalid, "a priced entry needs a currency")
		}
	}
	if len(p.Pricing) == 0 {
		p.Pricing = nil
	}
	p.Status = ""
	return p, nil
}

func modelProfileStatus(p ModelProfile, now time.Time) string {
	if p.CheckedAt == "" {
		return ProfileUnknown
	}
	checked, err := time.Parse(profileDateLayout, p.CheckedAt)
	if err != nil {
		return ProfileUnknown
	}
	if now.Sub(checked) > ModelProfileStaleAfter {
		return ProfileStale
	}
	return ProfileCurrent
}
