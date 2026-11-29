package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/cliint"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/tools"
	"github.com/tangcent/sagitta/internal/workflow"
)

// registry returns the operation catalog: built-in operations, the
// curated command-line operations, the tools of every registered MCP
// server version, and every published tool
// version. It is rebuilt after a tool is published.
func (c *Core) registry() (*ops.Registry, error) {
	c.tmu.Lock()
	defer c.tmu.Unlock()
	if c.reg != nil {
		return c.reg, nil
	}
	rows, err := c.cfg.Store.ListToolVersions()
	if err != nil {
		return nil, err
	}
	vs := make([]tools.Version, 0, len(rows))
	for _, r := range rows {
		var d tools.Def
		if err := json.Unmarshal(r.Definition, &d); err != nil {
			return nil, fmt.Errorf("tool %s@%d: %w", r.Name, r.Version, err)
		}
		vs = append(vs, tools.Version{Def: d, Version: r.Version, Hash: r.Hash, ApprovedBy: r.ApprovedBy})
	}
	base, err := c.withMCPServers(cliint.Extend(c.cfg.Ops, c.cfg.CLIDirs))
	if err != nil {
		return nil, err
	}
	if err := c.addSkills(base); err != nil {
		return nil, err
	}
	c.reg = tools.Extend(base, vs)
	return c.reg, nil
}

// planningOperations is the discovery view. Launch details belong in
// human review, and revoked MCP capabilities stay visible only to the
// registry so approved workflows can report why they can no longer run.
// Operations the edited workflow already pins stay visible so an edit can
// keep them unchanged.
func planningOperations(reg *ops.Registry, pinned map[string]bool) []workflow.OpSpec {
	specs := reg.List()
	out := make([]workflow.OpSpec, 0, len(specs))
	for _, spec := range specs {
		// Keep legacy pins executable while new plans discover one argument-based adapter.
		if spec.Ref() == "cli.gh.api_get@1" && !pinned[spec.Ref()] {
			continue
		}
		if spec.MCP != nil {
			if spec.MCP.Removed {
				continue
			}
			mcp := *spec.MCP
			mcp.Command = ""
			spec.MCP = &mcp
		}
		if spec.CLI != nil {
			cli := *spec.CLI
			cli.Command = ""
			spec.CLI = &cli
		}
		out = append(out, spec)
	}
	return out
}

func (c *Core) invalidateRegistry() {
	c.tmu.Lock()
	c.reg = nil
	c.tmu.Unlock()
}

// ToolView is one published tool version.
type ToolView struct {
	Name        string          `json:"name"`
	Version     int             `json:"version"`
	Latest      bool            `json:"latest"`
	Description string          `json:"description"`
	Effect      workflow.Effect `json:"effect"`
	Definition  tools.Def       `json:"definition"`
	ContentHash string          `json:"content_hash"`
	ApprovedBy  string          `json:"approved_by"`
	CreatedAt   time.Time       `json:"created_at"`
	Review      tools.Review    `json:"review"`
}

// ListTools returns every published tool version, grouped by name with
// the newest version first.
func (c *Core) ListTools() ([]ToolView, error) {
	rows, err := c.cfg.Store.ListToolVersions()
	if err != nil {
		return nil, err
	}
	reg, err := c.registry()
	if err != nil {
		return nil, err
	}
	latest := map[string]int{}
	for _, r := range rows {
		if r.Version > latest[r.Name] {
			latest[r.Name] = r.Version
		}
	}
	out := make([]ToolView, 0, len(rows))
	for _, r := range rows {
		var d tools.Def
		_ = json.Unmarshal(r.Definition, &d)
		rev := tools.BuildReview(d, r.Version, reg)
		out = append(out, ToolView{Name: r.Name, Version: r.Version, Latest: latest[r.Name] == r.Version, Description: d.Description,
			Effect: rev.Effect, Definition: d, ContentHash: r.Hash, ApprovedBy: r.ApprovedBy, CreatedAt: r.CreatedAt, Review: rev})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Version > out[j].Version
	})
	return out, nil
}

// GetTool returns one tool version: "name@version", or "name" for the
// latest.
func (c *Core) GetTool(ref string) (ToolView, error) {
	name, ver := workflow.SplitOp(ref)
	all, err := c.ListTools()
	if err != nil {
		return ToolView{}, err
	}
	for _, t := range all {
		if t.Name == name && ((ver == "" && t.Latest) || strconv.Itoa(t.Version) == ver) {
			return t, nil
		}
	}
	return ToolView{}, errf(CodeNotFound, "tool %q not found", ref)
}

// ToolProposal is a tool version checked against a catalog. Existing means an
// identical latest version is already published, so nothing new is stored.
type ToolProposal struct {
	Def      tools.Def    `json:"definition"`
	Version  int          `json:"version"`
	Existing bool         `json:"existing,omitempty"`
	Review   tools.Review `json:"review"`
}

// propose validates tool definitions in order and returns the catalog
// extended with them, so later tools and the workflow can use them.
func (c *Core) propose(defs []tools.Def) (*ops.Registry, []ToolProposal, error) {
	reg, err := c.registry()
	if err != nil {
		return nil, nil, err
	}
	ext := reg.Clone()
	var out []ToolProposal
	var problems []string
	seen := map[string]bool{}
	for _, d := range defs {
		if seen[d.Name] {
			problems = append(problems, fmt.Sprintf("tool %s: proposed twice", d.Name))
			continue
		}
		seen[d.Name] = true
		// A published version was approved under the rules of its time.
		// Resubmitting it unchanged reuses that version without re-checking
		// it, so stricter effect rules do not block edits to drafts that use it.
		if spec, ok := ext.Lookup(d.Name, ""); ok && spec.Tool != nil && spec.Tool.ContentHash == tools.Hash(d) {
			v, _ := strconv.Atoi(spec.Version)
			out = append(out, ToolProposal{Def: d, Version: v, Existing: true, Review: tools.BuildReview(d, v, ext)})
			continue
		}
		norm, err := tools.Validate(d, ext, c.cfg.Ops.Has)
		if err != nil {
			var ve *workflow.ValidationError
			if errors.As(err, &ve) {
				for _, p := range ve.Problems {
					problems = append(problems, fmt.Sprintf("tool %s: %s", d.Name, p))
				}
			} else {
				problems = append(problems, fmt.Sprintf("tool %s: %v", d.Name, err))
			}
			continue
		}
		if spec, ok := ext.Lookup(norm.Name, ""); ok && spec.Tool != nil && spec.Tool.ContentHash == tools.Hash(norm) {
			v, _ := strconv.Atoi(spec.Version)
			out = append(out, ToolProposal{Def: norm, Version: v, Existing: true, Review: tools.BuildReview(norm, v, ext)})
			continue
		}
		next := 1
		if spec, ok := ext.Lookup(norm.Name, ""); ok {
			v, _ := strconv.Atoi(spec.Version)
			next = v + 1
		}
		out = append(out, ToolProposal{Def: norm, Version: next, Review: tools.BuildReview(norm, next, ext)})
		ext.Register(tools.Op(norm, next, ext))
	}
	if len(problems) > 0 {
		return nil, nil, &Error{Code: CodeInvalid, Message: "invalid tool:\n  - " + strings.Join(problems, "\n  - ")}
	}
	return ext, out, nil
}

// ReviewTool validates a tool definition and describes the version it
// would become, without storing anything.
func (c *Core) ReviewTool(d tools.Def) (tools.Review, bool, error) {
	_, ps, err := c.propose([]tools.Def{d})
	if err != nil {
		return tools.Review{}, false, err
	}
	return ps[0].Review, ps[0].Existing, nil
}

// CreateTool publishes and approves a new tool version. An identical
// latest version is returned instead of adding a copy.
func (c *Core) CreateTool(d tools.Def, approvedBy string) (ToolView, bool, error) {
	_, ps, err := c.propose([]tools.Def{d})
	if err != nil {
		return ToolView{}, false, err
	}
	return c.publish(ps[0], approvedBy)
}

func (c *Core) publish(p ToolProposal, approvedBy string) (ToolView, bool, error) {
	if !p.Existing {
		raw, _ := json.Marshal(p.Def)
		if _, _, err := c.cfg.Store.AddToolVersion(p.Def.Name, raw, tools.Hash(p.Def), approvedBy, p.Version, c.now()); err != nil {
			return ToolView{}, false, wrapStore(err, "tool")
		}
		c.invalidateRegistry()
		c.cfg.Logf("tool %s@%d published (approved by %s)", p.Def.Name, p.Version, approvedBy)
	}
	t, err := c.GetTool(fmt.Sprintf("%s@%d", p.Def.Name, p.Version))
	return t, !p.Existing, err
}

// pinnedOperations lists the operation references a workflow uses in its
// steps, its poll check and its code steps' permissions.
func pinnedOperations(def *workflow.Definition) map[string]bool {
	out := map[string]bool{}
	if def == nil {
		return out
	}
	steps := def.Steps
	if def.Trigger.Poll != nil {
		steps = append([]workflow.Step{def.Trigger.Poll.Check}, steps...)
	}
	for _, s := range steps {
		if s.Op != "" {
			out[s.Op] = true
		}
		if s.Code != nil {
			for _, op := range s.Code.Permissions.Ops {
				out[op] = true
			}
		}
	}
	return out
}
