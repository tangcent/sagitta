package cliint

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/tangcent/sagitta/internal/workflow"
)

// ghCommand executes planner-selected arguments through the same process
// runner and login as the other GitHub operations.
func ghCommand() def {
	return def{
		spec: workflow.OpSpec{Name: "command", Version: "1",
			Description: "Run read-only GitHub CLI arguments. Use [\"api\", \"REST path?query\"] for a GET, or [\"search\", \"prs\", \"--author=@me\", \"--created=DATE\", \"--limit=100\", \"--json=number,title,body,url,createdAt\"] for a JSON PR search. Choose the arguments for the task.",
			Inputs:      map[string]workflow.Param{"args": {Type: workflow.TypeList, Required: true, Description: "Separate argv strings. Search flags use --name=value."}},
			Outputs:     map[string]workflow.Type{"result": workflow.TypeAny}, Effect: workflow.EffectRead, SafeToRepeat: true},
		usage: "api --method=GET <REST path> or search prs <read-only filters> --json=<fields>",
		args:  ghReadArgs,
		parse: parseCommandJSON,
	}
}

func parseCommandJSON(stdout []byte, _ string, code int) (map[string]any, bool, error) {
	if code != 0 {
		return nil, false, nil
	}
	v, err := jsonOut(stdout)
	if err != nil {
		return nil, true, err
	}
	return map[string]any{"result": v}, true, nil
}

func ghReadArgs(input map[string]any) ([]string, error) {
	values, _ := input["args"].([]any)
	if len(values) < 2 || len(values) > 20 {
		return nil, errors.New("args must contain 2 to 20 strings")
	}
	args := make([]string, 0, len(values))
	for _, value := range values {
		arg, ok := value.(string)
		if !ok || arg == "" || len(arg) > 4096 || strings.ContainsAny(arg, "\x00\r\n") {
			return nil, errors.New("each arg must be a nonempty string up to 4096 bytes without line breaks")
		}
		args = append(args, arg)
	}
	switch {
	case args[0] == "api" && len(args) == 2:
		path, _, _ := strings.Cut(args[1], "?")
		decoded, err := url.PathUnescape(path)
		if err == nil && apiPattern.MatchString(args[1]) && !strings.HasPrefix(decoded, "-") &&
			!strings.Contains(decoded, "//") && !strings.Contains(decoded, "..") &&
			!strings.ContainsAny(decoded, "\\:?#%\x00\r\n") && !strings.HasPrefix(strings.TrimPrefix(decoded, "/"), "graphql") {
			return []string{"api", "--method=GET", args[1]}, nil
		}
		return nil, errors.New("api requires a relative REST path and optional query")
	case args[0] == "search" && args[1] == "prs":
		if err := checkPRSearch(args[2:]); err != nil {
			return nil, err
		}
		return args, nil
	default:
		return nil, errors.New("supported read-only commands are api and search prs")
	}
}

func checkPRSearch(flags []string) error {
	seen := map[string]bool{}
	for _, flag := range flags {
		key, value, ok := strings.Cut(flag, "=")
		if !ok || value == "" || seen[key] {
			return errors.New("PR search requires distinct --name=value flags")
		}
		switch key {
		case "--author", "--created", "--updated", "--state", "--sort", "--order",
			"--repo", "--owner", "--base", "--head", "--label", "--language", "--assignee", "--review-requested", "--reviewed-by":
		case "--json":
			if strings.IndexFunc(value, func(r rune) bool {
				return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == ',')
			}) >= 0 {
				return errors.New("--json requires comma-separated field names")
			}
		case "--limit":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 1000 {
				return errors.New("--limit must be between 1 and 1000")
			}
		default:
			return errors.New("unsupported PR search flag")
		}
		seen[key] = true
	}
	if !seen["--json"] {
		return errors.New("PR search requires --json")
	}
	return nil
}

// Probe checks the login and optionally exercises the same read-only command
// policy used at runtime. It returns status and shape without tool output.
func Probe(ctx context.Context, in Integration, extra []string, args []string) (string, string) {
	status := Check(ctx, in, extra)
	if status.Status != StatusSignedIn || len(args) == 0 {
		return status.Status, status.Reason
	}
	for _, d := range in.ops {
		if d.spec.Name != "command" {
			continue
		}
		values := make([]any, len(args))
		for i, arg := range args {
			values[i] = arg
		}
		input := map[string]any{"args": values}
		if _, err := d.args(input); err != nil {
			return "invalid_args", err.Error()
		}
		out, err := in.runner(d, in.spec(d), extra)(ctx, nil, input)
		if err != nil {
			return "read_failed", "The CLI is signed in, but the sample read did not return valid JSON. Check query syntax and account permissions."
		}
		switch out["result"].(type) {
		case []any:
			return "read_ok", "The authenticated sample returned a JSON array."
		case map[string]any:
			return "read_ok", "The authenticated sample returned a JSON object."
		default:
			return "read_ok", "The authenticated sample returned JSON."
		}
	}
	return "unsupported", "This integration supports login checks only."
}
