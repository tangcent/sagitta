package testutil

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// FakeMCPArg marks a test binary started as a fake MCP server:
// <test binary> fake-mcp <dir>. The fake keeps its state in dir:
// "variant" (read at start) changes its tools, and every tool call is
// appended to "calls" as one JSON line.
const FakeMCPArg = "fake-mcp"

// RunFakeMCPIfAsked serves the fake MCP server and exits when the process
// was started as one. Call it first in TestMain.
func RunFakeMCPIfAsked() {
	if len(os.Args) < 3 || os.Args[1] != FakeMCPArg {
		return
	}
	if err := serveFakeMCP(os.Args[2], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fake mcp:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// FakeMCPCalls returns the tool calls the fake received.
func FakeMCPCalls(dir string) []map[string]any {
	b, _ := os.ReadFile(dir + "/calls")
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		json.Unmarshal([]byte(l), &m)
		out = append(out, m)
	}
	return out
}

func fakeTools(variant string) []map[string]any {
	ro := true
	list := map[string]any{
		"name": "list_issues", "description": "List open issues in a project.",
		"inputSchema":  map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}}, "required": []string{"project"}},
		"outputSchema": map[string]any{"type": "object", "properties": map[string]any{"issues": map[string]any{"type": "array"}, "count": map[string]any{"type": "number"}}},
		"annotations":  map[string]any{"readOnlyHint": ro},
	}
	if variant == "changed" {
		list["description"] = "List open issues in a project, now with labels."
	}
	tools := []map[string]any{
		list,
		{"name": "create-issue", "description": "Open an issue.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"}}, "required": []string{"project", "title"}}},
		{"name": "show_env", "description": "Report which environment variables the server sees.",
			"inputSchema": map[string]any{"type": "object"}, "annotations": map[string]any{"readOnlyHint": ro}},
	}
	if variant == "dropped" {
		tools = tools[1:]
	}
	return tools
}

func serveFakeMCP(dir string, in io.Reader, out io.Writer) error {
	variant := ""
	if b, err := os.ReadFile(dir + "/variant"); err == nil {
		variant = strings.TrimSpace(string(b))
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return err
		}
		if len(req.ID) == 0 {
			continue
		}
		reply := func(result any) { enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) }
		switch req.Method {
		case "initialize":
			// Servers may send notifications at any time; the client must
			// skip them.
			enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{"level": "info", "data": "starting"}})
			reply(map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake", "version": "1"}})
		case "tools/list":
			reply(map[string]any{"tools": fakeTools(variant)})
		case "tools/call":
			line, _ := json.Marshal(map[string]any{"tool": req.Params.Name, "arguments": req.Params.Arguments})
			f, _ := os.OpenFile(dir+"/calls", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			f.Write(append(line, '\n'))
			f.Close()
			switch req.Params.Name {
			case "list_issues":
				if req.Params.Arguments["project"] == "broken" {
					reply(map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "project broken does not exist"}}})
					continue
				}
				issues := []any{map[string]any{"id": "I-1", "title": "Crash on start"}, map[string]any{"id": "I-2", "title": "Typo"}}
				reply(map[string]any{"structuredContent": map[string]any{"issues": issues, "count": 2},
					"content": []any{map[string]any{"type": "text", "text": "2 open issues"}}})
			case "create-issue":
				reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf(`{"id":"I-3","title":%q}`, req.Params.Arguments["title"])}}})
			case "show_env":
				var names []string
				for _, kv := range os.Environ() {
					names = append(names, strings.SplitN(kv, "=", 2)[0])
				}
				sort.Strings(names)
				reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": strings.Join(names, ",") + ";token=" + os.Getenv("FAKE_TOKEN")}}})
			}
		default:
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "no"}})
		}
	}
	return sc.Err()
}
