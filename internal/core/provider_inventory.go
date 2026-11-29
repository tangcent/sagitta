package core

import (
	"context"
	"os"
	"time"

	"github.com/tangcent/sagitta/internal/model"
)

// ProviderInventory separates local client status from runnable accounts.
type ProviderInventory struct {
	Clients  []model.LocalClientStatus `json:"local_clients"`
	Accounts []ProviderModels          `json:"accounts"`
}

// ProviderModels is the catalog of an account usable through a Sagitta adapter.
type ProviderModels struct {
	Provider string               `json:"provider"`
	Type     string               `json:"type"`
	Models   []model.CatalogModel `json:"models"`
	Error    string               `json:"error,omitempty"`
}

// DiscoverProviderModels queries catalogs through the service's credentials.
func (c *Core) DiscoverProviderModels(ctx context.Context) (ProviderInventory, error) {
	ps, err := c.Providers()
	if err != nil {
		return ProviderInventory{}, err
	}
	inventory, _, err := c.discoverProviderModels(ctx, ps)
	return inventory, err
}

func (c *Core) discoverProviderModels(ctx context.Context, ps ProviderSettings) (ProviderInventory, []ProviderConfig, error) {
	clients, err := c.DiscoverProviderClients(ctx)
	if err != nil {
		return ProviderInventory{}, nil, err
	}
	inventory := ProviderInventory{Clients: clients, Accounts: []ProviderModels{}}
	configs := append([]ProviderConfig(nil), ps.Providers...)
	for _, client := range clients {
		if client.Name == "codex" && client.Status == "signed_in" && !containsProviderType(configs, "codex") {
			configs = append(configs, ProviderConfig{Name: nextProviderName(ProviderSettings{Providers: configs}, "codex"), Type: "codex", CLIPath: client.Path})
		}
	}
	for _, candidate := range []struct{ kind, variable, defaultModel string }{
		{"anthropic", "ANTHROPIC_API_KEY", model.DefaultAnthropicModel},
		{"deepseek", "DEEPSEEK_API_KEY", model.DefaultDeepSeekModel},
	} {
		if os.Getenv(candidate.variable) != "" && !containsProviderType(configs, candidate.kind) {
			configs = append(configs, ProviderConfig{
				Name: nextProviderName(ProviderSettings{Providers: configs}, candidate.kind), Type: candidate.kind,
				APIKeyRef: "env:" + candidate.variable, Model: candidate.defaultModel,
			})
		}
	}
	tokens, err := c.providerTokens()
	if err != nil {
		return inventory, nil, err
	}
	for _, config := range configs {
		if err := ctx.Err(); err != nil {
			return inventory, nil, err
		}
		catalog := ProviderModels{Provider: config.Name, Type: config.Type}
		listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		catalog.Models, err = c.listProviderModels(listCtx, config, tokens[config.Name])
		cancel()
		if err != nil {
			catalog.Error = err.Error()
		}
		inventory.Accounts = append(inventory.Accounts, catalog)
	}
	return inventory, configs, nil
}

func containsProviderType(configs []ProviderConfig, kind string) bool {
	for _, config := range configs {
		if config.Type == kind {
			return true
		}
	}
	return false
}

func (c *Core) listProviderModels(ctx context.Context, pc ProviderConfig, token string) ([]model.CatalogModel, error) {
	switch pc.Type {
	case "codex":
		status := c.codexStatus(ctx, pc.CLIPath)
		if status.Status != "signed_in" {
			return nil, errf(CodeInvalid, "Codex login status is %s; check with codex login status", status.Status)
		}
		return model.DiscoverCodexModels(ctx, status.Path)
	case "anthropic":
		p, err := c.buildProvider(pc, pc.Model, token)
		if err != nil {
			return nil, err
		}
		return p.(*model.Anthropic).Models(ctx)
	case "deepseek":
		if token == "" {
			var err error
			token, err = model.ResolveSecret(pc.APIKeyRef)
			if err != nil {
				return nil, err
			}
		}
		ids, err := model.DiscoverModels(ctx, pc.Type, pc.BaseURL, token)
		if err != nil {
			return nil, errf(CodeInvalid, "DeepSeek model catalog could not be read; verify the credential and API access")
		}
		models := make([]model.CatalogModel, 0, len(ids))
		for _, id := range ids {
			models = append(models, model.CatalogModel{ID: id, StructuredOutput: true})
		}
		return models, nil
	default:
		return nil, errf(CodeInvalid, "model catalog discovery is unavailable for %s", pc.Type)
	}
}
