package dashboard

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/service"
)

// maxRouteFormTargets is a structural bound for parsing index-named form
// fields. Core still owns the semantic limit on route length.
const maxRouteFormTargets = 64

func (b *browser) providers(w http.ResponseWriter, _ *http.Request) {
	ps, err := b.core.Providers()
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "providers", "Providers", providerPageFrom(ps))
}

func providerPageFrom(ps core.ProviderSettings) providerPage {
	page := providerPage{
		Settings: ps,
		Edit:     make(map[string]providerForm, len(ps.Providers)),
		Roles:    providerRolesForm{Planner: ps.Planner, Runtime: ps.Runtime},
	}
	for _, provider := range ps.Providers {
		page.Edit[provider.Name] = providerForm{
			Name:             provider.Name,
			PathName:         url.PathEscape(provider.Name),
			Type:             provider.Type,
			Model:            provider.Model,
			Effort:           provider.Effort,
			APIKeyRef:        provider.APIKeyRef,
			BaseURL:          provider.BaseURL,
			CLIPath:          provider.CLIPath,
			Planner:          ps.Planner == provider.Name,
			Runtime:          ps.Runtime == provider.Name,
			InlineCredential: provider.InlineCredential,
		}
	}
	page.Routes = providerRoutesFormFrom(ps.Routes)
	return page
}

func providerRoutesFormFrom(routes core.ProviderRoutes) providerRoutesForm {
	// Each list gets one blank row so the form can append a target.
	return providerRoutesForm{
		Planner: append(routeForms(routes.Planner), routeTargetForm{}),
		Runtime: append(routeForms(routes.Runtime), routeTargetForm{}),
	}
}

func routeForms(targets []model.Selection) []routeTargetForm {
	forms := make([]routeTargetForm, 0, len(targets))
	for _, target := range targets {
		forms = append(forms, routeTargetForm{Provider: target.Provider, Model: target.Model})
	}
	return forms
}

func (b *browser) addProviderForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		render(w, http.StatusBadRequest, "providers", "Providers", providerPage{Error: err.Error()})
		return
	}
	req := providerRequestFrom(values, values.Get("name"))
	ps, err := b.core.AddProvider(req.ProviderConfig, req.Planner, req.Runtime)
	if err != nil {
		b.providerFailure(w, err, func(page *providerPage) {
			page.Add = providerFormFrom(values, values.Get("name"))
		})
		return
	}
	renderProviderSuccess(w, ps, "Provider added.")
}

func (b *browser) editProviderForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		render(w, http.StatusBadRequest, "providers", "Providers", providerPage{Error: err.Error()})
		return
	}
	name := r.PathValue("name")
	current, err := b.core.Providers()
	if err != nil {
		pageError(w, err)
		return
	}
	var existing core.ProviderConfig
	found := false
	for _, provider := range current.Providers {
		if provider.Name == name {
			existing, found = provider, true
			break
		}
	}
	if !found {
		err = &core.Error{Code: core.CodeNotFound, Message: fmt.Sprintf("provider %q not found", name)}
		b.providerFailure(w, err, func(page *providerPage) {
			page.Edit[name] = providerFormFromEditRequest(values, name)
		})
		return
	}
	req := providerRequestFrom(editProviderValues(values, name, existing, current), name)
	// A provider that already holds a role keeps it, and editing an unrelated
	// field must not clear its ordered routes: Core resets the route list when
	// a provider is made planner or runtime.
	req.Planner = req.Planner && current.Planner != name
	req.Runtime = req.Runtime && current.Runtime != name
	ps, err := b.core.SetProvider(req.ProviderConfig, req.Planner, req.Runtime)
	if err != nil {
		b.providerFailure(w, err, func(page *providerPage) {
			page.Edit[name] = providerFormFromEditRequest(values, name)
		})
		return
	}
	renderProviderSuccess(w, ps, "Provider updated.")
}

func (b *browser) removeProviderForm(w http.ResponseWriter, r *http.Request) {
	if _, err := formValues(w, r); err != nil {
		render(w, http.StatusBadRequest, "providers", "Providers", providerPage{Error: err.Error()})
		return
	}
	ps, err := b.core.RemoveProvider(r.PathValue("name"))
	if err != nil {
		b.providerFailure(w, err, nil)
		return
	}
	renderProviderSuccess(w, ps, "Provider removed.")
}

func (b *browser) saveProviderRoutesForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		render(w, http.StatusBadRequest, "providers", "Providers", providerPage{Error: err.Error()})
		return
	}
	routes, countErr := providerRoutesFrom(values)
	if countErr != nil {
		b.providerFailure(w, countErr, func(page *providerPage) {
			page.Routes = providerRoutesFormFromValues(values)
		})
		return
	}
	ps, err := b.core.SetProviderRoutes(routes)
	if err != nil {
		b.providerFailure(w, err, func(page *providerPage) {
			page.Routes = providerRoutesFormFromValues(values)
		})
		return
	}
	renderProviderSuccess(w, ps, "Model routes saved.")
}

func (b *browser) saveProviderRolesForm(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		render(w, http.StatusBadRequest, "providers", "Providers", providerPage{Error: err.Error()})
		return
	}
	roles := providerRolesForm{Planner: values.Get("planner"), Runtime: values.Get("runtime")}
	ps, err := b.core.SetProviderRoles(roles.Planner, roles.Runtime)
	if err != nil {
		b.providerFailure(w, err, func(page *providerPage) {
			page.Roles = roles
		})
		return
	}
	renderProviderSuccess(w, ps, "Default roles saved.")
}

func (b *browser) providerFailure(w http.ResponseWriter, err error, restore func(*providerPage)) {
	current, getErr := b.core.Providers()
	if getErr != nil {
		pageError(w, getErr)
		return
	}
	page := providerPageFrom(current)
	if restore != nil {
		restore(&page)
	}
	page.Error = err.Error()
	render(w, draftStatus(err), "providers", "Providers", page)
}

func renderProviderSuccess(w http.ResponseWriter, ps core.ProviderSettings, notice string) {
	page := providerPageFrom(ps)
	page.Notice = notice
	render(w, http.StatusOK, "providers", "Providers", page)
}

func providerRequestFrom(values url.Values, name string) service.ProviderRequest {
	req := service.ProviderRequest{
		ProviderConfig: core.ProviderConfig{
			Name:      name,
			Type:      values.Get("type"),
			Model:     values.Get("model"),
			Effort:    values.Get("effort"),
			APIKeyRef: values.Get("key_ref"),
			BaseURL:   values.Get("base_url"),
			CLIPath:   values.Get("cli_path"),
		},
		Token:      values.Get("token"),
		ClearToken: hasFormValue(values, "clear_token"),
		Planner:    hasFormValue(values, "planner"),
		Runtime:    hasFormValue(values, "runtime"),
	}
	req.ProviderConfig.Token = req.Token
	req.ProviderConfig.ClearToken = req.ClearToken
	return req
}

func providerFormFrom(values url.Values, name string) providerForm {
	return providerForm{
		Name:       name,
		PathName:   url.PathEscape(name),
		Type:       values.Get("type"),
		Model:      values.Get("model"),
		Effort:     values.Get("effort"),
		APIKeyRef:  values.Get("key_ref"),
		BaseURL:    values.Get("base_url"),
		CLIPath:    values.Get("cli_path"),
		Planner:    hasFormValue(values, "planner"),
		Runtime:    hasFormValue(values, "runtime"),
		ClearToken: hasFormValue(values, "clear_token"),
	}
}

func editProviderValues(values url.Values, name string, provider core.ProviderConfig, ps core.ProviderSettings) url.Values {
	mapped := url.Values{
		"type":     {provider.Type},
		"model":    {provider.Model},
		"effort":   {provider.Effort},
		"key_ref":  {provider.APIKeyRef},
		"base_url": {provider.BaseURL},
		"cli_path": {provider.CLIPath},
	}
	if ps.Planner == name {
		mapped.Set("planner", "on")
	}
	if ps.Runtime == name {
		mapped.Set("runtime", "on")
	}
	prefix := "edit_" + name + "_"
	for _, key := range []string{"type", "model", "effort", "key_ref", "base_url", "cli_path", "token", "clear_token"} {
		if supplied, ok := values[prefix+key]; ok {
			mapped.Set(key, firstValue(supplied))
		}
	}
	if _, ok := values[prefix+"planner"]; ok {
		mapped.Set("planner", "on")
	}
	if _, ok := values[prefix+"runtime"]; ok {
		mapped.Set("runtime", "on")
	}
	return mapped
}

func providerFormFromEditRequest(values url.Values, name string) providerForm {
	prefix := "edit_" + name + "_"
	mapped := url.Values{}
	for _, key := range []string{"type", "model", "effort", "key_ref", "base_url", "cli_path", "clear_token"} {
		if supplied, ok := values[prefix+key]; ok {
			mapped.Set(key, firstValue(supplied))
		}
	}
	if _, ok := values[prefix+"planner"]; ok {
		mapped.Set("planner", "on")
	}
	if _, ok := values[prefix+"runtime"]; ok {
		mapped.Set("runtime", "on")
	}
	return providerFormFrom(mapped, name)
}

func providerRoutesFrom(values url.Values) (core.ProviderRoutes, error) {
	plannerCount, err := routeCount(values, "planner_count")
	if err != nil {
		return core.ProviderRoutes{}, err
	}
	runtimeCount, err := routeCount(values, "runtime_count")
	if err != nil {
		return core.ProviderRoutes{}, err
	}
	return core.ProviderRoutes{
		Planner: selectionsFrom(routeTargetsFrom(values, "planner", plannerCount)),
		Runtime: selectionsFrom(routeTargetsFrom(values, "runtime", runtimeCount)),
	}, nil
}

func providerRoutesFormFromValues(values url.Values) providerRoutesForm {
	plannerCount, _ := routeCount(values, "planner_count")
	runtimeCount, _ := routeCount(values, "runtime_count")
	return providerRoutesForm{
		Planner: routeTargetsFrom(values, "planner", plannerCount),
		Runtime: routeTargetsFrom(values, "runtime", runtimeCount),
	}
}

func routeCount(values url.Values, key string) (int, error) {
	raw := strings.TrimSpace(values.Get(key))
	if raw == "" {
		return 0, nil
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count < 0 || count > maxRouteFormTargets {
		return 0, &core.Error{Code: core.CodeInvalid, Message: "the routes form is invalid; reload the page"}
	}
	return count, nil
}

func routeTargetsFrom(values url.Values, role string, count int) []routeTargetForm {
	targets := make([]routeTargetForm, 0, count)
	for i := 0; i < count; i++ {
		prefix := fmt.Sprintf("%s_%d_", role, i)
		target := routeTargetForm{
			Provider: strings.TrimSpace(values.Get(prefix + "provider")),
			Model:    strings.TrimSpace(values.Get(prefix + "model")),
		}
		if target.Provider == "" && target.Model == "" {
			continue
		}
		targets = append(targets, target)
	}
	return targets
}

func selectionsFrom(targets []routeTargetForm) []model.Selection {
	selections := make([]model.Selection, 0, len(targets))
	for _, target := range targets {
		selections = append(selections, model.Selection{Provider: target.Provider, Model: target.Model})
	}
	return selections
}

func hasFormValue(values url.Values, key string) bool {
	_, ok := values[key]
	return ok
}

func firstValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
