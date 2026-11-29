package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/service"
	"golang.org/x/term"
)

type cliPrompter struct {
	in  *bufio.Reader
	out io.Writer
}

func newCLIPrompter() *cliPrompter {
	return &cliPrompter{in: bufio.NewReader(os.Stdin), out: os.Stdout}
}

func (p *cliPrompter) line(prompt string) (string, error) {
	fmt.Fprint(p.out, prompt)
	s, err := p.in.ReadString('\n')
	if err != nil && (err != io.EOF || strings.TrimSpace(s) == "") {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

func (p *cliPrompter) confirm(prompt string) bool {
	s, err := p.line(prompt + " [Y/n] ")
	if err != nil {
		return false
	}
	switch strings.ToLower(s) {
	case "", "y", "yes":
		return true
	default:
		return false
	}
}

// secret reads a token without echoing it at a terminal. An empty answer is
// an error unless allowEmpty is set.
func (p *cliPrompter) secret(prompt string, allowEmpty bool) (string, error) {
	fmt.Fprint(p.out, prompt)
	var s string
	if term.IsTerminal(int(os.Stdin.Fd())) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(p.out)
		if err != nil {
			return "", err
		}
		s = strings.TrimSpace(string(b))
	} else {
		var err error
		if s, err = p.line(""); err != nil {
			return "", err
		}
	}
	if s == "" && !allowEmpty {
		return "", errors.New("token cannot be empty")
	}
	return s, nil
}

func fetchProviders(c *client.Client) (core.ProviderSettings, error) {
	var ps core.ProviderSettings
	_, err := c.Do("GET", "/v1/providers", nil, nil, &ps)
	return ps, err
}

func renderProviders(w io.Writer, ps core.ProviderSettings) {
	if len(ps.Providers) == 0 {
		fmt.Fprintln(w, "No model providers configured.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tMODEL\tEFFORT\tCREDENTIAL\tROLES")
	for _, p := range ps.Providers {
		var roles []string
		if ps.Planner == p.Name {
			roles = append(roles, "planner")
		}
		if ps.Runtime == p.Name {
			roles = append(roles, "runtime")
		}
		ref := p.APIKeyRef
		if p.InlineCredential {
			ref = "(inline token)"
		} else if ref == "" {
			ref = "(SDK default)"
		}
		modelName := p.Model
		if p.Type == "codex" {
			ref = "(Codex CLI sign-in)"
			if modelName == "" {
				modelName = "(CLI default)"
			}
		}
		eff := p.Effort
		if eff == "" {
			eff = "(model default)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Type, modelName, eff, ref, strings.Join(roles, ", "))
	}
	tw.Flush()
	if len(ps.Routes.Planner) > 0 || len(ps.Routes.Runtime) > 0 {
		printProviderRoutes(w, ps.Routes)
	}
}

// suggestRoles keeps valid current choices and fills empty roles from the
// configured providers. Explicit routes handle Codex planning.
func suggestRoles(ps core.ProviderSettings) (planner, runtime string) {
	for _, p := range ps.Providers {
		if p.Name == ps.Runtime {
			runtime = p.Name
			break
		}
	}
	if runtime == "" && len(ps.Providers) > 0 {
		runtime = ps.Providers[0].Name
	}
	for _, p := range ps.Providers {
		if p.Name == ps.Planner && p.Type != "codex" {
			planner = p.Name
			break
		}
	}
	if planner == "" {
		for _, p := range ps.Providers {
			if p.Type != "codex" {
				planner = p.Name
				break
			}
		}
	}
	return planner, runtime
}

// confirmProviderRoles asks after add/remove when the saved roles are no
// longer usable. Non-interactive calls print the suggestion and move on.
func confirmProviderRoles(g globals, c *client.Client, p *cliPrompter) error {
	ps, err := fetchProviders(c)
	if err != nil {
		return err
	}
	if len(ps.Providers) == 0 {
		return nil
	}
	planner, runtime := suggestRoles(ps)
	if len(ps.Routes.Planner) > 0 {
		planner = ps.Planner
	}
	if len(ps.Routes.Runtime) > 0 {
		runtime = ps.Runtime
	}
	if planner == ps.Planner && runtime == ps.Runtime {
		return nil
	}
	// --json output must stay a single JSON document.
	if g.json {
		return nil
	}
	fmt.Fprintln(p.out, "Available providers:")
	renderProviders(p.out, ps)
	fmt.Fprintf(p.out, "Suggested planner: %s; runtime: %s\n", planner, runtime)
	if !interactive(g) || !p.confirm("Use these defaults?") {
		return nil
	}
	_, err = c.Do("PUT", "/v1/providers/roles", nil, service.ProviderRolesRequest{Planner: planner, Runtime: runtime}, &ps)
	return err
}

func readProviderToken(g globals, p *cliPrompter, providerType, keyRef, key string) (string, error) {
	if providerType == "codex" || keyRef != "" {
		return "", nil
	}
	if key != "" {
		return key, nil
	}
	// Anthropic can fall back to the SDK's own lookup (ANTHROPIC_API_KEY,
	// then an `ant auth login` profile), so a token is optional there.
	if providerType == "anthropic" {
		if !interactive(g) {
			return "", nil
		}
		return p.secret("Token (leave empty to use the SDK's own lookup): ", true)
	}
	if !interactive(g) {
		return "", errors.New("provide --key or --key-ref when not running interactively")
	}
	return p.secret("Token: ", false)
}

// chooseModel lists models behind the token and confirms the default. A
// failed discovery is only a warning: the provider can still be saved with
// the built-in default model.
func chooseModel(ctx context.Context, g globals, p *cliPrompter, providerType, baseURL, token, chosen string) (string, error) {
	if chosen != "" || !interactive(g) || token == "" || providerType == "codex" {
		return chosen, nil
	}
	models, err := model.DiscoverModels(ctx, providerType, baseURL, token)
	if err != nil {
		fmt.Fprintf(p.out, "Could not list models: %v\n", err)
		return "", nil
	}
	if len(models) == 0 {
		fmt.Fprintln(p.out, "No models returned; keeping the built-in default.")
		return "", nil
	}
	fmt.Fprintln(p.out, "Available models:")
	for i, id := range models {
		if i >= 20 {
			fmt.Fprintf(p.out, "  ... and %d more\n", len(models)-i)
			break
		}
		fmt.Fprintf(p.out, "  %s\n", id)
	}
	fallback := ""
	switch providerType {
	case "deepseek":
		fallback = model.DefaultDeepSeekModel
	default:
		fallback = model.DefaultAnthropicModel
	}
	return confirmModel(p, fallback)
}

// confirmModel asks whether to use fallback. "n" asks for another model ID;
// an empty answer there keeps the built-in default.
func confirmModel(p *cliPrompter, fallback string) (string, error) {
	answer, err := p.line(fmt.Sprintf("Use model %s? [Y/n or type a model] ", fallback))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(answer) {
	case "", "y", "yes":
		return fallback, nil
	case "n", "no":
		return p.line("Model ID (empty keeps the built-in default): ")
	default:
		return answer, nil
	}
}

func providerAddCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta provider add anthropic|deepseek|codex [--name N] [--key TOKEN] [--key-ref REF] [--model M]")
	}
	providerType := args[0]
	switch providerType {
	case "anthropic", "deepseek", "codex":
	default:
		return fmt.Errorf("unsupported provider type %q (supported: anthropic, deepseek, codex)", providerType)
	}
	fs := flag.NewFlagSet("provider add", flag.ContinueOnError)
	name := fs.String("name", "", "provider name (default: a unique name based on the type)")
	key := fs.String("key", "", "inline API token; stored outside the provider list")
	keyRef := fs.String("key-ref", "", "where the API key lives: env:NAME or keychain:SERVICE")
	baseURL := fs.String("base-url", "", "API endpoint override")
	modelName := fs.String("model", "", "model ID (default: confirm from the provider's model list)")
	effort := fs.String("effort", "", "reasoning effort")
	cliPath := fs.String("cli-path", "", "absolute path to the Codex CLI")
	asPlanner := fs.Bool("planner", false, "use this provider to plan tasks in the service")
	asRuntime := fs.Bool("runtime", false, "use this provider for model steps by default")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("provider add takes exactly one provider type")
	}
	p := newCLIPrompter()
	token, err := readProviderToken(g, p, providerType, *keyRef, *key)
	if err != nil {
		return err
	}
	chosen, err := chooseModel(context.Background(), g, p, providerType, *baseURL, token, *modelName)
	if err != nil {
		return err
	}
	c := client.New(g.socket())
	req := service.ProviderRequest{
		ProviderConfig: core.ProviderConfig{
			Name: *name, Type: providerType, Model: chosen, Effort: *effort,
			APIKeyRef: *keyRef, BaseURL: *baseURL, CLIPath: *cliPath,
		},
		Token: token, Planner: *asPlanner, Runtime: *asRuntime,
	}
	var ps core.ProviderSettings
	raw, err := c.Do("POST", "/v1/providers", nil, req, &ps)
	if err != nil {
		return err
	}
	if err := emitRaw(g, raw, func(w io.Writer) {
		fmt.Fprintln(w, "Added provider:")
		renderProviders(w, ps)
	}); err != nil {
		return err
	}
	return confirmProviderRoles(g, c, p)
}
