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
)

const (
	settingProviders = "providers"
	settingSources   = "sources"
)

// ProviderConfig is one configured model provider. It holds a reference to
// the credential, never the credential itself.
type ProviderConfig struct {
	Name      string `json:"name"`
	Type      string `json:"type"` // "anthropic", "deepseek", or "codex"
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	APIKeyRef string `json:"api_key_ref,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	CLIPath   string `json:"cli_path,omitempty"`
}

// ProviderSettings lists providers and says which one plans tasks and which
// one model steps use by default. They may differ.
type ProviderSettings struct {
	Providers []ProviderConfig `json:"providers"`
	Planner   string           `json:"planner,omitempty"`
	Runtime   string           `json:"runtime,omitempty"`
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
	return ps, nil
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

func (c *Core) setProvider(p ProviderConfig, asPlanner, asRuntime bool) (ProviderSettings, error) {
	if !namePattern.MatchString(p.Name) {
		return ProviderSettings{}, errf(CodeInvalid, "provider name must match %s", namePattern)
	}
	if p.Type == "" {
		p.Type = "anthropic"
	}
	if p.CLIPath != "" && p.Type != "codex" {
		return ProviderSettings{}, errf(CodeInvalid, "cli_path is only supported by codex")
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
		if p.APIKeyRef == "" {
			p.APIKeyRef = model.DefaultDeepSeekKeyRef
		}
	case "codex":
		if p.APIKeyRef != "" || p.BaseURL != "" || p.Effort != "" {
			return ProviderSettings{}, errf(CodeInvalid, "codex uses the CLI sign-in and does not accept key-ref, base-url, or effort")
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
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	if p.Type == "codex" && (asPlanner || ps.Planner == p.Name) {
		return ProviderSettings{}, errf(CodeInvalid, "codex supports scheduled model steps only; use a different provider for service planning")
	}
	replaced := false
	for i := range ps.Providers {
		if ps.Providers[i].Name == p.Name {
			ps.Providers[i], replaced = p, true
		}
	}
	if !replaced {
		ps.Providers = append(ps.Providers, p)
	}
	if asPlanner {
		ps.Planner = p.Name
	}
	if asRuntime || ps.Runtime == "" {
		ps.Runtime = p.Name
	}
	if err := c.cfg.Store.PutSetting(settingProviders, ps, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	delete(c.built, p.Name)
	delete(c.providerUI.authFailures, p.Name)
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return ps, nil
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
	if ps.Planner == name {
		ps.Planner = ""
	}
	if ps.Runtime == name {
		ps.Runtime = ""
	}
	if err := c.cfg.Store.PutSetting(settingProviders, ps, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	delete(c.built, name)
	delete(c.providerUI.authFailures, name)
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return ps, nil
}

func splitRef(ref string) (string, string, error) {
	for _, k := range []string{"env:", "keychain:"} {
		if len(ref) > len(k) && ref[:len(k)] == k {
			return k[:len(k)-1], ref[len(k):], nil
		}
	}
	return "", "", fmt.Errorf("credential reference %q must be env:NAME or keychain:SERVICE", ref)
}

type builtProvider struct {
	cfg ProviderConfig
	p   model.Provider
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
	for _, pc := range ps.Providers {
		if pc.Name != name {
			continue
		}
		c.pmu.Lock()
		defer c.pmu.Unlock()
		if b, ok := c.built[name]; ok && b.cfg == pc {
			return b.p, nil
		}
		var p model.Provider
		var err error
		switch pc.Type {
		case "codex":
			p = model.NewCodex(pc.Name, pc.CLIPath, pc.Model, c.cfg.CLIDirs)
		case "deepseek":
			p, err = model.NewDeepSeek(pc.Name, model.DeepSeekConfig{Model: pc.Model, Effort: pc.Effort, APIKeyRef: pc.APIKeyRef, BaseURL: pc.BaseURL})
		default:
			p, err = model.NewAnthropic(pc.Name, model.AnthropicConfig{Model: pc.Model, Effort: pc.Effort, APIKeyRef: pc.APIKeyRef, BaseURL: pc.BaseURL})
		}
		if err != nil {
			if errors.Is(err, model.ErrCredentials) {
				c.rememberCredentialFailure(pc, err)
			}
			return nil, err
		}
		if pc.Type != "codex" {
			p = observedProvider{Provider: p, core: c, config: pc}
		}
		if c.built == nil {
			c.built = map[string]builtProvider{}
		}
		c.built[name] = builtProvider{pc, p}
		return p, nil
	}
	return nil, fmt.Errorf("model provider %q is not configured", name)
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
			if ps.Runtime == "" {
				return nil, errors.New("no model provider is configured; run `sagitta provider discover` and `sagitta provider set`")
			}
			name = ps.Runtime
		}
		return c.provider(name)
	}}
}

func (c *Core) plannerConfigured() (bool, error) {
	if c.cfg.Planner != nil {
		return true, nil
	}
	ps, err := c.Providers()
	return ps.Planner != "", err
}

func (c *Core) plannerProvider() (model.Provider, error) {
	if c.cfg.Planner != nil {
		return c.cfg.Planner, nil
	}
	ps, err := c.Providers()
	if err != nil {
		return nil, err
	}
	if ps.Planner == "" {
		return nil, errf(CodeInvalid, "no planner model provider is configured; add one with `sagitta provider set <name>`")
	}
	return c.provider(ps.Planner)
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
