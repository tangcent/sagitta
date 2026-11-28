package core

import (
	"context"

	"github.com/tangcent/sagitta/internal/cliint"
)

// CLIs checks every curated command-line integration from the service's
// environment, which is where runs use them.
func (c *Core) CLIs(ctx context.Context) []cliint.Status {
	var out []cliint.Status
	for _, in := range cliint.List() {
		out = append(out, cliint.Check(ctx, in, c.cfg.CLIDirs))
	}
	return out
}

// CheckCLI checks one curated command-line integration.
func (c *Core) CheckCLI(ctx context.Context, name string) (cliint.Status, error) {
	in, ok := cliint.Lookup(name)
	if !ok {
		return cliint.Status{}, errf(CodeNotFound, "%q is not a known command-line integration (sagitta cli list shows them)", name)
	}
	return cliint.Check(ctx, in, c.cfg.CLIDirs), nil
}

// cliNeeds checks the named integrations and returns, as sign-in needs,
// those that are not installed or not signed in.
func (c *Core) cliNeeds(ctx context.Context, names []string) []ConnectionNeed {
	var out []ConnectionNeed
	for _, n := range names {
		in, ok := cliint.Lookup(n)
		if !ok {
			continue
		}
		s := cliint.Check(ctx, in, c.cfg.CLIDirs)
		if s.Status == cliint.StatusSignedIn {
			continue
		}
		setup := []string{in.SignIn}
		if s.Status == cliint.StatusNotInstalled {
			setup = in.Setup()
		}
		out = append(out, ConnectionNeed{ConnectionView: ConnectionView{Name: in.Name, Title: in.Title,
			SetupURL: in.Homepage, Help: in.Help, Status: s.Status, Reason: s.Reason}, Setup: setup})
	}
	return out
}
