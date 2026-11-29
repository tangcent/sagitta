package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/tangcent/sagitta/internal/model"
)

// failoverProvider tries configured providers in order until one answers.
// It is only used for default role routing; a step that names a provider
// keeps using exactly that provider.
type failoverProvider struct {
	name      string
	providers []model.Provider
}

func (f *failoverProvider) Name() string { return f.name }

// Complete implements model.Provider.
func (f *failoverProvider) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if len(f.providers) == 0 {
		return model.Response{}, errors.New("no model provider available")
	}
	var resp model.Response
	var err error
	for _, p := range f.providers {
		if err := ctx.Err(); err != nil {
			return resp, err
		}
		resp, err = p.Complete(ctx, req)
		if err == nil {
			return resp, nil
		}
		// A cancelled call or a request every account would reject ends
		// the attempt instead of being sent to the next account.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return resp, ctxErr
		}
		if errors.Is(err, model.ErrRequestRejected) {
			return resp, err
		}
	}
	return resp, err
}

// failoverFor builds the default provider for a role, followed by other
// providers of the same type. Providers that cannot resolve a credential are
// skipped so one bad account does not take down the whole role.
func (c *Core) failoverFor(role, primary string) (model.Provider, error) {
	ps, err := c.Providers()
	if err != nil {
		return nil, err
	}
	var primaryConfig ProviderConfig
	found := false
	for _, p := range ps.Providers {
		if p.Name == primary {
			primaryConfig, found = p, true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("model provider %q is not configured", primary)
	}
	names := []string{primary}
	for _, p := range ps.Providers {
		if p.Name == primary || p.Type != primaryConfig.Type {
			continue
		}
		if role == "planner" && p.Type == "codex" {
			continue
		}
		names = append(names, p.Name)
	}
	providers := make([]model.Provider, 0, len(names))
	var firstErr error
	for _, name := range names {
		p, err := c.provider(name)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		providers = append(providers, p)
	}
	if len(providers) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errors.New("no model provider available")
	}
	if len(providers) == 1 {
		return providers[0], nil
	}
	return &failoverProvider{name: primary, providers: providers}, nil
}
