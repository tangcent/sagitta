// Command sagitta is the Sagitta CLI and background service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/alecthomas/kong"
	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/dashboard"
	"github.com/tangcent/sagitta/internal/launchd"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/platform"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/servicemgr"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/webhook"
	"github.com/tangcent/sagitta/internal/workflow"
)

type globals struct {
	home string
	json bool
}

func (g globals) socket() string {
	if s := os.Getenv("SAGITTA_SOCKET"); s != "" {
		return s
	}
	return platform.SocketFile(g.home)
}

func defaultHome() string { return platform.DefaultHome() }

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

// cli is the command tree. Global flags (--home, --json) are not part of it:
// splitGlobals pulls them out wherever they appear before --.
type cli struct {
	Serve      serveCmd      `cmd:"" help:"run the service in the foreground"`
	Service    serviceCmd    `cmd:"" help:"manage the per-user background service"`
	Task       taskCmd       `cmd:"" help:"manage scheduled tasks"`
	Run        runCmd        `cmd:"" aliases:"runs" help:"execution history"`
	Event      eventCmd      `cmd:"" help:"deliver a local listener event"`
	Ops        opsCmd        `cmd:"" help:"registered operations"`
	Tool       toolCmd       `cmd:"" aliases:"tools" help:"reusable tools"`
	Draft      draftCmd      `cmd:"" aliases:"drafts" help:"turn plain words into a task"`
	Provider   providerCmd   `cmd:"" aliases:"providers" help:"model provider accounts"`
	Model      modelCmd      `cmd:"" help:"model profiles used to route steps"`
	Source     sourceCmd     `cmd:"" aliases:"sources" help:"fixture sources"`
	Connection connectionCmd `cmd:"" aliases:"connections" help:"integration sign-in"`
	CLI        cliCmd        `cmd:"" name:"cli" aliases:"clis" help:"command-line programs workflows can run"`
	MCP        mcpCmd        `cmd:"" name:"mcp" help:"serve the Sagitta MCP server on stdio"`
	MCPServer  mcpServerCmd  `cmd:"" name:"mcp-server" aliases:"mcp-servers" help:"MCP servers whose tools workflows can call"`
	Skill      skillCmd      `cmd:"" aliases:"skills" help:"stored skills"`
	Install    installCmd    `cmd:"" help:"install optional components"`
	Uninstall  uninstallCmd  `cmd:"" help:"uninstall optional components"`
	Web        webCmd        `cmd:"" help:"manage the local dashboard"`
	Version    versionCmd    `cmd:"" help:"print the CLI version"`
	Update     updateCmd     `cmd:"" help:"install the latest release over this executable"`
}

func newCLI() (*cli, *kong.Kong, error) {
	root := &cli{}
	p, err := kong.New(root,
		kong.Name("sagitta"),
		kong.Description("Global flags, which may appear anywhere before --: --home DIR, --json."),
		kong.Vars{
			"defaultLabel":     launchd.DefaultLabel,
			"defaultWebListen": dashboard.Address,
		},
	)
	if err != nil {
		return nil, nil, err
	}
	return root, p, nil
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
		args = []string{"--help"}
	}
	root, ctx, err := parseCLI(args)
	if err != nil {
		fatal(g, err)
	}
	cmdPath := commandPath(ctx)
	switch cmdPath {
	case "serve":
		err = runServe(g, &root.Serve)
	case "service install", "service uninstall", "service status", "service plist":
		err = runService(g, &root.Service, cmdPath)
	case "task review", "task create", "task edit", "task list", "task show",
		"task pause", "task resume", "task delete", "task run":
		err = runTask(g, &root.Task, cmdPath)
	case "run list", "run show", "run cancel":
		err = runRun(g, &root.Run, cmdPath)
	case "event emit":
		err = runEvent(g, &root.Event)
	case "ops list":
		err = runOps(g, &root.Ops)
	case "tool review", "tool create", "tool list", "tool show":
		err = runTool(g, &root.Tool, cmdPath)
	case "draft create", "draft retry-plan", "draft brief", "draft submit", "draft show", "draft answer",
		"draft recheck", "draft require", "draft decide", "draft register", "draft test", "draft list":
		err = runDraft(g, &root.Draft, cmdPath)
	case "provider add", "provider set", "provider list", "provider remove", "provider discover",
		"provider inventory", "provider routes", "provider init", "provider check", "provider use-codex":
		err = runProvider(g, &root.Provider, cmdPath)
	case "model profile list", "model profile set", "model profile remove", "model profile check", "model profile refresh":
		err = runModel(g, &root.Model, cmdPath)
	case "model evaluate":
		err = evaluateModels(g, &root.Model.Evaluate)
	case "source add", "source list", "source remove":
		err = runSource(g, &root.Source, cmdPath)
	case "connection list", "connection set", "connection check", "connection remove":
		err = runConnection(g, &root.Connection, cmdPath)
	case "cli list", "cli check":
		err = runCLI(g, &root.CLI, cmdPath)
	case "mcp":
		err = runMCP(g, &root.MCP)
	case "mcp-server review", "mcp-server add", "mcp-server list", "mcp-server show",
		"mcp-server refresh", "mcp-server remove":
		err = runMCPServer(g, &root.MCPServer, cmdPath)
	case "skill review", "skill add", "skill list", "skill show", "skill remove":
		err = runSkill(g, &root.Skill, cmdPath)
	case "install skills", "install mcp", "install web":
		err = runInstall(g, &root.Install, cmdPath)
	case "uninstall web":
		err = runUninstall(g, &root.Uninstall)
	case "web open":
		err = runWeb(g, &root.Web)
	case "version":
		err = runVersion(g)
	case "update":
		err = runUpdate(g, &root.Update)
	default:
		err = fmt.Errorf("unknown command %q", cmdPath)
	}
	if err != nil {
		fatal(g, err)
	}
}

// commandPath is the canonical command path without positional placeholders,
// such as "task list" or "mcp-server add".
func commandPath(ctx *kong.Context) string {
	var parts []string
	for _, field := range strings.Fields(ctx.Command()) {
		if strings.HasPrefix(field, "<") {
			continue
		}
		parts = append(parts, field)
	}
	return strings.Join(parts, " ")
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

type serveCmd struct {
	Tick                time.Duration `default:"1s" help:"scheduler interval"`
	Model               string        `default:"config" help:"default runtime model provider: config (from sagitta provider) or fake"`
	Grace               time.Duration `default:"1m" help:"how late a trigger can be handled and still count as on time"`
	ExtraCA             string        `name:"extra-ca" help:"PEM file of extra certificate authorities to trust for integrations, such as a GitHub Enterprise server's private CA"`
	GitHubWebhookRepo   string        `name:"github-webhook-repo" help:"repository whose new PRs the webhook bridge accepts"`
	GitHubWebhookListen string        `name:"github-webhook-listen" default:"127.0.0.1:47660" help:"loopback address for the GitHub webhook bridge"`
	WebListen           string        `name:"web-listen" default:"${defaultWebListen}" help:"loopback address for the web dashboard"`
	LogFile             string        `name:"log-file" help:"append the service log to this file instead of stderr (set by service install on Linux and Windows)"`
}

func runServe(g globals, c *serveCmd) error {
	if err := loopbackAddress("tcp4", c.WebListen); err != nil {
		return fmt.Errorf("--web-listen: %w", err)
	}
	if err := os.MkdirAll(g.home, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(g.home, 0o700); err != nil {
		return err
	}
	logOut := io.Writer(os.Stderr)
	if c.LogFile != "" {
		if err := os.MkdirAll(filepath.Dir(c.LogFile), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(c.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return fmt.Errorf("--log-file: %w", err)
		}
		defer f.Close()
		logOut = f
		// Other stderr writes, such as from libraries, go to the same file.
		os.Stderr = f
	}
	logger := log.New(logOut, "sagitta: ", log.LstdFlags)

	var provider model.Provider
	switch c.Model {
	case "config":
	case "fake":
		provider = &model.Fake{Usage: model.Usage{InputTokens: 100, OutputTokens: 20, Known: true}}
	default:
		return fmt.Errorf("unknown model provider %q (supported: config, fake)", c.Model)
	}

	st, err := store.Open(filepath.Join(g.home, "sagitta.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	var code coderun.Config
	if c.ExtraCA != "" {
		if code.HTTPClient, err = httpClientWithCA(c.ExtraCA); err != nil {
			return err
		}
	}
	cfg := core.Config{Store: st, Ops: ops.Builtin(), Provider: provider, Grace: c.Grace, Logf: logger.Printf, TimeZone: localZone(), Code: code,
		Catalog: catalog.Curated(filepath.Join(g.home, "tools"))}
	var bridge *webhook.GitHub
	var bridgeListener net.Listener
	if c.GitHubWebhookRepo != "" {
		if err := loopbackAddress("tcp", c.GitHubWebhookListen); err != nil {
			return fmt.Errorf("--github-webhook-listen: %w", err)
		}
		const secretEnv = "SAGITTA_GITHUB_WEBHOOK_SECRET"
		secret := os.Getenv(secretEnv)
		// Keep the webhook credential out of subprocess environments.
		if err := os.Unsetenv(secretEnv); err != nil {
			return err
		}
		bridge, err = webhook.NewGitHub(c.GitHubWebhookRepo, secret)
		if err != nil {
			return err
		}
		bridgeListener, err = net.Listen("tcp", c.GitHubWebhookListen)
		if err != nil {
			return err
		}
		defer bridgeListener.Close()
		cfg.EventSources = append(cfg.EventSources, bridge.Source())
	}
	c2 := core.New(cfg)
	if _, err := c2.Recover(); err != nil {
		return err
	}
	l, err := service.Listen(g.socket())
	if err != nil {
		return err
	}
	web := dashboard.New(c2, g.home, c.WebListen)
	defer web.Close()
	if err := web.Restore(); err != nil {
		logger.Printf("web dashboard unavailable: %v", err)
	}
	srv := &http.Server{Handler: web.LocalControl(service.Handler(c2)), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var webhookServer *http.Server
	if bridge != nil {
		webhookServer = &http.Server{Handler: bridge.Handler(c2.DeliverSourceEvent),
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
	go func() {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, _ = c2.DiscoverPlannerSetup(probeCtx)
	}()
	go c2.RunScheduler(ctx, c.Tick)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if webhookServer != nil {
			_ = webhookServer.Shutdown(sctx)
		}
		_ = srv.Shutdown(sctx)
	}()
	logger.Printf("service listening on %s (data %s, model provider %s)", g.socket(), g.home, c.Model)
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c2.Shutdown(sctx)
	_ = os.Remove(g.socket())
	logger.Printf("service stopped")
	return nil
}

type serviceCmd struct {
	Install   serviceInstallCmd   `cmd:"" help:"install the background service"`
	Uninstall serviceUninstallCmd `cmd:"" help:"uninstall the background service"`
	Status    serviceStatusCmd    `cmd:"" help:"show whether the background service is registered"`
	Plist     servicePlistCmd     `cmd:"" help:"print the service definition for this platform"`
	Label     string              `default:"${defaultLabel}" help:"service name"`
	Model     string              `default:"config" help:"default runtime model provider for the service"`
	WebListen string              `name:"web-listen" default:"${defaultWebListen}" help:"loopback address for the web dashboard"`
}

type serviceInstallCmd struct{}
type serviceUninstallCmd struct{}
type serviceStatusCmd struct{}
type servicePlistCmd struct{}

func runService(g globals, c *serviceCmd, cmd string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	extra, err := serviceArgs(c.Model, c.WebListen)
	if err != nil {
		return err
	}
	mgr := servicemgr.New(servicemgr.Spec{
		Label: c.Label, Executable: exe, Home: g.home, Args: extra,
	})
	sub := strings.TrimPrefix(cmd, "service ")
	switch sub {
	case "plist":
		fmt.Print(mgr.Definition())
		return nil
	case "install":
		path, err := mgr.Install()
		if err != nil {
			return err
		}
		// The service starts without the calling shell's socket override.
		socket := platform.SocketFile(g.home)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := waitForService(ctx, socket); err != nil {
			return fmt.Errorf("%s %s did not become ready on %s: %w (see %s)", mgr.Kind(), c.Label, socket, err, mgr.Logs())
		}
		return emit(g, map[string]any{"installed": true, "label": c.Label, "kind": mgr.Kind(), "definition": path, "plist": path, "socket": socket},
			fmt.Sprintf("Installed %s %s (%s).\nThe service runs at login and restarts if it stops. Socket: %s\n", mgr.Kind(), c.Label, path, socket))
	case "uninstall":
		path, err := mgr.Uninstall()
		if err != nil {
			return err
		}
		return emit(g, map[string]any{"installed": false, "label": c.Label, "kind": mgr.Kind(), "definition": path, "plist": path},
			fmt.Sprintf("Removed %s %s.\n", mgr.Kind(), c.Label))
	case "status":
		loaded := mgr.Loaded()
		var health map[string]string
		_, herr := client.New(g.socket()).Do("GET", "/v1/health", nil, nil, &health)
		// launch_agent_loaded and plist (above) are the earlier key names, kept so
		// existing --json consumers keep working.
		st := map[string]any{"service_registered": loaded, "launch_agent_loaded": loaded, "label": c.Label, "kind": mgr.Kind(), "socket": g.socket(), "responding": herr == nil}
		text := fmt.Sprintf("%s %s: %v\nservice responding on %s: %v\n", mgr.Kind(), c.Label, yesNo(loaded), g.socket(), yesNo(herr == nil))
		return emit(g, st, text)
	}
	return fmt.Errorf("unknown service command %q", sub)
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

type taskCmd struct {
	Review taskReviewCmd `cmd:"" help:"validate and show what a workflow does"`
	Create taskCreateCmd `cmd:"" help:"register (and approve) a workflow"`
	Edit   taskEditCmd   `cmd:"" help:"replace a task's workflow"`
	List   taskListCmd   `cmd:"" help:"list tasks"`
	Show   taskShowCmd   `cmd:"" help:"show a task"`
	Pause  taskPauseCmd  `cmd:"" help:"pause a task"`
	Resume taskResumeCmd `cmd:"" help:"resume a task"`
	Delete taskDeleteCmd `cmd:"" help:"delete a task"`
	Run    taskRunCmd    `cmd:"" help:"run now"`
}

type taskFileCmd struct {
	File string `name:"f" short:"f" help:"workflow definition file (- for stdin)"`
}

type taskReviewCmd struct{ taskFileCmd }
type taskCreateCmd struct{ taskFileCmd }
type taskEditCmd struct {
	taskFileCmd
	Task string `arg:"" help:"task ID or name"`
}
type taskListCmd struct {
	Deleted bool `help:"include deleted tasks"`
}
type taskShowCmd struct {
	Task string `arg:"" help:"task ID or name"`
}
type taskPauseCmd struct {
	Task string `arg:"" help:"task ID or name"`
}
type taskResumeCmd struct {
	Task string `arg:"" help:"task ID or name"`
}
type taskDeleteCmd struct {
	Task string `arg:"" help:"task ID or name"`
}
type taskRunCmd struct {
	Task string `arg:"" help:"task ID or name"`
	Wait bool   `help:"wait for the run to finish"`
}

func runTask(g globals, c *taskCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "task ")
	cl := client.New(g.socket())

	switch sub {
	case "review":
		def, err := readDefinition(c.Review.File)
		if err != nil {
			return err
		}
		var out struct {
			Review workflow.Review `json:"review"`
		}
		raw, err := cl.Do("POST", "/v1/review", nil, service.DefinitionRequest{Definition: def}, &out)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) { printReview(w, out.Review) })
	case "create", "edit":
		file := c.Create.File
		if sub == "edit" {
			file = c.Edit.File
		}
		def, err := readDefinition(file)
		if err != nil {
			return err
		}
		var res core.RegisterResult
		var raw json.RawMessage
		if sub == "create" {
			prepareWorkflowModels(g, cl, &def)
			raw, err = cl.Do("POST", "/v1/tasks", nil, service.DefinitionRequest{Definition: def}, &res)
		} else {
			ref := url.PathEscape(c.Edit.Task)
			prepareWorkflowModels(g, cl, &def)
			raw, err = cl.Do("PUT", "/v1/tasks/"+ref, nil, service.DefinitionRequest{Definition: def}, &res)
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
		if c.List.Deleted {
			q.Set("deleted", "1")
		}
		var ts []store.Task
		raw, err := cl.Do("GET", "/v1/tasks", q, nil, &ts)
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
		ref := url.PathEscape(c.Show.Task)
		var v core.TaskView
		raw, err := cl.Do("GET", "/v1/tasks/"+ref, nil, nil, &v)
		if err != nil {
			return err
		}
		var runs []store.Run
		_, _ = cl.Do("GET", "/v1/runs", url.Values{"task": {v.ID}, "limit": {"5"}}, nil, &runs)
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
		var name string
		switch sub {
		case "pause":
			name = c.Pause.Task
		case "resume":
			name = c.Resume.Task
		case "delete":
			name = c.Delete.Task
		}
		ref := url.PathEscape(name)
		method, path := "POST", "/v1/tasks/"+ref+"/"+sub
		if sub == "delete" {
			method, path = "DELETE", "/v1/tasks/"+ref
		}
		if sub == "resume" {
			prepareSavedTask(g, cl, ref)
		}
		var t store.Task
		raw, err := cl.Do(method, path, nil, nil, &t)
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
		ref := url.PathEscape(c.Run.Task)
		prepareSavedTask(g, cl, ref)
		q := url.Values{}
		if c.Run.Wait {
			q.Set("wait", "1")
		}
		var r store.Run
		raw, err := cl.Do("POST", "/v1/tasks/"+ref+"/run", q, nil, &r)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if c.Run.Wait {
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

type eventCmd struct {
	Emit eventEmitCmd `cmd:"" help:"deliver a local listener event"`
}

type eventEmitCmd struct {
	Task   string `arg:"" help:"task ID or name"`
	Source string `help:"the task's listener source name"`
	ID     string `name:"id" help:"the producer's stable event ID"`
	File   string `name:"f" short:"f" help:"an optional JSON payload object (- for stdin)"`
}

func runEvent(g globals, c *eventCmd) error {
	const usage = "usage: sagitta event emit <task> --source NAME --id ID [-f payload.json]"
	if c.Emit.Source == "" || c.Emit.ID == "" {
		return errors.New(usage)
	}
	req := service.EventRequest{Source: c.Emit.Source, Item: workflow.EventItem{ID: c.Emit.ID}}
	if c.Emit.File != "" {
		var input io.Reader = os.Stdin
		if c.Emit.File != "-" {
			f, err := os.Open(c.Emit.File)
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
	raw, err := client.New(g.socket()).Do("POST", "/v1/tasks/"+url.PathEscape(c.Emit.Task)+"/events", nil, req, &receipt)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		switch {
		case receipt.Run != nil:
			fmt.Fprintf(w, "Accepted event %s, run %s.\n", c.Emit.ID, receipt.Run.ID)
		case receipt.Status == "queued":
			fmt.Fprintf(w, "Queued event %s; it runs after the active run finishes.\n", c.Emit.ID)
		default:
			fmt.Fprintf(w, "Event %s was already received.\n", c.Emit.ID)
		}
	})
}

// ---- runs ----

type runCmd struct {
	List   runListCmd   `cmd:"" help:"execution history"`
	Show   runShowCmd   `cmd:"" help:"show a run"`
	Cancel runCancelCmd `cmd:"" help:"cancel a run"`
}

type runListCmd struct {
	Task  string `help:"only runs of this task (ID or name)"`
	Limit int    `default:"20" help:"maximum runs to list"`
}

type runShowCmd struct {
	Run string `arg:"" help:"run ID"`
}

type runCancelCmd struct {
	Run string `arg:"" help:"run ID"`
}

func runRun(g globals, c *runCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "run ")
	cl := client.New(g.socket())
	switch sub {
	case "list":
		q := url.Values{"limit": {fmt.Sprint(c.List.Limit)}}
		if c.List.Task != "" {
			q.Set("task", c.List.Task)
		}
		var runs []store.Run
		raw, err := cl.Do("GET", "/v1/runs", q, nil, &runs)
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
		name := c.Show.Run
		if sub == "cancel" {
			name = c.Cancel.Run
		}
		id := url.PathEscape(name)
		var r store.Run
		var raw json.RawMessage
		var err error
		if sub == "show" {
			raw, err = cl.Do("GET", "/v1/runs/"+id, nil, nil, &r)
		} else {
			raw, err = cl.Do("POST", "/v1/runs/"+id+"/cancel", nil, nil, &r)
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

type opsCmd struct {
	List opsListCmd `cmd:"" help:"registered operations"`
}

type opsListCmd struct{}

func runOps(g globals, c *opsCmd) error {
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
