package cliint

import (
	"strings"
	"testing"
)

func opDef(t *testing.T, name string) def {
	t.Helper()
	in, _ := Lookup("gh")
	for _, d := range in.ops {
		if d.spec.Name == name {
			return d
		}
	}
	t.Fatalf("no op %s", name)
	return def{}
}

// Inputs become single arguments that cannot be read as flags or as
// another command.
func TestArgumentsAreChecked(t *testing.T) {
	cases := []struct {
		op   string
		in   map[string]any
		want string // joined args, or "error: <part of message>"
	}{
		{"pr_list", map[string]any{"repo": "acme/app"}, "pr list --repo=acme/app --state=open --limit=30 --json=" + prFields},
		{"pr_list", map[string]any{"repo": "ghe.example.com/acme/app", "state": "merged", "limit": 5.0, "search": "--admin"},
			"pr list --repo=ghe.example.com/acme/app --state=merged --limit=5 --json=" + prFields + " --search=--admin"},
		{"pr_list", map[string]any{"repo": "-R/x"}, "error: repo must be"},
		{"pr_list", map[string]any{"repo": "acme/app; rm -rf"}, "error: repo must be"},
		{"pr_list", map[string]any{"repo": "a/../b"}, "error: repo must be"},
		{"pr_list", map[string]any{"repo": "acme/app", "state": "draft"}, "error: state must be one of"},
		{"pr_list", map[string]any{"repo": "acme/app", "limit": 101.0}, "error: limit must be at most 100"},
		{"pr_checks", map[string]any{"repo": "acme/app", "number": 42.0}, "pr checks 42 --repo=acme/app --json=name,state,bucket,link,workflow"},
		{"pr_checks", map[string]any{"repo": "acme/app", "number": 1.5}, "error: number must be a positive whole number"},
		{"pr_checks", map[string]any{"repo": "acme/app", "number": "-1"}, "error: number must be a positive whole number"},
		{"pr_checks", map[string]any{"repo": "acme/app"}, "error: number is required"},
		{"pr_merge", map[string]any{"repo": "acme/app", "number": 7.0, "head": "abc1234"}, "pr merge 7 --repo=acme/app --match-head-commit=abc1234 --merge"},
		{"pr_merge", map[string]any{"repo": "acme/app", "number": 7.0, "head": "--admin"}, "error: head must be a commit SHA"},
		{"pr_merge", map[string]any{"repo": "acme/app", "number": 7.0, "head": "abc1234", "method": "admin"}, "error: method must be one of"},
		{"api_get", map[string]any{"path": "repos/acme/app/pulls?state=open&per_page=50"}, "api --method=GET repos/acme/app/pulls?state=open&per_page=50"},
		{"api_get", map[string]any{"path": "-XPOST"}, "error: path must be"},
		{"api_get", map[string]any{"path": "graphql"}, "error: path must be"},
		{"api_get", map[string]any{"path": "https://evil.example/x"}, "error: path must be"},
		{"api_get", map[string]any{"path": "repos/../user"}, "error: path must be"},
		{"api_get", map[string]any{"path": "repos/a/b --method=POST"}, "error: path must be"},
	}
	for _, c := range cases {
		args, err := opDef(t, c.op).args(c.in)
		got := strings.Join(args, " ")
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s %v:\n got %s\nwant %s", c.op, c.in, got, c.want)
		}
	}
}

func TestChecksOutcome(t *testing.T) {
	parse := opDef(t, "pr_checks").parse
	for _, c := range []struct {
		stdout, stderr string
		code           int
		passed         bool
		pending        float64
		ok             bool
	}{
		{`[{"bucket":"pass"},{"bucket":"skipping"}]`, "", 0, true, 0, true},
		{`[{"bucket":"pass"},{"bucket":"pending"}]`, "", 8, false, 1, true},
		{`[{"bucket":"fail"}]`, "", 1, false, 0, true},
		{"", "no checks reported on the 'x' branch", 1, false, 0, true},
		{"", "HTTP 404: Not Found", 1, false, 0, false},
	} {
		out, ok, err := parse([]byte(c.stdout), c.stderr, c.code)
		if err != nil || ok != c.ok || (ok && (out["passed"] != c.passed || out["pending"] != c.pending)) {
			t.Errorf("%q exit %d: %v %v %v", c.stdout, c.code, out, ok, err)
		}
	}
}
