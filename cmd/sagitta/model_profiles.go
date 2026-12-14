package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

type modelCmd struct {
	Profile  modelProfileCmd  `cmd:"" help:"documented facts used to route model steps"`
	Evaluate modelEvaluateCmd `cmd:"" help:"compare eligible models on the same fixtures"`
}

type modelProfileCmd struct {
	List    modelProfileListCmd    `cmd:"" help:"list saved model profiles"`
	Set     modelProfileSetCmd     `cmd:"" help:"add or replace a model profile"`
	Remove  modelProfileRemoveCmd  `cmd:"" help:"remove a model profile"`
	Check   modelProfileCheckCmd   `cmd:"" help:"compare profiles with the models each account can use"`
	Refresh modelProfileRefreshCmd `cmd:"" help:"fill missing or stale profiles from official pages"`
}

type modelProfileListCmd struct{}

type modelProfileSetCmd struct {
	Type         string   `arg:"" help:"provider type: anthropic, deepseek or codex"`
	Model        string   `arg:"" help:"exact model ID from the account catalog"`
	Lifecycle    string   `help:"stable, preview or deprecated"`
	Capabilities []string `name:"capability" help:"capability tag; repeat for several"`
	Access       string   `default:"api" help:"access method for the price: api, cli or subscription"`
	InputPrice   float64  `name:"input-price" help:"price per million input tokens, when documented"`
	OutputPrice  float64  `name:"output-price" help:"price per million output tokens, when documented"`
	Currency     string   `help:"currency for the prices, such as USD"`
	Allowance    string   `help:"allowance text when access is not priced per token"`
	Source       string   `help:"where the facts came from, such as official documentation"`
	Checked      string   `help:"date the facts were checked, YYYY-MM-DD"`
}

type modelProfileRemoveCmd struct {
	Type  string `arg:"" help:"provider type"`
	Model string `arg:"" help:"exact model ID"`
}

type modelProfileCheckCmd struct{}

type modelProfileRefreshCmd struct {
	Type  string `help:"only this provider type"`
	Model string `help:"only this exact model ID"`
	Apply bool   `help:"save the proposals"`
}

func runModel(g globals, c *modelCmd, cmd string) error {
	switch strings.TrimPrefix(cmd, "model ") {
	case "profile list":
		return listModelProfiles(g)
	case "profile set":
		return setModelProfile(g, &c.Profile.Set)
	case "profile remove":
		return removeModelProfile(g, &c.Profile.Remove)
	case "profile check":
		return checkModelProfiles(g)
	case "profile refresh":
		return refreshModelProfiles(g, &c.Profile.Refresh)
	}
	return fmt.Errorf("unknown model command %q", cmd)
}

func (c *modelProfileSetCmd) profile() core.ModelProfile {
	p := core.ModelProfile{
		ProviderType: c.Type,
		Model:        c.Model,
		Lifecycle:    c.Lifecycle,
		Capabilities: c.Capabilities,
		Source:       c.Source,
		CheckedAt:    c.Checked,
	}
	if c.InputPrice != 0 || c.OutputPrice != 0 || c.Allowance != "" {
		p.Pricing = []core.ModelPrice{{
			Access:        c.Access,
			Currency:      c.Currency,
			InputPerMTok:  c.InputPrice,
			OutputPerMTok: c.OutputPrice,
			Allowance:     c.Allowance,
		}}
	}
	return p
}

func listModelProfiles(g globals) error {
	var profiles []core.ModelProfile
	raw, err := client.New(g.socket()).Do("GET", "/v1/model-profiles", nil, nil, &profiles)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printModelProfiles(w, profiles) })
}

func setModelProfile(g globals, c *modelProfileSetCmd) error {
	var profiles []core.ModelProfile
	raw, err := client.New(g.socket()).Do("PUT", "/v1/model-profiles", nil, c.profile(), &profiles)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printModelProfiles(w, profiles) })
}

func removeModelProfile(g globals, c *modelProfileRemoveCmd) error {
	query := url.Values{"type": {c.Type}, "model": {c.Model}}
	var profiles []core.ModelProfile
	raw, err := client.New(g.socket()).Do("DELETE", "/v1/model-profiles", query, nil, &profiles)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printModelProfiles(w, profiles) })
}

func checkModelProfiles(g globals) error {
	var report core.ModelProfileReport
	raw, err := client.New(g.socket()).Do("GET", "/v1/model-profiles/report", nil, nil, &report)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printModelProfileReport(w, report) })
}

func refreshModelProfiles(g globals, c *modelProfileRefreshCmd) error {
	req := service.ProfileRefreshRequest{Type: c.Type, Model: c.Model, Apply: c.Apply}
	var result core.ProfileRefreshResult
	raw, err := client.New(g.socket()).Do("POST", "/v1/model-profiles/refresh", nil, req, &result)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printProfileRefresh(w, result) })
}

func printModelProfiles(w io.Writer, profiles []core.ModelProfile) {
	if len(profiles) == 0 {
		fmt.Fprintln(w, "No model profiles are saved.")
		return
	}
	for _, p := range profiles {
		fmt.Fprintf(w, "%s/%s", p.ProviderType, p.Model)
		if p.Lifecycle != "" {
			fmt.Fprintf(w, "  %s", p.Lifecycle)
		}
		fmt.Fprintf(w, "  %s", p.Status)
		if p.CheckedAt != "" {
			fmt.Fprintf(w, "  checked %s", p.CheckedAt)
		}
		if p.Source != "" {
			fmt.Fprintf(w, "  %s", p.Source)
		}
		fmt.Fprintln(w)
		if len(p.Capabilities) > 0 {
			fmt.Fprintf(w, "  capabilities: %s\n", strings.Join(p.Capabilities, ", "))
		}
		for _, price := range p.Pricing {
			if price.Allowance != "" {
				fmt.Fprintf(w, "  %s: %s\n", price.Access, price.Allowance)
				continue
			}
			fmt.Fprintf(w, "  %s: %.2f input / %.2f output per million tokens %s\n", price.Access, price.InputPerMTok, price.OutputPerMTok, price.Currency)
		}
	}
}

func printModelProfileReport(w io.Writer, r core.ModelProfileReport) {
	fmt.Fprintf(w, "Profiles (%d)\n", len(r.Profiles))
	for _, p := range r.Profiles {
		fmt.Fprintf(w, "  %s/%s  %s", p.ProviderType, p.Model, p.Status)
		if !p.Eligible {
			fmt.Fprint(w, ", not offered by any account")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "Models without a profile (%d)\n", len(r.Missing))
	for _, m := range r.Missing {
		fmt.Fprintf(w, "  %s (%s)  %s\n", m.Provider, m.Type, m.Model)
	}
	for _, a := range r.Accounts {
		if a.Error != "" {
			fmt.Fprintf(w, "%s (%s): %s\n", a.Provider, a.Type, a.Error)
		}
	}
}

func printProfileRefresh(w io.Writer, r core.ProfileRefreshResult) {
	fmt.Fprintf(w, "Checked %s\n", r.CheckedAt)
	for _, source := range r.Sources {
		fmt.Fprintf(w, "  source: %s (%s)\n", source.URL, source.Title)
	}
	if len(r.Proposed) == 0 {
		fmt.Fprintln(w, "No profile proposals.")
	} else {
		printModelProfiles(w, r.Proposed)
	}
	for _, skipped := range r.Skipped {
		fmt.Fprintf(w, "  current: %s\n", skipped)
	}
	for _, problem := range r.Errors {
		fmt.Fprintf(w, "  error: %s\n", problem)
	}
	if r.Applied {
		fmt.Fprintln(w, "Proposals saved.")
	}
}
