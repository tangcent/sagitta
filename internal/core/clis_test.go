package core_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/cliint"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

const ghWorkflow = `{
  "name": "merge-approved",
  "trigger": {"type": "cron", "schedule": "*/10 * * * *"},
  "steps": [
    {"id": "prs", "op": "cli.gh.pr_list@1", "input": {"repo": "acme/app", "search": "review:approved"}},
    {"id": "checks", "op": "cli.gh.pr_checks@1", "input": {"repo": "acme/app", "number": 42}},
    {"id": "merge", "op": "cli.gh.pr_merge@1", "when": {"ref": "checks.passed", "is": "true"},
     "input": {"repo": "acme/app", "number": 42, "head": "aaa1111", "method": "squash"}}
  ]
}`

// The CLI integration loop: a workflow that runs the GitHub CLI shows
// what it runs at review, waits for gh to be signed in, and its runs use
// gh's own sign-in with none of the service's environment.
func TestCLIIntegrationLoop(t *testing.T) {
	gh := testutil.NewFakeGH(t)
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, CLIDirs: []string{gh.Dir}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}
	t.Setenv("GH_TOKEN", "ghp_service_secret")
	t.Setenv("DEEPSEEK_API_KEY", "sk-service-secret")

	// The catalog lists the operations with the program they run.
	ops, err := c.Ops()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, o := range ops {
		if o.CLI != nil && o.CLI.Program == "gh" {
			found[o.Ref()] = true
		}
	}
	for _, want := range []string{"cli.gh.pr_list@1", "cli.gh.pr_checks@1", "cli.gh.pr_merge@1", "cli.gh.api_get@1"} {
		if !found[want] {
			t.Fatalf("catalog lacks %s: %v", want, found)
		}
	}

	// 1. Signed out: the reviewed draft waits for gh's own sign-in.
	var def workflow.Definition
	if err := json.Unmarshal([]byte(ghWorkflow), &def); err != nil {
		t.Fatal(err)
	}
	d := agentDraft(t, e, "merge approved PRs in acme/app once CI passes", "", def)
	a := d.NextAction
	if d.State != store.DraftNeedsInput || a.Type != "sign_in" || len(a.Connections) != 1 || a.Connections[0].Name != "gh" ||
		a.Connections[0].Status != cliint.StatusSignedOut || strings.Join(a.Connections[0].Setup, ";") != "gh auth login" {
		t.Fatalf("draft before sign-in: %s %+v", d.State, a)
	}
	if strings.Join(d.Review.CLIs, ",") != "gh" || d.Review.Steps[2].Kind != "cli" {
		t.Fatalf("review: %+v", d.Review)
	}
	effects := strings.Join(d.Review.Effects, "\n")
	if !strings.Contains(effects, "merge (write): runs gh (GitHub CLI) as you, outside the code sandbox, with its own sign-in: gh pr merge <number> --repo=<repo> --match-head-commit=<head> --<method>") {
		t.Fatalf("review effects: %s", effects)
	}
	if _, _, err := c.RegisterDraft(d.DraftID, d.Revision); !isCode(err, core.CodeInvalid) {
		t.Fatalf("registered before sign-in: %v", err)
	}

	// 2. Rechecking before anything changed keeps the revision.
	same, err := c.RecheckDraft(d.DraftID, d.Revision)
	if err != nil || same.Revision != d.Revision {
		t.Fatalf("recheck without change: %d %v", same.Revision, err)
	}

	// 3. Signed in: the same draft is ready for review and registers.
	gh.SignIn()
	if s, err := c.CheckCLI(context.Background(), "gh"); err != nil || s.Status != cliint.StatusSignedIn || s.Version != "gh version 2.99.0 (fake)" || s.Path != filepath.Join(gh.Dir, "gh") {
		t.Fatalf("check: %+v %v", s, err)
	}
	d2, err := c.RecheckDraft(d.DraftID, d.Revision)
	if err != nil || d2.State != store.DraftReadyForReview {
		t.Fatalf("recheck after sign-in: %s %v", d2.State, err)
	}
	_, reg, err := c.RegisterDraft(d2.DraftID, d2.Revision)
	if err != nil {
		t.Fatal(err)
	}

	// 4. A run lists, checks and merges at the head commit, with only
	// gh's own sign-in.
	r := runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusSucceeded {
		t.Fatalf("run: %s %s", r.Status, r.Error)
	}
	if m := gh.Merges(); len(m) != 1 || m[0] != "pr merge 42 --repo=acme/app --match-head-commit=aaa1111 --squash" {
		t.Fatalf("merges: %v", m)
	}
	calls := strings.Join(gh.Calls(), "\n")
	if !strings.Contains(calls, "pr list --repo=acme/app --state=open --limit=30 --json=") || !strings.Contains(calls, "--search=review:approved") {
		t.Fatalf("calls: %s", calls)
	}
	envs := strings.Join(gh.Env(), "\n")
	if strings.Contains(envs, "secret") || !strings.Contains(envs, "GH_PROMPT_DISABLED=1") {
		t.Fatalf("gh's environment: %s", envs)
	}

	// 5. Pending checks (gh exits 8) skip the merge without failing.
	gh.SetChecks(`[{"name":"test","state":"IN_PROGRESS","bucket":"pending"}]`, 8)
	r = runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusSucceeded || len(gh.Merges()) != 1 {
		t.Fatalf("pending run: %s %s, merges %v", r.Status, r.Error, gh.Merges())
	}

	// 6. Signed out after registering: runs fail with gh's reason.
	gh.SignOut()
	r = runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusFailed || !strings.Contains(r.Error, "gh auth login") {
		t.Fatalf("run while signed out: %s %q", r.Status, r.Error)
	}
}

// Not installed: the sign-in action says how to install it first.
func TestCLINotInstalled(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", dir)
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, CLIDirs: []string{filepath.Join(dir, "none")}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}
	s, err := c.CheckCLI(context.Background(), "gh")
	if err != nil {
		t.Fatal(err)
	}
	if s.Path != "" && !strings.HasPrefix(s.Path, "/opt/homebrew/") && !strings.HasPrefix(s.Path, "/usr/local/") {
		t.Fatalf("found gh at %s", s.Path)
	}
	if s.Path != "" {
		t.Skip("gh is installed on this machine in a system folder")
	}
	var def workflow.Definition
	json.Unmarshal([]byte(ghWorkflow), &def)
	d := agentDraft(t, e, "merge approved PRs", "", def)
	n := d.NextAction.Connections
	if len(n) != 1 || n[0].Status != cliint.StatusNotInstalled || strings.Join(n[0].Setup, ";") != "brew install gh;gh auth login" {
		t.Fatalf("needs: %+v", n)
	}
	if _, err := c.CheckCLI(context.Background(), "nope"); !isCode(err, core.CodeNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}
