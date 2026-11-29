package core

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/model"
)

// PlannerSetup describes the default account Sagitta can offer before the
// first model call. A user must accept the offer before it is saved.
type PlannerSetup struct {
	Configured     bool   `json:"configured"`
	Option         string `json:"option,omitempty"`
	Label          string `json:"label,omitempty"`
	CodexInstalled bool   `json:"codex_installed"`
}

// DiscoverPlannerSetup checks local sign-in and existing API accounts.
func (c *Core) DiscoverPlannerSetup(ctx context.Context) (PlannerSetup, error) {
	ps, err := c.Providers()
	if err != nil {
		return PlannerSetup{}, err
	}
	setup, _ := c.discoverPlannerSetup(ctx, ps)
	return setup, nil
}

func (c *Core) discoverPlannerSetup(ctx context.Context, ps ProviderSettings) (PlannerSetup, ProviderConfig) {
	if c.cfg.Planner != nil || ps.Planner != "" || len(ps.Routes.Planner) > 0 {
		return PlannerSetup{Configured: true}, ProviderConfig{}
	}
	status := c.cachedCodexStatus(ctx, "", true)
	for _, pc := range ps.Providers {
		if pc.Type == "codex" {
			configured := status
			if pc.CLIPath != "" && pc.CLIPath != status.Path {
				configured = c.cachedCodexStatus(ctx, pc.CLIPath, true)
			}
			if configured.Status == "signed_in" {
				return PlannerSetup{Option: "codex", Label: "Codex", CodexInstalled: true}, pc
			}
			if status.Path == "" && configured.Path != "" {
				status = configured
			}
		}
	}
	if status.Status == "signed_in" {
		return PlannerSetup{Option: "codex", Label: "Codex", CodexInstalled: true}, ProviderConfig{Type: "codex", CLIPath: status.Path}
	}
	setup := PlannerSetup{CodexInstalled: status.Path != ""}
	// Prefer the current runtime account among existing API accounts.
	providers := append([]ProviderConfig{selectedProvider(ps, ps.Runtime)}, ps.Providers...)
	for _, pc := range providers {
		if (pc.Type == "anthropic" || pc.Type == "deepseek") && c.providerIssue(ctx, pc.Name, pc) == "" {
			setup.Option, setup.Label = "account:"+pc.Name, pc.Name
			return setup, pc
		}
	}
	for _, api := range []struct{ kind, label, env string }{
		{"anthropic", "Claude", "ANTHROPIC_API_KEY"},
		{"deepseek", "DeepSeek", "DEEPSEEK_API_KEY"},
	} {
		if os.Getenv(api.env) != "" {
			setup.Option, setup.Label = "env:"+api.kind, api.label
			return setup, ProviderConfig{Type: api.kind, APIKeyRef: "env:" + api.env}
		}
	}
	return setup, ProviderConfig{}
}

// RetryDraftPlanWithSetup saves the explicitly accepted planner and resumes
// the existing draft. A blank option retries with the current settings.
func (c *Core) RetryDraftPlanWithSetup(ctx context.Context, id string, revision int, option, key string) (DraftView, error) {
	if option != "" {
		if err := c.configureDraftPlanner(ctx, id, revision, option, key); err != nil {
			return DraftView{}, err
		}
	}
	return c.RetryDraftPlan(ctx, id, revision)
}

func (c *Core) configureDraftPlanner(ctx context.Context, id string, revision int, option, key string) error {
	if err := c.checkPlannerSetupDraft(id, revision); err != nil {
		return err
	}
	ps, err := c.Providers()
	if err != nil {
		return err
	}
	if c.cfg.Planner != nil || ps.Planner != "" || len(ps.Routes.Planner) > 0 {
		return errf(CodeConflict, "A planner is already configured. Continue planning with it.")
	}
	var pc ProviderConfig
	if option == "key:anthropic" || option == "key:deepseek" {
		if key = strings.TrimSpace(key); key == "" || len(key) > 4096 || strings.ContainsAny(key, "\r\n\x00") {
			return errf(CodeInvalid, "Enter a valid API key.")
		}
		pc = ProviderConfig{Type: strings.TrimPrefix(option, "key:"), Token: key}
	} else {
		setup, discovered := c.discoverPlannerSetup(ctx, ps)
		if option != setup.Option {
			return errf(CodeConflict, "Available accounts changed. Choose a planner again.")
		}
		pc = discovered
	}
	tokens, err := c.providerTokens()
	if err != nil {
		return err
	}
	token := pc.Token
	if token == "" {
		token = tokens[pc.Name]
	}
	// Fetch the catalog without asking a model to configure Sagitta.
	catalogCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if pc.Type == "codex" && model.DetectCodex(catalogCtx, c.cfg.CLIDirs, pc.CLIPath).Status != "signed_in" {
		return errf(CodeConflict, "Sagitta could not confirm Codex sign-in. Sign in and try again.")
	}
	models, err := c.listProviderModels(catalogCtx, pc, token)
	if err != nil {
		return errf(CodeInvalid, "Sagitta could not read the model list for this account. Check its sign-in or API key and try again.")
	}
	preferred := pc.Model
	if preferred == "" && pc.Type == "deepseek" {
		preferred = model.DefaultDeepSeekModel
	}
	if preferred == "" && pc.Type == "anthropic" {
		preferred = model.DefaultAnthropicModel
	}
	modelID := ""
	for _, m := range models {
		if m.ID != "" && m.StructuredOutput && (modelID == "" || m.ID == preferred) {
			modelID = m.ID
		}
	}
	if modelID == "" {
		return errf(CodeInvalid, "This account has no model available for planning.")
	}

	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	if err := c.checkPlannerSetupDraft(id, revision); err != nil {
		return err
	}
	current, err := c.Providers()
	if err != nil {
		return err
	}
	if current.Planner != "" || len(current.Routes.Planner) > 0 {
		return errf(CodeConflict, "A planner is already configured. Continue planning with it.")
	}
	if pc.Name != "" {
		currentTokens, err := c.providerTokens()
		if err != nil {
			return err
		}
		if selectedProvider(current, pc.Name) != pc || currentTokens[pc.Name] != token {
			return errf(CodeConflict, "The selected account changed. Choose a planner again.")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pc.Name == "" && pc.Type != "codex" {
		pc.Model = modelID
		_, err := c.setProviderWithRoles(pc, true, false, false)
		return err
	}
	if pc.Name == "" {
		pc.Name = nextProviderName(current, pc.Type)
		current.Providers = append(current.Providers, pc)
	}
	current.Routes.Planner = []model.Selection{{Provider: pc.Name, Model: modelID}}
	_, err = c.saveProviderRoutes(current, current.Routes)
	return err
}

func (c *Core) checkPlannerSetupDraft(id string, revision int) error {
	d, err := c.loadDraft(id)
	switch {
	case err != nil:
		return err
	case d.Revision != revision:
		return c.staleErr(id)
	case !needsPlannerSetup(d):
		return errf(CodeInvalid, "draft %s is not waiting for planner setup", id)
	default:
		return nil
	}
}
