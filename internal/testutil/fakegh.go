package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FakeGH is a stand-in GitHub CLI: a shell script named gh in its own
// folder. It answers from files in that folder, records each call's
// arguments in "calls" and its environment in "env".
type FakeGH struct {
	Dir string
	t   *testing.T
}

const fakeGHScript = `#!/bin/sh
d="$(cd "$(dirname "$0")" && pwd)"
echo "$*" >> "$d/calls"
env > "$d/env"
case "$1" in
--version) echo "gh version 2.99.0 (fake)"; exit 0 ;;
auth) [ -f "$d/signed_in" ] && { echo "Logged in to github.com account octo (keyring)"; echo "Token: gho_************"; exit 0; }
	echo "You are not logged into any GitHub hosts. To log in, run: gh auth login" >&2; exit 1 ;;
esac
[ -f "$d/signed_in" ] || { echo "To get started with GitHub CLI, please run:  gh auth login" >&2; exit 4; }
case "$1 $2" in
"pr list") cat "$d/prs.json" ;;
"pr checks") cat "$d/checks.json"; exit "$(cat "$d/checks.code" 2>/dev/null || echo 0)" ;;
"pr merge") echo "$*" >> "$d/merged" ;;
"api --method=GET") cat "$d/api.json" ;;
*) echo "unknown command: $*" >&2; exit 1 ;;
esac
`

// NewFakeGH writes the fake into a new folder. It starts signed out, with
// one open pull request whose checks pass.
func NewFakeGH(t *testing.T) *FakeGH {
	t.Helper()
	g := &FakeGH{Dir: t.TempDir(), t: t}
	g.write("gh", fakeGHScript, 0o755)
	g.SetPRs(`[{"number":42,"title":"Add feature","url":"https://github.com/acme/app/pull/42","headRefOid":"aaa1111","reviewDecision":"APPROVED"}]`)
	g.SetChecks(`[{"name":"test","state":"SUCCESS","bucket":"pass"}]`, 0)
	g.write("api.json", `{"login":"octo"}`, 0o644)
	return g
}

func (g *FakeGH) write(name, content string, mode os.FileMode) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.Dir, name), []byte(content), mode); err != nil {
		g.t.Fatal(err)
	}
}

// SignIn and SignOut change what `gh auth status` answers.
func (g *FakeGH) SignIn() { g.write("signed_in", "", 0o644) }

func (g *FakeGH) SignOut() { os.Remove(filepath.Join(g.Dir, "signed_in")) }

// SetPRs sets what `gh pr list` prints.
func (g *FakeGH) SetPRs(js string) { g.write("prs.json", js, 0o644) }

// SetChecks sets what `gh pr checks` prints and its exit code.
func (g *FakeGH) SetChecks(js string, code int) {
	g.write("checks.json", js, 0o644)
	g.write("checks.code", string(rune('0'+code)), 0o644)
}

func (g *FakeGH) lines(name string) []string {
	b, _ := os.ReadFile(filepath.Join(g.Dir, name))
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Calls returns the arguments of every call, one line each.
func (g *FakeGH) Calls() []string { return g.lines("calls") }

// Merges returns the arguments of every merge.
func (g *FakeGH) Merges() []string { return g.lines("merged") }

// Env returns the environment of the last call.
func (g *FakeGH) Env() []string { return g.lines("env") }
