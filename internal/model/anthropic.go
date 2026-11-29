package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultAnthropicModel is used when a provider config names no model.
const DefaultAnthropicModel = "claude-opus-5-5"

// AnthropicConfig configures a Claude provider.
type AnthropicConfig struct {
	Model string
	// Effort is low, medium, high, xhigh or max; empty uses the model default.
	Effort string
	// APIKeyRef says where the API key lives: "env:NAME" or
	// "keychain:SERVICE" (macOS login keychain, generic password). Empty
	// lets the SDK find credentials itself (ANTHROPIC_API_KEY, then an
	// `ant auth login` profile). The referenced key is never copied into
	// Sagitta's settings.
	APIKeyRef string
	// APIKey is an explicitly supplied inline token. Sagitta stores it
	// unencrypted in its local settings database (provider_tokens). It takes
	// precedence over APIKeyRef and is never included in error messages.
	APIKey string
	// BaseURL overrides the API endpoint (tests).
	BaseURL string
}

// Anthropic calls Claude through the Messages API with structured outputs.
type Anthropic struct {
	name   string
	cfg    AnthropicConfig
	client anthropic.Client
}

// NewAnthropic builds a provider. It resolves the API key reference now so a
// missing credential is reported when the provider is used, by reference
// name only.
func NewAnthropic(name string, cfg AnthropicConfig) (*Anthropic, error) {
	if cfg.Model == "" {
		cfg.Model = DefaultAnthropicModel
	}
	var opts []option.RequestOption
	if cfg.APIKey != "" {
		opts = append(opts, option.WithAPIKey(cfg.APIKey))
	} else if cfg.APIKeyRef != "" {
		key, err := ResolveSecret(cfg.APIKeyRef)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", name, err)
		}
		opts = append(opts, option.WithAPIKey(key))
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	return &Anthropic{name: name, cfg: cfg, client: anthropic.NewClient(opts...)}, nil
}

// ResolveSecret reads a secret reference. Error messages name the reference,
// never the value.
func ResolveSecret(ref string) (string, error) {
	kind, arg, ok := strings.Cut(ref, ":")
	if !ok || arg == "" {
		return "", fmt.Errorf("credential reference %q must be env:NAME or keychain:SERVICE", ref)
	}
	switch kind {
	case "env":
		v := os.Getenv(arg)
		if v == "" {
			return "", fmt.Errorf("%w: credential reference %s: environment variable is not set for the service", ErrCredentials, ref)
		}
		return v, nil
	case "keychain":
		out, err := exec.Command("security", "find-generic-password", "-s", arg, "-w").Output()
		if err != nil {
			return "", fmt.Errorf("%w: credential reference %s: not found in the login keychain (add it with `security add-generic-password -s %s -a sagitta -w`)", ErrCredentials, ref, arg)
		}
		return string(bytes.TrimSpace(out)), nil
	}
	return "", fmt.Errorf("credential reference %q: unknown kind %q", ref, kind)
}

// Name implements Provider.
func (a *Anthropic) Name() string { return a.name }

// Complete implements Provider.
func (a *Anthropic) Complete(ctx context.Context, req Request) (Response, error) {
	schema, err := APISchema(req.OutputSchema)
	if err != nil {
		return Response{}, err
	}
	user := "Input (JSON):\n" + string(req.Input)
	if req.ValidationError != "" {
		user += "\n\nYour previous reply was rejected: " + req.ValidationError + "\nReply again with JSON that satisfies every constraint in the instructions."
	}
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(a.cfg.Model),
		MaxTokens: 16000,
		System:    []anthropic.BetaTextBlockParam{{Text: req.Instructions}},
		Messages:  []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(user))},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffort(a.cfg.Effort),
			Format: anthropic.BetaJSONOutputFormatParam{Schema: schema},
		},
		// A refused request is re-served by a fallback model chosen by the
		// API according to the refusal category.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}
	resp, err := a.client.Beta.Messages.New(ctx, params)
	if err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == 401 {
				return Response{}, fmt.Errorf("%w: Claude API rejected the configured credential (HTTP 401)", ErrCredentials)
			}
			err := fmt.Errorf("claude API returned %d: %s", apiErr.StatusCode, apiErr.Error())
			if rejectedStatus(apiErr.StatusCode) {
				err = rejected(err)
			}
			return Response{}, err
		}
		return Response{}, err
	}
	usage := Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens, Known: true}
	switch resp.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return Response{Usage: usage}, rejected(fmt.Errorf("the model declined the request (category %q)", resp.StopDetails.Category))
	case anthropic.BetaStopReasonMaxTokens:
		return Response{Usage: usage}, rejected(errors.New("the model reply hit the output token limit"))
	}
	var text strings.Builder
	for _, block := range resp.Content {
		if b, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(b.Text)
		}
	}
	return Response{Text: text.String(), Usage: usage, Selection: Selection{Provider: a.name, Model: string(resp.Model)}}, nil
}

// APISchema converts a Sagitta output schema into the form structured
// outputs accepts: every object gets additionalProperties false, and
// constraints the API does not support (maxLength, minItems above 1) move
// into the description. Sagitta still validates the reply against the
// original schema.
func APISchema(raw json.RawMessage) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("output schema: %w", err)
	}
	adaptSchema(m)
	return m, nil
}

func adaptSchema(m map[string]any) {
	var notes []string
	if v, ok := m["maxLength"]; ok {
		notes = append(notes, fmt.Sprintf("at most %v characters", v))
		delete(m, "maxLength")
	}
	if v, ok := m["minItems"].(float64); ok && v > 1 {
		notes = append(notes, fmt.Sprintf("at least %v items", v))
		delete(m, "minItems")
	}
	if len(notes) > 0 {
		d, _ := m["description"].(string)
		m["description"] = strings.TrimSpace(d + " (" + strings.Join(notes, "; ") + ")")
	}
	delete(m, "title")
	if m["type"] == "object" {
		m["additionalProperties"] = false
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for _, p := range props {
			if pm, ok := p.(map[string]any); ok {
				adaptSchema(pm)
			}
		}
	}
	if items, ok := m["items"].(map[string]any); ok {
		adaptSchema(items)
	}
}

// Models lists the active models accessible to this Claude API account.
func (a *Anthropic) Models(ctx context.Context) ([]CatalogModel, error) {
	pager := a.client.Beta.Models.ListAutoPaging(ctx, anthropic.BetaModelListParams{
		Limit:     anthropic.Int(100),
		Lifecycle: []string{"active"},
	})
	models := []CatalogModel{}
	for pager.Next() {
		m := pager.Current()
		models = append(models, CatalogModel{
			ID: m.ID, Title: m.DisplayName, StructuredOutput: m.Capabilities.StructuredOutputs.Supported,
		})
	}
	if err := pager.Err(); err != nil {
		return nil, errors.New("Claude API model catalog could not be read; verify the credential and API access")
	}
	return models, nil
}
