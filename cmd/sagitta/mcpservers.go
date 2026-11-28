package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
)

type envFlag map[string]string

func (e envFlag) String() string { return "" }
func (e envFlag) Set(v string) error {
	k, ref, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("--env needs NAME=env:VAR or NAME=keychain:SERVICE, got %q", v)
	}
	e[k] = ref
	return nil
}

func mcpServerCmd(g globals, args []string) error {
	const usageLine = "usage: sagitta mcp-server review|add <name> [--env NAME=env:VAR|keychain:SERVICE ...] -- <command> [args...] | list | show|refresh|remove <name>"
	if len(args) == 0 {
		return errors.New(usageLine)
	}
	c := client.New(g.socket())
	sub := args[0]
	// Everything after "--" is the server's command line, never flags.
	rest, command := args[1:], []string(nil)
	for i, a := range rest {
		if a == "--" {
			rest, command = rest[:i], rest[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("mcp-server "+sub, flag.ContinueOnError)
	env := envFlag{}
	fs.Var(env, "env", "a variable for the server, as NAME=env:VAR or NAME=keychain:SERVICE (repeatable); the server gets no other environment except PATH, HOME, USER, LOGNAME, LANG and TMPDIR")
	pos, err := parseFlags(fs, rest)
	if err != nil {
		return err
	}
	if sub == "list" {
		var ss []core.MCPServerView
		raw, err := c.Do("GET", "/v1/mcp-servers", nil, nil, &ss)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(ss) == 0 {
				fmt.Fprintln(w, "No MCP servers registered. Add one with `sagitta mcp-server add <name> -- <command> [args...]`.")
				return
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tVERSION\tTOOLS\tSTATUS\tCOMMAND")
			for _, s := range ss {
				st := "active"
				if s.Removed {
					st = "removed"
				}
				fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\n", s.Name, s.Version, len(s.Tools), st, s.Command)
			}
			tw.Flush()
		})
	}
	if len(pos) != 1 {
		return errors.New(usageLine)
	}
	name := url.PathEscape(pos[0])
	var v core.MCPServerView
	var raw json.RawMessage
	switch sub {
	case "review", "add":
		if len(command) == 0 {
			return errors.New("give the server's command after --, for example: sagitta mcp-server add tracker -- /usr/local/bin/tracker-mcp --stdio")
		}
		// Resolve the command with the caller's PATH: the service, often
		// started by launchd, has a minimal one.
		path := command[0]
		if !filepath.IsAbs(path) {
			found, lerr := exec.LookPath(path)
			if lerr != nil {
				return fmt.Errorf("command %q not found: %v", path, lerr)
			}
			if path, lerr = filepath.Abs(found); lerr != nil {
				return lerr
			}
		}
		cfg := core.MCPServerConfig{Name: pos[0], Command: path, Args: command[1:], Env: env}
		if sub == "review" {
			raw, err = c.Do("POST", "/v1/mcp-servers/review", nil, cfg, &v)
		} else {
			raw, err = c.Do("PUT", "/v1/mcp-servers/"+name, nil, cfg, &v)
		}
	case "show":
		raw, err = c.Do("GET", "/v1/mcp-servers/"+name, nil, nil, &v)
	case "refresh":
		raw, err = c.Do("POST", "/v1/mcp-servers/"+name+"/refresh", nil, nil, &v)
	case "remove":
		raw, err = c.Do("DELETE", "/v1/mcp-servers/"+name, nil, nil, nil)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Removed MCP server %s. Tasks that use its tools fail with the reason until you add it again.\n", pos[0])
		})
	default:
		return fmt.Errorf("unknown mcp-server command %q", sub)
	}
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printMCPServer(w, sub, v) })
}

func printMCPServer(w io.Writer, sub string, v core.MCPServerView) {
	switch {
	case sub == "review":
		fmt.Fprintf(w, "MCP server %s would be version %d. Nothing is registered yet.\n", v.Name, v.Version)
	case (sub == "add" || sub == "refresh") && !v.Created:
		fmt.Fprintf(w, "MCP server %s is unchanged at version %d.\n", v.Name, v.Version)
	case sub == "add" || sub == "refresh":
		fmt.Fprintf(w, "Registered MCP server %s version %d. Tasks keep the version they were approved with.\n", v.Name, v.Version)
	default:
		fmt.Fprintf(w, "MCP server %s version %d", v.Name, v.Version)
		if v.Removed {
			fmt.Fprint(w, " (removed)")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  command: %s\n", v.Command)
	fmt.Fprintln(w, "  runs as you, outside the code sandbox, each time a task calls one of its tools")
	for k, ref := range v.Env {
		fmt.Fprintf(w, "  env %s from %s\n", k, ref)
	}
	fmt.Fprintln(w, "  tools:")
	for _, t := range v.Tools {
		claim := "changes things (server's claim"
		if t.MCP.ReadOnlyHint {
			claim = "read-only (server's claim"
		} else if t.MCP.DestructiveHint {
			claim = "may be destructive (server's claim"
		}
		fmt.Fprintf(w, "    - %s@%s  effect: %s  %s)\n", t.Name, t.Version, t.Effect, claim)
		if t.Description != "" {
			fmt.Fprintf(w, "      %s\n", t.Description)
		}
	}
}
