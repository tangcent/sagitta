package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/runner"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

func draftCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta draft create|show|list|answer|brief|submit|require|decide|recheck|register|test")
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("draft "+sub, flag.ContinueOnError)
	request := fs.String("request", "", "what the task should do, in plain words")
	task := fs.String("task", "", "edit this existing task (ID or name)")
	revision := fs.Int("revision", 0, "the draft revision you last saw")
	text := fs.String("text", "", "your answer, or the change you want")
	plannerMode := fs.String("planner", "", "who plans: service (the configured planner provider) or agent (your agent session); default service if one is configured")
	file := fs.String("f", "", "workflow JSON file to submit (- for stdin)")
	summary := fs.String("summary", "", "two or three plain sentences for the person approving the task")
	capability := fs.String("capability", "", "for require: the catalog entry or capability the task needs")
	reason := fs.String("reason", "", "for require: why the task needs it")
	choose := fs.String("choose", "", "for decide: the candidate to install")
	decline := fs.Bool("decline", false, "for decide: decline installing anything, so the task is planned without it")
	allowWrites := fs.Bool("allow-writes", false, "for test: allow real external writes for the reviewed --revision")
	var toolFiles listFlag
	fs.Var(&toolFiles, "tool", "a reusable tool JSON file proposed with the workflow (repeatable)")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	one := func() (string, error) {
		if len(pos) != 1 {
			return "", fmt.Errorf("usage: sagitta draft %s <draft>", sub)
		}
		return url.PathEscape(pos[0]), nil
	}
	needRevision := func() error {
		if *revision <= 0 {
			return errors.New("--revision is required (from the last draft response)")
		}
		return nil
	}
	var d core.DraftView
	var raw json.RawMessage
	switch sub {
	case "create":
		req := *request
		if req == "" {
			req = strings.Join(pos, " ")
		}
		if !g.json && *plannerMode == "service" {
			fmt.Fprintln(os.Stderr, "Planning... (this calls the planner model)")
		}
		raw, err = c.Do("POST", "/v1/drafts", nil, service.DraftRequest{Request: req, Task: *task, Planner: *plannerMode}, &d)
	case "brief":
		id, e := one()
		if e != nil {
			return e
		}
		var b core.AgentBrief
		raw, err = c.Do("GET", "/v1/drafts/"+id+"/brief", nil, nil, &b)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			in, _ := json.MarshalIndent(b.Input, "", "  ")
			fmt.Fprintf(w, "%s\n## Input\n\n%s\n\n## Submit\n\n%s\n", b.Guide, in, b.Submit)
		})
	case "submit":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		if *file == "" {
			return errors.New("-f <workflow.json> is required")
		}
		var data []byte
		if *file == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else {
			data, err = os.ReadFile(*file)
		}
		if err != nil {
			return err
		}
		var def workflow.Definition
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&def); err != nil {
			return fmt.Errorf("%s is not a valid workflow document: %v", *file, err)
		}
		var proposed []tools.Def
		for _, f := range toolFiles {
			td, terr := readTool(f)
			if terr != nil {
				return terr
			}
			proposed = append(proposed, td)
		}
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/submit", nil, service.DraftSubmit{Revision: *revision, Summary: *summary, Workflow: def, Tools: proposed}, &d)
	case "show":
		id, e := one()
		if e != nil {
			return e
		}
		raw, err = c.Do("GET", "/v1/drafts/"+id, nil, nil, &d)
	case "answer":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/answer", nil, service.DraftAnswer{Revision: *revision, Text: *text}, &d)
	case "recheck":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		// For an install action, look the program up on the caller's PATH,
		// which the service (often started by launchd) does not share.
		var program string
		var cur core.DraftView
		if _, e := c.Do("GET", "/v1/drafts/"+id, nil, nil, &cur); e == nil && cur.NextAction.Install != nil && cur.NextAction.Install.Bin != "" {
			if p, e := exec.LookPath(cur.NextAction.Install.Bin); e == nil {
				program, _ = filepath.Abs(p)
			}
		}
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/recheck", nil, service.DraftAnswer{Revision: *revision, Program: program}, &d)
	case "require":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/require", nil, service.DraftRequire{Revision: *revision, Capability: *capability, Reason: *reason}, &d)
	case "decide":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/decide", nil, service.DraftDecide{Revision: *revision, Choose: *choose, Decline: *decline}, &d)
	case "register":
		id, e := one()
		if e != nil {
			return e
		}
		if e := needRevision(); e != nil {
			return e
		}
		prepareDraftModels(g, c, id, *revision)
		var res service.RegisterResponse
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/register", nil, service.DraftAnswer{Revision: *revision}, &res)
		var ce *core.Error
		if errors.As(err, &ce) && ce.Code == core.CodeSignIn && ce.Current != nil && !g.json {
			// A connection stopped working after review: show the sign-in
			// steps the draft now waits for.
			var cur core.DraftView
			if b, e := json.Marshal(ce.Current); e == nil && json.Unmarshal(b, &cur) == nil {
				printDraft(os.Stderr, cur)
			}
		}
		if err != nil {
			return staleHint(g, err)
		}
		return emitRaw(g, raw, func(w io.Writer) {
			r := res.Register
			fmt.Fprintf(w, "Registered task %s (%s), version %d, approved from draft %s.\n", r.Task.Name, r.Task.ID, r.Task.CurrentVersion, res.Draft.DraftID)
			if r.Change == "schedule_only" {
				fmt.Fprintln(w, "Only the schedule or name changed, so the existing approval is kept.")
			}
			fmt.Fprintf(w, "Next run: %s\n", fmtNext(r.Task.Task))
		})
	case "test":
		id, e := one()
		if e != nil {
			return e
		}
		if *allowWrites {
			if e := needRevision(); e != nil {
				return e
			}
		}
		prepareDraftModels(g, c, id, *revision)
		var res runner.Result
		raw, err = c.Do("POST", "/v1/drafts/"+id+"/test-run", nil, core.DraftTestOptions{Revision: *revision, AllowWrites: *allowWrites}, &res)
		if err != nil {
			var ce *core.Error
			if errors.As(err, &ce) && ce.Code == "internal" && ce.Message == "service returned 404 Not Found" {
				return errors.New("the running Sagitta service does not support guarded draft tests; restart it with the current binary")
			}
			return staleHint(g, err)
		}
		return emitRaw(g, raw, func(w io.Writer) { printTestResult(w, res) })
	case "list":
		var ds []core.DraftView
		raw, err = c.Do("GET", "/v1/drafts", nil, nil, &ds)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(ds) == 0 {
				fmt.Fprintln(w, "No drafts.")
				return
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "DRAFT\tREV\tSTATE\tTASK\tUPDATED\tREQUEST")
			for _, d := range ds {
				req := d.Request
				if len(req) > 50 {
					req = req[:47] + "..."
				}
				fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\n", d.DraftID, d.Revision, d.State, d.TaskID, d.UpdatedAt.Local().Format("01-02 15:04"), req)
			}
			tw.Flush()
		})
	default:
		return fmt.Errorf("unknown draft command %q", sub)
	}
	if err != nil {
		return staleHint(g, err)
	}
	return emitRaw(g, raw, func(w io.Writer) { printDraft(w, d) })
}

// staleHint adds a pointer to `draft show` for people. JSON output keeps
// the structured error, whose current field holds the draft as it is now.
func staleHint(g globals, err error) error {
	var ce *core.Error
	if !g.json && errors.As(err, &ce) && ce.Code == core.CodeStale {
		return fmt.Errorf("%s; run `sagitta draft show` to see it", ce.Message)
	}
	return err
}

func printDraft(w io.Writer, d core.DraftView) {
	fmt.Fprintf(w, "Draft %s, revision %d: %s\n", d.DraftID, d.Revision, d.State)
	if d.TaskID != "" {
		fmt.Fprintf(w, "  task: %s\n", d.TaskID)
	}
	if d.Summary != "" {
		fmt.Fprintf(w, "  summary: %s\n", d.Summary)
	}
	if d.State != "registered" {
		for _, t := range d.Tools {
			fmt.Fprintln(w)
			if t.Existing {
				fmt.Fprintf(w, "Uses the published tool %s unchanged.\n", t.Review.Ref)
				continue
			}
			fmt.Fprintln(w, "New reusable tool, published when you register this draft:")
			printToolReview(w, t.Review, false)
		}
	}
	if d.Review != nil && d.State != "registered" {
		fmt.Fprintln(w)
		printReview(w, *d.Review)
		fmt.Fprintln(w)
	}
	for _, guidance := range d.ProviderGuidance {
		fmt.Fprintln(w, "  model provider:", guidance.Message)
	}
	a := d.NextAction
	fmt.Fprintf(w, "  next: %s", a.Type)
	if a.Message != "" {
		fmt.Fprintf(w, " - %s", a.Message)
	}
	fmt.Fprintln(w)
	for _, o := range a.Options {
		fmt.Fprintf(w, "    - %s\n", o)
	}
	for _, cand := range a.Candidates {
		fmt.Fprintf(w, "    - %s: %s (provides %s)\n", cand.Name, cand.Description, strings.Join(cand.Provides, ", "))
	}
	if in := a.Install; in != nil {
		fmt.Fprintf(w, "    %s (%s): %s\n", in.Title, in.Package, in.Description)
		fmt.Fprintf(w, "    about: %s\n", in.Homepage)
		for _, i := range in.Installs {
			fmt.Fprintf(w, "    to install %s (%s):\n", map[string]string{"sagitta": "only for Sagitta", "system": "system-wide"}[i.Scope], i.Location)
			for _, cmd := range i.Commands {
				fmt.Fprintf(w, "      %s\n", cmd)
			}
			if i.Note != "" {
				fmt.Fprintf(w, "      %s\n", i.Note)
			}
		}
	}
	for _, n := range a.Connections {
		fmt.Fprintf(w, "    - %s: %s\n", n.Title, n.Reason)
		fmt.Fprintf(w, "      create the credential: %s\n", n.SetupURL)
		if n.Help != "" {
			fmt.Fprintf(w, "      %s\n", n.Help)
		}
		for _, cmd := range n.Setup {
			fmt.Fprintf(w, "      then: %s\n", cmd)
		}
	}
	if a.Call != "" {
		fmt.Fprintf(w, "  run: %s\n", a.Call)
	}
	if a.Decline != "" {
		fmt.Fprintf(w, "  or decline: %s\n", a.Decline)
	}
	if d.PlannedBy == core.PlanByAgent {
		fmt.Fprintln(w, "  planner: your agent session")
	} else {
		pl := "tokens unknown"
		if d.Planner.UsageComplete {
			pl = fmt.Sprintf("%d in / %d out tokens", d.Planner.InputTokens, d.Planner.OutputTokens)
		}
		fmt.Fprintf(w, "  planner: %d calls, %s\n", d.Planner.Calls, pl)
	}
	if d.ExpiresAt != nil {
		fmt.Fprintf(w, "  expires: %s if untouched\n", d.ExpiresAt.Local().Format(time.DateTime))
	}
}

func printTestResult(w io.Writer, r runner.Result) {
	fmt.Fprintf(w, "Test run (not registered, state not saved): %s\n", r.Status)
	if r.Error != "" {
		fmt.Fprintf(w, "  error: %s\n", r.Error)
	}
	usage := "tokens unknown"
	if r.UsageComplete {
		usage = fmt.Sprintf("%d in / %d out tokens", r.InputTokens, r.OutputTokens)
	}
	fmt.Fprintf(w, "  model: %d calls, %s\n", r.ModelCalls, usage)
	for _, s := range r.Steps {
		extra := ""
		if s.Error != "" {
			extra = "  error: " + s.Error
		}
		fmt.Fprintf(w, "    %d. %-14s %-24s %s%s\n", s.Index+1, s.ID, s.Uses, s.Status, extra)
		printCodeActivity(w, s.Calls, s.Logs)
	}
	for _, o := range r.Outputs {
		b, _ := json.Marshal(o)
		fmt.Fprintf(w, "  result: %s\n", b)
	}
}

func providerCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta provider set|list|remove|discover|check|use-codex")
	}
	switch args[0] {
	case "discover":
		return providerDiscoverCmd(g, args[1:])
	case "check":
		return providerCheckCmd(g, args[1:])
	case "use-codex":
		return providerUseCodexCmd(g, args[1:])
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("provider "+sub, flag.ContinueOnError)
	ptype := fs.String("type", "anthropic", "provider type: anthropic, deepseek, or codex")
	modelName := fs.String("model", "", "model ID (defaults depend on the provider)")
	effort := fs.String("effort", "", "anthropic: low, medium, high, xhigh or max (default: the model's); deepseek: none, low, high or max (default none)")
	keyRef := fs.String("key-ref", "", "where the API key lives: env:NAME or keychain:SERVICE (default: the SDK's own lookup for anthropic, env:DEEPSEEK_API_KEY for deepseek)")
	baseURL := fs.String("base-url", "", "API endpoint override")
	cliPath := fs.String("cli-path", "", "absolute path to the Codex CLI, if the service cannot find it")
	asPlanner := fs.Bool("planner", false, "use this provider to plan tasks in the service (otherwise your agent session plans)")
	asRuntime := fs.Bool("runtime", false, "use this provider for model steps by default")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	var ps core.ProviderSettings
	var raw json.RawMessage
	switch sub {
	case "list":
		raw, err = c.Do("GET", "/v1/providers", nil, nil, &ps)
	case "set", "remove":
		if len(pos) != 1 {
			return fmt.Errorf("usage: sagitta provider %s <name>", sub)
		}
		if sub == "set" {
			req := service.ProviderRequest{ProviderConfig: core.ProviderConfig{Type: *ptype, Model: *modelName, Effort: *effort, APIKeyRef: *keyRef, BaseURL: *baseURL, CLIPath: *cliPath}, Planner: *asPlanner, Runtime: *asRuntime}
			raw, err = c.Do("PUT", "/v1/providers/"+url.PathEscape(pos[0]), nil, req, &ps)
		} else {
			raw, err = c.Do("DELETE", "/v1/providers/"+url.PathEscape(pos[0]), nil, nil, &ps)
		}
	default:
		return fmt.Errorf("unknown provider command %q", sub)
	}
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		if len(ps.Providers) == 0 {
			fmt.Fprintln(w, "No model providers configured.")
			return
		}
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tTYPE\tMODEL\tEFFORT\tCREDENTIAL\tROLES")
		for _, p := range ps.Providers {
			var roles []string
			if ps.Planner == p.Name {
				roles = append(roles, "planner")
			}
			if ps.Runtime == p.Name {
				roles = append(roles, "runtime")
			}
			ref := p.APIKeyRef
			if ref == "" {
				ref = "(SDK default)"
			}
			modelName := p.Model
			if p.Type == "codex" {
				ref = "(Codex CLI sign-in)"
				if modelName == "" {
					modelName = "(CLI default)"
				}
			}
			eff := p.Effort
			if eff == "" {
				eff = "(model default)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Type, modelName, eff, ref, strings.Join(roles, ", "))
		}
		tw.Flush()
	})
}

func sourceCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta source add|list|remove")
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("source "+sub, flag.ContinueOnError)
	fixture := fs.String("fixture", "", "path of a JSON fixture file (read-only)")
	desc := fs.String("description", "", "what the source holds, for the planner")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	var ss []planner.Source
	var raw json.RawMessage
	switch sub {
	case "list":
		raw, err = c.Do("GET", "/v1/sources", nil, nil, &ss)
	case "add", "remove":
		if len(pos) != 1 {
			return fmt.Errorf("usage: sagitta source %s <name>", sub)
		}
		if sub == "add" {
			if *fixture == "" {
				return errors.New("--fixture is required")
			}
			abs, aerr := filepath.Abs(*fixture)
			if aerr != nil {
				return aerr
			}
			raw, err = c.Do("PUT", "/v1/sources/"+url.PathEscape(pos[0]), nil, planner.Source{Type: "fixture", Path: abs, Description: *desc}, &ss)
		} else {
			raw, err = c.Do("DELETE", "/v1/sources/"+url.PathEscape(pos[0]), nil, nil, &ss)
		}
	default:
		return fmt.Errorf("unknown source command %q", sub)
	}
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		if len(ss) == 0 {
			fmt.Fprintln(w, "No sources registered.")
			return
		}
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tTYPE\tPATH\tDESCRIPTION")
		for _, s := range ss {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Type, s.Path, s.Description)
		}
		tw.Flush()
	})
}

// localZone returns the IANA name of the local time zone, for the planner.
func localZone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return "UTC"
}

func connectionCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta connection list|set|check|remove")
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("connection "+sub, flag.ContinueOnError)
	keyRef := fs.String("key-ref", "", "where the credential lives: env:NAME or keychain:SERVICE")
	host := fs.String("host", "", "the integration's API host, if not the default (for example a GitHub Enterprise server)")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if sub == "list" {
		var cs []core.ConnectionView
		raw, err := c.Do("GET", "/v1/connections", nil, nil, &cs)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tTITLE\tHOST\tCREDENTIAL")
			for _, v := range cs {
				ref := v.KeyRef
				if ref == "" {
					ref = "(not set up)"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", v.Name, v.Title, v.Host, ref)
			}
			tw.Flush()
		})
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: sagitta connection %s <name>", sub)
	}
	name := url.PathEscape(pos[0])
	var v core.ConnectionView
	var raw json.RawMessage
	switch sub {
	case "set":
		if *keyRef == "" {
			return errors.New("--key-ref is required: env:NAME or keychain:SERVICE (store the credential with `security add-generic-password -s SERVICE -a sagitta -w`)")
		}
		raw, err = c.Do("PUT", "/v1/connections/"+name, nil, core.ConnectionConfig{KeyRef: *keyRef, Host: *host}, &v)
	case "check":
		raw, err = c.Do("POST", "/v1/connections/"+name+"/check", nil, nil, &v)
	case "remove":
		raw, err = c.Do("DELETE", "/v1/connections/"+name, nil, nil, nil)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Signed out of %s. Tasks that use it fail before their code runs until you set it up again.\n", pos[0])
		})
	default:
		return fmt.Errorf("unknown connection command %q", sub)
	}
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		fmt.Fprintf(w, "%s (%s) on %s: %s\n", v.Title, v.Name, v.Host, v.Status)
		if v.Reason != "" {
			fmt.Fprintf(w, "  %s\n", v.Reason)
		}
		if v.Status != core.ConnSignedIn {
			fmt.Fprintf(w, "  create the credential: %s\n", v.SetupURL)
		}
	})
}
