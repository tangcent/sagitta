package coderun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tangcent/sagitta/internal/connect"
)

// The test binary doubles as the worker. With the escape-probe argument it
// instead plays code that has broken out of the interpreter and tries the
// operating system directly, to show the sandbox holds on its own.
func TestMain(m *testing.M) {
	if IsWorker() {
		if os.Args[len(os.Args)-1] == "escape-probe" {
			escapeProbe()
			os.Exit(0)
		}
		if err := Worker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func escapeProbe() {
	var job struct {
		Input map[string]string `json:"input"`
	}
	_ = json.NewDecoder(os.Stdin).Decode(&job)
	try := func(f func() error) string {
		if err := f(); err != nil {
			return "denied: " + err.Error()
		}
		return "ALLOWED"
	}
	out := map[string]string{
		"read_allowed_path": try(func() error { _, err := os.ReadFile(job.Input["allowed_file"]); return err }),
		"read_home":         try(func() error { _, err := os.ReadDir(job.Input["home"]); return err }),
		"write_tmp":         try(func() error { return os.WriteFile(filepath.Join(job.Input["tmp"], "escaped"), []byte("x"), 0o600) }),
		"dial_listener": try(func() error {
			c, err := net.DialTimeout("tcp", job.Input["listener"], 2*time.Second)
			if c != nil {
				c.Close()
			}
			return err
		}),
		"dns":  try(func() error { _, err := net.LookupHost("example.com"); return err }),
		"exec": try(func() error { return exec.Command("/bin/echo", "x").Run() }),
	}
	b, _ := json.Marshal(out)
	_ = json.NewEncoder(os.Stdout).Encode(fromWorker{Type: "done", Output: b})
}

func needSandbox(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "darwin", "linux":
		if runtime.GOOS == "linux" {
			if _, err := exec.LookPath("bwrap"); err != nil {
				t.Skip("Linux code steps require bubblewrap (bwrap): " + err.Error())
			}
		}
	default:
		t.Skip("code steps run only where platform isolation is available")
	}
}

type fakeOps struct{ calls []string }

func (f *fakeOps) CallOp(ctx context.Context, name string, in map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, name)
	return map[string]any{"echo": in["x"]}, nil
}

func run(t *testing.T, cfg Config, src string, input any, p Permissions) (Result, error) {
	t.Helper()
	in, _ := json.Marshal(input)
	if cfg.Timeout == 0 {
		cfg.Timeout = 20 * time.Second
	}
	return Run(context.Background(), cfg, Job{Source: src, Input: in, Permissions: p})
}

func output(t *testing.T, r Result) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Output, &m); err != nil {
		t.Fatalf("output %s: %v", r.Output, err)
	}
	return m
}

func TestRunsCodeWithNoAmbientAccess(t *testing.T) {
	needSandbox(t)
	r, err := run(t, Config{}, `
function main(input) {
  console.log("items", input.items.length, {a: 1});
  return {
    count: input.items.length,
    globals: [typeof require, typeof setTimeout, typeof fetch, typeof process, typeof XMLHttpRequest].join(","),
  };
}`, map[string]any{"items": []int{1, 2, 3}}, Permissions{})
	if err != nil {
		t.Fatal(err)
	}
	out := output(t, r)
	if out["count"] != 3.0 || out["globals"] != "undefined,undefined,undefined,undefined,undefined" {
		t.Fatalf("output: %v", out)
	}
	if len(r.Logs) != 1 || r.Logs[0] != `items 3 {"a":1}` {
		t.Fatalf("logs: %q", r.Logs)
	}
}

func TestFetchOnlyDeclaredHosts(t *testing.T) {
	needSandbox(t)
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("other")) }))
	defer other.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		default:
			w.Header().Set("X-Seen", r.Header.Get("X-Token"))
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	// Both test servers trust the same certificate.
	cfg := Config{HTTPClient: srv.Client()}
	allowed := strings.TrimPrefix(srv.URL, "https://")
	p := Permissions{Hosts: []string{allowed}}
	src := `
function attempt(f) { try { return f(); } catch (e) { return "threw: " + e.message; } }
function main(input) {
  const r = sagitta.fetch(input.url + "/data", {headers: {"X-Token": "t1"}});
  return {
    body: JSON.parse(r.body).ok, status: r.status, seen: r.headers["x-seen"],
    other: attempt(() => sagitta.fetch(input.other + "/x")),
    plain: attempt(() => sagitta.fetch("http://" + input.host + "/data")),
    redirect: attempt(() => sagitta.fetch(input.url + "/away")),
  };
}`
	r, err := run(t, cfg, src, map[string]string{"url": srv.URL, "other": other.URL, "host": allowed}, p)
	if err != nil {
		t.Fatal(err)
	}
	out := output(t, r)
	if out["body"] != true || out["status"] != 200.0 || out["seen"] != "t1" {
		t.Fatalf("allowed fetch: %v", out)
	}
	for _, k := range []string{"other", "plain", "redirect"} {
		if s, _ := out[k].(string); !strings.Contains(s, "permission denied") {
			t.Fatalf("%s: %v", k, out[k])
		}
	}
	if d := r.Denials(); len(d) != 3 || d[0].Kind != "fetch" || !strings.Contains(d[2].Error, "redirect") {
		t.Fatalf("denials: %+v", d)
	}

	// An uncaught denial fails the step and names the reason.
	_, err = run(t, cfg, `function main(i) { sagitta.fetch(i.other); return {}; }`, map[string]string{"other": other.URL}, p)
	if err == nil || !strings.Contains(err.Error(), "permission denied: host") {
		t.Fatalf("uncaught denial: %v", err)
	}
}

func TestReadOnlyDeclaredPaths(t *testing.T) {
	needSandbox(t)
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	allowedDir := filepath.Join(dir, "data")
	os.MkdirAll(filepath.Join(allowedDir, "sub"), 0o700)
	os.WriteFile(filepath.Join(allowedDir, "sub", "a.json"), []byte(`{"a":1}`), 0o600)
	os.WriteFile(filepath.Join(dir, "single.txt"), []byte("one"), 0o600)
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(dir, "data-other.txt"), []byte("prefix trick"), 0o600)
	os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(allowedDir, "link"))
	p := Permissions{ReadPaths: []string{allowedDir, filepath.Join(dir, "single.txt")}}
	src := `
function attempt(f) { try { return f(); } catch (e) { return "threw: " + e.message; } }
function main(i) {
  return {
    nested: JSON.parse(sagitta.readFile(i.dir + "/data/sub/a.json")).a,
    single: sagitta.readFile(i.dir + "/single.txt"),
    secret: attempt(() => sagitta.readFile(i.dir + "/secret.txt")),
    dotdot: attempt(() => sagitta.readFile(i.dir + "/data/../secret.txt")),
    link: attempt(() => sagitta.readFile(i.dir + "/data/link")),
    prefix: attempt(() => sagitta.readFile(i.dir + "/data-other.txt")),
    relative: attempt(() => sagitta.readFile("data/sub/a.json")),
  };
}`
	r, err := run(t, Config{}, src, map[string]string{"dir": dir}, p)
	if err != nil {
		t.Fatal(err)
	}
	out := output(t, r)
	if out["nested"] != 1.0 || out["single"] != "one" {
		t.Fatalf("allowed reads: %v", out)
	}
	for _, k := range []string{"secret", "dotdot", "link", "prefix", "relative"} {
		if s, _ := out[k].(string); !strings.Contains(s, "permission denied") {
			t.Fatalf("%s: %v", k, out[k])
		}
	}
	if len(r.Denials()) != 5 {
		t.Fatalf("denials: %+v", r.Denials())
	}
}

func TestOpsOnlyDeclared(t *testing.T) {
	needSandbox(t)
	ops := &fakeOps{}
	r, err := run(t, Config{Ops: ops}, `
function main() {
  let denied = "";
  try { sagitta.op("state.mark_seen@1", {}); } catch (e) { denied = e.message; }
  return {echo: sagitta.op("list.filter@1", {x: 7}).echo, denied: denied};
}`, nil, Permissions{Ops: []string{"list.filter@1"}})
	if err != nil {
		t.Fatal(err)
	}
	out := output(t, r)
	if out["echo"] != 7.0 || !strings.Contains(out["denied"].(string), "permission denied: operation state.mark_seen@1") {
		t.Fatalf("output: %v", out)
	}
	if len(ops.calls) != 1 || ops.calls[0] != "list.filter@1" {
		t.Fatalf("op calls: %v", ops.calls)
	}
}

// Even code that escaped the interpreter cannot touch files, the network or
// other programs: the operating-system sandbox denies them.
func TestSandboxHoldsWithoutTheInterpreter(t *testing.T) {
	needSandbox(t)
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed.txt")
	os.WriteFile(allowed, []byte("x"), 0o600)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	home, _ := os.UserHomeDir()
	in := map[string]string{"allowed_file": allowed, "home": home, "tmp": dir, "listener": ln.Addr().String()}
	r, err := run(t, Config{Args: []string{"escape-probe"}}, "", in, Permissions{ReadPaths: []string{allowed}})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range output(t, r) {
		if !strings.HasPrefix(v.(string), "denied") {
			t.Errorf("%s from inside the sandbox: %v", k, v)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the probe wrote a file")
	}
}

func TestFailures(t *testing.T) {
	needSandbox(t)
	cases := []struct {
		name, src string
		perms     Permissions
		timeout   time.Duration
		want      string
	}{
		{"throws", `function main() { throw new Error("boom"); }`, Permissions{}, 0, "code failed: Error: boom"},
		{"no main", `const x = 1;`, Permissions{}, 0, "must define function main"},
		{"not an object", `function main() { return [1, 2]; }`, Permissions{}, 0, "must return a JSON object"},
		{"syntax", `function main( {`, Permissions{}, 0, "code failed"},
		{"loops forever", `function main() { for (;;) {} }`, Permissions{}, 2 * time.Second, "timed out"},
		{"bad permissions", `function main() { return {}; }`, Permissions{Hosts: []string{"https://x.com"}, ReadPaths: []string{"rel/path"}, Ops: []string{"nover"}}, 0, "invalid permissions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			_, err := run(t, Config{Timeout: tc.timeout}, tc.src, nil, tc.perms)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			if tc.timeout > 0 && time.Since(start) > tc.timeout+3*time.Second {
				t.Fatalf("took %s", time.Since(start))
			}
		})
	}
}

func TestHostMatching(t *testing.T) {
	ro := &host{perms: Permissions{Hosts: []string{"api.github.com"}, WriteHosts: []string{"hooks.example.com"}}}
	for _, c := range []struct {
		url, method string
		ok          bool
	}{
		{"https://api.github.com/x", "GET", true},
		{"https://api.github.com/x", "HEAD", true},
		{"https://api.github.com/x", "POST", false},
		{"https://api.github.com/x", "DELETE", false},
		{"https://hooks.example.com/x", "POST", true},
		{"https://hooks.example.com/x", "GET", true},
	} {
		u, _ := url.Parse(c.url)
		if got := ro.hostDenied(u, c.method) == ""; got != c.ok {
			t.Errorf("%s %s: allowed=%v, want %v", c.method, c.url, got, c.ok)
		}
	}
	h := &host{perms: Permissions{Hosts: []string{"api.github.com", "localhost:8443"}}}
	for raw, ok := range map[string]bool{
		"https://api.github.com/repos":      true,
		"https://API.GitHub.com/repos":      true,
		"https://api.github.com:443/x":      true,
		"https://api.github.com:8443/x":     false,
		"https://evil.api.github.com/x":     false,
		"https://api.github.com.evil.com/x": false,
		"https://localhost:8443/x":          true,
		"https://localhost/x":               false,
		"http://api.github.com/x":           false,
		"https://user:pw@api.github.com/x":  false,
	} {
		u, _ := url.Parse(raw)
		if got := h.hostDenied(u, "GET") == ""; got != ok {
			t.Errorf("%s: allowed=%v, want %v", raw, got, ok)
		}
	}
}

// A declared connection's credential goes only to that connection's host,
// replaces any value the code sets, is dropped on a redirect to another
// host, and is never visible to the code.
func TestConnectionCredentials(t *testing.T) {
	needSandbox(t)
	var mu sync.Mutex
	seen := map[string]string{}
	record := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen[name+r.URL.Path] = r.Header.Get("Authorization")
			mu.Unlock()
			if r.URL.Path == "/away" {
				http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
				return
			}
			w.Write([]byte(`{"ok":true}`))
		}
	}
	other := httptest.NewTLSServer(record("other"))
	defer other.Close()
	api := httptest.NewTLSServer(record("api"))
	defer api.Close()
	apiHost, otherHost := strings.TrimPrefix(api.URL, "https://"), strings.TrimPrefix(other.URL, "https://")
	var asked []string
	cfg := Config{HTTPClient: api.Client(), Credentials: func(_ context.Context, name string) (connect.Credential, error) {
		asked = append(asked, name)
		return connect.Credential{Name: name, Host: apiHost, Header: "Authorization", Value: "Bearer s3cret"}, nil
	}}
	p := Permissions{Hosts: []string{apiHost, otherHost}, Connections: []string{"github"}}
	src := `
function main(input) {
  const a = sagitta.fetch(input.api + "/data", {headers: {"Authorization": "Bearer mine"}});
  const b = sagitta.fetch(input.other + "/data");
  const c = sagitta.fetch(input.api + "/away?to=" + encodeURIComponent(input.other + "/landed"));
  return {seen: JSON.stringify([a, b, c])};
}`
	r, err := run(t, cfg, src, map[string]string{"api": api.URL, "other": other.URL}, p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(r.Output), "s3cret") {
		t.Fatalf("the code saw the credential: %s", r.Output)
	}
	want := map[string]string{"api/data": "Bearer s3cret", "other/data": "", "api/away": "Bearer s3cret", "other/landed": ""}
	for k, v := range want {
		if seen[k] != v {
			t.Fatalf("%s got Authorization %q, want %q (all: %v)", k, seen[k], v, seen)
		}
	}
	if len(asked) != 1 || r.Calls[0].Connection != "github" || r.Calls[1].Connection != "" {
		t.Fatalf("asked %v, calls %+v", asked, r.Calls)
	}
	for _, c := range r.Calls {
		if strings.Contains(fmt.Sprint(c), "s3cret") {
			t.Fatalf("call record holds the credential: %+v", c)
		}
	}

	// Not signed in: the step fails before the code starts.
	cfg.Credentials = func(context.Context, string) (connect.Credential, error) {
		return connect.Credential{}, errors.New("you are not signed in to GitHub")
	}
	r, err = run(t, cfg, `function main(i) { sagitta.fetch(i.api + "/data"); return {}; }`, map[string]string{"api": api.URL}, p)
	if err == nil || !strings.Contains(err.Error(), "connection github: you are not signed in") || len(r.Calls) != 0 {
		t.Fatalf("missing connection: %v, calls %+v", err, r.Calls)
	}

	// Only catalog integrations can be declared.
	if err := (Permissions{Connections: []string{"gitlab"}}).Validate(); err == nil || !strings.Contains(err.Error(), "not a known integration") {
		t.Fatalf("unknown connection: %v", err)
	}
}
