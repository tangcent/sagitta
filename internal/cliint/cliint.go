// Package cliint is the small curated set of command-line programs that
// workflows can call, such as the GitHub CLI. Each integration offers a
// few fixed operations ("cli.<name>.<op>@<version>"), each with an
// argument template that Sagitta owns: inputs become single arguments,
// never shell text, and none can be read as a flag.
//
// The program is the user's own installation, signed in with its own
// sign-in, so Sagitta never sees or stores the credential. The service
// runs the program as the user, outside the code sandbox, with a minimal
// environment; review says so for every step that uses one.
package cliint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Statuses of an integration.
const (
	StatusSignedIn     = "signed_in"
	StatusNotInstalled = "not_installed"
	StatusSignedOut    = "signed_out"
)

// maxOutput bounds what one call may print.
const maxOutput = 5 << 20

// checkTimeout bounds a version or sign-in check.
const checkTimeout = 15 * time.Second

// Integration is one curated program.
type Integration struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Program  string `json:"program"`
	Homepage string `json:"homepage"`
	// Install and SignIn are the commands the user runs to set it up.
	Install string `json:"install"`
	SignIn  string `json:"sign_in"`
	Help    string `json:"help"`
	// statusArgs exit 0 when the program is signed in.
	statusArgs []string
	ops        []def
}

type def struct {
	spec workflow.OpSpec
	// usage is the argument template shown at review.
	usage string
	args  func(in map[string]any) ([]string, error)
	// parse turns a finished call into outputs. ok is false when the exit
	// code means failure.
	parse func(stdout []byte, stderr string, code int) (out map[string]any, ok bool, err error)
}

// OpName is the catalog name of an integration's operation.
func OpName(integration, op string) string { return "cli." + integration + "." + op }

var catalog = []Integration{gh()}

// List returns the curated integrations, sorted by name.
func List() []Integration {
	out := append([]Integration(nil), catalog...)
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Lookup returns the integration named name.
func Lookup(name string) (Integration, bool) {
	for _, in := range catalog {
		if in.Name == name {
			return in, true
		}
	}
	return Integration{}, false
}

// Setup is how the user installs and signs in to in.
func (in Integration) Setup() []string { return []string{in.Install, in.SignIn} }

// Dirs are the folders searched for a program after extra and the
// service's PATH. A launch agent's PATH holds only the system folders, so
// the usual install locations are searched too.
func Dirs() []string {
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
	}
	return dirs
}

func executable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

// Locate finds program in extra, then on the service's PATH, then in
// Dirs. It returns the absolute path, or "" and the places it looked.
func Locate(program string, extra []string) (string, []string) {
	var looked []string
	for _, d := range extra {
		p := filepath.Join(d, program)
		looked = append(looked, p)
		if executable(p) {
			return p, looked
		}
	}
	if p, err := exec.LookPath(program); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs, looked
		}
	}
	looked = append(looked, program+" on the service's PATH")
	for _, d := range Dirs() {
		p := filepath.Join(d, program)
		looked = append(looked, p)
		if executable(p) {
			return p, looked
		}
	}
	return "", looked
}

// baseEnv are the service's variables a program gets. Nothing else is
// passed, so the service's own secrets, such as model API keys or a
// GH_TOKEN, never reach it, and it uses its own sign-in.
var baseEnv = []string{"HOME", "USER", "LOGNAME", "LANG", "TMPDIR"}

// Env is the whole environment of a program at path.
func Env(path string) []string {
	var env []string
	for _, k := range baseEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	dirs := []string{filepath.Dir(path)}
	if p := os.Getenv("PATH"); p != "" {
		dirs = append(dirs, p)
	} else {
		dirs = append(dirs, "/usr/bin:/bin:/usr/sbin:/sbin")
	}
	env = append(env, "PATH="+strings.Join(dirs, ":"),
		// Never prompt, check for updates or color the output.
		"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1", "NO_COLOR=1", "GH_SPINNER_DISABLED=1")
	return env
}

type capped struct {
	bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.Len()+len(p) > maxOutput {
		c.over = true
		return len(p), nil
	}
	return c.Buffer.Write(p)
}

// run starts path with args and waits. A non-zero exit is not an error;
// err is set only when the program could not run or printed too much.
func run(ctx context.Context, path string, args []string) (stdout []byte, stderr string, code int, err error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = Env(path)
	if home, herr := os.UserHomeDir(); herr == nil {
		cmd.Dir = home
	}
	var out, errb capped
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		code, err = exit.ExitCode(), nil
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, "", -1, err
	}
	if out.over {
		return nil, "", code, fmt.Errorf("printed more than %d MiB", maxOutput>>20)
	}
	return out.Bytes(), errb.String(), code, nil
}

// Status is an integration as the service sees it.
type Status struct {
	Integration
	// Operations are the catalog references of its operations.
	Operations []string `json:"operations"`
	Path       string   `json:"path,omitempty"`
	Version    string   `json:"version,omitempty"`
	// Status is signed_in, not_installed or signed_out.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Check finds the program and asks it whether it is signed in, from the
// service's environment, which is where runs use it.
func Check(ctx context.Context, in Integration, extra []string) Status {
	s := Status{Integration: in}
	for _, sp := range in.Specs() {
		s.Operations = append(s.Operations, sp.Ref())
	}
	path, looked := Locate(in.Program, extra)
	if path == "" {
		s.Status = StatusNotInstalled
		s.Reason = fmt.Sprintf("%s is not installed (looked in %s); install it with `%s`", in.Program, strings.Join(looked, ", "), in.Install)
		return s
	}
	s.Path = path
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if out, _, code, err := run(ctx, path, []string{"--version"}); err == nil && code == 0 {
		s.Version = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	}
	// The status output can show part of the token, so only the exit code
	// is used.
	_, _, code, err := run(ctx, path, in.statusArgs)
	switch {
	case err != nil:
		s.Status, s.Reason = StatusSignedOut, fmt.Sprintf("could not ask %s whether it is signed in: %v", in.Program, err)
	case code != 0:
		s.Status, s.Reason = StatusSignedOut, fmt.Sprintf("%s is not signed in for the service (`%s` failed); run `%s`", in.Program, in.Program+" "+strings.Join(in.statusArgs, " "), in.SignIn)
	default:
		s.Status = StatusSignedIn
	}
	return s
}

// Specs returns the catalog entries of in's operations.
func (in Integration) Specs() []workflow.OpSpec {
	out := make([]workflow.OpSpec, 0, len(in.ops))
	for _, d := range in.ops {
		out = append(out, in.spec(d))
	}
	return out
}

func (in Integration) spec(d def) workflow.OpSpec {
	s := d.spec
	s.Name = OpName(in.Name, s.Name)
	s.CLI = &workflow.CLIInfo{Integration: in.Name, Title: in.Title, Program: in.Program, Command: in.Program + " " + d.usage}
	return s
}

// Extend returns a copy of base with every curated operation. extra are
// folders searched first for the programs (tests).
func Extend(base *ops.Registry, extra []string) *ops.Registry {
	r := base.Clone()
	for _, in := range List() {
		for _, d := range in.ops {
			spec := in.spec(d)
			if _, taken := r.Get(spec.Name, spec.Version); taken {
				continue
			}
			r.Register(ops.Op{OpSpec: spec, Run: in.runner(d, spec, extra)})
		}
	}
	return r
}

func (in Integration) runner(d def, spec workflow.OpSpec, extra []string) ops.Func {
	return func(ctx context.Context, _ *ops.Env, input map[string]any) (map[string]any, error) {
		args, err := d.args(input)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.Ref(), err)
		}
		path, looked := Locate(in.Program, extra)
		if path == "" {
			return nil, fmt.Errorf("%s is not installed (looked in %s); install it with `%s`, then `%s`", in.Program, strings.Join(looked, ", "), in.Install, in.SignIn)
		}
		stdout, stderr, code, err := run(ctx, path, args)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", spec.Ref(), in.Program, err)
		}
		out, ok, err := d.parse(stdout, stderr, code)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.Ref(), err)
		}
		if !ok {
			msg := strings.TrimSpace(stderr)
			if msg == "" {
				msg = strings.TrimSpace(string(stdout))
			}
			if len(msg) > 2000 {
				msg = msg[:2000] + "..."
			}
			return nil, fmt.Errorf("%s: %s exited with status %d: %s", spec.Ref(), in.Program, code, msg)
		}
		return out, nil
	}
}

// Input helpers. Inputs arrive as decoded JSON.

func str(in map[string]any, k string) string {
	s, _ := in[k].(string)
	return strings.TrimSpace(s)
}

func num(in map[string]any, k string) (int, bool, error) {
	v, ok := in[k]
	if !ok || v == nil {
		return 0, false, nil
	}
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case json.Number:
		var err error
		if f, err = x.Float64(); err != nil {
			return 0, true, fmt.Errorf("%s must be a number", k)
		}
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil {
			return 0, true, fmt.Errorf("%s must be a number, not %q", k, x)
		}
		f = float64(n)
	default:
		return 0, true, fmt.Errorf("%s must be a number", k)
	}
	if f != float64(int(f)) || f < 1 || f > 1e9 {
		return 0, true, fmt.Errorf("%s must be a positive whole number", k)
	}
	return int(f), true, nil
}

func oneOf(in map[string]any, k, def string, allowed ...string) (string, error) {
	v := str(in, k)
	if v == "" {
		return def, nil
	}
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", fmt.Errorf("%s must be one of %s, not %q", k, strings.Join(allowed, ", "), v)
}

func jsonOut(stdout []byte) (any, error) {
	var v any
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &v); err != nil {
		return nil, fmt.Errorf("output is not JSON: %v", err)
	}
	return v, nil
}

func list(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

// regexps for inputs that become arguments.
var (
	repoPattern = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*/)?[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9_.][A-Za-z0-9_.-]*$`)
	shaPattern  = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	apiPattern  = regexp.MustCompile(`^/?[A-Za-z0-9_.~%/-]+(\?[A-Za-z0-9_.~%&=+,:@/-]*)?$`)
)

func repo(in map[string]any) (string, error) {
	r := str(in, "repo")
	if !repoPattern.MatchString(r) || strings.Contains(r, "..") {
		return "", fmt.Errorf("repo must be OWNER/REPO or HOST/OWNER/REPO, not %q", r)
	}
	return r, nil
}

func prNumber(in map[string]any) (string, error) {
	n, ok, err := num(in, "number")
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("number is required")
	}
	return strconv.Itoa(n), nil
}

const prFields = "number,title,url,author,headRefName,headRefOid,baseRefName,isDraft,reviewDecision,labels,createdAt,updatedAt"

func gh() Integration {
	P := func(t workflow.Type, req bool, desc string) workflow.Param {
		return workflow.Param{Type: t, Required: req, Description: desc}
	}
	repoP := P(workflow.TypeString, true, "OWNER/REPO, or HOST/OWNER/REPO for GitHub Enterprise")
	numberP := P(workflow.TypeNumber, true, "pull request number")
	return Integration{
		Name: "gh", Title: "GitHub CLI", Program: "gh", Homepage: "https://cli.github.com",
		Install: "brew install gh", SignIn: "gh auth login",
		Help:       "Runs your own GitHub CLI with its own sign-in, so Sagitta never holds a GitHub token. Sign in with `gh auth login` (it keeps the token in your keychain).",
		statusArgs: []string{"auth", "status"},
		ops: []def{
			{
				spec: workflow.OpSpec{Name: "pr_list", Version: "1",
					Description: "List pull requests of a repository with the GitHub CLI: number, title, url, author, head branch and commit, base, draft, review decision, labels and times. Read-only.",
					Inputs: map[string]workflow.Param{
						"repo":   repoP,
						"state":  P(workflow.TypeString, false, "open (default), closed, merged or all"),
						"search": P(workflow.TypeString, false, "a GitHub search query, such as review-requested:@me or author:@me"),
						"limit":  P(workflow.TypeNumber, false, "at most this many, 1 to 100 (default 30)"),
					},
					Outputs: map[string]workflow.Type{"items": workflow.TypeList, "count": workflow.TypeNumber},
					Effect:  workflow.EffectRead, SafeToRepeat: true},
				usage: "pr list --repo=<repo> --state=<state> --limit=<limit> [--search=<search>] --json=" + prFields,
				args: func(in map[string]any) ([]string, error) {
					r, err := repo(in)
					if err != nil {
						return nil, err
					}
					state, err := oneOf(in, "state", "open", "open", "closed", "merged", "all")
					if err != nil {
						return nil, err
					}
					limit, ok, err := num(in, "limit")
					if err != nil {
						return nil, err
					}
					if !ok {
						limit = 30
					}
					if limit > 100 {
						return nil, errors.New("limit must be at most 100")
					}
					args := []string{"pr", "list", "--repo=" + r, "--state=" + state, "--limit=" + strconv.Itoa(limit), "--json=" + prFields}
					if s := str(in, "search"); s != "" {
						args = append(args, "--search="+s)
					}
					return args, nil
				},
				parse: func(stdout []byte, _ string, code int) (map[string]any, bool, error) {
					if code != 0 {
						return nil, false, nil
					}
					v, err := jsonOut(stdout)
					if err != nil {
						return nil, true, err
					}
					items := list(v)
					return map[string]any{"items": items, "count": float64(len(items))}, true, nil
				},
			},
			{
				spec: workflow.OpSpec{Name: "pr_checks", Version: "1",
					Description: "The CI checks of a pull request's head commit with the GitHub CLI. passed is true when there is at least one check and none is failing or pending. Read-only.",
					Inputs:      map[string]workflow.Param{"repo": repoP, "number": numberP},
					Outputs: map[string]workflow.Type{"checks": workflow.TypeList, "count": workflow.TypeNumber,
						"passed": workflow.TypeBool, "pending": workflow.TypeNumber, "failed": workflow.TypeNumber},
					Effect: workflow.EffectRead, SafeToRepeat: true},
				usage: "pr checks <number> --repo=<repo> --json=name,state,bucket,link,workflow",
				args: func(in map[string]any) ([]string, error) {
					r, err := repo(in)
					if err != nil {
						return nil, err
					}
					n, err := prNumber(in)
					if err != nil {
						return nil, err
					}
					return []string{"pr", "checks", n, "--repo=" + r, "--json=name,state,bucket,link,workflow"}, nil
				},
				parse: func(stdout []byte, stderr string, code int) (map[string]any, bool, error) {
					var checks []any
					switch {
					case len(bytes.TrimSpace(stdout)) > 0 && (code == 0 || code == 1 || code == 8):
						// gh exits 1 when a check failed and 8 while
						// checks are pending, after printing them.
						v, err := jsonOut(stdout)
						if err != nil {
							return nil, true, err
						}
						checks = list(v)
					case strings.Contains(stderr, "no checks reported"):
						checks = []any{}
					case code != 0:
						return nil, false, nil
					default:
						checks = []any{}
					}
					var pending, failed float64
					for _, c := range checks {
						m, _ := c.(map[string]any)
						switch b, _ := m["bucket"].(string); b {
						case "pending":
							pending++
						case "fail", "cancel":
							failed++
						}
					}
					return map[string]any{"checks": checks, "count": float64(len(checks)),
						"passed": len(checks) > 0 && pending == 0 && failed == 0, "pending": pending, "failed": failed}, true, nil
				},
			},
			{
				spec: workflow.OpSpec{Name: "pr_merge", Version: "1",
					Description: "Merge a pull request with the GitHub CLI, only if its head is still the given commit (so nothing pushed after the checks passed is merged). Changes the repository.",
					Inputs: map[string]workflow.Param{"repo": repoP, "number": numberP,
						"head":   P(workflow.TypeString, true, "the head commit SHA whose checks passed"),
						"method": P(workflow.TypeString, false, "merge (default), squash or rebase")},
					Outputs: map[string]workflow.Type{"merged": workflow.TypeBool, "text": workflow.TypeString},
					Effect:  workflow.EffectWrite},
				usage: "pr merge <number> --repo=<repo> --match-head-commit=<head> --<method>",
				args: func(in map[string]any) ([]string, error) {
					r, err := repo(in)
					if err != nil {
						return nil, err
					}
					n, err := prNumber(in)
					if err != nil {
						return nil, err
					}
					head := str(in, "head")
					if !shaPattern.MatchString(head) {
						return nil, fmt.Errorf("head must be a commit SHA, not %q", head)
					}
					method, err := oneOf(in, "method", "merge", "merge", "squash", "rebase")
					if err != nil {
						return nil, err
					}
					return []string{"pr", "merge", n, "--repo=" + r, "--match-head-commit=" + head, "--" + method}, nil
				},
				parse: func(stdout []byte, stderr string, code int) (map[string]any, bool, error) {
					if code != 0 {
						return nil, false, nil
					}
					text := strings.TrimSpace(string(stdout) + "\n" + stderr)
					return map[string]any{"merged": true, "text": text}, true, nil
				},
			},
			{
				spec: workflow.OpSpec{Name: "api_get", Version: "1",
					Description: "GET one GitHub REST API path with the GitHub CLI, such as repos/OWNER/REPO/pulls/12/reviews, and return the decoded JSON as result. Read-only.",
					Inputs: map[string]workflow.Param{
						"path": P(workflow.TypeString, true, "the REST path, with an optional query string; {owner} and {repo} are not filled in"),
					},
					Outputs: map[string]workflow.Type{"result": workflow.TypeAny},
					Effect:  workflow.EffectRead, SafeToRepeat: true},
				usage: "api --method=GET <path>",
				args: func(in map[string]any) ([]string, error) {
					p := str(in, "path")
					if !apiPattern.MatchString(p) || strings.HasPrefix(p, "-") || strings.Contains(p, "..") || strings.HasPrefix(strings.TrimPrefix(p, "/"), "graphql") {
						return nil, fmt.Errorf("path must be a REST API path such as repos/OWNER/REPO/pulls, not %q", p)
					}
					return []string{"api", "--method=GET", p}, nil
				},
				parse: func(stdout []byte, _ string, code int) (map[string]any, bool, error) {
					if code != 0 {
						return nil, false, nil
					}
					v, err := jsonOut(stdout)
					if err != nil {
						return nil, true, err
					}
					return map[string]any{"result": v}, true, nil
				},
			},
		},
	}
}
