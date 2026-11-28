// Package mcpclient is Sagitta's outbound MCP client: it starts a
// registered stdio MCP server, lists its tools and calls them.
package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ProtocolVersion is the MCP revision the client asks for.
const ProtocolVersion = "2025-06-18"

// stderrKeep bounds the server output kept for error messages.
const stderrKeep = 4 << 10

// Command says how to start a server.
type Command struct {
	Path string
	Args []string
	// Env is the server's whole environment; nothing is inherited.
	Env []string
	Dir string
}

// Tool is one tool a server offers.
type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  *Annotations    `json:"annotations,omitempty"`
}

// Annotations are the server's hints about a tool. They are claims by
// the server, used to describe the tool at review, not to enforce
// anything.
type Annotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Hash identifies a tool definition, so a run can tell that the server
// changed the tool since it was approved.
func (t Tool) Hash() string {
	b, _ := json.Marshal(struct {
		Name, Description string
		In, Out           json.RawMessage
		A                 *Annotations
	}{t.Name, t.Description, canonical(t.InputSchema), canonical(t.OutputSchema), t.Annotations})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func canonical(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	b, _ := json.Marshal(v) // map keys sorted
	return b
}

// Content is one content block of a tool result.
type Content struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// CallResult is a tool call's result.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// Text joins the result's text blocks.
func (r CallResult) Text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Client is a session with one running server.
type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan []byte
	done   chan struct{}
	stderr *tail
	mu     sync.Mutex
	nextID int
	Server struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
}

// Start launches the server and initializes the session. The server is
// stopped when ctx ends or Close is called.
func Start(ctx context.Context, c Command) (*Client, error) {
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env, cmd.Dir = c.Env, c.Dir
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cl := &Client{cmd: cmd, stdin: stdin, lines: make(chan []byte, 16), done: make(chan struct{}), stderr: &tail{}}
	cmd.Stderr = cl.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", c.Path, err)
	}
	go func() {
		defer close(cl.done)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for sc.Scan() {
			cl.lines <- append([]byte(nil), sc.Bytes()...)
		}
	}()
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := cl.request(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "sagitta", "version": "0.4"},
	}, &init); err != nil {
		cl.Close()
		return nil, err
	}
	cl.Server.Name, cl.Server.Version = init.ServerInfo.Name, init.ServerInfo.Version
	if err := cl.notify("notifications/initialized"); err != nil {
		cl.Close()
		return nil, err
	}
	return cl, nil
}

// Close stops the server.
func (c *Client) Close() error {
	c.stdin.Close()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Kill()
	}
	_ = c.cmd.Wait()
	return nil
}

// ListTools returns every tool, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for page := 0; page < 100; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.request(ctx, "tools/list", params, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return nil, errors.New("tools/list: too many pages")
}

// CallTool calls a tool.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (CallResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	var res CallResult
	err := c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res)
	return res, err
}

func (c *Client) notify(method string) error {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	_, err := c.stdin.Write(append(b, '\n'))
	return err
}

func (c *Client) request(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if _, err := c.stdin.Write(append(b, '\n')); err != nil {
		return c.exited(method, err)
	}
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", method, ctx.Err())
		case line, ok := <-c.lines:
			if !ok {
				return c.exited(method, io.EOF)
			}
			var msg struct {
				ID     *json.RawMessage `json:"id"`
				Method string           `json:"method"`
				Result json.RawMessage  `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(line, &msg); err != nil {
				return fmt.Errorf("%s: the server wrote something that is not JSON-RPC: %.200q", method, line)
			}
			if msg.Method != "" {
				// A server notification or request; this client offers no
				// capabilities, so requests get an error and notifications
				// are ignored.
				if msg.ID != nil {
					reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32601, "message": "not supported"}})
					c.stdin.Write(append(reply, '\n'))
				}
				continue
			}
			if msg.ID == nil || strings.TrimSpace(string(*msg.ID)) != fmt.Sprint(id) {
				continue
			}
			if msg.Error != nil {
				return fmt.Errorf("%s: server error %d: %s", method, msg.Error.Code, msg.Error.Message)
			}
			if out != nil {
				if err := json.Unmarshal(msg.Result, out); err != nil {
					return fmt.Errorf("%s: %w", method, err)
				}
			}
			return nil
		}
	}
}

func (c *Client) exited(method string, err error) error {
	msg := strings.TrimSpace(c.stderr.String())
	if msg != "" {
		return fmt.Errorf("%s: the server stopped (%v): %s", method, err, msg)
	}
	return fmt.Errorf("%s: the server stopped (%v)", method, err)
}

// tail keeps the last bytes written to it.
type tail struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b.Write(p)
	if t.b.Len() > stderrKeep {
		rest := t.b.Bytes()[t.b.Len()-stderrKeep:]
		t.b.Reset()
		t.b.Write(rest)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}
