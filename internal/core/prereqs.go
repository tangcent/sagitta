package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tangcent/sagitta/internal/catalog"
	"github.com/tangcent/sagitta/internal/store"
)

const agentInstallGuide = `

## Missing capabilities

If the task needs something that neither the catalog nor a code step can do, look at "installable" in this brief. To ask for one, run the brief's "require" command with the entry's name or one of its capability words and the reason the task needs it. Sagitta then asks the user whether to install it, and where; when the draft comes back to "plan", the conversation says what happened and the new tools are in the catalog. Do not install anything yourself unless the user approves the install action's commands.`

// InstallNeed is an installable capability a draft waits for.
type InstallNeed struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Homepage    string `json:"homepage"`
	Package     string `json:"package"`
	// Bin is the program the installation provides.
	Bin      string            `json:"bin"`
	Reason   string            `json:"reason"`
	Installs []catalog.Install `json:"installs"`
	// Status says what the last check found, once there was one.
	Status string `json:"status,omitempty"`
}

// need is the requirement stored with a draft while the user decides.
type need struct {
	Capability string   `json:"capability"`
	Reason     string   `json:"reason"`
	Candidates []string `json:"candidates"`
	Entry      string   `json:"entry,omitempty"`
}

// installable returns the catalog entries whose MCP server is not
// registered (or was removed).
func (c *Core) installable() []catalog.Entry {
	servers, _ := c.ListMCPServers()
	active := map[string]bool{}
	for _, s := range servers {
		active[s.Name] = !s.Removed
	}
	var out []catalog.Entry
	for _, e := range c.cfg.Catalog {
		if !active[e.Name] {
			out = append(out, e)
		}
	}
	return out
}

// RequireCapability records that the agent planning a draft needs a
// capability that is not installed. One matching catalog entry makes the
// draft wait with an install action; several make it a choice.
func (c *Core) RequireCapability(id string, revision int, capability, reason string) (DraftView, error) {
	if strings.TrimSpace(capability) == "" || strings.TrimSpace(reason) == "" {
		return DraftView{}, errf(CodeInvalid, "both the capability and the reason the task needs it are required")
	}
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	if d.Revision != revision {
		return DraftView{}, c.staleErr(id)
	}
	if d.Body.PlannedBy != PlanByAgent || (d.State != store.DraftNeedsInput && d.State != store.DraftReadyForReview) {
		return DraftView{}, errf(CodeInvalid, "draft %s is %s; capabilities can be required only while your agent session plans it", id, d.State)
	}
	var cur NextAction
	_ = json.Unmarshal(d.Body.NextAction, &cur)
	if d.State == store.DraftNeedsInput && cur.Type != "plan" {
		return DraftView{}, errf(CodeInvalid, "draft %s is waiting for %s first", id, cur.Type)
	}
	active := map[string]bool{}
	for _, s := range c.mustServers() {
		active[s.Name] = !s.Removed
	}
	for _, e := range catalog.Find(c.cfg.Catalog, capability) {
		if active[e.Name] {
			return DraftView{}, errf(CodeInvalid, "%s already provides %s: its tools (mcp.%s.*) are in the catalog; plan with them", e.Title, capability, e.Name)
		}
	}
	if active[strings.ToLower(capability)] {
		return DraftView{}, errf(CodeInvalid, "MCP server %s is already registered: its tools (mcp.%s.*) are in the catalog; plan with them", capability, strings.ToLower(capability))
	}
	found := catalog.Find(c.installable(), capability)
	if len(found) == 0 {
		var names []string
		for _, e := range c.installable() {
			names = append(names, e.Name)
		}
		return DraftView{}, errf(CodeInvalid, "nothing Sagitta can install provides %q (installable: %s); plan without it, or ask the user how to get it", capability, strings.Join(names, ", "))
	}
	n := need{Capability: capability, Reason: reason}
	for _, e := range found {
		n.Candidates = append(n.Candidates, e.Name)
	}
	next := revision + 1
	now := c.now()
	d.State, d.UpdatedAt = store.DraftNeedsInput, now
	d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "agent", Text: fmt.Sprintf("Needs %s: %s", capability, reason), At: now})
	if len(found) == 1 {
		n.Entry = found[0].Name
		d.Body.NextAction, _ = json.Marshal(installAction(d.ID, next, found[0], reason, ""))
	} else {
		a := NextAction{Type: "choose", Options: n.Candidates,
			Message: fmt.Sprintf("The task needs %s (%s). Several things Sagitta can install provide it; choose one, or decline to plan without it.", capability, reason),
			Call:    fmt.Sprintf("sagitta draft decide %s --revision %d --choose <name>", d.ID, next),
			Decline: fmt.Sprintf("sagitta draft decide %s --revision %d --decline", d.ID, next)}
		for _, e := range found {
			a.Candidates = append(a.Candidates, e.Summary())
		}
		d.Body.NextAction, _ = json.Marshal(a)
	}
	d.Body.Need, _ = json.Marshal(n)
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(id)
		}
		return DraftView{}, err
	}
	c.cfg.Logf("draft %s: needs %s (%d candidates)", d.ID, capability, len(found))
	return viewDraft(d), nil
}

func (c *Core) mustServers() []MCPServerView {
	s, _ := c.ListMCPServers()
	return s
}

func installAction(id string, rev int, e catalog.Entry, reason, status string) NextAction {
	var where []string
	for _, in := range e.Installs {
		where = append(where, fmt.Sprintf("%s (%s)", in.Scope, in.Location))
	}
	msg := fmt.Sprintf("The task needs %s: %s. Install %s (%s) %s. Run the commands for one place, then recheck the draft; or decline to plan without it.",
		e.Title, reason, e.Title, e.Package, "only for Sagitta or system-wide: "+strings.Join(where, " or "))
	if status != "" {
		msg = status + " " + msg
	}
	return NextAction{Type: "install", Message: msg, URL: e.Homepage,
		Options: []string{catalog.ScopeSagitta, catalog.ScopeSystem},
		Install: &InstallNeed{Name: e.Name, Title: e.Title, Description: e.Description, Homepage: e.Homepage, Package: e.Package, Bin: e.Bin, Reason: reason, Installs: e.Installs, Status: status},
		Call:    fmt.Sprintf("sagitta draft recheck %s --revision %d", id, rev),
		Decline: fmt.Sprintf("sagitta draft decide %s --revision %d --decline", id, rev)}
}

func (c *Core) draftNeed(d store.Draft) (need, catalog.Entry, error) {
	var n need
	if len(d.Body.Need) == 0 || json.Unmarshal(d.Body.Need, &n) != nil {
		return n, catalog.Entry{}, errf(CodeInvalid, "draft %s is not waiting for an installation decision", d.ID)
	}
	e, _ := catalog.Lookup(c.cfg.Catalog, n.Entry)
	return n, e, nil
}

// DecideDraft records the user's decision on a choose or install action
// for a missing capability: choose one of the candidates, or decline.
func (c *Core) DecideDraft(id string, revision int, choose string, decline bool) (DraftView, error) {
	if (choose == "") == !decline {
		return DraftView{}, errf(CodeInvalid, "give either a choice or a decline")
	}
	d, err := c.loadDraft(id)
	if err != nil {
		return DraftView{}, err
	}
	if d.Revision != revision {
		return DraftView{}, c.staleErr(id)
	}
	var cur NextAction
	_ = json.Unmarshal(d.Body.NextAction, &cur)
	if d.State != store.DraftNeedsInput || (cur.Type != "install" && !(cur.Type == "choose" && len(cur.Candidates) > 0)) {
		return DraftView{}, errf(CodeInvalid, "draft %s is not waiting for an installation decision (next action %s)", id, cur.Type)
	}
	n, _, err := c.draftNeed(d)
	if err != nil {
		return DraftView{}, err
	}
	now := c.now()
	next := revision + 1
	d.UpdatedAt = now
	switch {
	case decline:
		d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "user", At: now,
			Text: fmt.Sprintf("Declined installing anything for %s. Plan without it, or ask how to proceed.", n.Capability)})
		d.Body.Need = nil
		awaitAgent(&d, next)
	default:
		if cur.Type != "choose" {
			return DraftView{}, errf(CodeInvalid, "draft %s is waiting for an installation, not a choice", id)
		}
		ok := false
		for _, cand := range n.Candidates {
			ok = ok || cand == choose
		}
		e, found := catalog.Lookup(c.cfg.Catalog, choose)
		if !ok || !found {
			return DraftView{}, errf(CodeInvalid, "%q is not one of the choices: %s", choose, strings.Join(n.Candidates, ", "))
		}
		n.Entry = choose
		d.Body.Need, _ = json.Marshal(n)
		d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "user", Text: "Chose " + e.Title + " for " + n.Capability + ".", At: now})
		d.Body.NextAction, _ = json.Marshal(installAction(d.ID, next, e, n.Reason, ""))
	}
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(id)
		}
		return DraftView{}, err
	}
	return viewDraft(d), nil
}

// findProgram returns where an entry's program is installed, checking the
// Sagitta-only location, then the caller's hint, the service's PATH and
// ~/.local/bin.
func findProgram(e catalog.Entry, hint string) (string, []string) {
	var looked []string
	executable := func(p string) bool {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			return false
		}
		// Windows has no execute bits; an existing regular file is enough.
		if runtime.GOOS == "windows" {
			return true
		}
		return st.Mode()&0o111 != 0
	}
	for _, in := range e.Installs {
		if in.Path != "" {
			looked = append(looked, in.Path)
			if executable(in.Path) {
				return in.Path, looked
			}
		}
	}
	base := filepath.Base(hint)
	binName := e.Bin
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	if hint != "" && filepath.IsAbs(hint) && (base == e.Bin || base == binName) {
		looked = append(looked, hint)
		if executable(hint) {
			return hint, looked
		}
	}
	if p, err := exec.LookPath(e.Bin); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs, looked
		}
	}
	looked = append(looked, e.Bin+" on the service's PATH")
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", e.Bin)
		looked = append(looked, p)
		if executable(p) {
			return p, looked
		}
	}
	return "", looked
}

// recheckInstall verifies an installation the user says is done and
// registers it as an MCP server. The draft then goes back to the agent
// with the new tools in its catalog.
func (c *Core) recheckInstall(d store.Draft, cur NextAction, hint string) (DraftView, error) {
	n, e, err := c.draftNeed(d)
	if err != nil {
		return DraftView{}, err
	}
	revision := d.Revision
	next := revision + 1
	now := c.now()
	path, looked := findProgram(e, hint)
	var status string
	if path == "" {
		status = fmt.Sprintf("%s is not installed yet (looked for %s).", e.Title, strings.Join(looked, ", "))
	} else {
		sv, err := c.AddMCPServer(context.Background(), MCPServerConfig{Name: e.Name, Command: path, Args: e.Args}, "draft:"+d.ID)
		if err != nil {
			status = fmt.Sprintf("%s was found at %s but did not start as an MCP server: %v.", e.Title, path, err)
		} else {
			var tools []string
			for _, t := range sv.Tools {
				tools = append(tools, t.Ref())
			}
			d.Body.Conversation = append(d.Body.Conversation, store.Turn{Role: "sagitta", At: now,
				Text: fmt.Sprintf("Installed %s at %s for %s. Its tools are now in the catalog: %s.", e.Title, path, n.Capability, strings.Join(tools, ", "))})
			d.Body.Need, d.UpdatedAt = nil, now
			awaitAgent(&d, next)
			if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
				if errors.Is(err, store.ErrStale) {
					return DraftView{}, c.staleErr(d.ID)
				}
				return DraftView{}, err
			}
			c.cfg.Logf("draft %s: %s installed at %s", d.ID, e.Name, path)
			return viewDraft(d), nil
		}
	}
	if cur.Install != nil && cur.Install.Status == status {
		return viewDraft(d), nil // nothing changed; keep the revision
	}
	d.UpdatedAt = now
	d.Body.NextAction, _ = json.Marshal(installAction(d.ID, next, e, n.Reason, status))
	if err := c.cfg.Store.UpdateDraft(&d, revision); err != nil {
		if errors.Is(err, store.ErrStale) {
			return DraftView{}, c.staleErr(d.ID)
		}
		return DraftView{}, err
	}
	return viewDraft(d), nil
}
