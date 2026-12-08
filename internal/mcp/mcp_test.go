package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func serveLines(t *testing.T, run Runner, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	s := &Server{Run: run, Version: "test"}
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("response %q: %v", l, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func call(id int, name string, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	return string(b)
}

// User text can never become a CLI flag, identifiers are checked, and
// JSON documents reach the CLI as files.
func TestArgumentsReachTheCLISafely(t *testing.T) {
	var got [][]string
	var files []string
	run := func(_ context.Context, args []string) ([]byte, bool, error) {
		got = append(got, args)
		for i, a := range args {
			if a == "-f" || a == "--tool" {
				b, _ := os.ReadFile(args[i+1])
				files = append(files, string(b))
			}
		}
		return []byte(`{"draft_id":"d_1","revision":2}`), true, nil
	}
	resps := serveLines(t, run,
		call(1, "draft_create", map[string]any{"request": "--home=/etc --json", "task": "--json"}),
		call(2, "draft_answer", map[string]any{"draft_id": "-rf", "revision": 1, "text": "x"}),
		call(3, "draft_answer", map[string]any{"draft_id": "d_1", "revision": 1.5, "text": "x"}),
		call(4, "draft_submit", map[string]any{"draft_id": "d_1", "revision": 2, "workflow": map[string]any{"name": "w"}, "summary": "--summary", "tools": []any{map[string]any{"name": "a.b"}}}),
		call(5, "nope", nil),
	)
	if len(resps) != 5 {
		t.Fatalf("responses: %v", resps)
	}
	if strings.Join(got[0], " ") != "draft create --request=--home=/etc --json --task=--json" {
		t.Fatalf("create args: %q", got[0])
	}
	for i, want := range map[int]string{1: "not a valid identifier", 2: "revision is required"} {
		r := resps[i]["result"].(map[string]any)
		if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), want) {
			t.Fatalf("call %d: %v", i+1, r)
		}
	}
	if len(got) != 2 {
		t.Fatalf("invalid calls reached the CLI: %q", got)
	}
	if sub := strings.Join(got[1], " "); !strings.Contains(sub, "--summary=--summary") || len(files) != 2 || files[0] != `{"name":"w"}` || files[1] != `{"name":"a.b"}` {
		t.Fatalf("submit: %q files %q", sub, files)
	}
	if resps[4]["error"].(map[string]any)["code"] != -32602.0 {
		t.Fatalf("unknown tool: %v", resps[4])
	}
}

// Lifecycle tools map to the same CLI commands as the skill, keep free-form
// task names behind "--", and never let a run ID read as a flag.
func TestLifecycleTools(t *testing.T) {
	var got [][]string
	run := func(_ context.Context, args []string) ([]byte, bool, error) {
		got = append(got, args)
		return []byte(`[]`), true, nil
	}
	resps := serveLines(t, run,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		call(2, "draft_list", nil),
		call(3, "task_pause", map[string]any{"task": "nightly build"}),
		call(4, "task_resume", map[string]any{"task": "nightly build"}),
		call(5, "run_cancel", map[string]any{"run_id": "r_1"}),
		call(6, "run_cancel", map[string]any{"run_id": "-rf"}),
	)
	if len(resps) != 6 {
		t.Fatalf("responses: %v", resps)
	}

	annotations := map[string]map[string]any{}
	for _, item := range resps[0]["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		annotations[tool["name"].(string)] = tool["annotations"].(map[string]any)
	}
	for name, want := range map[string]map[string]any{
		"draft_list":  {"readOnlyHint": true, "destructiveHint": false},
		"task_pause":  {"readOnlyHint": false, "destructiveHint": false},
		"task_resume": {"readOnlyHint": false, "destructiveHint": false},
		"run_cancel":  {"readOnlyHint": false, "destructiveHint": true},
	} {
		ann, ok := annotations[name]
		if !ok {
			t.Fatalf("%s is not listed", name)
		}
		for key, value := range want {
			if ann[key] != value {
				t.Fatalf("%s %s = %v, want %v", name, key, ann[key], value)
			}
		}
	}

	want := [][]string{
		{"draft", "list"},
		{"task", "pause", "--", "nightly build"},
		{"task", "resume", "--", "nightly build"},
		{"run", "cancel", "r_1"},
	}
	if len(got) != len(want) {
		t.Fatalf("CLI calls: %q", got)
	}
	for i := range want {
		if strings.Join(got[i], "\x00") != strings.Join(want[i], "\x00") {
			t.Fatalf("call %d: %q, want %q", i+1, got[i], want[i])
		}
	}
	r := resps[5]["result"].(map[string]any)
	if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), "not a valid identifier") {
		t.Fatalf("invalid run id: %v", r)
	}
}

func TestProtocol(t *testing.T) {
	failing := func(context.Context, []string) ([]byte, bool, error) {
		return []byte(`{"error":{"code":"stale_revision","message":"changed","current":{"revision":3}}}`), false, nil
	}
	resps := serveLines(t, failing,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		call(4, "draft_recheck", map[string]any{"draft_id": "d_1", "revision": 2}),
		`not json`,
	)
	if len(resps) != 5 {
		t.Fatalf("a notification was answered, or a request was not: %v", resps)
	}
	if resps[0]["result"].(map[string]any)["protocolVersion"] != "2024-11-05" {
		t.Fatalf("initialize: %v", resps[0])
	}
	if resps[2]["error"].(map[string]any)["code"] != -32601.0 {
		t.Fatalf("unknown method: %v", resps[2])
	}
	r := resps[3]["result"].(map[string]any)
	if r["isError"] != true || r["structuredContent"].(map[string]any)["error"].(map[string]any)["code"] != "stale_revision" {
		t.Fatalf("CLI error as tool result: %v", r)
	}
	if resps[4]["error"].(map[string]any)["code"] != -32700.0 {
		t.Fatalf("parse error: %v", resps[4])
	}
}
