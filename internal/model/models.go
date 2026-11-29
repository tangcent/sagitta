package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultAnthropicBaseURL is the public Claude API endpoint.
const DefaultAnthropicBaseURL = "https://api.anthropic.com"

type modelList struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// DiscoverModels lists the models a credential can use. It is called by the
// CLI during provider setup; the token is used for this request only and is
// never included in returned errors.
func DiscoverModels(ctx context.Context, providerType, baseURL, token string) ([]string, error) {
	if token == "" {
		return nil, fmt.Errorf("a token is required to list models")
	}
	var applyAuth func(*http.Request)
	switch providerType {
	case "anthropic":
		if baseURL == "" {
			baseURL = DefaultAnthropicBaseURL
		}
		applyAuth = func(req *http.Request) {
			req.Header.Set("x-api-key", token)
			req.Header.Set("anthropic-version", "2023-06-01")
		}
	case "deepseek":
		if baseURL == "" {
			baseURL = DefaultDeepSeekBaseURL
		}
		applyAuth = func(req *http.Request) {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	default:
		return nil, fmt.Errorf("model discovery is not supported for %q", providerType)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	applyAuth(req)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("model discovery failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("model discovery failed with HTTP %d", resp.StatusCode)
	}
	var list modelList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("model discovery returned invalid JSON: %w", err)
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, entry := range list.Data {
		if entry.ID != "" && !seen[entry.ID] {
			seen[entry.ID] = true
			ids = append(ids, entry.ID)
		}
	}
	return ids, nil
}
