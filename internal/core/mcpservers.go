package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"time"

	"github.com/tangcent/sagitta/internal/mcpclient"
	"github.com/tangcent/sagitta/internal/mcptools"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/workflow"
)

// listTimeout bounds starting a server and listing its tools.
const listTimeout = 30 * time.Second

func (c *Core) mcpVersions() ([]mcptools.Version, error) {
	rows, err := c.cfg.Store.ListMCPServerVersions()
	if err != nil {
		return nil, err
	}
	out := make([]mcptools.Version, 0, len(rows))
	for _, r := range rows {
		var cfg mcptools.Config
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return nil, fmt.Errorf("MCP server %s v%d: %w", r.Name, r.Version, err)
		}
		out = append(out, mcptools.Version{Config: cfg, Version: r.Version, Removed: r.Removed})
	}
	return out, nil
}

func (c *Core) withMCPServers(base *ops.Registry) (*ops.Registry, error) {
	vs, err := c.mcpVersions()
	if err != nil {
		return nil, err
	}
	reg, skipped := mcptools.Extend(base, vs, model.ResolveSecret)
	for _, s := range skipped {
		c.cfg.Logf("MCP tool skipped: %s", s)
	}
	return reg, nil
}

// MCPServerConfig is what the user gives to add a server.
type MCPServerConfig struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// MCPServerView is a server version with its tools as catalog entries.
type MCPServerView struct {
	Name       string            `json:"name"`
	Version    int               `json:"version"`
	Latest     bool              `json:"latest"`
	Removed    bool              `json:"removed,omitempty"`
	Command    string            `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	Tools      []workflow.OpSpec `json:"tools"`
	ApprovedBy string            `json:"approved_by,omitempty"`
	CreatedAt  time.Time         `json:"created_at,omitzero"`
	// Created is false when the server's content matched its latest
	// version, which is returned instead of a new one.
	Created bool `json:"created"`
}

func viewServer(v mcptools.Version) MCPServerView {
	out := MCPServerView{Name: v.Config.Name, Version: v.Version, Removed: v.Removed, Command: v.Config.CommandLine(), Env: v.Config.Env, Tools: []workflow.OpSpec{}}
	for _, t := range v.Config.Tools {
		out.Tools = append(out.Tools, mcptools.Spec(v, t))
	}
	sort.Slice(out.Tools, func(a, b int) bool { return out.Tools[a].Name < out.Tools[b].Name })
	return out
}

// inspectServer starts a server and lists its tools.
func (c *Core) inspectServer(ctx context.Context, in MCPServerConfig) (mcptools.Config, error) {
	cfg := mcptools.Config{Name: in.Name, Command: in.Command, Args: in.Args, Env: in.Env}
	if cfg.Command != "" && !filepath.IsAbs(cfg.Command) {
		p, err := exec.LookPath(cfg.Command)
		if err != nil {
			return cfg, errf(CodeInvalid, "command %q not found: %v", cfg.Command, err)
		}
		if cfg.Command, err = filepath.Abs(p); err != nil {
			return cfg, err
		}
	}
	if err := cfg.Validate(); err != nil {
		return cfg, &Error{Code: CodeInvalid, Message: "invalid MCP server: " + err.Error()}
	}
	cmd, err := cfg.StartCommand(model.ResolveSecret)
	if err != nil {
		return cfg, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	cl, err := mcpclient.Start(ctx, cmd)
	if err != nil {
		return cfg, errf(CodeInvalid, "MCP server %s did not start: %v", cfg.Name, err)
	}
	defer cl.Close()
	if cfg.Tools, err = cl.ListTools(ctx); err != nil {
		return cfg, errf(CodeInvalid, "MCP server %s: %v", cfg.Name, err)
	}
	if len(cfg.Tools) == 0 {
		return cfg, errf(CodeInvalid, "MCP server %s offers no tools", cfg.Name)
	}
	return cfg, nil
}

// ReviewMCPServer starts a server and shows the catalog entries its tools
// would become, without registering anything.
func (c *Core) ReviewMCPServer(ctx context.Context, in MCPServerConfig) (MCPServerView, error) {
	cfg, err := c.inspectServer(ctx, in)
	if err != nil {
		return MCPServerView{}, err
	}
	next, err := c.nextServerVersion(cfg)
	if err != nil {
		return MCPServerView{}, err
	}
	v := viewServer(mcptools.Version{Config: cfg, Version: next})
	v.Latest = true
	return v, nil
}

func (c *Core) nextServerVersion(cfg mcptools.Config) (int, error) {
	vs, err := c.mcpVersions()
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, v := range vs {
		if v.Config.Name == cfg.Name && v.Version > latest {
			latest = v.Version
			if mcptools.Hash(v.Config) == mcptools.Hash(cfg) {
				return v.Version, nil
			}
		}
	}
	return latest + 1, nil
}

// AddMCPServer starts a server, lists its tools and registers them as a
// new server version, approved by approvedBy. Adding a server is
// approving it to run as the user whenever a task calls one of its tools.
func (c *Core) AddMCPServer(ctx context.Context, in MCPServerConfig, approvedBy string) (MCPServerView, error) {
	cfg, err := c.inspectServer(ctx, in)
	if err != nil {
		return MCPServerView{}, err
	}
	return c.storeServer(cfg, approvedBy)
}

func (c *Core) storeServer(cfg mcptools.Config, approvedBy string) (MCPServerView, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return MCPServerView{}, err
	}
	ver, reused, err := c.cfg.Store.AddMCPServerVersion(cfg.Name, raw, mcptools.Hash(cfg), approvedBy, c.now())
	if err != nil {
		return MCPServerView{}, err
	}
	c.invalidateRegistry()
	if !reused {
		c.cfg.Logf("MCP server %s v%d added (%d tools, approved by %s)", cfg.Name, ver, len(cfg.Tools), approvedBy)
	}
	v, err := c.GetMCPServer(cfg.Name)
	if err != nil {
		return v, err
	}
	v.Created = !reused
	return v, nil
}

// RefreshMCPServer lists the latest version's tools again with the same
// command. If they changed, it adds a version; tasks keep the version
// they pinned until they are edited and approved again.
func (c *Core) RefreshMCPServer(ctx context.Context, name, approvedBy string) (MCPServerView, error) {
	cur, err := c.GetMCPServer(name)
	if err != nil {
		return cur, err
	}
	vs, err := c.mcpVersions()
	if err != nil {
		return MCPServerView{}, err
	}
	var latest mcptools.Config
	for _, v := range vs {
		if v.Config.Name == name && v.Version == cur.Version {
			latest = v.Config
		}
	}
	cfg, err := c.inspectServer(ctx, MCPServerConfig{Name: name, Command: latest.Command, Args: latest.Args, Env: latest.Env})
	if err != nil {
		return MCPServerView{}, err
	}
	return c.storeServer(cfg, approvedBy)
}

// RemoveMCPServer removes a server. Its tools leave the catalog for new
// workflows, and runs of tasks that pin them fail with the reason.
func (c *Core) RemoveMCPServer(name string) error {
	ok, err := c.cfg.Store.RemoveMCPServer(name, c.now())
	if err != nil {
		return err
	}
	if !ok {
		return errf(CodeNotFound, "no MCP server %q is registered", name)
	}
	c.invalidateRegistry()
	c.cfg.Logf("MCP server %s removed", name)
	return nil
}

// ListMCPServers returns the latest version of each server.
func (c *Core) ListMCPServers() ([]MCPServerView, error) {
	vs, err := c.mcpVersions()
	if err != nil {
		return nil, err
	}
	latest := map[string]mcptools.Version{}
	for _, v := range vs {
		if v.Version > latest[v.Config.Name].Version {
			latest[v.Config.Name] = v
		}
	}
	out := []MCPServerView{}
	for _, v := range latest {
		sv := viewServer(v)
		sv.Latest = true
		out = append(out, sv)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// GetMCPServer returns the latest version of a server.
func (c *Core) GetMCPServer(name string) (MCPServerView, error) {
	rows, err := c.cfg.Store.ListMCPServerVersions()
	if err != nil {
		return MCPServerView{}, err
	}
	vs, err := c.mcpVersions()
	if err != nil {
		return MCPServerView{}, err
	}
	for i := len(vs) - 1; i >= 0; i-- {
		if vs[i].Config.Name == name {
			v := viewServer(vs[i])
			v.Latest, v.ApprovedBy, v.CreatedAt = true, rows[i].ApprovedBy, rows[i].CreatedAt
			return v, nil
		}
	}
	return MCPServerView{}, errf(CodeNotFound, "no MCP server %q is registered", name)
}
