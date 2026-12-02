// Package mcp is Sagitta's inbound MCP server: it lets an agent client
// plan, review and register tasks over the Model Context Protocol (stdio
// transport, JSON-RPC 2.0, one message per line).
//
// Every tool call invokes the sagitta CLI with --json and returns its
// output unchanged, so an MCP client and an agent using the CLI directly
// (through the Sagitta skill) see the same draft responses and the same
// next_action, and share the core's revision checks. Free text goes in
// --flag=value form or behind a -- separator. Other positional identifiers
// are checked before being passed to the CLI.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
)

// ProtocolVersions are the MCP revisions this server speaks, newest first.
var ProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// Runner runs the sagitta CLI with args (--json is added) and returns its
// standard output and whether it exited successfully.
type Runner func(ctx context.Context, args []string) (stdout []byte, ok bool, err error)

// Server serves MCP over a reader and writer.
type Server struct {
	Run     Runner
	Version string
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Serve reads requests until in ends. Requests are handled one at a time,
// in order.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	var mu sync.Mutex
	enc := json.NewEncoder(out)
	send := func(r response) {
		mu.Lock()
		defer mu.Unlock()
		r.JSONRPC = "2.0"
		_ = enc.Encode(r)
	}
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			send(response{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: " + err.Error()}})
			continue
		}
		notification := len(req.ID) == 0 || string(req.ID) == "null"
		result, rerr := s.handle(ctx, req)
		if notification {
			continue
		}
		if rerr != nil {
			send(response{ID: req.ID, Error: rerr})
		} else {
			send(response{ID: req.ID, Result: result})
		}
	}
	return sc.Err()
}

func (s *Server) handle(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := ProtocolVersions[0]
		for _, v := range ProtocolVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "sagitta", "version": s.Version},
			"instructions":    Instructions,
		}, nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		list := make([]map[string]any, len(tools))
		for i, t := range tools {
			list[i] = map[string]any{"name": t.Name, "title": t.Title, "description": t.Description, "inputSchema": t.schema(), "annotations": t.annotations()}
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: err.Error()}
		}
		t := lookup(p.Name)
		if t == nil {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool %q", p.Name)}
		}
		return s.call(ctx, t, p.Arguments), nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + req.Method}
}

// call runs one tool. Problems with the call itself and errors from the
// CLI are tool results with isError set, so the agent sees them.
func (s *Server) call(ctx context.Context, t *tool, args map[string]any) map[string]any {
	fail := func(msg string) map[string]any {
		body, _ := json.Marshal(map[string]any{"error": map[string]string{"code": "invalid", "message": msg}})
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(body)}}, "isError": true}
	}
	if args == nil {
		args = map[string]any{}
	}
	a := argReader{args: args}
	dir, err := os.MkdirTemp("", "sagitta-mcp-")
	if err != nil {
		return fail(err.Error())
	}
	defer os.RemoveAll(dir)
	a.dir = dir
	cli := t.Build(&a)
	if a.err != nil {
		return fail(a.err.Error())
	}
	out, ok, err := s.Run(ctx, cli)
	if err != nil {
		return fail("could not run the sagitta CLI: " + err.Error())
	}
	res := map[string]any{"content": []any{map[string]any{"type": "text", "text": string(out)}}}
	var structured any
	if json.Unmarshal(out, &structured) == nil {
		if _, isObject := structured.(map[string]any); !isObject {
			structured = map[string]any{"items": structured}
		}
		res["structuredContent"] = structured
	}
	if !ok {
		res["isError"] = true
	}
	return res
}

// argReader reads tool arguments, keeping the first problem.
type argReader struct {
	args map[string]any
	dir  string
	err  error
	n    int
}

func (a *argReader) fail(format string, v ...any) {
	if a.err == nil {
		a.err = fmt.Errorf(format, v...)
	}
}

func (a *argReader) str(name string, required bool) string {
	v, ok := a.args[name]
	if !ok || v == nil {
		if required {
			a.fail("%s is required", name)
		}
		return ""
	}
	s, ok := v.(string)
	if !ok || (required && s == "") {
		a.fail("%s must be a non-empty string", name)
	}
	return s
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,127}$`)

// id reads an identifier that is passed to the CLI as a positional
// argument, so it can never be read as a flag.
func (a *argReader) id(name string) string {
	s := a.str(name, true)
	if s != "" && !idPattern.MatchString(s) {
		a.fail("%s %q is not a valid identifier", name, s)
	}
	return s
}

func (a *argReader) revision() string {
	v, ok := a.args["revision"].(float64)
	if !ok || v < 1 || v != float64(int(v)) {
		a.fail("revision is required: the revision from the last draft response")
		return "0"
	}
	return strconv.Itoa(int(v))
}

// file writes a JSON argument to a temporary file for the CLI.
func (a *argReader) file(name string, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		a.fail("%s: %v", name, err)
		return ""
	}
	a.n++
	p := filepath.Join(a.dir, fmt.Sprintf("%s-%d.json", name, a.n))
	if err := os.WriteFile(p, b, 0o600); err != nil {
		a.fail("%s: %v", name, err)
	}
	return p
}

func (a *argReader) object(name string, required bool) any {
	v, ok := a.args[name]
	if !ok || v == nil {
		if required {
			a.fail("%s is required", name)
		}
		return nil
	}
	if _, ok := v.(map[string]any); !ok {
		a.fail("%s must be a JSON object", name)
	}
	return v
}
