package testutil

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// CheckRun is one check run on a commit.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`               // queued, in_progress, completed
	Conclusion string `json:"conclusion,omitempty"` // success, failure, ...
}

// MergeCall is one merge request the fake received.
type MergeCall struct {
	SHA    string
	Method string
	Status int
}

// FakeGitHub serves the parts of the GitHub REST API the CI-merge example
// uses, for one pull request, over TLS.
type FakeGitHub struct {
	*httptest.Server
	Repo   string
	Number int

	mu        sync.Mutex
	state     string
	merged    bool
	mergeable *bool
	head      string
	checks    map[string][]CheckRun
	merges    []MergeCall
	gets      int
	failGets  int
	// afterStatus runs once after the next check-runs read: it models a
	// push landing between reading the checks and merging.
	afterStatus func()
	// token, when set, is required as "Authorization: Bearer token".
	token    string
	requests int
	refused  int
}

// NewFakeGitHub starts a fake with an open pull request at head.
func NewFakeGitHub(t *testing.T, repo string, number int, head string) *FakeGitHub {
	f := &FakeGitHub{Repo: repo, Number: number, state: "open", head: head, checks: map[string][]CheckRun{}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

// Host is the host:port to declare in tool permissions.
func (f *FakeGitHub) Host() string { return strings.TrimPrefix(f.URL, "https://") }

// Push moves the pull request's head to sha.
func (f *FakeGitHub) Push(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = sha
}

// SetChecks replaces the check runs for sha.
func (f *FakeGitHub) SetChecks(sha string, runs ...CheckRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks[sha] = runs
}

// PushAfterNextStatus moves the head to sha right after the next read of
// check runs, before any merge in the same run.
func (f *FakeGitHub) PushAfterNextStatus(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterStatus = func() { f.head = sha }
}

// FailGets makes the next n GET requests return 500.
func (f *FakeGitHub) FailGets(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failGets = n
}

// RequireToken makes every request need "Authorization: Bearer token";
// others get 401, as GitHub answers a bad token.
func (f *FakeGitHub) RequireToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
}

// Requests returns how many requests arrived and how many were refused
// for a missing or wrong token.
func (f *FakeGitHub) Requests() (total, refused int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.refused
}

// Merges returns the merge requests received so far.
func (f *FakeGitHub) Merges() []MergeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]MergeCall(nil), f.merges...)
}

// Merged reports whether the pull request was merged.
func (f *FakeGitHub) Merged() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.merged
}

func (f *FakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr := fmt.Sprintf("/repos/%s/pulls/%d", f.Repo, f.Number)
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	f.requests++
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		f.refused++
		reply(http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/user" {
		reply(200, map[string]string{"login": "octocat"})
		return
	}
	if r.Method == http.MethodGet && f.failGets > 0 {
		f.failGets--
		reply(http.StatusInternalServerError, map[string]string{"message": "Server Error"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == pr:
		f.gets++
		reply(200, map[string]any{"number": f.Number, "state": f.state, "merged": f.merged, "mergeable": f.mergeable, "head": map[string]string{"sha": f.head}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+f.Repo+"/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
		sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"+f.Repo+"/commits/"), "/check-runs")
		runs := f.checks[sha]
		if runs == nil {
			runs = []CheckRun{}
		}
		reply(200, map[string]any{"total_count": len(runs), "check_runs": runs})
		if f.afterStatus != nil {
			f.afterStatus()
			f.afterStatus = nil
		}
	case r.Method == http.MethodPut && r.URL.Path == pr+"/merge":
		var body struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		call := MergeCall{SHA: body.SHA, Method: body.MergeMethod}
		switch {
		case f.merged || f.state != "open":
			call.Status = http.StatusMethodNotAllowed
			reply(call.Status, map[string]string{"message": "Pull Request is not mergeable"})
		case body.SHA != "" && body.SHA != f.head:
			call.Status = http.StatusConflict
			reply(call.Status, map[string]string{"message": "Head branch was modified. Review and try the merge again."})
		default:
			f.merged, f.state = true, "closed"
			// Like GitHub, a merge without a sha merges whatever the head is.
			call.SHA = f.head
			call.Status = http.StatusOK
			reply(call.Status, map[string]any{"merged": true, "sha": "merge-" + f.head, "message": "Pull Request successfully merged"})
		}
		f.merges = append(f.merges, call)
	default:
		reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

// CIMerge loads examples/ci-merge with its placeholders filled for f.
func CIMerge(t *testing.T, f *FakeGitHub) (workflow []byte, status, merge []byte) {
	t.Helper()
	load := func(name string) []byte {
		raw, err := readExample("ci-merge", name)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ReplaceAll(string(raw), "__GITHUB_HOST__", f.Host())
		s = strings.ReplaceAll(s, "__REPO__", f.Repo)
		s = strings.Replace(s, `"number": 0`, fmt.Sprintf(`"number": %d`, f.Number), -1)
		return []byte(s)
	}
	return load("workflow.json"), load("github.pr_status.json"), load("github.merge.json")
}
