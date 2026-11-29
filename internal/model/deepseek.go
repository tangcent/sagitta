package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/schema"
)

// DeepSeek defaults.
const (
	DefaultDeepSeekModel   = "deepseek-flash"
	DefaultDeepSeekBaseURL = "https://api.deepseek.com"
	DefaultDeepSeekKeyRef  = "env:DEEPSEEK_API_KEY"
)

// DeepSeekEfforts are the accepted reasoning_effort values. "none" turns
// thinking off, which is the default: model steps are short extraction
// and summarizing calls.
var DeepSeekEfforts = map[string]bool{"": true, "none": true, "low": true, "high": true, "max": true}

// DeepSeekConfig configures a DeepSeek provider (OpenAI-compatible chat
// completions API).
type DeepSeekConfig struct {
	Model string
	// Effort is the reasoning effort: none (default), low, high or max.
	Effort string
	// APIKeyRef says where the API key lives: env:NAME or keychain:SERVICE.
	// Empty means env:DEEPSEEK_API_KEY. The referenced key is never copied
	// into Sagitta's settings.
	APIKeyRef string
	// APIKey is an explicitly supplied inline token. Sagitta stores it
	// unencrypted in its local settings database (provider_tokens). It takes
	// precedence over APIKeyRef and is never included in error messages.
	APIKey  string
	BaseURL string
	// HTTPClient overrides the client (tests).
	HTTPClient *http.Client
}

// DeepSeek calls the DeepSeek chat completions API in JSON mode. JSON mode
// guarantees valid JSON but not the schema, so the schema and an example go
// into the system prompt and the runner validates the reply as for any
// provider.
type DeepSeek struct {
	name string
	cfg  DeepSeekConfig
	key  string
}

// NewDeepSeek builds a provider, resolving the key reference now so a
// missing credential is reported by reference name only.
func NewDeepSeek(name string, cfg DeepSeekConfig) (*DeepSeek, error) {
	if cfg.Model == "" {
		cfg.Model = DefaultDeepSeekModel
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultDeepSeekBaseURL
	}
	if cfg.APIKeyRef == "" {
		cfg.APIKeyRef = DefaultDeepSeekKeyRef
	}
	if cfg.Effort == "" {
		cfg.Effort = "none"
	}
	if !DeepSeekEfforts[cfg.Effort] {
		return nil, fmt.Errorf("provider %s: effort must be none, low, high or max", name)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Minute}
	}
	key := cfg.APIKey
	if key == "" {
		var err error
		key, err = ResolveSecret(cfg.APIKeyRef)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", name, err)
		}
	}
	return &DeepSeek{name: name, cfg: cfg, key: key}, nil
}

// Name implements Provider.
func (d *DeepSeek) Name() string { return d.name }

type dsMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type dsRequest struct {
	Model           string            `json:"model"`
	Messages        []dsMessage       `json:"messages"`
	ResponseFormat  map[string]string `json:"response_format"`
	MaxTokens       int               `json:"max_tokens"`
	ReasoningEffort string            `json:"reasoning_effort"`
	Stream          bool              `json:"stream"`
}

type dsResponse struct {
	Choices []struct {
		Message      dsMessage `json:"message"`
		FinishReason string    `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// blankRetries is how many extra calls are made when the API returns empty
// content, which JSON mode occasionally does.
const blankRetries = 1

// Complete implements Provider.
func (d *DeepSeek) Complete(ctx context.Context, req Request) (Response, error) {
	sc, err := schema.Parse(req.OutputSchema)
	if err != nil {
		return Response{}, err
	}
	example, _ := json.Marshal(sc.Example("..."))
	system := req.Instructions + "\n\nReply with a single json object, and nothing else, that matches this JSON Schema:\n" +
		string(req.OutputSchema) + "\n\nExample of the shape (values are placeholders):\n" + string(example)
	user := "Input (JSON):\n" + string(req.Input)
	if req.ValidationError != "" {
		user += "\n\nYour previous reply was rejected: " + req.ValidationError + "\nReply again with json that satisfies every constraint in the schema."
	}
	body, _ := json.Marshal(dsRequest{
		Model:           d.cfg.Model,
		Messages:        []dsMessage{{Role: "system", Content: system}, {Role: "user", Content: user}},
		ResponseFormat:  map[string]string{"type": "json_object"},
		MaxTokens:       8192,
		ReasoningEffort: d.cfg.Effort,
	})
	usage := Usage{Known: true}
	for attempt := 0; ; attempt++ {
		text, u, err := d.call(ctx, body)
		if u == nil {
			usage.Known = false
		} else {
			usage.InputTokens += u.InputTokens
			usage.OutputTokens += u.OutputTokens
		}
		if err != nil {
			return Response{Usage: usage}, err
		}
		if strings.TrimSpace(text) != "" {
			return Response{Text: text, Usage: usage, Selection: Selection{Provider: d.name, Model: d.cfg.Model}}, nil
		}
		if attempt >= blankRetries {
			return Response{Usage: usage}, errors.New("deepseek returned an empty reply")
		}
	}
}

func (d *DeepSeek) call(ctx context.Context, body []byte) (string, *Usage, error) {
	hr, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(d.cfg.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Authorization", "Bearer "+d.key)
	resp, err := d.cfg.HTTPClient.Do(hr)
	if err != nil {
		return "", nil, fmt.Errorf("deepseek request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", nil, fmt.Errorf("%w: DeepSeek API rejected the configured credential (HTTP 401)", ErrCredentials)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", nil, err
	}
	var r dsResponse
	jerr := json.Unmarshal(raw, &r)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(raw))
		if jerr == nil && r.Error != nil {
			msg = r.Error.Message
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		err := fmt.Errorf("deepseek API returned %d: %s", resp.StatusCode, msg)
		if rejectedStatus(resp.StatusCode) {
			err = rejected(err)
		}
		return "", nil, err
	}
	if jerr != nil {
		return "", nil, fmt.Errorf("deepseek reply is not valid JSON: %v", jerr)
	}
	var u *Usage
	if r.Usage != nil {
		u = &Usage{InputTokens: r.Usage.PromptTokens, OutputTokens: r.Usage.CompletionTokens, Known: true}
	}
	if len(r.Choices) == 0 {
		return "", u, errors.New("deepseek reply has no choices")
	}
	c := r.Choices[0]
	switch c.FinishReason {
	case "length":
		return "", u, rejected(errors.New("the model reply hit the output token limit"))
	case "content_filter":
		return "", u, rejected(errors.New("the model reply was blocked by the content filter"))
	}
	return c.Message.Content, u, nil
}
