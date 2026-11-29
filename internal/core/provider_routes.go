package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tangcent/sagitta/internal/model"
)

// ProviderRoutes stores independently ordered defaults for planning and runtime.
// An omitted role keeps its existing provider default.
type ProviderRoutes struct {
	Planner []model.Selection `json:"planner,omitempty"`
	Runtime []model.Selection `json:"runtime,omitempty"`
}

const maxRouteTargets = 12

func validateRoutes(routes ProviderRoutes, ps ProviderSettings) error {
	for _, route := range [][]model.Selection{routes.Planner, routes.Runtime} {
		if len(route) > maxRouteTargets {
			return errf(CodeInvalid, "a provider route may have at most %d targets", maxRouteTargets)
		}
		seen := map[model.Selection]bool{}
		for _, target := range route {
			if selectedProvider(ps, target.Provider).Name == "" {
				return errf(CodeInvalid, "provider %q is not configured", target.Provider)
			}
			if strings.TrimSpace(target.Model) != target.Model || target.Model == "" || len(target.Model) > 200 || strings.ContainsAny(target.Model, "\r\n\x00") {
				return errf(CodeInvalid, "each route target needs a valid explicit model ID")
			}
			if seen[target] {
				return errf(CodeInvalid, "duplicate route target %s/%s", target.Provider, target.Model)
			}
			seen[target] = true
		}
	}
	return nil
}

// SetProviderRoutes replaces both explicit routes in one write.
func (c *Core) SetProviderRoutes(routes ProviderRoutes) (ProviderSettings, error) {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	ps, err := c.Providers()
	if err != nil {
		return ps, err
	}
	return c.saveProviderRoutes(ps, routes)
}

func (c *Core) saveProviderRoutes(ps ProviderSettings, routes ProviderRoutes) (ProviderSettings, error) {
	if err := validateRoutes(routes, ps); err != nil {
		return ps, err
	}
	ps.Routes = routes
	clearInlineCredentials(&ps)
	if err := c.cfg.Store.PutSetting(settingProviders, ps, c.now()); err != nil {
		return ps, err
	}
	c.pmu.Lock()
	c.providerUI.lastHint = ProviderGuidance{}
	c.pmu.Unlock()
	return c.Providers()
}

func removeRouteProvider(route []model.Selection, name string) []model.Selection {
	return slices.DeleteFunc(route, func(target model.Selection) bool { return target.Provider == name })
}

type routeCandidate struct {
	core   *Core
	target model.Selection
	config ProviderConfig
}

func (p routeCandidate) Name() string { return p.target.Provider }

func (p routeCandidate) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	provider, err := p.core.providerModel(p.config, p.target.Model)
	if err != nil {
		return model.Response{}, err
	}
	resp, err := provider.Complete(ctx, req)
	if err == nil {
		resp.Selection.Provider = p.target.Provider
		if resp.Selection.Model == "" {
			resp.Selection.Model = p.target.Model
		}
	}
	return resp, err
}

func (c *Core) orderedProvider(ps ProviderSettings, route []model.Selection) model.Provider {
	providers := make([]model.Provider, 0, len(route))
	for _, target := range route {
		providers = append(providers, routeCandidate{
			core: c, target: target, config: selectedProvider(ps, target.Provider),
		})
	}
	return &failoverProvider{name: fmt.Sprintf("%s/%s", route[0].Provider, route[0].Model), providers: providers}
}
