package core

import (
	"context"
	"crypto/rand"
	"time"
)

type draftProviderInit struct {
	pendingProviderInit
	draftID  string
	revision int
	token    string
}

// PreviewDraftProviderRoutes builds a proposal without saving provider settings.
// A later apply must name this exact proposal and draft revision.
func (c *Core) PreviewDraftProviderRoutes(ctx context.Context, id string, revision int) (ProviderInitialization, string, error) {
	if err := c.checkPlannerSetupDraft(id, revision); err != nil {
		return ProviderInitialization{}, "", err
	}
	before, err := c.Providers()
	if err != nil {
		return ProviderInitialization{}, "", err
	}
	if before.Planner != "" || len(before.Routes.Planner) > 0 {
		return ProviderInitialization{}, "", errf(CodeConflict, "A planner is already configured. Continue planning with it.")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	pending, err := c.buildProviderInit(ctx, before)
	if err == errNoEligibleRouteModel {
		err = errf(CodeInvalid, "No eligible model was found for these routes.")
	}
	if err != nil {
		return pending.result, "", err
	}

	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	if err := c.checkPlannerSetupDraft(id, revision); err != nil {
		return pending.result, "", err
	}
	preview := &draftProviderInit{pendingProviderInit: pending, draftID: id, revision: revision, token: rand.Text()}
	c.draftProviderInit = preview
	return pending.result, preview.token, nil
}

func (c *Core) ApplyDraftProviderRoutes(ctx context.Context, id string, revision int, token string) (DraftView, error) {
	if err := c.saveDraftProviderRoutes(ctx, id, revision, token); err != nil {
		return DraftView{}, err
	}
	return c.RetryDraftPlan(ctx, id, revision)
}

func (c *Core) saveDraftProviderRoutes(ctx context.Context, id string, revision int, token string) error {
	c.providerSettingsMu.Lock()
	defer c.providerSettingsMu.Unlock()
	if err := c.checkPlannerSetupDraft(id, revision); err != nil {
		return err
	}
	preview := c.draftProviderInit
	if preview == nil || preview.draftID != id || preview.revision != revision ||
		preview.token != token || !c.now().Before(preview.expires) {
		return errf(CodeConflict, "This route preview is no longer current. Preview routes again before applying.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := c.applyProviderInit(preview.before, preview.configs, preview.result)
	if err == errRouteSettingsChanged {
		return errf(CodeConflict, "Provider settings changed. Preview routes again, or continue with the configured planner.")
	}
	if err != nil {
		return err
	}
	c.draftProviderInit = nil
	return nil
}
