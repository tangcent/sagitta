package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/core"
)

func TestSuggestRoles(t *testing.T) {
	ps := core.ProviderSettings{
		Providers: []core.ProviderConfig{
			{Name: "local", Type: "codex"},
			{Name: "deepseek", Type: "deepseek"},
			{Name: "claude", Type: "anthropic"},
		},
		Planner: "local",
		Runtime: "claude",
	}
	planner, runtime := suggestRoles(ps)
	if planner != "deepseek" || runtime != "claude" {
		t.Fatalf("suggested planner=%q runtime=%q", planner, runtime)
	}
	ps.Runtime = "missing"
	planner, runtime = suggestRoles(ps)
	if planner != "deepseek" || runtime != "local" {
		t.Fatalf("suggested planner=%q runtime=%q", planner, runtime)
	}
}

func TestProviderPrompts(t *testing.T) {
	out := &bytes.Buffer{}
	p := &cliPrompter{in: bufio.NewReader(strings.NewReader("\nyes\nno\n")), out: out}
	if !p.confirm("first") || !p.confirm("second") || p.confirm("third") {
		t.Fatalf("unexpected confirm results: %s", out.String())
	}
	if _, err := readProviderToken(globals{}, p, "deepseek", "", ""); err == nil {
		t.Fatal("non-interactive setup without a key should fail")
	}
	if got, err := readProviderToken(globals{}, p, "deepseek", "", "token"); err != nil || got != "token" {
		t.Fatalf("inline key: %q, %v", got, err)
	}
}

func TestProviderSetupAnswers(t *testing.T) {
	prompter := func(input string) *cliPrompter {
		return &cliPrompter{in: bufio.NewReader(strings.NewReader(input)), out: &bytes.Buffer{}}
	}
	for input, want := range map[string]string{"\n": "def", "y\n": "def", "n\nother\n": "other", "no\n\n": "", "custom\n": "custom"} {
		got, err := confirmModel(prompter(input), "def")
		if err != nil || got != want {
			t.Fatalf("answer %q: got %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := prompter("\n").secret("Token: ", false); err == nil {
		t.Fatal("an empty token should be rejected")
	}
	if got, err := prompter("\n").secret("Token: ", true); err != nil || got != "" {
		t.Fatalf("optional token: %q, %v", got, err)
	}
	if got, err := readProviderToken(globals{}, prompter(""), "anthropic", "", ""); err != nil || got != "" {
		t.Fatalf("anthropic without a key should use the SDK lookup: %q, %v", got, err)
	}
}
