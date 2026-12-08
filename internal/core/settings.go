package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/platform"
)

const (
	settingProviders      = "providers"
	settingProviderTokens = "provider_tokens"
	settingSources        = "sources"
)

// ProviderConfig is one configured model provider. It normally holds a
// reference to the credential. Token carries an explicitly supplied inline
// credential for the current write only; it is stored separately and never
// serialized into the provider list.
type ProviderConfig struct {
	Name      string `json:"name"`
	Type      string `json:"type"` // "anthropic", "deepseek", or "codex"
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	APIKeyRef string `json:"api_key_ref,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	CLIPath   string `json:"cli_path,omitempty"`
	Token     string `json:"-"`
	// ClearToken removes a stored inline token on a write. It distinguishes
	// an explicit clear from omitting the token, which keeps the stored one.
	ClearToken bool `json:"-"`
	// InlineCredential reports whether a token is stored for this provider.
	// It is derived on read, returned to clients, and cleared before writes.
	InlineCredential bool `json:"inline_credential,omitempty"`
}

// ProviderSettings lists providers and says which one plans tasks and which
// one model steps use by default. They may differ.
type ProviderSettings struct {
	Providers []ProviderConfig `json:"providers"`
	Planner   string           `json:"planner,omitempty"`
	Runtime   string           `json:"runtime,omitempty"`
	Routes    ProviderRoutes   `json:"routes,omitzero"`
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

var efforts = map[string]bool{"": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// DiscoverProviderClients reports local agent CLI sign-ins from the service.
func (c *Core) DiscoverProviderClients(ctx context.Context) ([]model.LocalClientStatus, error) {
	ps, err := c.Providers()
	if err != nil {
		return nil, err
	}
	var codexPath string
	for _, p := range ps.Providers {
		if p.Type == "codex" && (codexPath == "" || p.Name == ps.Runtime) {
			codexPath = p.CLIPath
			if p.Name == ps.Runtime {
				break
			}
		}
	}
	return model.DiscoverLocalClients(ctx, c.cfg.CLIDirs, codexPath), nil
}

// Providers returns the provider settings.
func (c *Core) Providers() (ProviderSettings, error) {
	var ps ProviderSettings
	if _, err := c.cfg.Store.GetSetting(settingProviders, &ps); err != nil {
		return ps, err
	}
	if ps.Providers == nil {
		ps.Providers = []ProviderConfig{}
	}
	if tokens, err := c.providerTokens(); err == nil {
		for i := range ps.Providers {
			ps.Providers[i].InlineCredential = tokens[ps.Providers[i].Name] != ""
		}
	}
	return ps, nil
}

// providerTokens returns inline credentials by provider name. They live in
// their own setting so listing or exporting providers never reveals them.
func (c *Core) providerTokens() (map[string]string, error) {
	var tokens map[string]string
	if _, err := c.cfg.Store.GetSetting(settingProviderTokens, &tokens); err != nil {
		return nil, err
	}
	if tokens == nil {
		tokens = map[string]string{}
	}
	return tokens, nil
}

// nextProviderName gives a new provider of the same type a unique name, so
// several deepseek accounts can coexist without changing the keys used by
// workflow steps and the service API.
func nextProviderName(ps ProviderSettings, providerType string) string {
	if providerType == "" {
		providerType = "anthropic"
	}
	used := map[string]bool{}
	for _, p := range ps.Providers {
		used[p.Name] = true
	}
	if !used[providerType] {
		return providerType
	}
	base := providerType
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		if len(base)+len(suffix) > 32 {
			base = base[:32-len(suffix)]
		}
		candidate := base + suffix
		if !used[candidate] {
			return candidate
		}
	}
}

func clearInlineCredentials(ps *ProviderSettings) {
	for i := range ps.Providers {
		ps.Providers[i].InlineCredential = false
	}
}

// SetProvider adds or replaces a provider. asPlanner and asRuntime make it
// the default for that role. The first provider becomes the runtime
// default; the planner role is only ever set explicitly, because without a
// planner provider drafts are planned by the calling agent session.
func (c *Core) SetProvider(p ProviderConfig, asPlanner, asRuntime bool) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	return c.setProvider(p, asPlanner, asRuntime)
}

// AddProvider adds a new provider. An empty name gets a unique one based on
// the type; an explicit name that already exists is rejected, so adding a
// second account never overwrites the first. SetProvider replaces.
func (c *Core) AddProvider(p ProviderConfig, asPlanner, asRuntime bool) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	if p.Name != "" {
		ps, err := c.Providers()
		if err != nil {
			return ps, err
		}
		for _, existing := range ps.Providers {
			if existing.Name == p.Name {
				return ProviderSettings{}, errf(CodeConflict, "provider %q already exists; use `sagitta provider set %s` to replace it", p.Name, p.Name)
			}
		}
	}
	return c.setProvider(p, asPlanner, asRuntime)
}

func (c *Core) setProvider(p ProviderConfig, asPlanner, asRuntime bool) (ProviderSettings, error) {
	return c.setProviderWithRoles(p, asPlanner, asRuntime, true)
}

func (c *Core) setProviderWithRoles(p ProviderConfig, asPlanner, asRuntime, defaultRuntime bool) (ProviderSettings, error) {
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	tokens, err := c.providerTokens()
	if err != nil {
		return ps, err
	}
	if p.Type == "" {
		p.Type = "anthropic"
	}
	if p.Name == "" {
		p.Name = nextProviderName(ps, p.Type)
	}
	if !namePattern.MatchString(p.Name) {
		return ProviderSettings{}, errf(CodeInvalid, "provider name must match %s", namePattern)
	}
	// Replacing a provider keeps its inline token unless the new settings
	// name a different credential (a token or key-ref), clear it explicitly,
	// or change the type.
	if p.Token == "" && !p.ClearToken && p.APIKeyRef == "" && p.Type != "codex" && tokens[p.Name] != "" {
		for _, existing := range ps.Providers {
			if existing.Name == p.Name && existing.Type == p.Type {
				p.Token = tokens[p.Name]
			}
		}
	}
	if p.CLIPath != "" && p.Type != "codex" {
		return ProviderSettings{}, errf(CodeInvalid, "cli_path is only supported by codex")
	}
	if p.Token != "" && p.APIKeyRef != "" {
		return ProviderSettings{}, errf(CodeInvalid, "use either token or key-ref, not both")
	}
	if p.ClearToken && p.Token != "" {
		return ProviderSettings{}, errf(CodeInvalid, "use either token or clear-token, not both")
	}
	switch p.Type {
	case "anthropic":
		if !efforts[p.Effort] {
			return ProviderSettings{}, errf(CodeInvalid, "effort must be low, medium, high, xhigh or max")
		}
		if p.Model == "" {
			p.Model = model.DefaultAnthropicModel
		}
	case "deepseek":
		if !model.DeepSeekEfforts[p.Effort] {
			return ProviderSettings{}, errf(CodeInvalid, "effort must be none, low, high or max for deepseek")
		}
		if p.Model == "" {
			p.Model = model.DefaultDeepSeekModel
		}
		if p.APIKeyRef == "" && p.Token == "" {
			p.APIKeyRef = model.DefaultDeepSeekKeyRef
		}
	case "codex":
		if p.APIKeyRef != "" || p.Token != "" || p.BaseURL != "" || p.Effort != "" {
			return ProviderSettings{}, errf(CodeInvalid, "codex uses the CLI sign-in and does not accept token, key-ref, base-url, or effort")
		}
		if p.CLIPath != "" && !filepath.IsAbs(p.CLIPath) {
			return ProviderSettings{}, errf(CodeInvalid, "codex cli_path must be absolute")
		}
	default:
		return ProviderSettings{}, errf(CodeInvalid, "unsupported provider type %q (supported: anthropic, deepseek, codex)", p.Type)
	}
	if p.APIKeyRef != "" {
		if _, _, err := splitRef(p.APIKeyRef); err != nil {
			return ProviderSettings{}, errf(CodeInvalid, "%v", err)
		}
	}
	if p.Type == "codex" && (asPlanner || ps.Planner == p.Name) {
		return ProviderSettings{}, errf(CodeInvalid, "use an explicit planner route to select a Codex model")
	}
	replaced := false
	for i := range ps.Providers {
		if ps.Providers[i].Name == p.Name {
			// Route targets name model IDs of the old type; they would be
			// sent to the wrong API after a type change.
			if ps.Providers[i].Type != p.Type {
				ps.Routes.Planner = removeRouteProvider(ps.Routes.Planner, p.Name)
				ps.Routes.Runtime = removeRouteProvider(ps.Routes.Runtime, p.Name)
			}
			ps.Providers[i], replaced = p, true
		}
	}
	if !replaced {
		ps.Providers = append(ps.Providers, p)
	}
	if asPlanner {
		ps.Planner = p.Name
		ps.Routes.Planner = nil
	}
	if asRuntime || defaultRuntime && ps.Runtime == "" {
		ps.Runtime = p.Name
	}
	if asRuntime {
		ps.Routes.Runtime = nil
	}
	if p.Token != "" {
		tokens[p.Name] = p.Token
	} else {
		delete(tokens, p.Name)
	}
	clearInlineCredentials(&ps)
	if err := c.cfg.Store.PutSettings(map[string]any{settingProviders: ps, settingProviderTokens: tokens}, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	delete(c.built, p.Name)
	delete(c.providerUI.authFailures, p.Name)
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return c.Providers()
}

// RemoveProvider deletes a provider and clears the roles it held.
func (c *Core) RemoveProvider(name string) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	kept := ps.Providers[:0]
	found := false
	for _, p := range ps.Providers {
		if p.Name == name {
			found = true
			continue
		}
		kept = append(kept, p)
	}
	if !found {
		return ps, errf(CodeNotFound, "provider %q not found", name)
	}
	ps.Providers = kept
	ps.Routes.Planner = removeRouteProvider(ps.Routes.Planner, name)
	ps.Routes.Runtime = removeRouteProvider(ps.Routes.Runtime, name)
	if ps.Planner == name {
		ps.Planner = ""
	}
	if ps.Runtime == name {
		ps.Runtime = ""
	}
	tokens, err := c.providerTokens()
	if err != nil {
		return ps, err
	}
	delete(tokens, name)
	if err := c.cfg.Store.PutSetting(settingProviderTokens, tokens, c.now()); err != nil {
		return ps, err
	}
	clearInlineCredentials(&ps)
	if err := c.cfg.Store.PutSetting(settingProviders, ps, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	delete(c.built, name)
	delete(c.providerUI.authFailures, name)
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return c.Providers()
}

// SetProviderRoles updates the planner and runtime defaults together. Empty
// names clear a role. Both names must refer to configured providers, and a
// Codex can be selected for planning through an explicit route.
func (c *Core) SetProviderRoles(planner, runtime string) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	byName := map[string]ProviderConfig{}
	for _, p := range ps.Providers {
		byName[p.Name] = p
	}
	if planner != "" {
		p, ok := byName[planner]
		if !ok {
			return ps, errf(CodeNotFound, "provider %q not found", planner)
		}
		if p.Type == "codex" {
			return ps, errf(CodeInvalid, "use an explicit planner route to select a Codex model")
		}
	}
	if runtime != "" {
		if _, ok := byName[runtime]; !ok {
			return ps, errf(CodeNotFound, "provider %q not found", runtime)
		}
	}
	// The CLI also sends this request after adding an unrelated account.
	if ps.Planner != planner {
		ps.Routes.Planner = nil
	}
	if ps.Runtime != runtime {
		ps.Routes.Runtime = nil
	}
	ps.Planner, ps.Runtime = planner, runtime
	clearInlineCredentials(&ps)
	if err := c.cfg.Store.PutSetting(settingProviders, ps, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return c.Providers()
}

func splitRef(ref string) (string, string, error) {
	return platform.SplitRef(ref)
}

type builtProvider struct {
	cfg    ProviderConfig
	models map[string]model.Provider
}

// caches reports whether p is one of the cached clients.
func (b builtProvider) caches(p model.Provider) bool {
	for _, cached := range b.models {
		if cached == p {
			return true
		}
	}
	return false
}

// provider builds (or reuses) the configured provider called name.
func (c *Core) provider(name string) (model.Provider, error) {
	if p, ok := c.cfg.Providers[name]; ok {
		return p, nil
	}
	ps, err := c.Providers()
	if err != nil {
		return nil, err
	}
	pc := selectedProvider(ps, name)
	if pc.Name == "" {
		return nil, fmt.Errorf("model provider %q is not configured", name)
	}
	return c.providerModel(pc, "")
}

func (c *Core) providerModel(pc ProviderConfig, modelID string) (model.Provider, error) {
	if pc.Name == "" {
		return nil, fmt.Errorf("model provider is not configured")
	}
	if p, ok := c.cfg.Providers[pc.Name]; ok {
		return p, nil
	}
	if modelID == "" {
		modelID = pc.Model
	}
	tokens, err := c.providerTokens()
	if err != nil {
		return nil, err
	}
	c.pmu.Lock()
	defer c.pmu.Unlock()
	// Cache one client per account and model, so route targets that use a
	// non-default model do not rebuild a client and resolve secrets per call.
	b, ok := c.built[pc.Name]
	if !ok || b.cfg != pc {
		b = builtProvider{cfg: pc, models: map[string]model.Provider{}}
	}
	if p, ok := b.models[modelID]; ok {
		return p, nil
	}
	token := tokens[pc.Name]
	p, err := c.buildProvider(pc, modelID, token)
	if err != nil {
		if errors.Is(err, model.ErrCredentials) {
			c.rememberCredentialFailure(pc, err)
		}
		return nil, err
	}
	if pc.Type != "codex" {
		p = observedProvider{Provider: p, core: c, config: pc}
	}
	b.models[modelID] = p
	if c.built == nil {
		c.built = map[string]builtProvider{}
	}
	c.built[pc.Name] = b
	return p, nil
}

func (c *Core) buildProvider(pc ProviderConfig, modelID, token string) (model.Provider, error) {
	switch pc.Type {
	case "codex":
		return model.NewCodex(pc.Name, pc.CLIPath, modelID, c.cfg.CLIDirs), nil
	case "deepseek":
		return model.NewDeepSeek(pc.Name, model.DeepSeekConfig{Model: modelID, Effort: pc.Effort, APIKeyRef: pc.APIKeyRef, APIKey: token, BaseURL: pc.BaseURL})
	default:
		return model.NewAnthropic(pc.Name, model.AnthropicConfig{Model: modelID, Effort: pc.Effort, APIKeyRef: pc.APIKeyRef, APIKey: token, BaseURL: pc.BaseURL})
	}
}

func (c *Core) runtimeRouter() model.Provider {
	return &model.Router{Resolve: func(name string) (model.Provider, error) {
		if name == "" {
			if c.cfg.Provider != nil {
				return c.cfg.Provider, nil
			}
			ps, err := c.Providers()
			if err != nil {
				return nil, err
			}
			if len(ps.Routes.Runtime) > 0 {
				return c.orderedProvider(ps, ps.Routes.Runtime), nil
			}
			if ps.Runtime == "" {
				return nil, errors.New("no model provider is configured; run `sagitta provider discover` and `sagitta provider add`")
			}
			return c.failoverFor("runtime", ps.Runtime)
		}
		return c.provider(name)
	}}
}

func (c *Core) plannerConfigured() (bool, error) {
	if c.cfg.Planner != nil {
		return true, nil
	}
	ps, err := c.Providers()
	return ps.Planner != "" || len(ps.Routes.Planner) > 0, err
}

const plannerNotConfigured = "no planner model provider is configured; add one with `sagitta provider add <type> --planner`"

func (c *Core) plannerProvider() (model.Provider, error) {
	if c.cfg.Planner != nil {
		return c.cfg.Planner, nil
	}
	ps, err := c.Providers()
	if err != nil {
		return nil, err
	}
	if len(ps.Routes.Planner) > 0 {
		return c.orderedProvider(ps, ps.Routes.Planner), nil
	}
	if ps.Planner == "" {
		return nil, errf(CodeInvalid, "%s", plannerNotConfigured)
	}
	return c.failoverFor("planner", ps.Planner)
}

// Sources returns the registered sources.
func (c *Core) Sources() ([]planner.Source, error) {
	var ss []planner.Source
	if _, err := c.cfg.Store.GetSetting(settingSources, &ss); err != nil {
		return nil, err
	}
	if ss == nil {
		ss = []planner.Source{}
	}
	sort.Slice(ss, func(i, j int) bool { return ss[i].Name < ss[j].Name })
	return ss, nil
}

// AddSource registers or replaces a named source.
func (c *Core) AddSource(s planner.Source) ([]planner.Source, error) {
	if !namePattern.MatchString(s.Name) {
		return nil, errf(CodeInvalid, "source name must match %s", namePattern)
	}
	if s.Type == "" {
		s.Type = "fixture"
	}
	if s.Type != "fixture" {
		return nil, errf(CodeInvalid, "unsupported source type %q (supported: fixture)", s.Type)
	}
	if !filepath.IsAbs(s.Path) {
		return nil, errf(CodeInvalid, "fixture path must be absolute")
	}
	ss, err := c.Sources()
	if err != nil {
		return nil, err
	}
	out := []planner.Source{s}
	for _, x := range ss {
		if x.Name != s.Name {
			out = append(out, x)
		}
	}
	if err := c.cfg.Store.PutSetting(settingSources, out, c.now()); err != nil {
		return nil, err
	}
	return c.Sources()
}

// RemoveSource unregisters a source. Saved workflows keep the path they
// were planned with.
func (c *Core) RemoveSource(name string) ([]planner.Source, error) {
	ss, err := c.Sources()
	if err != nil {
		return nil, err
	}
	out := []planner.Source{}
	for _, x := range ss {
		if x.Name != name {
			out = append(out, x)
		}
	}
	if len(out) == len(ss) {
		return nil, errf(CodeNotFound, "source %q not found", name)
	}
	if err := c.cfg.Store.PutSetting(settingSources, out, c.now()); err != nil {
		return nil, err
	}
	return out, nil
}
