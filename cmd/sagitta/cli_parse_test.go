package main

import (
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/dashboard"
)

// leafCommands lists every leaf command and the canonical path kong reports.
func TestCLICommandTree(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"serve"}, "serve"},
		{[]string{"service", "install"}, "service install"},
		{[]string{"service", "uninstall"}, "service uninstall"},
		{[]string{"service", "status"}, "service status"},
		{[]string{"service", "plist"}, "service plist"},
		{[]string{"task", "review"}, "task review"},
		{[]string{"task", "create"}, "task create"},
		{[]string{"task", "edit", "t1"}, "task edit"},
		{[]string{"task", "list"}, "task list"},
		{[]string{"task", "show", "t1"}, "task show"},
		{[]string{"task", "pause", "t1"}, "task pause"},
		{[]string{"task", "resume", "t1"}, "task resume"},
		{[]string{"task", "delete", "t1"}, "task delete"},
		{[]string{"task", "run", "t1"}, "task run"},
		{[]string{"run", "list"}, "run list"},
		{[]string{"run", "show", "r1"}, "run show"},
		{[]string{"run", "cancel", "r1"}, "run cancel"},
		{[]string{"event", "emit", "t1"}, "event emit"},
		{[]string{"ops", "list"}, "ops list"},
		{[]string{"tool", "review"}, "tool review"},
		{[]string{"tool", "create"}, "tool create"},
		{[]string{"tool", "list"}, "tool list"},
		{[]string{"tool", "show", "x"}, "tool show"},
		{[]string{"draft", "create"}, "draft create"},
		{[]string{"draft", "retry-plan", "d1", "--revision", "2"}, "draft retry-plan"},
		{[]string{"draft", "brief", "d1"}, "draft brief"},
		{[]string{"draft", "submit", "d1"}, "draft submit"},
		{[]string{"draft", "show", "d1"}, "draft show"},
		{[]string{"draft", "answer", "d1"}, "draft answer"},
		{[]string{"draft", "recheck", "d1"}, "draft recheck"},
		{[]string{"draft", "require", "d1"}, "draft require"},
		{[]string{"draft", "decide", "d1"}, "draft decide"},
		{[]string{"draft", "register", "d1"}, "draft register"},
		{[]string{"draft", "test", "d1"}, "draft test"},
		{[]string{"draft", "list"}, "draft list"},
		{[]string{"provider", "add", "anthropic"}, "provider add"},
		{[]string{"provider", "set", "p1"}, "provider set"},
		{[]string{"provider", "list"}, "provider list"},
		{[]string{"provider", "remove", "p1"}, "provider remove"},
		{[]string{"provider", "discover"}, "provider discover"},
		{[]string{"provider", "inventory"}, "provider inventory"},
		{[]string{"provider", "routes"}, "provider routes"},
		{[]string{"provider", "init"}, "provider init"},
		{[]string{"provider", "check"}, "provider check"},
		{[]string{"provider", "check", "p1"}, "provider check"},
		{[]string{"provider", "use-codex", "offer.json"}, "provider use-codex"},
		{[]string{"model", "profile", "list"}, "model profile list"},
		{[]string{"model", "profile", "set", "anthropic", "claude-x"}, "model profile set"},
		{[]string{"model", "profile", "remove", "anthropic", "claude-x"}, "model profile remove"},
		{[]string{"model", "profile", "check"}, "model profile check"},
		{[]string{"model", "profile", "refresh"}, "model profile refresh"},
		{[]string{"model", "evaluate"}, "model evaluate"},
		{[]string{"source", "add", "s1"}, "source add"},
		{[]string{"source", "list"}, "source list"},
		{[]string{"source", "remove", "s1"}, "source remove"},
		{[]string{"connection", "list"}, "connection list"},
		{[]string{"connection", "set", "c1"}, "connection set"},
		{[]string{"connection", "check", "c1"}, "connection check"},
		{[]string{"connection", "remove", "c1"}, "connection remove"},
		{[]string{"cli", "list"}, "cli list"},
		{[]string{"cli", "check", "gh"}, "cli check"},
		{[]string{"mcp"}, "mcp"},
		{[]string{"mcp-server", "review", "m1"}, "mcp-server review"},
		{[]string{"mcp-server", "add", "m1"}, "mcp-server add"},
		{[]string{"mcp-server", "list"}, "mcp-server list"},
		{[]string{"mcp-server", "show", "m1"}, "mcp-server show"},
		{[]string{"mcp-server", "refresh", "m1"}, "mcp-server refresh"},
		{[]string{"mcp-server", "remove", "m1"}, "mcp-server remove"},
		{[]string{"skill", "review", "dir"}, "skill review"},
		{[]string{"skill", "add", "dir"}, "skill add"},
		{[]string{"skill", "list"}, "skill list"},
		{[]string{"skill", "show", "name"}, "skill show"},
		{[]string{"skill", "remove", "name"}, "skill remove"},
		{[]string{"install", "skills"}, "install skills"},
		{[]string{"install", "mcp"}, "install mcp"},
		{[]string{"install", "web"}, "install web"},
		{[]string{"uninstall", "web"}, "uninstall web"},
		{[]string{"web", "open"}, "web open"},
		{[]string{"version"}, "version"},
		{[]string{"update"}, "update"},
		{[]string{"update", "--check"}, "update"},
		{[]string{"update", "v1.1.0"}, "update"},
	}
	for _, tc := range cases {
		_, p, err := newCLI()
		if err != nil {
			t.Fatalf("newCLI: %v", err)
		}
		ctx, err := p.Parse(tc.args)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		if got := commandPath(ctx); got != tc.want {
			t.Errorf("%v: command %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestCLIAliasesNormalize(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"runs", "list"}, "run list"},
		{[]string{"tools", "list"}, "tool list"},
		{[]string{"drafts", "list"}, "draft list"},
		{[]string{"providers", "list"}, "provider list"},
		{[]string{"sources", "list"}, "source list"},
		{[]string{"connections", "list"}, "connection list"},
		{[]string{"clis", "list"}, "cli list"},
		{[]string{"mcp-servers", "list"}, "mcp-server list"},
		{[]string{"skills", "list"}, "skill list"},
		{[]string{"install", "skill"}, "install skills"},
	}
	for _, tc := range cases {
		_, p, err := newCLI()
		if err != nil {
			t.Fatalf("newCLI: %v", err)
		}
		ctx, err := p.Parse(tc.args)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		if got := commandPath(ctx); got != tc.want {
			t.Errorf("%v: command %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestCLIWebDefaultSubcommand(t *testing.T) {
	root, p, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	ctx, err := p.Parse([]string{"web"})
	if err != nil {
		t.Fatalf("parse web: %v", err)
	}
	if got := commandPath(ctx); got != "web open" {
		t.Fatalf("command %q, want web open", got)
	}
	if root.Web.Open.Print {
		t.Fatal("print should default to false")
	}

	root2, p2, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	ctx2, err := p2.Parse([]string{"web", "--print"})
	if err != nil {
		t.Fatalf("parse web --print: %v", err)
	}
	if got := commandPath(ctx2); got != "web open" {
		t.Fatalf("command %q, want web open", got)
	}
	if !root2.Web.Open.Print {
		t.Fatal("print should be set")
	}
}

func TestCLIUnknownCommandSuggestions(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"wev"}, []string{`did you mean "web"`}},
		{[]string{"task", "lsit"}, []string{"did you mean", `"list"`}},
	}
	for _, tc := range cases {
		_, p, err := newCLI()
		if err != nil {
			t.Fatalf("newCLI: %v", err)
		}
		_, err = p.Parse(tc.args)
		if err == nil {
			t.Errorf("%v: expected an error", tc.args)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v: error %v, want it to contain %q", tc.args, err, want)
			}
		}
	}
}

func TestCLIFlagsAfterPositionals(t *testing.T) {
	root, p, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	ctx, err := p.Parse([]string{"draft", "submit", "d1", "--revision", "3", "-f", "w.json"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := commandPath(ctx); got != "draft submit" {
		t.Fatalf("command %q", got)
	}
	sub := root.Draft.Submit
	if sub.Draft != "d1" || sub.Revision != 3 || sub.File != "w.json" {
		t.Fatalf("parsed %+v", sub)
	}

	// --json is pulled out by splitGlobals before kong sees the arguments.
	root2, p2, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	ctx2, err := p2.Parse([]string{"task", "pause", "abc"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := commandPath(ctx2); got != "task pause" {
		t.Fatalf("command %q", got)
	}
	if root2.Task.Pause.Task != "abc" {
		t.Fatalf("task %q", root2.Task.Pause.Task)
	}
}

func TestCLIShortFileFlag(t *testing.T) {
	root, p, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	if _, err := p.Parse([]string{"tool", "review", "-f", "tool.json"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := root.Tool.Review.File; got != "tool.json" {
		t.Fatalf("file %q", got)
	}
}

func TestCLIMCPServerEnv(t *testing.T) {
	root, p, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	if _, err := p.Parse([]string{"mcp-server", "add", "m1", "--env", "A=env:B", "--env", "C=keychain:D"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	env := root.MCPServer.Add.Env
	if env["A"] != "env:B" || env["C"] != "keychain:D" || len(env) != 2 {
		t.Fatalf("env %v", env)
	}

	_, p2, err := newCLI()
	if err != nil {
		t.Fatalf("newCLI: %v", err)
	}
	_, err = p2.Parse([]string{"mcp-server", "add", "m1", "--env", "bad"})
	if err == nil || !strings.Contains(err.Error(), `--env needs NAME=env:VAR or NAME=keychain:SERVICE, got "bad"`) {
		t.Fatalf("invalid env error: %v", err)
	}
}

// Flag forms that Go's flag package accepted keep working.
func TestCLIGoFlagForms(t *testing.T) {
	root, ctx, err := parseCLI([]string{"task", "run", "t1", "-wait"})
	if err != nil || commandPath(ctx) != "task run" || !root.Task.Run.Wait {
		t.Fatalf("-wait: %v %+v", err, root.Task.Run)
	}
	root, _, err = parseCLI([]string{"run", "list", "-limit", "5", "-task=t1"})
	if err != nil || root.Run.List.Limit != 5 || root.Run.List.Task != "t1" {
		t.Fatalf("-limit/-task=: %v %+v", err, root.Run.List)
	}
	root, _, err = parseCLI([]string{"task", "create", "-f=wf.json"})
	if err != nil || root.Task.Create.File != "wf.json" {
		t.Fatalf("-f=: %v %q", err, root.Task.Create.File)
	}
	root, _, err = parseCLI([]string{"draft", "answer", "d1", "-revision", "2", "--text", "-1 day is fine"})
	if err != nil || root.Draft.Answer.Revision != 2 || root.Draft.Answer.Text != "-1 day is fine" {
		t.Fatalf("dash value: %v %+v", err, root.Draft.Answer)
	}
	root, _, err = parseCLI([]string{"draft", "submit", "d1", "--summary", "- checks PRs", "--tool", "a.json", "-tool", "b.json"})
	if err != nil || root.Draft.Submit.Summary != "- checks PRs" || len(root.Draft.Submit.Tool) != 2 {
		t.Fatalf("summary/tool: %v %+v", err, root.Draft.Submit)
	}
	root, _, err = parseCLI([]string{"run", "list", "--limit", "-1"})
	if err != nil || root.Run.List.Limit != -1 {
		t.Fatalf("negative: %v %+v", err, root.Run.List)
	}
	// A bool takes no separate value; the next word stays positional.
	root, _, err = parseCLI([]string{"draft", "decide", "d1", "--decline", "--revision", "3"})
	if err != nil || !root.Draft.Decide.Decline || root.Draft.Decide.Revision != 3 {
		t.Fatalf("bool: %v %+v", err, root.Draft.Decide)
	}
	// Flags of a default subcommand and of a parent command.
	root, ctx, err = parseCLI([]string{"web", "-print"})
	if err != nil || commandPath(ctx) != "web open" || !root.Web.Open.Print {
		t.Fatalf("web -print: %v", err)
	}
	root, _, err = parseCLI([]string{"service", "plist", "-label", "x"})
	if err != nil || root.Service.Label != "x" {
		t.Fatalf("service -label: %v %q", err, root.Service.Label)
	}
	// Unknown flags are still rejected.
	if _, _, err := parseCLI([]string{"task", "list", "-nope"}); err == nil || !strings.Contains(err.Error(), "--nope") {
		t.Fatalf("unknown flag: %v", err)
	}
}

func TestCLIMCPServerCommandPassthrough(t *testing.T) {
	cases := []struct {
		args    []string
		name    string
		command []string
	}{
		{[]string{"mcp-server", "add", "tr", "--env", "A=env:B", "--", "/bin/tr", "--stdio", "-x"}, "tr", []string{"/bin/tr", "--stdio", "-x"}},
		{[]string{"mcp-servers", "review", "tr", "--", "tr-mcp", "--", "--json"}, "tr", []string{"tr-mcp", "--", "--json"}},
	}
	for _, tc := range cases {
		root, ctx, err := parseCLI(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		sub := strings.TrimPrefix(commandPath(ctx), "mcp-server ")
		name := root.MCPServer.Add.Name
		if sub == "review" {
			name = root.MCPServer.Review.Name
		}
		if name != tc.name || strings.Join(root.MCPServer.command, " ") != strings.Join(tc.command, " ") {
			t.Errorf("%v: name %q command %q", tc.args, name, root.MCPServer.command)
		}
	}
	// "--" right after the subcommand still hands over the command, and
	// kong reports the missing name.
	if _, _, err := parseCLI([]string{"mcp-server", "add", "--", "/bin/tr"}); err == nil {
		t.Fatal("missing name accepted")
	}
	// Other commands keep "--" for kong.
	root, _, err := parseCLI([]string{"mcp-server", "show", "tr"})
	if err != nil || root.MCPServer.command != nil {
		t.Fatalf("show: %v %q", err, root.MCPServer.command)
	}
}

func TestCLIWebListen(t *testing.T) {
	root, _, err := parseCLI([]string{"serve"})
	if err != nil || root.Serve.WebListen != dashboard.Address {
		t.Fatalf("serve default: %v %q", err, root.Serve.WebListen)
	}
	root, _, err = parseCLI([]string{"serve", "--web-listen", "127.0.0.1:5000"})
	if err != nil || root.Serve.WebListen != "127.0.0.1:5000" {
		t.Fatalf("serve: %v %q", err, root.Serve.WebListen)
	}
	root, _, err = parseCLI([]string{"serve", "--log-file", "/h/logs/service.log"})
	if err != nil || root.Serve.LogFile != "/h/logs/service.log" {
		t.Fatalf("serve --log-file: %v %q", err, root.Serve.LogFile)
	}
	root, _, err = parseCLI([]string{"service", "plist", "-web-listen=127.0.0.1:5001"})
	if err != nil || root.Service.WebListen != "127.0.0.1:5001" || root.Service.Model != "config" {
		t.Fatalf("service: %v %+v", err, root.Service)
	}
}
