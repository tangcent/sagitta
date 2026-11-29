// Package webhook verifies provider deliveries and translates them to task events.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/workflow"
)

const GitHubPath = "/webhooks/github"

// MaxPayloadBytes matches GitHub's own cap on webhook payloads, so a large
// pull_request delivery is never rejected for its size.
const MaxPayloadBytes = 25 << 20

var githubRepository = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// GitHub accepts pull_request.opened deliveries for a single repository.
type GitHub struct {
	repository string
	sourceName string
	secret     []byte
}

func NewGitHub(repository, secret string) (*GitHub, error) {
	if !githubRepository.MatchString(repository) {
		return nil, fmt.Errorf("GitHub webhook repository must be owner/name")
	}
	if len(secret) < 32 {
		return nil, fmt.Errorf("GitHub webhook secret must be at least 32 bytes")
	}
	scope := sha256.Sum256([]byte(strings.ToLower(repository)))
	return &GitHub{repository: repository, sourceName: "github_prs_" + hex.EncodeToString(scope[:8]), secret: []byte(secret)}, nil
}

func (g *GitHub) Source() planner.EventSource {
	return planner.EventSource{Name: g.sourceName, Provider: "github", Repository: g.repository,
		Event: "pull_request.opened", PayloadFields: []string{"repository", "number", "title", "url"}}
}

func (g *GitHub) Handler(deliver func(string, workflow.EventItem) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+GitHubPath, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxPayloadBytes))
		if err != nil {
			http.Error(w, "cannot read webhook body", http.StatusBadRequest)
			return
		}
		if !g.validSignature(r.Header.Get("X-Hub-Signature-256"), raw) {
			http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-GitHub-Event") != "pull_request" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var event struct {
			Action     string `json:"action"`
			Repository struct {
				ID       int64  `json:"id"`
				FullName string `json:"full_name"`
			} `json:"repository"`
			PullRequest struct {
				ID     int64  `json:"id"`
				Number int    `json:"number"`
				Title  string `json:"title"`
				URL    string `json:"html_url"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			http.Error(w, "invalid pull request payload", http.StatusBadRequest)
			return
		}
		if event.Action != "opened" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !strings.EqualFold(event.Repository.FullName, g.repository) {
			http.Error(w, "repository does not match the configured source", http.StatusForbidden)
			return
		}
		pr := event.PullRequest
		if event.Repository.ID <= 0 || pr.ID <= 0 || pr.Number <= 0 || pr.URL == "" {
			http.Error(w, "missing pull request identity", http.StatusBadRequest)
			return
		}
		item := workflow.EventItem{ID: fmt.Sprintf("github:%d:pr:%d:opened", event.Repository.ID, pr.ID),
			Payload: map[string]any{"repository": event.Repository.FullName, "number": pr.Number, "title": pr.Title, "url": pr.URL}}
		if err := deliver(g.sourceName, item); err != nil {
			http.Error(w, "event could not be delivered; redeliver it later", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (g *GitHub) validSignature(header string, payload []byte) bool {
	value, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(value) != sha256.Size*2 {
		return false
	}
	signature, err := hex.DecodeString(value)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, g.secret)
	_, _ = mac.Write(payload)
	return hmac.Equal(signature, mac.Sum(nil))
}
