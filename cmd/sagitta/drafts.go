package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

type draftCmd struct {
	RetryPlan draftRecheckCmd  `cmd:"" help:"resume a draft after setting up a planner"`
	Create    draftCreateCmd   `cmd:"" help:"start a task from plain words"`
	Brief     draftBriefCmd    `cmd:"" help:"what your agent session needs to plan the draft"`
	Submit    draftSubmitCmd   `cmd:"" help:"submit the workflow your agent session planned"`
	Show      draftShowCmd     `cmd:"" help:"show a draft"`
	Answer    draftAnswerCmd   `cmd:"" help:"answer a question or ask for a change"`
	Recheck   draftRecheckCmd  `cmd:"" help:"check again the sign-in or install a draft is waiting for"`
	Require   draftRequireCmd  `cmd:"" help:"ask for a capability that is not installed"`
	Decide    draftDecideCmd   `cmd:"" help:"choose what to install, or decline"`
	Register  draftRegisterCmd `cmd:"" help:"approve and register the reviewed workflow"`
	Test      draftTestCmd     `cmd:"" help:"run a guarded test of the reviewed workflow"`
	List      draftListCmd     `cmd:"" help:"list drafts"`
}

type draftCreateCmd struct {
	Words   []string `arg:"" optional:"" help:"what the task should do, in plain words"`
	Request string   `help:"what the task should do, in plain words"`
	Task    string   `help:"edit this existing task (ID or name)"`
	Planner string   `help:"who plans: service (the configured planner provider) or agent (your agent session); default service if one is configured"`
}

type draftBriefCmd struct {
	Draft string `arg:"" help:"draft ID"`
}

type draftSubmitCmd struct {
	Draft    string   `arg:"" help:"draft ID"`
	Revision int      `help:"the draft revision you last saw"`
	File     string   `name:"f" short:"f" help:"workflow JSON file to submit (- for stdin)"`
	Summary  string   `help:"two or three plain sentences for the person approving the task"`
	Tool     []string `name:"tool" sep:"none" help:"a reusable tool JSON file proposed with the workflow (repeatable)"`
}

type draftShowCmd struct {
	Draft string `arg:"" help:"draft ID"`
}

type draftAnswerCmd struct {
	Draft    string `arg:"" help:"draft ID"`
	Revision int    `help:"the draft revision you last saw"`
	Text     string `help:"your answer, or the change you want"`
}

type draftRecheckCmd struct {
	Draft    string `arg:"" help:"draft ID"`
	Revision int    `help:"the draft revision you last saw"`
}

type draftRequireCmd struct {
	Draft      string `arg:"" help:"draft ID"`
	Revision   int    `help:"the draft revision you last saw"`
	Capability string `help:"the catalog entry or capability the task needs"`
	Reason     string `help:"why the task needs it"`
}

type draftDecideCmd struct {
	Draft    string `arg:"" help:"draft ID"`
	Revision int    `help:"the draft revision you last saw"`
	Choose   string `help:"the candidate to install"`
	Decline  bool   `help:"decline installing anything, so the task is planned without it"`
}

type draftRegisterCmd struct {
	Draft    string `arg:"" help:"draft ID"`
	Revision int    `help:"the draft revision you last saw"`
}

type draftTestCmd struct {
	Draft       string `arg:"" help:"draft ID"`
	Revision    int    `help:"the draft revision you last saw"`
	AllowWrites bool   `name:"allow-writes" help:"allow real external writes for the reviewed --revision"`
}

type draftListCmd struct{}

func runDraft(g globals, c *draftCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "draft ")
	cl := client.New(g.socket())
	needRevision := func(revision int) error {
		if revision <= 0 {
			return errors.New("--revision is required (from the last draft response)")
		}
		return nil
	}
	var d core.DraftView
	var raw json.RawMessage
	var err error
	switch sub {
	case "create":
		req := c.Create.Request
		if req == "" {
			req = strings.Join(c.Create.Words, " ")
		}
		mode, option := c.Create.Planner, ""
		if strings.TrimSpace(req) != "" && (mode == "" || mode == core.PlanByService) && interactive(g) {
			option = confirmPlannerSetup(cl)
			if option != "" {
				mode = core.PlanByService
			}
		}
		if !g.json && mode == core.PlanByService && option == "" {
			fmt.Fprintln(os.Stderr, "Planning...")
		}
		raw, err = cl.Do("POST", "/v1/drafts", nil, service.DraftRequest{Request: req, Task: c.Create.Task, Planner: mode}, &d)
		if err == nil && d.NextAction.PlannerSetup && option != "" {
			fmt.Fprintln(os.Stderr, "Setting up the planner and planning your workflow...")
			saved := d
			raw, err = retryDraftPlan(cl, d.DraftID, d.Revision, option, &d)
			if err != nil {
				printDraft(os.Stderr, saved)
			}
		}
	case "retry-plan":
		if e := needRevision(c.RetryPlan.Revision); e != nil {
			return e
		}
		option := ""
		if interactive(g) {
			option = confirmPlannerSetup(cl)
		}
		raw, err = retryDraftPlan(cl, c.RetryPlan.Draft, c.RetryPlan.Revision, option, &d)
	case "brief":
		id := url.PathEscape(c.Brief.Draft)
		var b core.AgentBrief
		raw, err = cl.Do("GET", "/v1/drafts/"+id+"/brief", nil, nil, &b)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			in, _ := json.MarshalIndent(b.Input, "", "  ")
			fmt.Fprintf(w, "%s\n## Input\n\n%s\n\n## Submit\n\n%s\n", b.Guide, in, b.Submit)
		})
	case "submit":
		id := url.PathEscape(c.Submit.Draft)
		if e := needRevision(c.Submit.Revision); e != nil {
			return e
		}
		if c.Submit.File == "" {
			return errors.New("-f <workflow.json> is required")
		}
		var data []byte
		if c.Submit.File == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else {
			data, err = os.ReadFile(c.Submit.File)
		}
		if err != nil {
			return err
		}
		var def workflow.Definition
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&def); err != nil {
			return fmt.Errorf("%s is not a valid workflow document: %v", c.Submit.File, err)
		}
		var proposed []tools.Def
		for _, f := range c.Submit.Tool {
			td, terr := readTool(f)
			if terr != nil {
				return terr
			}
			proposed = append(proposed, td)
		}
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/submit", nil, service.DraftSubmit{Revision: c.Submit.Revision, Summary: c.Submit.Summary, Workflow: def, Tools: proposed}, &d)
	case "show":
		id := url.PathEscape(c.Show.Draft)
		raw, err = cl.Do("GET", "/v1/drafts/"+id, nil, nil, &d)
	case "answer":
		id := url.PathEscape(c.Answer.Draft)
		if e := needRevision(c.Answer.Revision); e != nil {
			return e
		}
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/answer", nil, service.DraftAnswer{Revision: c.Answer.Revision, Text: c.Answer.Text}, &d)
	case "recheck":
		id := url.PathEscape(c.Recheck.Draft)
		if e := needRevision(c.Recheck.Revision); e != nil {
			return e
		}
		// For an install action, look the program up on the caller's PATH,
		// which the service (often started by launchd) does not share.
		var program string
		var cur core.DraftView
		if _, e := cl.Do("GET", "/v1/drafts/"+id, nil, nil, &cur); e == nil && cur.NextAction.Install != nil && cur.NextAction.Install.Bin != "" {
			if p, e := exec.LookPath(cur.NextAction.Install.Bin); e == nil {
				program, _ = filepath.Abs(p)
			}
		}
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/recheck", nil, service.DraftAnswer{Revision: c.Recheck.Revision, Program: program}, &d)
	case "require":
		id := url.PathEscape(c.Require.Draft)
		if e := needRevision(c.Require.Revision); e != nil {
			return e
		}
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/require", nil, service.DraftRequire{Revision: c.Require.Revision, Capability: c.Require.Capability, Reason: c.Require.Reason}, &d)
	case "decide":
		id := url.PathEscape(c.Decide.Draft)
		if e := needRevision(c.Decide.Revision); e != nil {
			return e
		}
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/decide", nil, service.DraftDecide{Revision: c.Decide.Revision, Choose: c.Decide.Choose, Decline: c.Decide.Decline}, &d)
	case "register":
		id := url.PathEscape(c.Register.Draft)
		if e := needRevision(c.Register.Revision); e != nil {
			return e
		}
		prepareDraftModels(g, cl, id, c.Register.Revision)
		var res service.RegisterResponse
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/register", nil, service.DraftAnswer{Revision: c.Register.Revision}, &res)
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
			fmt.Fprintf(w, "Next scheduled time: %s\n", fmtNext(r.Task.Task))
		})
	case "test":
		id := url.PathEscape(c.Test.Draft)
		if c.Test.AllowWrites {
			if e := needRevision(c.Test.Revision); e != nil {
				return e
			}
		}
		prepareDraftModels(g, cl, id, c.Test.Revision)
		var res runner.Result
		raw, err = cl.Do("POST", "/v1/drafts/"+id+"/test-run", nil, core.DraftTestOptions{Revision: c.Test.Revision, AllowWrites: c.Test.AllowWrites}, &res)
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
		raw, err = cl.Do("GET", "/v1/drafts", nil, nil, &ds)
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

func confirmPlannerSetup(cl *client.Client) string {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	var setup core.PlannerSetup
	if _, err := cl.DoContext(ctx, "GET", "/v1/providers/planner-setup", nil, nil, &setup); err != nil || setup.Configured {
		return ""
	}
	if setup.Option == "" {
		fmt.Fprintln(os.Stderr, "Sign in with `codex login` or add an API key from the Sagitta dashboard to use service planning.")
		return ""
	}
	fmt.Fprintf(os.Stderr, "Use %s to plan this workflow and remember it as your planner? [y/N] ", setup.Label)
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.EqualFold(strings.TrimSpace(answer), "y") || strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return setup.Option
	}
	return ""
}

func retryDraftPlan(cl *client.Client, id string, revision int, option string, d *core.DraftView) (json.RawMessage, error) {
	return cl.Do("POST", "/v1/drafts/"+url.PathEscape(id)+"/retry-plan", nil,
		service.DraftPlanRetry{Revision: revision, Option: option}, d)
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
	if len(d.RuntimeProviders) > 0 {
		fmt.Fprintln(w, "  runtime accounts:", strings.Join(d.RuntimeProviders, ", "))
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
		if used := d.Planner.ModelUsed; used.Provider != "" {
			fmt.Fprintf(w, "  planner model: %s/%s\n", used.Provider, used.Model)
		}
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
		if used := s.ModelUsed; used.Provider != "" {
			fmt.Fprintf(w, "      model: %s/%s\n", used.Provider, used.Model)
		}
		printCodeActivity(w, s.Calls, s.Logs)
	}
	for _, o := range r.Outputs {
		b, _ := json.Marshal(o)
		fmt.Fprintf(w, "  result: %s\n", b)
	}
}

type providerCmd struct {
	Add       providerAddCmd       `cmd:"" help:"add a provider"`
	Set       providerSetCmd       `cmd:"" help:"change a provider"`
	List      providerListCmd      `cmd:"" help:"list providers"`
	Remove    providerRemoveCmd    `cmd:"" help:"remove a provider"`
	Discover  providerDiscoverCmd  `cmd:"" help:"check local agent sign-in from the service"`
	Inventory providerInventoryCmd `cmd:"" help:"query available models for each account"`
	Routes    providerRoutesCmd    `cmd:"" help:"inspect or set planner and runtime model order"`
	Init      providerInitCmd      `cmd:"" help:"discover models and propose or save both routes"`
	Check     providerCheckCmd     `cmd:"" help:"check runtime provider setup and see any available offer"`
	UseCodex  providerUseCodexCmd  `cmd:"" name:"use-codex" help:"use a signed-in Codex CLI as the runtime provider"`
}

type providerSetCmd struct {
	Name       string `arg:"" help:"provider name"`
	Type       string `default:"anthropic" help:"provider type: anthropic, deepseek, or codex"`
	Model      string `help:"model ID (defaults depend on the provider)"`
	Effort     string `help:"anthropic: low, medium, high, xhigh or max (default: the model's); deepseek: none, low, high or max (default none)"`
	KeyRef     string `name:"key-ref" help:"where the API key lives: env:NAME or keychain:SERVICE (default: the SDK's own lookup for anthropic, env:DEEPSEEK_API_KEY for deepseek)"`
	Key        string `help:"inline API token; stored outside the provider list"`
	ClearToken bool   `name:"clear-token" help:"remove the stored inline token (keeps a key-ref or the SDK's own lookup)"`
	BaseURL    string `name:"base-url" help:"API endpoint override"`
	CLIPath    string `name:"cli-path" help:"absolute path to the Codex CLI, if the service cannot find it"`
	Planner    bool   `help:"use this provider to plan tasks in the service (otherwise your agent session plans)"`
	Runtime    bool   `help:"use this provider for model steps by default"`
}

type providerListCmd struct{}

type providerRemoveCmd struct {
	Name string `arg:"" help:"provider name"`
}

func runProvider(g globals, c *providerCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "provider ")
	switch sub {
	case "add":
		return runProviderAdd(g, &c.Add)
	case "discover":
		return runProviderDiscover(g, &c.Discover)
	case "inventory":
		return runProviderInventory(g, &c.Inventory)
	case "routes":
		return runProviderRoutes(g, &c.Routes)
	case "init":
		return runProviderInit(g, &c.Init)
	case "check":
		return runProviderCheck(g, &c.Check)
	case "use-codex":
		return runProviderUseCodex(g, &c.UseCodex)
	}
	cl := client.New(g.socket())
	var ps core.ProviderSettings
	var raw json.RawMessage
	var err error
	switch sub {
	case "list":
		raw, err = cl.Do("GET", "/v1/providers", nil, nil, &ps)
	case "set":
		req := service.ProviderRequest{ProviderConfig: core.ProviderConfig{Type: c.Set.Type, Model: c.Set.Model, Effort: c.Set.Effort, APIKeyRef: c.Set.KeyRef, BaseURL: c.Set.BaseURL, CLIPath: c.Set.CLIPath}, Token: c.Set.Key, ClearToken: c.Set.ClearToken, Planner: c.Set.Planner, Runtime: c.Set.Runtime}
		raw, err = cl.Do("PUT", "/v1/providers/"+url.PathEscape(c.Set.Name), nil, req, &ps)
	case "remove":
		raw, err = cl.Do("DELETE", "/v1/providers/"+url.PathEscape(c.Remove.Name), nil, nil, &ps)
	default:
		return fmt.Errorf("unknown provider command %q", sub)
	}
	if err != nil {
		return err
	}
	if err := emitRaw(g, raw, func(w io.Writer) { renderProviders(w, ps) }); err != nil {
		return err
	}
	if sub == "remove" {
		return confirmProviderRoles(g, cl, newCLIPrompter())
	}
	return nil
}

type sourceCmd struct {
	Add    sourceAddCmd    `cmd:"" help:"register a fixture source"`
	List   sourceListCmd   `cmd:"" help:"list sources"`
	Remove sourceRemoveCmd `cmd:"" help:"remove a source"`
}

type sourceAddCmd struct {
	Name        string `arg:"" help:"source name"`
	Fixture     string `help:"path of a JSON fixture file (read-only)"`
	Description string `help:"what the source holds, for the planner"`
}

type sourceListCmd struct{}

type sourceRemoveCmd struct {
	Name string `arg:"" help:"source name"`
}

func runSource(g globals, c *sourceCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "source ")
	cl := client.New(g.socket())
	var ss []planner.Source
	var raw json.RawMessage
	var err error
	switch sub {
	case "list":
		raw, err = cl.Do("GET", "/v1/sources", nil, nil, &ss)
	case "add":
		if c.Add.Fixture == "" {
			return errors.New("--fixture is required")
		}
		abs, aerr := filepath.Abs(c.Add.Fixture)
		if aerr != nil {
			return aerr
		}
		raw, err = cl.Do("PUT", "/v1/sources/"+url.PathEscape(c.Add.Name), nil, planner.Source{Type: "fixture", Path: abs, Description: c.Add.Description}, &ss)
	case "remove":
		raw, err = cl.Do("DELETE", "/v1/sources/"+url.PathEscape(c.Remove.Name), nil, nil, &ss)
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

type connectionCmd struct {
	List   connectionListCmd   `cmd:"" help:"list integrations"`
	Set    connectionSetCmd    `cmd:"" help:"sign in to an integration by credential reference"`
	Check  connectionCheckCmd  `cmd:"" help:"check an integration's sign-in"`
	Remove connectionRemoveCmd `cmd:"" help:"sign out of an integration"`
}

type connectionListCmd struct{}

type connectionSetCmd struct {
	Name   string `arg:"" help:"integration name"`
	KeyRef string `name:"key-ref" help:"where the credential lives: env:NAME or keychain:SERVICE"`
	Host   string `help:"the integration's API host, if not the default (for example a GitHub Enterprise server)"`
}

type connectionCheckCmd struct {
	Name string `arg:"" help:"integration name"`
}

type connectionRemoveCmd struct {
	Name string `arg:"" help:"integration name"`
}

func runConnection(g globals, c *connectionCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "connection ")
	cl := client.New(g.socket())
	if sub == "list" {
		var cs []core.ConnectionView
		raw, err := cl.Do("GET", "/v1/connections", nil, nil, &cs)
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
	var name, display string
	switch sub {
	case "set":
		name, display = url.PathEscape(c.Set.Name), c.Set.Name
	case "check":
		name, display = url.PathEscape(c.Check.Name), c.Check.Name
	case "remove":
		name, display = url.PathEscape(c.Remove.Name), c.Remove.Name
	}
	var v core.ConnectionView
	var raw json.RawMessage
	var err error
	switch sub {
	case "set":
		if c.Set.KeyRef == "" {
			return errors.New("--key-ref is required: env:NAME or keychain:SERVICE (store the credential with `security add-generic-password -s SERVICE -a sagitta -w`)")
		}
		raw, err = cl.Do("PUT", "/v1/connections/"+name, nil, core.ConnectionConfig{KeyRef: c.Set.KeyRef, Host: c.Set.Host}, &v)
	case "check":
		raw, err = cl.Do("POST", "/v1/connections/"+name+"/check", nil, nil, &v)
	case "remove":
		raw, err = cl.Do("DELETE", "/v1/connections/"+name, nil, nil, nil)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Signed out of %s. Tasks that use it fail before their code runs until you set it up again.\n", display)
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
