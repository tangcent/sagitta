package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/store"
)

// ProviderGuidance contains the current issue and an optional Codex setup.
type ProviderGuidance struct {
	Message   string `json:"message,omitempty"`
	Runtime   string `json:"runtime,omitempty"`
	CodexPath string `json:"codex_path,omitempty"`
	Revision  string `json:"revision,omitempty"`
}

type providerUI struct {
	authFailures map[string]providerFailure
	lastHint     ProviderGuidance
	codex        map[string]cachedCodex
}

type providerFailure struct {
	config  ProviderConfig
	message string
}

type cachedCodex struct {
	status model.LocalClientStatus
	until  time.Time
}

func (c *Core) codexStatus(ctx context.Context, path string) model.LocalClientStatus {
	return c.cachedCodexStatus(ctx, path, false)
}

func (c *Core) cachedCodexStatus(ctx context.Context, path string, recheckSignIn bool) model.LocalClientStatus {
	c.pmu.Lock()
	cached := c.providerUI.codex[path]
	c.pmu.Unlock()
	if c.now().Before(cached.until) && (!recheckSignIn || cached.status.Status == "signed_in") {
		return cached.status
	}
	status := model.DetectCodex(ctx, c.cfg.CLIDirs, path)
	if ctx.Err() == nil {
		c.pmu.Lock()
		if c.providerUI.codex == nil {
			c.providerUI.codex = make(map[string]cachedCodex)
		}
		c.providerUI.codex[path] = cachedCodex{status: status, until: c.now().Add(30 * time.Second)}
		c.pmu.Unlock()
	}
	return status
}

func selectedProvider(ps ProviderSettings, name string) ProviderConfig {
	for _, p := range ps.Providers {
		if p.Name == name {
			return p
		}
	}
	return ProviderConfig{}
}

// ModelProviderGuidance checks runtime setup without making a model call.
// Passive hints are consumed once per issue during the service session.
func (c *Core) ModelProviderGuidance(ctx context.Context, name string, passive bool) (ProviderGuidance, error) {
	ps, err := c.Providers()
	if err != nil {
		return ProviderGuidance{}, err
	}
	initial := name
	if name == "" {
		if c.cfg.Provider != nil {
			return ProviderGuidance{}, nil
		}
		if len(ps.Routes.Runtime) > 0 {
			var first ProviderGuidance
			for i, target := range ps.Routes.Runtime {
				p := selectedProvider(ps, target.Provider)
				issue := c.providerIssue(ctx, target.Provider, p)
				if issue == "" {
					return ProviderGuidance{}, nil
				}
				if i == 0 {
					first = ProviderGuidance{Runtime: target.Provider, Message: issue}
				}
			}
			return c.passiveProviderGuidance(first, passive), nil
		}
		name = ps.Runtime
	}
	if c.cfg.Providers[name] != nil {
		return ProviderGuidance{}, nil
	}
	p := selectedProvider(ps, name)
	result := ProviderGuidance{Runtime: p.Name, Message: c.providerIssue(ctx, name, p)}
	if result.Message != "" && initial == "" {
		result.CodexPath = c.codexCandidate(ctx, ps, p)
		if result.CodexPath != "" {
			result.Revision = providerRevision(p)
		}
	}
	return c.passiveProviderGuidance(result, passive), nil
}

func (c *Core) passiveProviderGuidance(result ProviderGuidance, passive bool) ProviderGuidance {
	if passive {
		c.pmu.Lock()
		defer c.pmu.Unlock()
		if result == c.providerUI.lastHint {
			return ProviderGuidance{}
		}
		c.providerUI.lastHint = result
	}
	return result
}

// AddDraftProviderReview describes the accounts used by the reviewed
// workflow and flags any that need setup before a model step can run.
func (c *Core) AddDraftProviderReview(ctx context.Context, draft *DraftView) {
	draft.ProviderGuidance = c.DraftProviderGuidance(ctx, *draft)
	if draft.Definition == nil || draft.State != store.DraftReadyForReview {
		return
	}
	ps, err := c.Providers()
	if err != nil {
		return
	}
	add := func(name string) {
		if name != "" && !slices.Contains(draft.RuntimeProviders, name) {
			draft.RuntimeProviders = append(draft.RuntimeProviders, name)
		}
	}
	for _, step := range draft.Definition.Steps {
		if step.Model == nil {
			continue
		}
		switch {
		case step.Model.Provider != "":
			add(step.Model.Provider)
		case c.cfg.Provider != nil:
			add(c.cfg.Provider.Name())
		case len(ps.Routes.Runtime) > 0:
			for _, target := range ps.Routes.Runtime {
				add(target.Provider)
			}
		default:
			add(ps.Runtime)
		}
	}
}

// DraftProviderGuidance checks each runtime provider used by a draft in review.
func (c *Core) DraftProviderGuidance(ctx context.Context, draft DraftView) []ProviderGuidance {
	if draft.Definition == nil || draft.State != store.DraftReadyForReview {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var guidance []ProviderGuidance
	seen := make(map[string]bool)
	for _, step := range draft.Definition.Steps {
		if step.Model == nil || seen[step.Model.Provider] {
			continue
		}
		seen[step.Model.Provider] = true
		if info, err := c.ModelProviderGuidance(ctx, step.Model.Provider, false); err == nil && info.Message != "" {
			guidance = append(guidance, info)
		}
	}
	return guidance
}

func providerRevision(p ProviderConfig) string {
	data, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (c *Core) providerIssue(ctx context.Context, name string, p ProviderConfig) string {
	if p.Name == "" {
		if name != "" {
			return fmt.Sprintf("Model provider %q is not configured. Run `sagitta provider list`.", name)
		}
		return "No runtime model provider is configured."
	}
	if p.Type == "codex" {
		switch c.codexStatus(ctx, p.CLIPath).Status {
		case "signed_in":
			return ""
		case "sign_in_unconfirmed":
			return "Codex sign-in could not be confirmed. Run `codex login` as the Sagitta service user."
		case "not_installed":
			return "The service could not find Codex. Install it or configure its absolute path with `sagitta provider set` and `--cli-path`."
		default:
			return "The Codex sign-in check did not complete. Check the CLI path and run `sagitta provider discover` to retry."
		}
	}
	if key, ok := strings.CutPrefix(p.APIKeyRef, "env:"); ok && os.Getenv(key) == "" {
		return fmt.Sprintf("The service has no credential at %s for provider %q. Set it and restart the service.", p.APIKeyRef, p.Name)
	}
	c.pmu.Lock()
	failure := c.providerUI.authFailures[p.Name]
	c.pmu.Unlock()
	if failure.config == p {
		return fmt.Sprintf("Provider %q needs attention. %s. Update its credential and run the model step again.", p.Name, failure.message)
	}
	return ""
}

func (c *Core) codexCandidate(ctx context.Context, ps ProviderSettings, active ProviderConfig) string {
	for _, p := range ps.Providers {
		if p.Type == "codex" && p.CLIPath != "" && p != active {
			if status := c.codexStatus(ctx, p.CLIPath); status.Status == "signed_in" {
				return status.Path
			}
		}
	}
	status := c.codexStatus(ctx, "")
	if status.Status == "signed_in" && !(active.Type == "codex" && status.Path == active.CLIPath) {
		return status.Path
	}
	return ""
}

// UseCodex applies an explicitly accepted offer against the runtime the
// user saw, without replacing unrelated provider definitions.
func (c *Core) UseCodex(ctx context.Context, offer ProviderGuidance) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	if c.cfg.Provider != nil {
		return ps, errf(CodeConflict, "the service has a runtime provider override")
	}
	active := selectedProvider(ps, ps.Runtime)
	if providerRevision(active) != offer.Revision || offer.CodexPath == "" ||
		c.providerIssue(ctx, ps.Runtime, active) == "" || c.codexCandidate(ctx, ps, active) != offer.CodexPath {
		return ps, errf(CodeConflict, "provider setup changed; retry the command or use `sagitta provider set`")
	}
	if ctx.Err() != nil {
		return ps, ctx.Err()
	}
	for _, p := range ps.Providers {
		if p.Type == "codex" {
			status := c.codexStatus(ctx, p.CLIPath)
			if status.Status == "signed_in" && status.Path == offer.CodexPath {
				return c.setProvider(p, false, true)
			}
		}
	}
	name := "codex"
	for i := 2; selectedProvider(ps, name).Name != ""; i++ {
		name = fmt.Sprintf("codex-%d", i)
	}
	return c.setProvider(ProviderConfig{Name: name, Type: "codex", CLIPath: offer.CodexPath}, false, true)
}

type observedProvider struct {
	model.Provider
	core   *Core
	config ProviderConfig
}

func (p observedProvider) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	resp, err := p.Provider.Complete(ctx, req)
	p.core.pmu.Lock()
	defer p.core.pmu.Unlock()
	switch {
	case errors.Is(err, model.ErrCredentials):
		if b, ok := p.core.built[p.config.Name]; ok && b.cfg == p.config && b.caches(p) {
			p.core.rememberCredentialFailure(p.config, err)
			// Re-resolve the key for every model of this account on the next
			// call after the user rotates it.
			delete(p.core.built, p.config.Name)
		}
	case err == nil:
		if p.core.providerUI.authFailures[p.config.Name].config == p.config {
			delete(p.core.providerUI.authFailures, p.config.Name)
		}
	}
	return resp, err
}

// Caller holds pmu. Only credential failures from the service or an HTTP
// authentication response are recorded, never transient request failures.
func (c *Core) rememberCredentialFailure(p ProviderConfig, err error) {
	if c.providerUI.authFailures == nil {
		c.providerUI.authFailures = make(map[string]providerFailure)
	}
	c.providerUI.authFailures[p.Name] = providerFailure{config: p, message: err.Error()}
}
