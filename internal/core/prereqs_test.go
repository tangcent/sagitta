package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
	"github.com/tangcent/sagitta/internal/workflow"
)

// The stage 4 install loop: an agent planning a draft asks for a missing
// capability, the user chooses between candidates or declines, installs
// it with the commands shown, and the same draft comes back to the agent
// with the new tools in its catalog.
func TestInstallLoop(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	exe, _ := os.Executable()
	fakeState := t.TempDir()
	entry := func(name string) catalog.Entry {
		bin := filepath.Join(dir, "tools", name, "bin", "fake-tracker")
		return catalog.Entry{Name: name, Title: "Tracker " + name, Description: "Issues in a tracker.", Homepage: "https://example.com/" + name,
			Provides: []string{"issues"}, Package: "test fake-tracker==1", Bin: "fake-tracker", Args: []string{testutil.FakeMCPArg, fakeState},
			Installs: []catalog.Install{{Scope: catalog.ScopeSagitta, Location: filepath.Dir(bin), Commands: []string{"install " + name}, Path: bin},
				{Scope: catalog.ScopeSystem, Location: "PATH", Commands: []string{"install -g " + name}}}}
	}
	install := func(name string) {
		bin := filepath.Join(dir, "tools", name, "bin", "fake-tracker")
		os.MkdirAll(filepath.Dir(bin), 0o755)
		os.WriteFile(bin, []byte("#!/bin/sh\nexec '"+exe+"' \"$@\"\n"), 0o755)
	}
	st, err := store.Open(filepath.Join(dir, "sagitta.db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Now: (&clock{t: t0}).Now, Catalog: []catalog.Entry{entry("tracker"), entry("tracker_alt")}})
	t.Cleanup(func() { c.Wait(); st.Close() })
	e := &env{t: t, dir: dir, st: st, c: c}

	d, err := c.CreateDraft(ctx, "open an issue for every new crash", "", core.PlanByAgent)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := c.Brief(d.DraftID)
	if len(b.Installable) != 2 || !strings.Contains(b.Guide, "## Missing capabilities") || !strings.Contains(b.Require, "draft require "+d.DraftID) {
		t.Fatalf("brief: %+v %q", b.Installable, b.Require)
	}

	// 1. Nothing provides it: the agent is told what can be installed.
	if _, err := c.RequireCapability(d.DraftID, d.Revision, "spreadsheets", "to read the crash list"); !isCode(err, core.CodeInvalid) || !strings.Contains(err.Error(), "installable: tracker, tracker_alt") {
		t.Fatalf("unknown capability: %v", err)
	}

	// 2. Two candidates: the user chooses.
	d, err = c.RequireCapability(d.DraftID, d.Revision, "issues", "to open issues")
	a := d.NextAction
	if err != nil || d.State != store.DraftNeedsInput || a.Type != "choose" || strings.Join(a.Options, ",") != "tracker,tracker_alt" || len(a.Candidates) != 2 || !strings.Contains(a.Decline, "--decline") {
		t.Fatalf("require: %+v %v", a, err)
	}
	if _, err := c.DecideDraft(d.DraftID, d.Revision-1, "tracker", false); !isCode(err, core.CodeStale) {
		t.Fatalf("stale decision: %v", err)
	}
	if _, err := c.DecideDraft(d.DraftID, d.Revision, "other", false); !isCode(err, core.CodeInvalid) {
		t.Fatalf("a choice that was not offered: %v", err)
	}
	d, err = c.DecideDraft(d.DraftID, d.Revision, "tracker", false)
	a = d.NextAction
	if err != nil || a.Type != "install" || a.Install == nil || a.Install.Name != "tracker" || len(a.Install.Installs) != 2 ||
		a.Call != "sagitta draft recheck "+d.DraftID+" --revision "+itoa(d.Revision) {
		t.Fatalf("install action: %+v %v", a, err)
	}

	// 3. Rechecking before the install says it is missing, once.
	d, err = c.RecheckDraft(d.DraftID, d.Revision)
	if err != nil || d.NextAction.Type != "install" || !strings.Contains(d.NextAction.Install.Status, "not installed yet") {
		t.Fatalf("recheck before install: %+v %v", d.NextAction, err)
	}
	if same, _ := c.RecheckDraft(d.DraftID, d.Revision); same.Revision != d.Revision {
		t.Fatal("an unchanged recheck moved the revision")
	}

	// 4. Installed: the same draft goes back to the agent with the tools.
	install("tracker")
	d2, err := c.RecheckDraft(d.DraftID, d.Revision)
	last := d2.Conversation[len(d2.Conversation)-1]
	if err != nil || d2.DraftID != d.DraftID || d2.NextAction.Type != "plan" || last.Role != "sagitta" || !strings.Contains(last.Text, "mcp.tracker.list_issues@1") {
		t.Fatalf("after install: %+v %v, last turn %+v", d2.NextAction, err, last)
	}
	sv, err := c.GetMCPServer("tracker")
	if err != nil || sv.ApprovedBy != "draft:"+d.DraftID {
		t.Fatalf("registered server: %+v %v", sv, err)
	}
	b, _ = c.Brief(d.DraftID)
	if len(b.Installable) != 1 || b.Installable[0].Name != "tracker_alt" {
		t.Fatalf("installable after install: %+v", b.Installable)
	}
	if _, err := c.RequireCapability(d.DraftID, d2.Revision, "issues", "again"); !isCode(err, core.CodeInvalid) || !strings.Contains(err.Error(), "already provides issues") {
		t.Fatalf("require an installed capability: %v", err)
	}

	// 5. The agent plans with the new tool; the task runs.
	def := workflow.Definition{Name: "crashes", Trigger: workflow.Trigger{Type: "manual"}, Steps: []workflow.Step{
		{ID: "list", Op: "mcp.tracker.list_issues", Input: map[string]json.RawMessage{"project": raw(`"app"`)}},
		{ID: "log", Op: "result.log", Input: map[string]json.RawMessage{"value": raw(`{"$ref":"list.count"}`)}},
	}}
	d3, err := c.SubmitDraft(d2.DraftID, d2.Revision, def, "Lists crash issues.", nil)
	if err != nil || d3.State != store.DraftReadyForReview {
		t.Fatalf("submit: %v", err)
	}
	_, reg, err := c.RegisterDraft(d3.DraftID, d3.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, e, reg.Task.ID); r.Status != runner.StatusSucceeded {
		t.Fatalf("run: %s %s", r.Status, r.Error)
	}

	// 6. Declined: the agent is told to plan without it.
	dd, _ := c.CreateDraft(ctx, "another", "", core.PlanByAgent)
	dd, err = c.RequireCapability(dd.DraftID, dd.Revision, "tracker_alt", "to open issues")
	if err != nil || dd.NextAction.Type != "install" {
		t.Fatalf("single candidate: %+v %v", dd.NextAction, err)
	}
	dd, err = c.DecideDraft(dd.DraftID, dd.Revision, "", true)
	if err != nil || dd.NextAction.Type != "plan" || !strings.Contains(dd.Conversation[len(dd.Conversation)-1].Text, "Declined") {
		t.Fatalf("decline: %+v %v", dd.NextAction, err)
	}
	if _, err := c.GetMCPServer("tracker_alt"); !isCode(err, core.CodeNotFound) {
		t.Fatal("a declined entry was registered")
	}
}

// The curated catalog's install commands match the entry and its pins.
func TestCuratedCatalog(t *testing.T) {
	entries := catalog.Curated("/data/Sagitta/tools")
	if len(entries) == 0 {
		t.Fatal("empty catalog")
	}
	for _, e := range entries {
		suffix := filepath.Join("bin", e.Bin)
		if runtime.GOOS == "windows" {
			suffix = filepath.Join("Scripts", e.Bin+".exe")
		}
		wantPath := filepath.Join("/data/Sagitta/tools", e.Name, suffix)
		if !strings.Contains(e.Package, "==") || len(e.Installs) != 2 || e.Installs[0].Path != wantPath {
			t.Fatalf("entry %s: %+v", e.Name, e)
		}
		pin := strings.TrimPrefix(e.Package, "PyPI ")
		for _, in := range e.Installs {
			if !strings.Contains(strings.Join(in.Commands, "\n"), pin) {
				t.Fatalf("%s %s install does not pin %s: %q", e.Name, in.Scope, pin, in.Commands)
			}
		}
		if len(catalog.Find(entries, e.Name)) != 1 {
			t.Fatalf("%s is not found by its name", e.Name)
		}
	}
}
