// Package mcptools turns the tools of registered MCP servers into
// catalog operations. A server version pins how the server is started and
// the definition of every tool it offered when the user added it; each
// tool becomes operation "mcp.<server>.<tool>@<server version>".
//
// A server runs as the user, outside the code sandbox, so what it can
// reach is whatever its own code does. Review says so, and shows the
// server's own read-only and destructive claims for each tool.
package mcptools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/tangcent/sagitta/internal/mcpclient"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/platform"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Config is one server version as stored.
type Config struct {
	Name    string   `json:"name"`
	Command string   `json:"command"` // absolute path
	Args    []string `json:"args,omitempty"`
	// Env maps variable names to credential references (env:NAME or
	// keychain:SERVICE), resolved when the server starts. Apart from these
	// and a few basic variables, the server inherits no environment.
	Env   map[string]string `json:"env,omitempty"`
	Tools []mcpclient.Tool  `json:"tools"`
}

// Version is a stored server version.
type Version struct {
	Config  Config
	Version int
	Removed bool
}

// BaseEnv are the service's environment variables every server gets.
var BaseEnv = append([]string{"PATH"}, platform.ChildEnvKeys...)

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	envPattern  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	nonIdent    = regexp.MustCompile(`[^a-z0-9_]+`)
)

// Validate checks a config before its tools are listed.
func (c Config) Validate() error {
	var problems []string
	if !namePattern.MatchString(c.Name) {
		problems = append(problems, fmt.Sprintf("server name %q must be lowercase letters, digits and underscores", c.Name))
	}
	if !filepath.IsAbs(c.Command) {
		problems = append(problems, fmt.Sprintf("command %q must be an absolute path", c.Command))
	}
	for k, ref := range c.Env {
		if !envPattern.MatchString(k) {
			problems = append(problems, fmt.Sprintf("environment variable %q must be uppercase letters, digits and underscores", k))
		}
		if _, _, err := platform.SplitRef(ref); err != nil {
			problems = append(problems, fmt.Sprintf("%s must be a credential reference (env:NAME or keychain:SERVICE), not a value", k))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// Hash identifies a server version's content.
func Hash(c Config) string {
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\x00%q\x00", c.Command, c.Args)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\x00", k, c.Env[k])
	}
	for _, t := range c.Tools {
		b.WriteString(t.Hash())
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// OpName is the catalog name of a server's tool.
func OpName(server, tool string) string {
	t := strings.Trim(nonIdent.ReplaceAllString(strings.ToLower(tool), "_"), "_")
	if t == "" || t[0] < 'a' || t[0] > 'z' {
		t = "t_" + t
	}
	return "mcp." + server + "." + t
}

// CommandLine renders how a server is started.
func (c Config) CommandLine() string {
	parts := []string{c.Command}
	for _, a := range c.Args {
		if strings.ContainsAny(a, " \t\"'") {
			a = strconv.Quote(a)
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

// Spec returns the catalog entry for one tool of a server version.
func Spec(v Version, t mcpclient.Tool) workflow.OpSpec {
	ro := t.Annotations != nil && t.Annotations.ReadOnlyHint != nil && *t.Annotations.ReadOnlyHint
	destructive := !ro && (t.Annotations == nil || t.Annotations.DestructiveHint == nil || *t.Annotations.DestructiveHint)
	effect := workflow.EffectWrite
	if ro {
		effect = workflow.EffectRead
	}
	desc := t.Description
	if desc == "" {
		desc = t.Title
	}
	inputs, _ := inputParams(t.InputSchema)
	outputs := map[string]workflow.Type{"result": workflow.TypeAny, "text": workflow.TypeString}
	for k, ty := range outputFields(t.OutputSchema) {
		if _, taken := outputs[k]; !taken {
			outputs[k] = ty
		}
	}
	return workflow.OpSpec{
		Name: OpName(v.Config.Name, t.Name), Version: strconv.Itoa(v.Version),
		Description: strings.TrimSpace(desc + " (MCP tool " + t.Name + " on server " + v.Config.Name + ")"),
		Inputs:      inputs, Outputs: outputs, Effect: effect,
		MCP: &workflow.MCPInfo{Server: v.Config.Name, ServerVersion: v.Version, Command: v.Config.CommandLine(), Tool: t.Name,
			ReadOnlyHint: ro, DestructiveHint: destructive, Removed: v.Removed},
	}
}

type jsonSchema struct {
	Type        any                    `json:"type"`
	Description string                 `json:"description"`
	Properties  map[string]*jsonSchema `json:"properties"`
	Required    []string               `json:"required"`
}

func schemaType(s *jsonSchema) workflow.Type {
	t, _ := s.Type.(string)
	switch t {
	case "string":
		return workflow.TypeString
	case "number", "integer":
		return workflow.TypeNumber
	case "boolean":
		return workflow.TypeBool
	case "array":
		return workflow.TypeList
	case "object":
		return workflow.TypeObject
	}
	return workflow.TypeAny
}

// inputParams maps a tool's input schema to step inputs. Only top-level
// properties become inputs; their own schemas are the server's to check.
func inputParams(raw json.RawMessage) (map[string]workflow.Param, error) {
	out := map[string]workflow.Param{}
	if len(raw) == 0 {
		return out, nil
	}
	var s jsonSchema
	if err := json.Unmarshal(raw, &s); err != nil {
		return out, err
	}
	req := map[string]bool{}
	for _, r := range s.Required {
		req[r] = true
	}
	for k, p := range s.Properties {
		if p == nil {
			p = &jsonSchema{}
		}
		out[k] = workflow.Param{Type: schemaType(p), Required: req[k], Description: p.Description}
	}
	return out, nil
}

func outputFields(raw json.RawMessage) map[string]workflow.Type {
	if len(raw) == 0 {
		return nil
	}
	var s jsonSchema
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	out := map[string]workflow.Type{}
	for k, p := range s.Properties {
		if p == nil {
			p = &jsonSchema{}
		}
		out[k] = schemaType(p)
	}
	return out
}

// Resolver turns a credential reference into its value.
type Resolver func(ref string) (string, error)

// StartCommand returns how to start a server version: its whole environment is
// BaseEnv from the service plus the configured references, resolved.
func (c Config) StartCommand(resolve Resolver) (mcpclient.Command, error) {
	var env []string
	for _, k := range BaseEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, err := resolve(c.Env[k])
		if err != nil {
			return mcpclient.Command{}, fmt.Errorf("MCP server %s: %s: %w", c.Name, k, err)
		}
		env = append(env, k+"="+v)
	}
	dir, _ := os.UserHomeDir()
	return mcpclient.Command{Path: c.Command, Args: c.Args, Env: env, Dir: dir}, nil
}

// Op returns the runnable operation for one tool of a server version.
// Each call starts the server, checks that the tool is still exactly the
// one approved, calls it, and stops the server.
func Op(v Version, t mcpclient.Tool, resolve Resolver) ops.Op {
	spec := Spec(v, t)
	approved := t.Hash()
	return ops.Op{OpSpec: spec, Run: func(ctx context.Context, env *ops.Env, in map[string]any) (map[string]any, error) {
		if v.Removed {
			return nil, fmt.Errorf("MCP server %s was removed; add it again with `sagitta mcp-server add %s` to run this task", v.Config.Name, v.Config.Name)
		}
		cmd, err := v.Config.StartCommand(resolve)
		if err != nil {
			return nil, err
		}
		cl, err := mcpclient.Start(ctx, cmd)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", v.Config.Name, err)
		}
		defer cl.Close()
		live, err := cl.ListTools(ctx)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", v.Config.Name, err)
		}
		found := false
		for _, lt := range live {
			if lt.Name == t.Name {
				found = true
				if lt.Hash() != approved {
					return nil, fmt.Errorf("MCP server %s changed tool %q since version %d was approved; run `sagitta mcp-server refresh %s`, then review the tasks that use it", v.Config.Name, t.Name, v.Version, v.Config.Name)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("MCP server %s no longer offers tool %q; run `sagitta mcp-server refresh %s`, then review the tasks that use it", v.Config.Name, t.Name, v.Config.Name)
		}
		args := map[string]any{}
		for k, val := range in {
			if val != nil {
				args[k] = val
			}
		}
		res, err := cl.CallTool(ctx, t.Name, args)
		if err != nil {
			return nil, fmt.Errorf("MCP tool %s: %w", spec.Ref(), err)
		}
		text := res.Text()
		if res.IsError {
			if len(text) > 2000 {
				text = text[:2000] + "..."
			}
			return nil, fmt.Errorf("MCP tool %s reported an error: %s", spec.Ref(), text)
		}
		out := map[string]any{"text": text}
		var result any = text
		if len(res.StructuredContent) > 0 {
			if json.Unmarshal(res.StructuredContent, &result) != nil {
				result = text
			}
		} else if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var parsed any
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				result = parsed
			}
		}
		out["result"] = result
		if m, ok := result.(map[string]any); ok {
			for k := range spec.Outputs {
				if k == "result" || k == "text" {
					continue
				}
				if val, ok := m[k]; ok {
					out[k] = val
				}
			}
		}
		return out, nil
	}}
}

// Extend returns a copy of base with every tool of every server version.
// Tools whose catalog names collide within a server version are skipped
// and reported.
func Extend(base *ops.Registry, versions []Version, resolve Resolver) (*ops.Registry, []string) {
	r := base.Clone()
	var skipped []string
	for _, v := range versions {
		seen := map[string]bool{}
		for _, t := range v.Config.Tools {
			name := OpName(v.Config.Name, t.Name)
			if _, taken := r.Get(name, strconv.Itoa(v.Version)); seen[name] || taken {
				skipped = append(skipped, fmt.Sprintf("%s: tool %q maps to %s, which another tool already uses", v.Config.Name, t.Name, name))
				continue
			}
			seen[name] = true
			r.Register(Op(v, t, resolve))
		}
	}
	return r, skipped
}
