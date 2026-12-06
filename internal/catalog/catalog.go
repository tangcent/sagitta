// Package catalog is the small curated list of capabilities Sagitta can
// offer to install when a draft needs one that is not available. Each
// entry is an MCP server with a pinned package version and two ways to
// install it: only for Sagitta, inside Sagitta's data folder, or
// system-wide, where other programs can use it too.
//
// Sagitta never downloads or installs anything itself. The install action
// shows the commands; the user runs them (or approves an agent running
// them), and Sagitta then verifies the program and registers it.
package catalog

import (
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Scopes of an installation.
const (
	ScopeSagitta = "sagitta"
	ScopeSystem  = "system"
)

// Install is one way to install an entry.
type Install struct {
	Scope    string   `json:"scope"`
	Location string   `json:"location"`
	Commands []string `json:"commands"`
	// Path is where the program will be. Empty means it is looked up by
	// Bin on the PATH.
	Path string `json:"path,omitempty"`
	Note string `json:"note,omitempty"`
}

// Entry is one installable capability.
type Entry struct {
	// Name is also the name the MCP server is registered under.
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Homepage    string   `json:"homepage"`
	Provides    []string `json:"provides"`
	// Package is what is installed, with its pinned version.
	Package string `json:"package"`
	// Bin is the program's name; Args are passed when Sagitta starts it.
	Bin      string    `json:"bin"`
	Args     []string  `json:"args,omitempty"`
	Installs []Install `json:"installs"`
}

// Summary is what a planner sees about an installable entry.
type Summary struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Provides    []string `json:"provides"`
}

// Summary returns the planner's view of e.
func (e Entry) Summary() Summary {
	return Summary{Name: e.Name, Title: e.Title, Description: e.Description, Provides: e.Provides}
}

// Matches reports whether e provides capability: its name or one of its
// capability words, compared without case.
func (e Entry) Matches(capability string) bool {
	c := strings.ToLower(strings.TrimSpace(capability))
	if c == "" {
		return false
	}
	if c == e.Name {
		return true
	}
	for _, p := range e.Provides {
		if p == c {
			return true
		}
	}
	return false
}

// Find returns the entries that provide capability, sorted by name.
func Find(entries []Entry, capability string) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.Matches(capability) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// Lookup returns the entry named name.
func Lookup(entries []Entry, name string) (Entry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// pypi builds an entry for a Python MCP server from PyPI. For Sagitta only
// it goes in its own virtual environment under toolsDir; system-wide it
// is installed with pipx, which puts the program on the PATH.
func pypi(toolsDir, name, title, desc, home, pkg, version, bin string, provides ...string) Entry {
	venv := filepath.Join(toolsDir, name)
	spec := pkg + "==" + version
	python, pip, program := "python3", filepath.Join(venv, "bin", "pip"), filepath.Join(venv, "bin", bin)
	note := "Needs Python 3.10 or later (check with `python3 --version`). Only Sagitta uses this copy; remove the folder to uninstall."
	systemNote := "Other programs can use it too. Needs pipx (`brew install pipx`)."
	if runtime.GOOS == "windows" {
		python = "python"
		pip = filepath.Join(venv, "Scripts", "pip.exe")
		program = filepath.Join(venv, "Scripts", bin+".exe")
		note = "Needs Python 3.10 or later (check with `python --version`). Only Sagitta uses this copy; remove the folder to uninstall."
		systemNote = "Other programs can use it too. Needs pipx (`pip install --user pipx`)."
	}
	return Entry{Name: name, Title: title, Description: desc, Homepage: home, Provides: provides,
		Package: "PyPI " + spec, Bin: bin,
		Installs: []Install{
			{Scope: ScopeSagitta, Location: venv,
				Commands: []string{
					python + " -m venv " + shellQuote(venv),
					shellQuote(pip) + " install " + spec,
				},
				Path: program,
				Note: note},
			{Scope: ScopeSystem, Location: "pipx (usually ~/.local/bin)",
				Commands: []string{"pipx install " + spec},
				Note:     systemNote},
		}}
}

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + s + `"`
	}
	if !strings.ContainsAny(s, " '\"$`\\") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Curated returns the built-in catalog. toolsDir is where installs for
// Sagitta only go. Versions are pinned to releases at least two weeks old
// when the entry was last updated.
func Curated(toolsDir string) []Entry {
	const servers = "https://github.com/modelcontextprotocol/servers/tree/main/src/"
	return []Entry{
		pypi(toolsDir, "fetch", "Fetch", "Fetch a web page and return it as Markdown or raw text.", servers+"fetch",
			"mcp-server-fetch", "2026.11.11", "mcp-server-fetch", "fetch", "web", "http", "url", "webpage"),
		pypi(toolsDir, "git", "Git", "Read, search and change local Git repositories: status, log, diff, branches and commits.", servers+"git",
			"mcp-server-git", "2026.11.11", "mcp-server-git", "git", "repository", "commits"),
		pypi(toolsDir, "time", "Time", "Current time and time zone conversions.", servers+"time",
			"mcp-server-time", "2026.11.11", "mcp-server-time", "time", "timezone"),
	}
}
