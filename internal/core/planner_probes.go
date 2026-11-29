package core

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/tangcent/sagitta/internal/cliint"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/workflow"
)

func (c *Core) probePlannerCapability(ctx context.Context, req planner.ProbeRequest) planner.ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res := planner.ProbeResult{ProbeRequest: req}
	switch req.Kind {
	case "cli":
		if in, ok := cliint.Lookup(req.Ref); ok {
			res.Status, res.Detail = cliint.Probe(ctx, in, c.cfg.CLIDirs, req.Args)
			return res
		}
	case "skill":
		if len(req.Args) == 0 {
			name, version := workflow.SplitOp(req.Ref)
			n, err := strconv.Atoi(version)
			if err == nil && n > 0 {
				skill, err := c.GetSkill(name, n)
				if err == nil && !skill.Removed {
					if _, err := c.skillFile(ctx, req.Ref, "SKILL.md"); err == nil {
						res.Status, res.Detail = "available", "The stored skill instructions are readable. Inspect the listed instructions to choose an operation."
						return res
					}
				}
			}
		}
	case "mcp":
		if len(req.Args) == 0 {
			res.Status, res.Detail = c.probeMCPDeclaration(ctx, req.Ref)
			return res
		}
	case "connection":
		if len(req.Args) == 0 {
			view, err := c.CheckConnection(ctx, req.Ref)
			if err == nil {
				res.Status, res.Detail = view.Status, view.Reason
				return res
			}
		}
	}
	res.Status, res.Detail = "unavailable", "Use an exact reference from the planning catalog. Only CLI probes accept args."
	return res
}

func (c *Core) probeMCPDeclaration(ctx context.Context, ref string) (string, string) {
	reg, err := c.registry()
	if err != nil {
		return "unavailable", "Could not read the operation catalog."
	}
	name, version := workflow.SplitOp(ref)
	spec, ok := reg.Lookup(name, version)
	if version == "" || !ok || spec.MCP == nil || spec.MCP.Removed {
		return "unavailable", "The pinned MCP operation is not registered."
	}
	servers, err := c.mcpVersions()
	if err != nil {
		return "unavailable", "Could not read MCP registrations."
	}
	for _, server := range servers {
		cfg := server.Config
		if cfg.Name != spec.MCP.Server || server.Version != spec.MCP.ServerVersion || server.Removed {
			continue
		}
		live, err := c.inspectServer(ctx, MCPServerConfig{Name: cfg.Name, Command: cfg.Command, Args: cfg.Args, Env: cfg.Env})
		if err != nil {
			return "unavailable", "The registered MCP server could not start or list tools."
		}
		for _, pinned := range cfg.Tools {
			if pinned.Name != spec.MCP.Tool {
				continue
			}
			for _, tool := range live.Tools {
				if tool.Name == pinned.Name && tool.Hash() == pinned.Hash() {
					return "available", "The live server lists the pinned tool with its expected declaration. Calling the tool requires workflow review."
				}
			}
		}
		return "changed", fmt.Sprintf("The live declaration changed. Ask the user to refresh the %s MCP registration.", cfg.Name)
	}
	return "unavailable", "The pinned MCP server is not registered."
}
