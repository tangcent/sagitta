package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/workflow"
)

func TestGitHubVerifiesAndRoutesOpenedPullRequests(t *testing.T) {
	const secret = "a-strong-secret-for-synthetic-tests"
	bridge, err := NewGitHub("owner/project", secret)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewGitHub("owner/another-project", secret)
	if bridge.Source().Name == other.Source().Name {
		t.Fatal("different repository scopes share a source name")
	}
	const opened = `{"action":"opened","repository":{"id":10,"full_name":"owner/project"},"pull_request":{"id":913,"number":7,"title":"One change","html_url":"https://github.com/owner/project/pull/7"}}`
	var delivered int
	var fail bool
	h := bridge.Handler(func(source string, item workflow.EventItem) error {
		delivered++
		if source != bridge.Source().Name || item.ID != "github:10:pr:913:opened" ||
			item.Payload["title"] != "One change" || item.Payload["number"] != 7 {
			t.Fatalf("unexpected delivery %q %+v", source, item)
		}
		if fail {
			return errors.New("listener busy")
		}
		return nil
	})
	for _, test := range []struct {
		name, event, body, signingSecret string
		status, wantCount                int
		fail                             bool
	}{
		{"bad signature", "pull_request", opened, "incorrect", http.StatusUnauthorized, 0, false},
		{"unsigned", "pull_request", opened, "", http.StatusUnauthorized, 0, false},
		{"ping", "ping", `{}`, secret, http.StatusNoContent, 0, false},
		{"closed", "pull_request", strings.Replace(opened, "opened", "closed", 1), secret, http.StatusNoContent, 0, false},
		{"other repo", "pull_request", strings.Replace(opened, "owner/project", "owner/other", 1), secret, http.StatusForbidden, 0, false},
		{"opened", "pull_request", opened, secret, http.StatusNoContent, 1, false},
		{"retry required", "pull_request", opened, secret, http.StatusServiceUnavailable, 2, true},
		{"large body", "pull_request", strings.Replace(opened, `"title":"One change"`,
			`"title":"One change","body":"`+strings.Repeat("x", 3<<20)+`"`, 1), secret, http.StatusNoContent, 3, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fail = test.fail
			req := httptest.NewRequest(http.MethodPost, GitHubPath, strings.NewReader(test.body))
			req.Header.Set("X-GitHub-Event", test.event)
			if test.signingSecret != "" {
				hmac := hmac.New(sha256.New, []byte(test.signingSecret))
				_, _ = hmac.Write([]byte(test.body))
				req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(hmac.Sum(nil)))
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != test.status || delivered != test.wantCount {
				t.Fatalf("status %d and %d deliveries, want %d and %d", w.Code, delivered, test.status, test.wantCount)
			}
		})
	}
}
