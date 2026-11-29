// Command sagitta is the Sagitta CLI and background service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/dashboard"
	"github.com/tangcent/sagitta/internal/launchd"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/webhook"
	"github.com/tangcent/sagitta/internal/workflow"
)

const usage = `Sagitta: local workflows that run on a schedule.

Usage:
  sagitta serve [--tick 1s] [--model config|fake] [--extra-ca ca.pem] [--web-listen 127.0.0.1:PORT]
                                                   run the service in the foreground
  sagitta serve --github-webhook-repo owner/name --github-webhook-listen 127.0.0.1:47660
                                                   enable the GitHub PR webhook bridge
  sagitta service install|uninstall|status|plist [--label L] [--web-listen 127.0.0.1:PORT]
                                                   manage the per-user launch agent (macOS)

  sagitta draft create "<what the task should do>" [--task <task>] [--planner agent|service]
                                                   start a task (or a change to one) from plain words
  sagitta draft brief <draft>                     what your agent session needs to plan the draft
  sagitta draft submit <draft> --revision N -f workflow.json --summary "..." [--tool tool.json ...]
                                                   submit the workflow your agent session planned,
                                                   with any reusable tools it proposes
  sagitta draft show <draft>
  sagitta draft test <draft> [--allow-writes --revision N]
  sagitta draft answer <draft> --revision N --text "..."   answer a question or ask for a change
  sagitta draft require <draft> --revision N --capability=<name> --reason="..."
                                                   ask for a capability that is not installed
  sagitta draft decide <draft> --revision N (--choose <name> | --decline)
                                                   choose what to install, or decline
  sagitta draft recheck <draft> --revision N      check again the sign-in or install a draft is waiting for
  sagitta draft register <draft> --revision N     approve and register the reviewed workflow
  sagitta draft list

  sagitta provider add <type> [--name N] [--key TOKEN] [--key-ref env:NAME|keychain:SERVICE]
                       [--model M] [--effort E] [--base-url URL] [--planner] [--runtime]
                       [--cli-path PATH]          prompts for token and model when interactive
  sagitta provider set <name> [--type anthropic|deepseek|codex] [--model M] [--effort E]
                       [--key TOKEN] [--key-ref env:NAME|keychain:SERVICE] [--base-url URL]
                       [--planner] [--runtime] [--cli-path PATH]
  sagitta provider list|remove <name>
  sagitta provider discover                      check local agent sign-in from the service
  sagitta provider inventory                     query available models for each account
  sagitta provider routes [--file routes.json]     inspect or set planner and runtime model order
  sagitta provider init [--apply]                 discover models and propose or save both routes
  sagitta provider check [name]                   check runtime provider setup and see any available offer
  sagitta source add <name> --fixture file.json [--description "..."]
  sagitta source list|remove <name>
  sagitta connection set <name> --key-ref env:NAME|keychain:SERVICE [--host H]
                                                   sign in to an integration (github) by credential reference
  sagitta connection list|check|remove <name>
  sagitta cli list                                show the command-line programs workflows can run (gh) and their sign-in
  sagitta cli check <name>                        check one from the service, where runs use it

  sagitta mcp-server review|add <name> [--env NAME=env:VAR|keychain:SERVICE ...] -- <command> [args...]
                                                   register an MCP server whose tools workflows can call
  sagitta mcp-server list
  sagitta mcp-server show|refresh|remove <name>

  sagitta skill list [--available]                show stored skills, or the skills installed for your agents
  sagitta skill review|add <folder> [--name N]    store a copy of an installed skill for workflows to use
  sagitta skill show <name>[@version] [--file P]  show a stored version, or print one of its files
  sagitta skill remove <name>

  sagitta mcp                                     serve the Sagitta MCP server on stdio, for agent clients
  sagitta install skills [--dir DIR] [--print]    install the Sagitta skill for agent clients
  sagitta install mcp                             show how to add the MCP server to agent clients
  sagitta install web [--print]                   turn on the local dashboard and open it
  sagitta web open [--print]                      open a fresh dashboard sign-in link
  sagitta uninstall web                          turn off the dashboard and revoke browser sessions

  sagitta tool review|create -f tool.json         check, or publish and approve, a reusable tool version
  sagitta tool list
  sagitta tool show <name[@version]>

  sagitta task review -f workflow.json            validate and show what a workflow does
  sagitta task create -f workflow.json            register (and approve) a workflow
  sagitta task edit <task> -f workflow.json       replace a task's workflow
  sagitta task list [--deleted]
  sagitta task show <task>
  sagitta task pause|resume|delete <task>
  sagitta task run <task> [--wait]                run now

  sagitta run list [--task <task>] [--limit N]    execution history
  sagitta run show <run>
  sagitta run cancel <run>
  sagitta event emit <task> --source NAME --id ID [-f payload.json]
                                                   deliver a local listener event

  sagitta ops list                                registered operations

Global flags:
  --home DIR   data directory (default $SAGITTA_HOME or the platform data dir)
  --json       print structured JSON instead of text

<task> is a task ID or name.
`

type globals struct {
	home string
	json bool
}

func (g globals) socket() string {
	if s := os.Getenv("SAGITTA_SOCKET"); s != "" {
		return s
	}
	return filepath.Join(g.home, "sagitta.sock")
}

func defaultHome() string {
	if h := os.Getenv("SAGITTA_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "Sagitta")
	}
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "sagitta")
	}
	return filepath.Join(home, ".local", "share", "sagitta")
}

// splitGlobals pulls --home and --json out of args wherever they appear
// before "--". Arguments after "--" (such as an MCP server's own command
// line) are passed on untouched.
func splitGlobals(args []string) (globals, []string, error) {
	g := globals{home: defaultHome()}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		switch {
		case a == "--json" || a == "-json":
			g.json = true
		case a == "--home" || a == "-home":
			if i+1 >= len(args) {
				return g, nil, errors.New("--home needs a directory")
			}
			g.home = args[i+1]
			i++
		case strings.HasPrefix(a, "--home="):
			g.home = strings.TrimPrefix(a, "--home=")
		default:
			rest = append(rest, a)
		}
	}
	abs, err := filepath.Abs(g.home)
	if err != nil {
		return g, nil, err
	}
	g.home = abs
	return g, rest, nil
}

func main() {
	// A code step's worker: started by the service under the sandbox, it
	// talks only over stdin and stdout.
	if coderun.IsWorker() {
		if err := coderun.Worker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "sagitta code worker:", err)
			os.Exit(1)
		}
		return
	}
	g, args, err := splitGlobals(os.Args[1:])
	if err != nil {
		fatal(g, err)
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		err = serve(g, rest)
	case "service":
		err = serviceCmd(g, rest)
	case "task":
		err = taskCmd(g, rest)
	case "run", "runs":
		err = runCmd(g, rest)
	case "event":
		err = eventCmd(g, rest)
	case "ops":
		err = opsCmd(g, rest)
	case "tool", "tools":
		err = toolCmd(g, rest)
	case "draft", "drafts":
		err = draftCmd(g, rest)
	case "provider", "providers":
		err = providerCmd(g, rest)
	case "source", "sources":
		err = sourceCmd(g, rest)
	case "connection", "connections":
		err = connectionCmd(g, rest)
	case "cli", "clis":
		err = cliCmd(g, rest)
	case "mcp":
		err = mcpCmd(g, rest)
	case "mcp-server", "mcp-servers":
		err = mcpServerCmd(g, rest)
	case "skill", "skills":
		err = skillCmd(g, rest)
	case "install":
		err = installCmd(g, rest)
	case "uninstall":
		err = uninstallWeb(g, rest)
	case "web":
		err = webCmd(g, rest)
	default:
		err = fmt.Errorf("unknown command %q; run `sagitta help`", cmd)
	}
	if err != nil {
		fatal(g, err)
	}
	providerHint(g, cmd, rest)
}

func fatal(g globals, err error) {
	if g.json {
		var ce *core.Error
		body := service.ErrorBody{Error: core.Error{Code: "error", Message: err.Error()}}
		if errors.As(err, &ce) {
			body.Error = *ce
		}
		_ = json.NewEncoder(os.Stdout).Encode(body)
	} else {
		fmt.Fprintln(os.Stderr, "sagitta:", err)
	}
	os.Exit(1)
}

// ---- service ----

func serve(g globals, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	tick := fs.Duration("tick", time.Second, "scheduler interval")
	modelName := fs.String("model", "config", "default runtime model provider: config (from `sagitta provider`) or fake")
	grace := fs.Duration("grace", time.Minute, "how late a trigger can be handled and still count as on time")
	extraCA := fs.String("extra-ca", "", "PEM file of extra certificate authorities to trust for integrations, such as a GitHub Enterprise server's private CA")
	githubRepository := fs.String("github-webhook-repo", "", "repository whose new PRs the webhook bridge accepts")
	githubListen := fs.String("github-webhook-listen", "127.0.0.1:47660", "loopback address for the GitHub webhook bridge")
	webListen := fs.String("web-listen", dashboard.Address, "loopback address for the web dashboard")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := loopbackAddress("tcp4", *webListen); err != nil {
		return fmt.Errorf("--web-listen: %w", err)
	}
	if err := os.MkdirAll(g.home, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(g.home, 0o700); err != nil {
		return err
	}
	logger := log.New(os.Stderr, "sagitta: ", log.LstdFlags)

	var provider model.Provider
	switch *modelName {
	case "config":
	case "fake":
		provider = &model.Fake{Usage: model.Usage{InputTokens: 100, OutputTokens: 20, Known: true}}
	default:
		return fmt.Errorf("unknown model provider %q (supported: config, fake)", *modelName)
	}

	st, err := store.Open(filepath.Join(g.home, "sagitta.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	var code coderun.Config
	if *extraCA != "" {
		if code.HTTPClient, err = httpClientWithCA(*extraCA); err != nil {
			return err
		}
	}
	cfg := core.Config{Store: st, Ops: ops.Builtin(), Provider: provider, Grace: *grace, Logf: logger.Printf, TimeZone: localZone(), Code: code,
		Catalog: catalog.Curated(filepath.Join(g.home, "tools"))}
	var bridge *webhook.GitHub
	var bridgeListener net.Listener
	if *githubRepository != "" {
		if err := loopbackAddress("tcp", *githubListen); err != nil {
			return fmt.Errorf("--github-webhook-listen: %w", err)
		}
		const secretEnv = "SAGITTA_GITHUB_WEBHOOK_SECRET"
		secret := os.Getenv(secretEnv)
		// Keep the webhook credential out of subprocess environments.
		if err := os.Unsetenv(secretEnv); err != nil {
			return err
		}
		bridge, err = webhook.NewGitHub(*githubRepository, secret)
		if err != nil {
			return err
		}
		bridgeListener, err = net.Listen("tcp", *githubListen)
		if err != nil {
			return err
		}
		defer bridgeListener.Close()
		cfg.EventSources = append(cfg.EventSources, bridge.Source())
	}
	c := core.New(cfg)
	if _, err := c.Recover(); err != nil {
		return err
	}
	l, err := service.Listen(g.socket())
	if err != nil {
		return err
	}
	web := dashboard.New(c, g.home, *webListen)
	defer web.Close()
	if err := web.Restore(); err != nil {
		logger.Printf("web dashboard unavailable: %v", err)
	}
	srv := &http.Server{Handler: web.LocalControl(service.Handler(c)), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var webhookServer *http.Server
	if bridge != nil {
		webhookServer = &http.Server{Handler: bridge.Handler(c.DeliverSourceEvent),
			ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
		defer webhookServer.Close()
		go func() {
			if err := webhookServer.Serve(bridgeListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Printf("GitHub webhook bridge stopped: %v", err)
				stop()
			}
		}()
		logger.Printf("GitHub webhook bridge listening on %s", bridgeListener.Addr())
	}
	go c.RunScheduler(ctx, *tick)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if webhookServer != nil {
			_ = webhookServer.Shutdown(sctx)
		}
		_ = srv.Shutdown(sctx)
	}()
	logger.Printf("service listening on %s (data %s, model provider %s)", g.socket(), g.home, *modelName)
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.Shutdown(sctx)
	_ = os.Remove(g.socket())
	logger.Printf("service stopped")
	return nil
}

func serviceCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta service install|uninstall|status|plist")
	}
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	label := fs.String("label", launchd.DefaultLabel, "launch agent label")
	modelName := fs.String("model", "config", "default runtime model provider for the service")
	webListen := fs.String("web-listen", dashboard.Address, "loopback address for the web dashboard")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	extra, err := serviceArgs(*modelName, *webListen)
	if err != nil {
		return err
	}
	a := launchd.Agent{Label: *label, Executable: exe, Home: g.home, ExtraArgs: extra}
	switch args[0] {
	case "plist":
		fmt.Print(a.Plist())
		return nil
	case "install":
		if runtime.GOOS != "darwin" {
			return errors.New("launch agents are macOS only; run `sagitta serve` under your service manager")
		}
		path, err := a.Install()
		if err != nil {
			return err
		}
		// launchd starts the service without the calling shell's socket override.
		socket := filepath.Join(a.Home, "sagitta.sock")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := waitForService(ctx, socket); err != nil {
			return fmt.Errorf("launch agent %s did not become ready on %s: %w (see %s)", a.Label, socket, err, filepath.Join(a.Home, "logs", "service.log"))
		}
		return emit(g, map[string]any{"installed": true, "label": a.Label, "plist": path, "socket": socket},
			fmt.Sprintf("Installed launch agent %s (%s).\nThe service runs at login and restarts if it stops. Socket: %s\n", a.Label, path, socket))
	case "uninstall":
		path, err := a.Uninstall()
		if err != nil {
			return err
		}
		return emit(g, map[string]any{"installed": false, "label": a.Label, "plist": path},
			fmt.Sprintf("Removed launch agent %s.\n", a.Label))
	case "status":
		loaded := runtime.GOOS == "darwin" && a.Loaded()
		var health map[string]string
		_, herr := client.New(g.socket()).Do("GET", "/v1/health", nil, nil, &health)
		st := map[string]any{"launch_agent_loaded": loaded, "label": a.Label, "socket": g.socket(), "responding": herr == nil}
		text := fmt.Sprintf("launch agent %s: %v\nservice responding on %s: %v\n", a.Label, yesNo(loaded), g.socket(), yesNo(herr == nil))
		return emit(g, st, text)
	}
	return fmt.Errorf("unknown service command %q", args[0])
}

// serviceArgs returns the serve flags the launch agent passes on, leaving out
// the ones that match serve's defaults.
func serviceArgs(modelName, webListen string) ([]string, error) {
	var args []string
	if modelName != "config" {
		args = append(args, "--model", modelName)
	}
	if webListen != dashboard.Address {
		if err := loopbackAddress("tcp4", webListen); err != nil {
			return nil, fmt.Errorf("--web-listen: %w", err)
		}
		args = append(args, "--web-listen", webListen)
	}
	return args, nil
}

// loopbackAddress checks that addr is a loopback IP address with a fixed
// port, which keeps a listener reachable only from this machine. For "tcp4"
// the address must also be IPv4, matching what the listener can bind.
func loopbackAddress(network, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not a host:port address", addr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() || (network == "tcp4" && ip.To4() == nil) {
		if network == "tcp4" {
			return fmt.Errorf("%q must use an IPv4 loopback address, such as 127.0.0.1:47659", addr)
		}
		return fmt.Errorf("%q must use a loopback IP address, such as 127.0.0.1:47660", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("%q needs a port from 1 to 65535", addr)
	}
	return nil
}

func waitForService(ctx context.Context, socket string) error {
	c := client.New(socket)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var health map[string]string
		if _, err := c.DoContext(ctx, "GET", "/v1/health", nil, nil, &health); err == nil && health["status"] == "ok" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func emit(g globals, v any, text string) error {
	if g.json {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	fmt.Print(text)
	return nil
}

// ---- tasks ----

func readDefinition(path string) (workflow.Definition, error) {
	var d workflow.Definition
	var r io.Reader = os.Stdin
	if path == "" {
		return d, errors.New("-f workflow.json is required (use -f - for stdin)")
	}
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return d, err
		}
		defer f.Close()
		r = f
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

// parseFlags parses flags that may appear before or after positionals.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func taskCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta task review|create|edit|list|show|pause|resume|delete|run")
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("task "+sub, flag.ContinueOnError)
	file := fs.String("f", "", "workflow definition file (- for stdin)")
	wait := fs.Bool("wait", false, "wait for the run to finish")
	deleted := fs.Bool("deleted", false, "include deleted tasks")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	needRef := func() (string, error) {
		if len(pos) != 1 {
			return "", fmt.Errorf("usage: sagitta task %s <task>", sub)
		}
		return url.PathEscape(pos[0]), nil
	}

	switch sub {
	case "review":
		def, err := readDefinition(*file)
		if err != nil {
			return err
		}
		var out struct {
			Review workflow.Review `json:"review"`
		}
		raw, err := c.Do("POST", "/v1/review", nil, service.DefinitionRequest{Definition: def}, &out)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) { printReview(w, out.Review) })
	case "create", "edit":
		def, err := readDefinition(*file)
		if err != nil {
			return err
		}
		var res core.RegisterResult
		var raw json.RawMessage
		if sub == "create" {
			prepareWorkflowModels(g, c, &def)
			raw, err = c.Do("POST", "/v1/tasks", nil, service.DefinitionRequest{Definition: def}, &res)
		} else {
			ref, rerr := needRef()
			if rerr != nil {
				return rerr
			}
			prepareWorkflowModels(g, c, &def)
			raw, err = c.Do("PUT", "/v1/tasks/"+ref, nil, service.DefinitionRequest{Definition: def}, &res)
		}
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			switch res.Change {
			case "created":
				fmt.Fprintf(w, "Registered task %s (%s), version 1, approved.\n\n", res.Task.Name, res.Task.ID)
			case "new_version":
				fmt.Fprintf(w, "Task %s now runs version %d (approved). Runs in progress keep their version.\n\n", res.Task.ID, res.Task.CurrentVersion)
			case "schedule_only":
				fmt.Fprintf(w, "Task %s: schedule/name updated; version %d and its approval are unchanged.\n\n", res.Task.ID, res.Task.CurrentVersion)
			}
			printReview(w, res.Review)
			fmt.Fprintf(w, "\nNext scheduled time: %s\n", fmtNext(res.Task.Task))
		})
	case "list":
		q := url.Values{}
		if *deleted {
			q.Set("deleted", "1")
		}
		var ts []store.Task
		raw, err := c.Do("GET", "/v1/tasks", q, nil, &ts)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(ts) == 0 {
				fmt.Fprintln(w, "No tasks.")
				return
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tVERSION\tTRIGGER\tNEXT SCHEDULED TIME")
			for _, t := range ts {
				fmt.Fprintf(tw, "%s\t%s\t%s\tv%d\t%s\t%s\n", t.ID, t.Name, t.Status, t.CurrentVersion, shortTrigger(t.Trigger), fmtNext(t))
			}
			tw.Flush()
		})
	case "show":
		ref, err := needRef()
		if err != nil {
			return err
		}
		var v core.TaskView
		raw, err := c.Do("GET", "/v1/tasks/"+ref, nil, nil, &v)
		if err != nil {
			return err
		}
		var runs []store.Run
		_, _ = c.Do("GET", "/v1/runs", url.Values{"task": {v.ID}, "limit": {"5"}}, nil, &runs)
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Task %s (%s)\n", v.Name, v.ID)
			fmt.Fprintf(w, "  status:    %s\n", v.Status)
			fmt.Fprintf(w, "  version:   v%d, approved %s, content %s\n", v.CurrentVersion, v.ApprovedAt.Local().Format(time.RFC3339), v.ContentHash[:12])
			fmt.Fprintf(w, "  trigger:   %s\n", workflow.DescribeTrigger(v.Trigger))
			fmt.Fprintf(w, "  next scheduled time: %s\n", fmtNext(v.Task))
			if len(v.Active) > 0 {
				fmt.Fprintf(w, "  active:    %s\n", strings.Join(v.Active, ", "))
			}
			fmt.Fprintln(w, "  steps:")
			for i, s := range v.Definition.Steps {
				uses := s.Op
				if s.Model != nil {
					uses = "model step"
				}
				when := ""
				if s.When != nil {
					when = fmt.Sprintf("  (when %s is %s)", s.When.Ref, s.When.Is)
				}
				fmt.Fprintf(w, "    %d. %-14s %s%s\n", i+1, s.ID, uses, when)
			}
			if len(runs) > 0 {
				fmt.Fprintln(w, "  recent runs:")
				printRuns(w, runs, "    ")
			}
		})
	case "pause", "resume", "delete":
		ref, err := needRef()
		if err != nil {
			return err
		}
		method, path := "POST", "/v1/tasks/"+ref+"/"+sub
		if sub == "delete" {
			method, path = "DELETE", "/v1/tasks/"+ref
		}
		if sub == "resume" {
			prepareSavedTask(g, c, ref)
		}
		var t store.Task
		raw, err := c.Do(method, path, nil, nil, &t)
		if err != nil {
			return err
		}
		msg := map[string]string{
			"pause":  "Paused %s. Its trigger is off; the workflow, state and history are kept.\n",
			"resume": "Resumed %s. Next scheduled time: %s\n",
			"delete": "Deleted %s. Its trigger is removed; past runs stay in `sagitta run list --task %[1]s`.\n",
		}[sub]
		return emitRaw(g, raw, func(w io.Writer) {
			if sub == "resume" {
				fmt.Fprintf(w, msg, t.ID, fmtNext(t))
			} else {
				fmt.Fprintf(w, msg, t.ID)
			}
		})
	case "run":
		ref, err := needRef()
		if err != nil {
			return err
		}
		prepareSavedTask(g, c, ref)
		q := url.Values{}
		if *wait {
			q.Set("wait", "1")
		}
		var r store.Run
		raw, err := c.Do("POST", "/v1/tasks/"+ref+"/run", q, nil, &r)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if *wait {
				printRun(w, r)
				return
			}
			if r.Status == "skipped" {
				fmt.Fprintf(w, "Run %s skipped: %s\n", r.ID, r.Reason)
				return
			}
			fmt.Fprintf(w, "Started run %s. Follow it with `sagitta run show %s`.\n", r.ID, r.ID)
		})
	}
	return fmt.Errorf("unknown task command %q", sub)
}

func eventCmd(g globals, args []string) error {
	const usage = "usage: sagitta event emit <task> --source NAME --id ID [-f payload.json]"
	if len(args) == 0 || args[0] != "emit" {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("event emit", flag.ContinueOnError)
	source := fs.String("source", "", "the task's listener source name")
	id := fs.String("id", "", "the producer's stable event ID")
	file := fs.String("f", "", "an optional JSON payload object (- for stdin)")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 || *source == "" || *id == "" {
		return errors.New(usage)
	}
	req := service.EventRequest{Source: *source, Item: workflow.EventItem{ID: *id}}
	if *file != "" {
		var input io.Reader = os.Stdin
		if *file != "-" {
			f, err := os.Open(*file)
			if err != nil {
				return err
			}
			defer f.Close()
			input = f
		}
		const maxPayload = 1 << 20
		b, err := io.ReadAll(io.LimitReader(input, maxPayload+1))
		if err != nil {
			return err
		}
		if len(b) > maxPayload || json.Unmarshal(b, &req.Item.Payload) != nil || req.Item.Payload == nil {
			return errors.New("payload must be a JSON object within 1 MiB")
		}
	}
	var receipt core.EventReceipt
	raw, err := client.New(g.socket()).Do("POST", "/v1/tasks/"+url.PathEscape(pos[0])+"/events", nil, req, &receipt)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		switch {
		case receipt.Run != nil:
			fmt.Fprintf(w, "Accepted event %s, run %s.\n", *id, receipt.Run.ID)
		case receipt.Status == "queued":
			fmt.Fprintf(w, "Queued event %s; it runs after the active run finishes.\n", *id)
		default:
			fmt.Fprintf(w, "Event %s was already received.\n", *id)
		}
	})
}

// ---- runs ----

func runCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta run list|show|cancel")
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("run "+sub, flag.ContinueOnError)
	task := fs.String("task", "", "only runs of this task (ID or name)")
	limit := fs.Int("limit", 20, "maximum runs to list")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		q := url.Values{"limit": {fmt.Sprint(*limit)}}
		if *task != "" {
			q.Set("task", *task)
		}
		var runs []store.Run
		raw, err := c.Do("GET", "/v1/runs", q, nil, &runs)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(runs) == 0 {
				fmt.Fprintln(w, "No runs.")
				return
			}
			printRuns(w, runs, "")
		})
	case "show", "cancel":
		if len(pos) != 1 {
			return fmt.Errorf("usage: sagitta run %s <run>", sub)
		}
		id := url.PathEscape(pos[0])
		var r store.Run
		var raw json.RawMessage
		if sub == "show" {
			raw, err = c.Do("GET", "/v1/runs/"+id, nil, nil, &r)
		} else {
			raw, err = c.Do("POST", "/v1/runs/"+id+"/cancel", nil, nil, &r)
		}
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if sub == "cancel" {
				fmt.Fprintf(w, "Cancellation requested for run %s. No later step will start; check `sagitta run show %s` for whether a write had begun.\n", r.ID, r.ID)
				return
			}
			printRun(w, r)
		})
	}
	return fmt.Errorf("unknown run command %q", sub)
}

func opsCmd(g globals, args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return errors.New("usage: sagitta ops list")
	}
	var specs []workflow.OpSpec
	raw, err := client.New(g.socket()).Do("GET", "/v1/ops", nil, nil, &specs)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "OPERATION\tKIND\tEFFECT\tSAFE TO REPEAT\tDESCRIPTION")
		for _, s := range specs {
			kind := "built-in"
			if s.Tool != nil {
				kind = "tool"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Ref(), kind, s.Effect, yesNo(s.SafeToRepeat), s.Description)
		}
		tw.Flush()
	})
}

// ---- output helpers ----

func emitRaw(g globals, raw json.RawMessage, text func(io.Writer)) error {
	if g.json {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	text(os.Stdout)
	return nil
}

func printReview(w io.Writer, r workflow.Review) {
	fmt.Fprintf(w, "Workflow %q\n", r.Name)
	fmt.Fprintf(w, "  trigger: %s\n", r.Trigger)
	fmt.Fprintln(w, "  steps:")
	for i, s := range r.Steps {
		when := ""
		if s.When != "" {
			when = "  (when " + s.When + ")"
		}
		fmt.Fprintf(w, "    %d. %-14s %-24s effect: %s%s\n", i+1, s.ID, s.Uses, s.Effect, when)
	}
	if len(r.Effects) > 0 {
		fmt.Fprintln(w, "  reads and writes:")
		for _, e := range r.Effects {
			fmt.Fprintf(w, "    - %s\n", e)
		}
	}
	fmt.Fprintf(w, "  model steps: %d\n", r.ModelSteps)
	fmt.Fprintf(w, "  pinned operations: %s\n", strings.Join(r.Dependencies, ", "))
	if len(r.Skills) > 0 {
		fmt.Fprintf(w, "  pinned skills: %s\n", strings.Join(r.Skills, ", "))
	}
	fmt.Fprintf(w, "  content hash: %s\n", r.ContentHash[:12])
	for _, c := range r.Code {
		fmt.Fprintf(w, "  code of step %s (approving this version approves exactly this code):\n", c.ID)
		for i, line := range strings.Split(strings.TrimRight(c.Source, "\n"), "\n") {
			fmt.Fprintf(w, "    %3d | %s\n", i+1, line)
		}
		p := c.Permissions
		if len(p.Hosts)+len(p.WriteHosts)+len(p.ReadPaths)+len(p.Ops) == 0 {
			fmt.Fprintln(w, "    permissions: none (no network, files or operations)")
		}
	}
}

// printCodeActivity lists a code step's host calls and console output.
func printCodeActivity(w io.Writer, calls []coderun.Call, logs []string) {
	for _, c := range calls {
		switch {
		case c.Denied:
			fmt.Fprintf(w, "         DENIED %s %s: %s\n", c.Kind, c.Target, c.Error)
		case c.Error != "":
			fmt.Fprintf(w, "         %s %s failed: %s\n", c.Kind, c.Target, c.Error)
		case c.Status != 0:
			fmt.Fprintf(w, "         %s %s -> %d\n", c.Kind, c.Target, c.Status)
		default:
			fmt.Fprintf(w, "         %s %s\n", c.Kind, c.Target)
		}
	}
	for _, l := range logs {
		fmt.Fprintf(w, "         log: %s\n", l)
	}
}

func shortTrigger(t workflow.Trigger) string {
	if t.Type == "manual" {
		return "manual"
	}
	if t.Type == "at" {
		return "once at " + t.At
	}
	if t.Type == "poll" || t.Type == "listener" {
		return workflow.DescribeTrigger(t)
	}
	tz := t.Timezone
	if tz == "" {
		tz = "UTC"
	}
	return fmt.Sprintf("%s (%s)", t.Schedule, tz)
}

func fmtNext(t store.Task) string {
	switch {
	case t.Status == store.TaskPaused:
		return "paused"
	case t.Status == store.TaskDeleted:
		return "deleted"
	case t.NextFireAt == nil:
		return "-"
	}
	return t.NextFireAt.Local().Format("2006-01-02 15:04:05 MST")
}

func fmtUsage(r store.Run) string {
	if r.ModelCalls == 0 {
		return "0 calls"
	}
	if r.InputTokens == nil || r.OutputTokens == nil {
		return fmt.Sprintf("%d calls, tokens unknown", r.ModelCalls)
	}
	return fmt.Sprintf("%d calls, %d in / %d out tokens", r.ModelCalls, *r.InputTokens, *r.OutputTokens)
}

func printRuns(w io.Writer, runs []store.Run, indent string) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintf(tw, "%sRUN\tTASK\tVERSION\tTRIGGER\tSTATUS\tCREATED\tMODEL\tNOTE\n", indent)
	for _, r := range runs {
		note := r.Reason
		if r.Error != "" {
			note = r.Error
		}
		if len(note) > 60 {
			note = note[:57] + "..."
		}
		fmt.Fprintf(tw, "%s%s\t%s\tv%d\t%s\t%s\t%s\t%s\t%s\n", indent, r.ID, r.TaskName, r.Version, r.Trigger, r.Status,
			r.CreatedAt.Local().Format("01-02 15:04:05"), fmtUsage(r), note)
	}
	tw.Flush()
}

func printRun(w io.Writer, r store.Run) {
	fmt.Fprintf(w, "Run %s of task %s (%s), version %d\n", r.ID, r.TaskName, r.TaskID, r.Version)
	fmt.Fprintf(w, "  trigger: %s", r.Trigger)
	if r.ScheduledFor != nil {
		fmt.Fprintf(w, " (scheduled for %s)", r.ScheduledFor.Local().Format(time.RFC3339))
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  status:  %s\n", r.Status)
	if r.Reason != "" {
		fmt.Fprintf(w, "  reason:  %s\n", r.Reason)
	}
	if r.Error != "" {
		fmt.Fprintf(w, "  error:   %s\n", r.Error)
	}
	if r.StartedAt != nil && r.FinishedAt != nil {
		fmt.Fprintf(w, "  took:    %s\n", r.FinishedAt.Sub(*r.StartedAt).Round(time.Millisecond))
	}
	fmt.Fprintf(w, "  model:   %s\n", fmtUsage(r))
	if r.CancelRequested || r.Status == "cancelled" || r.Status == store.RunInterrupted {
		fmt.Fprintf(w, "  write action had begun: %s\n", yesNo(r.EffectStarted))
	}
	if len(r.Steps) > 0 {
		fmt.Fprintln(w, "  steps:")
		for _, s := range r.Steps {
			extra := ""
			if s.ModelCalls > 0 {
				if s.UsageKnown {
					extra = fmt.Sprintf("  model calls %d, %d/%d tokens", s.ModelCalls, *s.InputTokens, *s.OutputTokens)
				} else {
					extra = fmt.Sprintf("  model calls %d, tokens unknown", s.ModelCalls)
				}
			}
			if s.Error != "" {
				extra += "  error: " + s.Error
			}
			dur := ""
			if !s.FinishedAt.IsZero() {
				dur = s.FinishedAt.Sub(s.StartedAt).Round(time.Millisecond).String()
			}
			fmt.Fprintf(w, "    %d. %-14s %-24s %-10s %s%s\n", s.Index+1, s.ID, s.Uses, s.Status, dur, extra)
			if used := s.ModelUsed; used.Provider != "" {
				fmt.Fprintf(w, "      model: %s/%s\n", used.Provider, used.Model)
			}
			printCodeActivity(w, s.Calls, s.Logs)
		}
	}
	if len(r.Outputs) > 0 {
		fmt.Fprintln(w, "  results:")
		for _, o := range r.Outputs {
			b, _ := json.Marshal(o)
			fmt.Fprintf(w, "    %s\n", b)
		}
	}
}
