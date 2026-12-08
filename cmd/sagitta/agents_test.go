package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/testutil"
)

// The stage 4 exit criterion, end to end with the real binary: an agent
// receives a sign_in action, the user completes it, and the agent resumes
// the same draft, once through the MCP server and once through the CLI as
// the skill describes. A stale revision is refused on both paths.
func TestAgentEntryPoints(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the example's tools run in the code runtime, which needs platform isolation")
	}
	if testing.Short() {
		t.Skip("builds the binary and starts a service")
	}
	bin := filepath.Join(t.TempDir(), "sagitta")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// The socket path must stay short.
	home, err := os.MkdirTemp("/tmp", "sg-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	gh := testutil.NewFakeGitHub(t, "acme/app", 42, "aaa1111")
	gh.RequireToken("ghp_e2e_secret")
	gh.SetChecks("aaa1111", testutil.CheckRun{Name: "test", Status: "completed", Conclusion: "success"})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gh.Certificate().Raw}), 0o600)

	serveLog := &lockedBuffer{}
	srv := exec.Command(bin, "--home="+home, "serve", "--tick", "1h", "--extra-ca", ca)
	fakeGH := testutil.NewFakeGH(t)
	// The service looks for agents' skills in its own home folder.
	userHome := t.TempDir()
	skillDir := filepath.Join(userHome, ".claude", "skills", "triage")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: triage\ndescription: Label comments.\n---\nUse rules.json.\n"), 0o644)
	os.WriteFile(filepath.Join(skillDir, "rules.json"), []byte(`{"words":["asap"]}`), 0o644)
	srv.Env = append(os.Environ(), "SAGITTA_E2E_TOKEN=ghp_e2e_secret", "PATH="+fakeGH.Dir+":"+os.Getenv("PATH"), "HOME="+userHome)
	srv.Stdout, srv.Stderr = serveLog, serveLog
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Process.Signal(os.Interrupt)
		srv.Wait()
		if t.Failed() {
			t.Logf("service log:\n%s", serveLog.String())
		}
	})

	cli := func(args ...string) (map[string]any, bool) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"--json", "--home=" + home}, args...)...)
		out, err := cmd.Output()
		var v any
		if jerr := json.Unmarshal(out, &v); jerr != nil {
			t.Fatalf("sagitta %v: %v, output %q", args, err, out)
		}
		m, ok := v.(map[string]any)
		if !ok {
			m = map[string]any{"items": v}
		}
		return m, err == nil
	}
	for i := 0; ; i++ {
		if _, ok := cli("task", "list"); ok {
			break
		}
		if i > 100 {
			t.Fatal("the service did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The GitHub CLI is checked from the service, where runs use it.
	if v, ok := cli("cli", "check", "gh"); !ok || v["status"] != "signed_out" || v["path"] != filepath.Join(fakeGH.Dir, "gh") {
		t.Fatalf("cli check while signed out: %v", v)
	}
	fakeGH.SignIn()
	if v, ok := cli("cli", "list"); !ok || len(v["items"].([]any)) != 1 || v["items"].([]any)[0].(map[string]any)["status"] != "signed_in" {
		t.Fatalf("cli list: %v", v)
	}
	if v, ok := cli("cli", "check", "nope"); ok || v["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("cli check of an unknown program: %v", v)
	}
	// Installed skills: found in the agent's folder, stored, and read back
	// as code steps read them.
	if v, ok := cli("skill", "list", "--available"); !ok || len(v["items"].([]any)) != 1 || v["items"].([]any)[0].(map[string]any)["add"] != "sagitta skill add "+skillDir {
		t.Fatalf("skill list --available: %v", v)
	}
	if v, ok := cli("skill", "add", skillDir); !ok || v["name"] != "triage" || v["version"] != float64(1) || v["created"] != true {
		t.Fatalf("skill add: %v", v)
	}
	if v, ok := cli("skill", "show", "triage@1", "--file", "rules.json"); !ok || v["content"] != `{"words":["asap"]}` {
		t.Fatalf("skill show --file: %v", v)
	}
	if v, ok := cli("skill", "show", "triage@2"); ok || v["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("skill show of a missing version: %v", v)
	}
	signIn := func() {
		t.Helper()
		v, ok := cli("connection", "set", "github", "--key-ref=env:SAGITTA_E2E_TOKEN", "--host="+gh.Host())
		if !ok || v["status"] != "signed_in" {
			t.Fatalf("user sign-in: %v", v)
		}
	}
	wfRaw, statusRaw, mergeRaw := testutil.CIMerge(t, gh)
	var wf, status, merge map[string]any
	json.Unmarshal(wfRaw, &wf)
	json.Unmarshal(statusRaw, &status)
	json.Unmarshal(mergeRaw, &merge)

	// ---- MCP ----
	m := startMCP(t, bin, home)
	init := m.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	if init["protocolVersion"] != "2025-06-18" || !strings.Contains(fmt.Sprint(init["instructions"]), "sign_in") {
		t.Fatalf("initialize: %v", init)
	}
	m.notify("notifications/initialized")
	names := []string{}
	for _, tl := range m.call("tools/list", map[string]any{})["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if !strings.Contains(strings.Join(names, ","), "draft_create,draft_show,draft_list,draft_brief,draft_submit,draft_answer,draft_require,draft_decide,draft_recheck,draft_test,draft_register") {
		t.Fatalf("tools: %v", names)
	}
	if !strings.Contains(strings.Join(names, ","), "task_list,task_show,task_run,task_pause,task_resume,run_list,run_show,run_cancel") {
		t.Fatalf("lifecycle tools: %v", names)
	}

	d, isErr := m.tool("draft_create", map[string]any{"request": "merge acme/app#42 once CI passes", "planner": "agent"})
	if isErr || d["next_action"].(map[string]any)["type"] != "plan" {
		t.Fatalf("draft_create: %v", d)
	}
	id := d["draft_id"].(string)
	if b, isErr := m.tool("draft_brief", map[string]any{"draft_id": id}); isErr || !strings.Contains(fmt.Sprint(b["guide"]), "connections") {
		t.Fatal("draft_brief has no guide on connections")
	}
	d, isErr = m.tool("draft_submit", map[string]any{"draft_id": id, "revision": d["revision"], "workflow": wf,
		"summary": "Merges acme/app#42 once its checks pass.", "tools": []any{status, merge}})
	next := d["next_action"].(map[string]any)
	if isErr || d["state"] != "needs_input" || next["type"] != "sign_in" || !strings.Contains(fmt.Sprint(next["connections"]), "github") {
		t.Fatalf("draft_submit before sign-in: %v", d)
	}
	waiting := d["revision"].(float64)

	signIn() // the user completes the action outside the agent

	// A stale decision cannot overwrite the newer revision.
	stale, isErr := m.tool("draft_recheck", map[string]any{"draft_id": id, "revision": waiting - 1})
	if e, _ := stale["error"].(map[string]any); !isErr || e["code"] != "stale_revision" || e["current"] == nil {
		t.Fatalf("stale recheck over MCP: %v", stale)
	}
	d, isErr = m.tool("draft_recheck", map[string]any{"draft_id": id, "revision": waiting})
	if isErr || d["draft_id"] != id || d["state"] != "ready_for_review" {
		t.Fatalf("draft_recheck after sign-in: %v", d)
	}
	requestsBeforeTests, _ := gh.Requests()
	if blocked, isErr := m.tool("draft_test", map[string]any{"draft_id": id}); !isErr || blocked["error"].(map[string]any)["code"] != core.CodeDraftTestWrites {
		t.Fatalf("draft_test over MCP: %v", blocked)
	}
	if blocked, ok := cli("draft", "test", id); ok || blocked["error"].(map[string]any)["code"] != core.CodeDraftTestWrites {
		t.Fatalf("draft test through CLI: %v", blocked)
	}
	_, err = client.New(filepath.Join(home, "sagitta.sock")).Do("POST", "/v1/drafts/"+id+"/test", nil, nil, nil)
	if ce, ok := err.(*core.Error); !ok || ce.Code != core.CodeDraftTestWrites {
		t.Fatalf("legacy draft test: %v", err)
	}
	if stale, isErr := m.tool("draft_test", map[string]any{"draft_id": id, "revision": waiting, "allow_writes": true}); !isErr || stale["error"].(map[string]any)["code"] != core.CodeStale {
		t.Fatalf("stale draft test over MCP: %v", stale)
	}
	if requests, _ := gh.Requests(); requests != requestsBeforeTests || len(gh.Merges()) != 0 {
		t.Fatalf("blocked draft tests reached GitHub: %d requests, %v merges", requests-requestsBeforeTests, gh.Merges())
	}
	reg, isErr := m.tool("draft_register", map[string]any{"draft_id": id, "revision": d["revision"]})
	if isErr {
		t.Fatalf("draft_register: %v", reg)
	}
	taskID, _ := reg["draft"].(map[string]any)["task_id"].(string)
	if taskID == "" || reg["registration"] == nil {
		t.Fatalf("draft_register: %v", reg)
	}

	task, isErr := m.tool("task_show", map[string]any{"task": taskID})
	if isErr || task["id"] != taskID || task["definition"] == nil {
		t.Fatalf("task_show: %v", task)
	}
	if v, isErr := m.tool("task_show", map[string]any{"task": "--unknown task"}); !isErr || v["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("task_show with name beginning with a dash: %v", v)
	}
	started, isErr := m.tool("task_run", map[string]any{"task": taskID})
	runID, _ := started["id"].(string)
	if isErr || runID == "" || started["task_id"] != taskID {
		t.Fatalf("task_run: %v", started)
	}
	var run map[string]any
	for deadline := time.Now().Add(10 * time.Second); ; {
		run, isErr = m.tool("run_show", map[string]any{"run_id": runID})
		if isErr || run["finished_at"] != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if isErr || run["id"] != runID || run["status"] != "succeeded" || run["steps"] == nil ||
		run["model_calls"] != float64(0) || !gh.Merged() {
		t.Fatalf("run_show: %v, merged %v", run, gh.Merged())
	}
	if raw, _ := json.Marshal(run); strings.Contains(string(raw), "ghp_e2e_secret") || strings.Contains(serveLog.String(), "ghp_e2e_secret") {
		t.Fatal("the token reached the run record or the service log")
	}

	// An install action over MCP, from the curated catalog, declined.
	di, _ := m.tool("draft_create", map[string]any{"request": "save the changelog page every day", "planner": "agent"})
	di, isErr = m.tool("draft_require", map[string]any{"draft_id": di["draft_id"], "revision": di["revision"], "capability": "fetch", "reason": "to read the changelog page"})
	in, _ := di["next_action"].(map[string]any)["install"].(map[string]any)
	if isErr || di["next_action"].(map[string]any)["type"] != "install" || in["name"] != "fetch" || !strings.Contains(fmt.Sprint(in["installs"]), filepath.Join(home, "tools", "fetch")) {
		t.Fatalf("draft_require: %v", di)
	}
	di, isErr = m.tool("draft_decide", map[string]any{"draft_id": di["draft_id"], "revision": di["revision"], "decline": true})
	if isErr || di["next_action"].(map[string]any)["type"] != "plan" {
		t.Fatalf("draft_decide decline: %v", di)
	}

	// ---- Skill: the same loop through the CLI, after the user signed out ----
	if _, ok := cli("connection", "remove", "github"); !ok {
		t.Fatal("sign out")
	}
	dir := t.TempDir()
	wf["name"] = "merge-when-green-2"
	// The workflow reuses the tools the first draft published.
	wfFile := filepath.Join(dir, "workflow.json")
	b, _ := json.Marshal(wf)
	os.WriteFile(wfFile, b, 0o600)

	d, ok := cli("draft", "create", "--planner", "agent", "--request=merge acme/app#42 when green, again")
	if !ok {
		t.Fatalf("draft create: %v", d)
	}
	id2 := d["draft_id"].(string)
	d, ok = cli("draft", "submit", id2, "--revision", fmt.Sprint(d["revision"]), "-f", wfFile, "--summary=Merges acme/app#42 once its checks pass.")
	if !ok || d["next_action"].(map[string]any)["type"] != "sign_in" {
		t.Fatalf("submit before sign-in: %v", d)
	}
	waiting = d["revision"].(float64)
	signIn()
	if e, ok := cli("draft", "recheck", id2, "--revision", fmt.Sprint(waiting-1)); ok || e["error"].(map[string]any)["code"] != "stale_revision" {
		t.Fatalf("stale recheck through the CLI: %v", e)
	}
	d, ok = cli("draft", "recheck", id2, "--revision", fmt.Sprint(waiting))
	if !ok || d["draft_id"] != id2 || d["state"] != "ready_for_review" {
		t.Fatalf("recheck after sign-in: %v", d)
	}
	if tested, ok := cli("draft", "test", id2, "--allow-writes", "--revision", fmt.Sprint(d["revision"])); !ok || tested["status"] != "succeeded" || len(gh.Merges()) != 1 {
		t.Fatalf("confirmed draft test against already-merged PR: %v", tested)
	}
	if r, ok := cli("draft", "register", id2, "--revision", fmt.Sprint(d["revision"])); !ok {
		t.Fatalf("register: %v", r)
	}
	if tasks, _ := cli("task", "list"); len(tasks["items"].([]any)) != 2 {
		t.Fatalf("tasks: %v", tasks)
	}
}

// lockedBuffer collects the service's output while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type mcpClient struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Scanner
	id  int
}

func startMCP(t *testing.T, bin, home string) *mcpClient {
	cmd := exec.Command(bin, "--home="+home, "mcp")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); cmd.Wait() })
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 1<<16), 16<<20)
	return &mcpClient{t: t, in: in, out: sc}
}

func (c *mcpClient) notify(method string) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	c.in.Write(append(b, '\n'))
}

func (c *mcpClient) call(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	if !c.out.Scan() {
		c.t.Fatalf("%s: no response (%v)", method, c.out.Err())
	}
	var resp struct {
		ID     int             `json:"id"`
		Result map[string]any  `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(c.out.Bytes(), &resp); err != nil || resp.ID != c.id || resp.Error != nil {
		c.t.Fatalf("%s: %s (%v)", method, c.out.Bytes(), err)
	}
	return resp.Result
}

// tool calls an MCP tool and returns its structured result.
func (c *mcpClient) tool(name string, args map[string]any) (map[string]any, bool) {
	c.t.Helper()
	r := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	sc, _ := r["structuredContent"].(map[string]any)
	if sc == nil {
		c.t.Fatalf("%s: no structured content: %v", name, r)
	}
	isErr, _ := r["isError"].(bool)
	return sc, isErr
}

func TestGlobalsStopAtDoubleDash(t *testing.T) {
	g, rest, err := splitGlobals([]string{"mcp-server", "add", "x", "--json", "--", "/bin/srv", "--home=/elsewhere", "--json"})
	if err != nil || !g.json || strings.Contains(g.home, "elsewhere") || strings.Join(rest, " ") != "mcp-server add x -- /bin/srv --home=/elsewhere --json" {
		t.Fatalf("globals %+v, rest %q, %v", g, rest, err)
	}
}
