package main

import (
	"slices"
	"strings"

	"github.com/alecthomas/kong"
)

// parseCLI parses the arguments left after splitGlobals into a fresh command
// tree. main and the parser tests share it, so both see the same rewriting.
func parseCLI(args []string) (*cli, *kong.Context, error) {
	root, p, err := newCLI()
	if err != nil {
		return nil, nil, err
	}
	args, root.MCPServer.command = splitServerCommand(args)
	ctx, err := p.Parse(normalizeFlags(p.Model.Node, args))
	return root, ctx, err
}

// splitServerCommand splits an MCP server's own command line, after "--",
// off "mcp-server add|review" so that kong never sees those arguments.
func splitServerCommand(args []string) (rest, command []string) {
	if len(args) < 2 || (args[0] != "mcp-server" && args[0] != "mcp-servers") ||
		(args[1] != "add" && args[1] != "review") {
		return args, nil
	}
	for i := 2; i < len(args); i++ {
		if args[i] == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

// normalizeFlags rewrites every known flag to "--name" or "--name=value", so
// that the forms Go's flag package accepted keep working under kong: one or
// two dashes (-wait, --wait), a value after "=" on a short flag (-f=x), and
// a separate value that itself starts with "-" (--text "-1 day"). Flags are
// looked up on the command reached so far, its parents and its default
// subcommand. Unknown tokens are left for kong to report.
func normalizeFlags(root *kong.Node, args []string) []string {
	node := root
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) < 2 || a[0] != '-' {
			if child := childCommand(node, a); child != nil {
				node = child
			}
			out = append(out, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(a[1:], "-"), "=")
		f := findFlag(node, name)
		if f == nil {
			// Report "-nope" as the unknown flag --nope, not as -n.
			if len(a) > 2 && a[1] != '-' {
				a = "-" + a
			}
			out = append(out, a)
			continue
		}
		switch {
		case hasValue:
			out = append(out, "--"+f.Name+"="+value)
		case !f.IsBool() && i+1 < len(args):
			out = append(out, "--"+f.Name+"="+args[i+1])
			i++
		default:
			out = append(out, "--"+f.Name)
		}
	}
	return out
}

func childCommand(n *kong.Node, name string) *kong.Node {
	for _, c := range n.Children {
		if c.Type == kong.CommandNode && (c.Name == name || slices.Contains(c.Aliases, name)) {
			return c
		}
	}
	return nil
}

func findFlag(n *kong.Node, name string) *kong.Flag {
	if name == "" {
		return nil
	}
	if n.DefaultCmd != nil {
		if f := flagIn(n.DefaultCmd, name); f != nil {
			return f
		}
	}
	for ; n != nil; n = n.Parent {
		if f := flagIn(n, name); f != nil {
			return f
		}
	}
	return nil
}

func flagIn(n *kong.Node, name string) *kong.Flag {
	for _, f := range n.Flags {
		if f.Name == name || slices.Contains(f.Aliases, name) ||
			(len(name) == 1 && f.Short == rune(name[0])) {
			return f
		}
	}
	return nil
}
