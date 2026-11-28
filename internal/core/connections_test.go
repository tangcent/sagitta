package core_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

// The stage 4 sign-in loop: a draft that needs GitHub waits with a
// sign_in action, the user signs in, the agent rechecks the same draft
// and registers it. Stale revisions are refused, a connection removed
// after review blocks registration, and runs send the credential without
// the code or the run history ever holding it.
func TestSignInLoop(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("tools run in the code runtime, which needs platform isolation")
	}
	ctx := context.Background()
	gh := testutil.NewFakeGitHub(t, "acme/app", 42, "aaa1111")
	gh.RequireToken("ghp_test_secret")
	gh.SetChecks("aaa1111", passed("test")...)
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, Code: coderun.Config{HTTPClient: gh.Client()}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}

	wfRaw, statusRaw, mergeRaw := testutil.CIMerge(t, gh)
	var def workflow.Definition
	var status, merge tools.Def
	json.Unmarshal(wfRaw, &def)
	json.Unmarshal(statusRaw, &status)
	json.Unmarshal(mergeRaw, &merge)

	// 1. Not signed in: the reviewed draft waits for a GitHub sign-in.
	d := agentDraft(t, e, "merge acme/app#42 once CI passes", "", def, status, merge)
	a := d.NextAction
	if d.State != store.DraftNeedsInput || a.Type != "sign_in" || len(a.Connections) != 1 || a.Connections[0].Name != "github" ||
		a.Connections[0].Status != core.ConnNotSetUp || !strings.HasPrefix(a.URL, "https://github.com/settings/") ||
		a.Call != "sagitta draft recheck "+d.DraftID+" --revision "+itoa(d.Revision) {
		t.Fatalf("draft before sign-in: %s %+v", d.State, a)
	}
	if d.Review == nil || strings.Join(d.Review.Connections, ",") != "github" || len(d.Tools) != 2 {
		t.Fatalf("the review is not shown while waiting: %+v", d.Review)
	}
	if !strings.Contains(strings.Join(d.Review.Effects, "\n"), "merge (credential): signed in as your github connection") {
		t.Fatalf("review effects: %v", d.Review.Effects)
	}
	if _, _, err := c.RegisterDraft(d.DraftID, d.Revision); !isCode(err, core.CodeInvalid) {
		t.Fatalf("registered before sign-in: %v", err)
	}
	if n, _ := gh.Requests(); n != 0 {
		t.Fatalf("%d requests to GitHub before any credential was set up", n)
	}

	// 2. Rechecking before anything changed leaves the draft as it was.
	same, err := c.RecheckDraft(d.DraftID, d.Revision)
	if err != nil || same.Revision != d.Revision || same.NextAction.Type != "sign_in" {
		t.Fatalf("recheck without change: rev %d %v", same.Revision, err)
	}

	// 3. A wrong token is refused, and the draft says so.
	t.Setenv("SAGITTA_TEST_GITHUB_TOKEN", "ghp_wrong")
	v, err := c.SetConnection(ctx, core.ConnectionConfig{Name: "github", KeyRef: "env:SAGITTA_TEST_GITHUB_TOKEN", Host: gh.Host()})
	if err != nil || v.Status != core.ConnRejected || v.KeyRef != "env:SAGITTA_TEST_GITHUB_TOKEN" {
		t.Fatalf("wrong token: %+v %v", v, err)
	}
	d2, err := c.RecheckDraft(d.DraftID, d.Revision)
	if err != nil || d2.Revision != d.Revision+1 || d2.NextAction.Type != "sign_in" || !strings.Contains(d2.NextAction.Connections[0].Reason, "refused the credential (HTTP 401)") {
		t.Fatalf("recheck with a wrong token: %+v %v", d2.NextAction, err)
	}

	// 4. A decision from a stale revision cannot overwrite the newer one.
	if _, err := c.RecheckDraft(d.DraftID, d.Revision); !isCode(err, core.CodeStale) {
		t.Fatalf("stale recheck: %v", err)
	}

	// 5. The right token: the same draft is ready for review.
	t.Setenv("SAGITTA_TEST_GITHUB_TOKEN", "ghp_test_secret")
	if v, _ := c.CheckConnection(ctx, "github"); v.Status != core.ConnSignedIn {
		t.Fatalf("check: %+v", v)
	}
	d3, err := c.RecheckDraft(d2.DraftID, d2.Revision)
	if err != nil || d3.DraftID != d.DraftID || d3.State != store.DraftReadyForReview || d3.NextAction.Type != "review" {
		t.Fatalf("recheck after sign-in: %s %+v %v", d3.State, d3.NextAction, err)
	}

	// 6. Signed out after review: registration is refused and the draft
	// waits for the sign-in again.
	if err := c.RemoveConnection("github"); err != nil {
		t.Fatal(err)
	}
	back, _, err := c.RegisterDraft(d3.DraftID, d3.Revision)
	if !isCode(err, core.CodeSignIn) || back.State != store.DraftNeedsInput || back.NextAction.Type != "sign_in" {
		t.Fatalf("register while signed out: %v, draft %s", err, back.State)
	}
	signIn(t, c, gh)
	d4, err := c.RecheckDraft(back.DraftID, back.Revision)
	if err != nil || d4.State != store.DraftReadyForReview {
		t.Fatalf("recheck: %s %v", d4.State, err)
	}
	_, reg, err := c.RegisterDraft(d4.DraftID, d4.Revision)
	if err != nil {
		t.Fatal(err)
	}

	// 7. A run sends the token; neither the code nor the run record holds it.
	_, refusedBefore := gh.Requests()
	r := runOnce(t, e, reg.Task.ID)
	if r.Status != runner.StatusSucceeded || !gh.Merged() {
		t.Fatalf("run: %s %s, merged %v", r.Status, r.Error, gh.Merged())
	}
	if _, refused := gh.Requests(); refused != refusedBefore {
		t.Fatalf("%d run requests went without the token", refused-refusedBefore)
	}
	if strings.Contains(mustJSON(r), "ghp_test_secret") {
		t.Fatal("the run record holds the token")
	}
	if r.Steps[0].Calls[0].Connection != "github" {
		t.Fatalf("calls do not name the connection: %+v", r.Steps[0].Calls)
	}

	// 8. Revoked: later runs fail with the reason before sending anything.
	if err := c.RemoveConnection("github"); err != nil {
		t.Fatal(err)
	}
	before, _ := gh.Requests()
	r = runOnce(t, e, reg.Task.ID)
	if after, _ := gh.Requests(); r.Status != runner.StatusFailed || !strings.Contains(r.Error, "not signed in to GitHub") || after != before {
		t.Fatalf("run after sign-out: %s %q, %d new requests", r.Status, r.Error, after-before)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
