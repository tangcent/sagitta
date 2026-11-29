package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/alecthomas/kong"
	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
)

// envFlag collects repeated NAME=REF values. Kong decodes each occurrence
// through Decode, which keeps the original validation message.
type envFlag map[string]string

func (e *envFlag) Decode(ctx *kong.DecodeContext) error {
	var v string
	if err := ctx.Scan.PopValueInto("value", &v); err != nil {
		return err
	}
	if *e == nil {
		*e = envFlag{}
	}
	return e.Set(v)
}

func (e envFlag) Set(v string) error {
	k, ref, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("--env needs NAME=env:VAR or NAME=keychain:SERVICE, got %q", v)
	}
	e[k] = ref
	return nil
}

type mcpServerCmd struct {
	Review  mcpServerReviewCmd  `cmd:"" help:"check an MCP server without registering it"`
	Add     mcpServerAddCmd     `cmd:"" help:"register an MCP server whose tools workflows can call"`
	List    mcpServerListCmd    `cmd:"" help:"list MCP servers"`
	Show    mcpServerShowCmd    `cmd:"" help:"show an MCP server"`
	Refresh mcpServerRefreshCmd `cmd:"" help:"refresh an MCP server's tools"`
	Remove  mcpServerRemoveCmd  `cmd:"" help:"remove an MCP server"`

	// command is the server's own command line, after "--". main fills it in
	// before parsing so kong never sees those arguments.
	command []string
}

type mcpServerReviewCmd struct {
	Name string  `arg:"" help:"server name"`
	Env  envFlag `help:"a variable for the server, as NAME=env:VAR or NAME=keychain:SERVICE (repeatable); the server gets no other environment except PATH, HOME, USER, LOGNAME, LANG and TMPDIR"`
}

type mcpServerAddCmd struct {
	Name string  `arg:"" help:"server name"`
	Env  envFlag `help:"a variable for the server, as NAME=env:VAR or NAME=keychain:SERVICE (repeatable); the server gets no other environment except PATH, HOME, USER, LOGNAME, LANG and TMPDIR"`
}

type mcpServerListCmd struct{}

type mcpServerShowCmd struct {
	Name string `arg:"" help:"server name"`
}

type mcpServerRefreshCmd struct {
	Name string `arg:"" help:"server name"`
}

type mcpServerRemoveCmd struct {
	Name string `arg:"" help:"server name"`
}

func runMCPServer(g globals, c *mcpServerCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "mcp-server ")
	cl := client.New(g.socket())
	if sub == "list" {
		var ss []core.MCPServerView
		raw, err := cl.Do("GET", "/v1/mcp-servers", nil, nil, &ss)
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
	var name string
	var env envFlag
	switch sub {
	case "review":
		name, env = c.Review.Name, c.Review.Env
	case "add":
		name, env = c.Add.Name, c.Add.Env
	case "show":
		name = c.Show.Name
	case "refresh":
		name = c.Refresh.Name
	case "remove":
		name = c.Remove.Name
	}
	var v core.MCPServerView
	var raw json.RawMessage
	var err error
	switch sub {
	case "review", "add":
		if len(c.command) == 0 {
			return errors.New("give the server's command after --, for example: sagitta mcp-server add tracker -- /usr/local/bin/tracker-mcp --stdio")
		}
		// Resolve the command with the caller's PATH: the service, often
		// started by launchd, has a minimal one.
		path := c.command[0]
		if !filepath.IsAbs(path) {
			found, lerr := exec.LookPath(path)
			if lerr != nil {
				return fmt.Errorf("command %q not found: %v", path, lerr)
			}
			if path, lerr = filepath.Abs(found); lerr != nil {
				return lerr
			}
		}
		cfg := core.MCPServerConfig{Name: name, Command: path, Args: c.command[1:], Env: env}
		if sub == "review" {
			raw, err = cl.Do("POST", "/v1/mcp-servers/review", nil, cfg, &v)
		} else {
			raw, err = cl.Do("PUT", "/v1/mcp-servers/"+url.PathEscape(name), nil, cfg, &v)
		}
	case "show":
		raw, err = cl.Do("GET", "/v1/mcp-servers/"+url.PathEscape(name), nil, nil, &v)
	case "refresh":
		raw, err = cl.Do("POST", "/v1/mcp-servers/"+url.PathEscape(name)+"/refresh", nil, nil, &v)
	case "remove":
		raw, err = cl.Do("DELETE", "/v1/mcp-servers/"+url.PathEscape(name), nil, nil, nil)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Removed MCP server %s. Tasks that use its tools fail with the reason until you add it again.\n", name)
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
