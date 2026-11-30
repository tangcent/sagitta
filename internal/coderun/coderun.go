// Package coderun runs generated JavaScript code steps in an isolated
// worker process.
//
// The worker runs the code in an embedded interpreter that has no file,
// network or process access of its own. Everything the code may touch goes
// through host calls (fetch, readFile, readSkillFile, op) that this package checks against
// the step's declared permissions before acting. The worker process also
// runs under an operating-system sandbox that denies network access, file
// writes, reads outside the system libraries, and starting other programs,
// so an escape from the interpreter still cannot reach anything. Where no
// such sandbox exists, Run refuses to start the code.
package coderun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tangcent/sagitta/internal/connect"
)

// Limits on what a code step may send and receive.
const (
	MaxSourceBytes   = 256 << 10
	MaxOutputBytes   = 1 << 20
	MaxFetchBytes    = 5 << 20
	MaxReadBytes     = 5 << 20
	MaxCalls         = 1000
	MaxLogLines      = 200
	MaxLogLineBytes  = 2 << 10
	DefaultTimeout   = 30 * time.Second
	stderrKeepBytes  = 4 << 10
	workerEnvVar     = "SAGITTA_CODE_WORKER"
	workerEnvVarMark = "1"
)

// ErrNoIsolation is returned when the platform sandbox is unavailable. Code
// steps are rejected rather than run without it.
var ErrNoIsolation = errors.New("generated code needs platform isolation but none is available; the code step was not run")

// noIsolation wraps ErrNoIsolation with platform-specific guidance while
// keeping errors.Is(err, ErrNoIsolation) true.
func noIsolation(hint string) error {
	if hint == "" {
		return ErrNoIsolation
	}
	return fmt.Errorf("%w (%s)", ErrNoIsolation, hint)
}

// Permissions is what a code step's version declares it may access.
// Anything not listed is denied.
type Permissions struct {
	// Hosts the code may read over HTTPS with GET or HEAD: "host" (port
	// 443) or "host:port". No wildcards.
	Hosts []string `json:"hosts,omitempty"`
	// WriteHosts may also be sent other methods (POST, PUT, DELETE...),
	// which can change things outside Sagitta.
	WriteHosts []string `json:"write_hosts,omitempty"`
	// ReadPaths are absolute files or directories the code may read.
	ReadPaths []string `json:"read_paths,omitempty"`
	// Ops are registered operations ("name@version") the code may call.
	// Listing an operation allows it with any input; its own effect is
	// shown at review.
	Ops []string `json:"ops,omitempty"`
	// Connections are integrations ("github") whose credential the
	// service adds to requests to that connection's host. The code never
	// sees the credential, and the host must still be declared above.
	Connections []string `json:"connections,omitempty"`
	// Skills are stored skill versions ("name@version") whose files the
	// code may read with readSkillFile. They are copies taken when the
	// skill was added, so the files cannot change after approval.
	Skills []string `json:"skills,omitempty"`
}

var (
	hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	opPattern   = regexp.MustCompile(`^[a-z][a-z0-9_.]*@[0-9]+$`)
	skillRef    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}@[1-9][0-9]*$`)
)

// Validate checks the permission list itself.
func (p Permissions) Validate() error {
	var problems []string
	for _, h := range append(append([]string{}, p.Hosts...), p.WriteHosts...) {
		if !hostPattern.MatchString(h) {
			problems = append(problems, fmt.Sprintf("host %q must be a lowercase host name or host:port, without scheme or wildcard", h))
		}
	}
	for _, r := range p.ReadPaths {
		if !filepath.IsAbs(r) || filepath.Clean(r) != r {
			problems = append(problems, fmt.Sprintf("read path %q must be an absolute, clean path", r))
		}
	}
	for _, o := range p.Ops {
		if !opPattern.MatchString(o) {
			problems = append(problems, fmt.Sprintf("op %q must be written name@version", o))
		}
	}
	for _, k := range p.Skills {
		if !skillRef.MatchString(k) {
			problems = append(problems, fmt.Sprintf("skill %q must be written name@version", k))
		}
	}
	seen := map[string]bool{}
	for _, c := range p.Connections {
		if err := connect.CheckName(c); err != nil {
			problems = append(problems, err.Error())
		} else if seen[c] {
			problems = append(problems, fmt.Sprintf("connection %q is listed twice", c))
		}
		seen[c] = true
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// Job is one code step execution.
type Job struct {
	// Source must define function main(input) returning a JSON object.
	Source      string          `json:"source"`
	Input       json.RawMessage `json:"input"`
	Permissions Permissions     `json:"permissions"`
}

// OpCaller runs a registered operation for a code step.
type OpCaller interface {
	CallOp(ctx context.Context, name string, input map[string]any) (map[string]any, error)
}

// Config says how to start workers and perform host calls.
type Config struct {
	// Executable and Args start a worker: the process must call Worker
	// when workerEnvVar is set. Default: this executable with no args.
	Executable string
	Args       []string
	// Timeout bounds the whole step; the worker is killed when it passes.
	Timeout    time.Duration
	HTTPClient *http.Client
	Ops        OpCaller
	// Credentials resolves a declared connection. A step that declares a
	// connection fails before it starts when this is nil or returns an
	// error, so it never runs half signed in.
	Credentials func(ctx context.Context, name string) (connect.Credential, error)
	// SkillFile returns a file of a stored skill version ("name@version"),
	// by its path inside the skill. Code that reads a skill fails when it
	// is nil.
	SkillFile func(ctx context.Context, skill, path string) (string, error)
}

// Call records one host call the code made.
type Call struct {
	Kind   string `json:"kind"` // fetch, read_file, op
	Target string `json:"target"`
	// Denied is set when the permissions did not allow the call; Error is
	// then the reason. A permitted call that failed has only Error.
	Denied     bool   `json:"denied,omitempty"`
	Error      string `json:"error,omitempty"`
	Status     int    `json:"status,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	// Connection names the connection whose credential was sent.
	Connection string `json:"connection,omitempty"`
}

// Result is what a code step did.
type Result struct {
	Output json.RawMessage `json:"output,omitempty"`
	Logs   []string        `json:"logs,omitempty"`
	Calls  []Call          `json:"calls,omitempty"`
}

// Denials returns the calls the permissions refused.
func (r Result) Denials() []Call {
	var out []Call
	for _, c := range r.Calls {
		if c.Denied {
			out = append(out, c)
		}
	}
	return out
}

// Messages between the service and the worker, one JSON value each.
type toWorker struct {
	Source string          `json:"source,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	ID     int             `json:"id,omitempty"`
	Value  json.RawMessage `json:"value,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type fromWorker struct {
	Type    string          `json:"type"` // call, log, done, error
	ID      int             `json:"id,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Args    json.RawMessage `json:"args,omitempty"`
	Text    string          `json:"text,omitempty"`
	Output  json.RawMessage `json:"output,omitempty"`
	Message string          `json:"message,omitempty"`
}

// Run executes a code step in an isolated worker. The error is set when the
// step failed: the code threw (including on a denied call it did not
// catch), timed out, or could not start. The result is filled either way.
func Run(ctx context.Context, cfg Config, job Job) (Result, error) {
	var res Result
	if len(job.Source) > MaxSourceBytes {
		return res, fmt.Errorf("code is %d bytes; the limit is %d", len(job.Source), MaxSourceBytes)
	}
	if err := job.Permissions.Validate(); err != nil {
		return res, fmt.Errorf("invalid permissions: %w", err)
	}
	if len(job.Input) == 0 {
		job.Input = json.RawMessage(`{}`)
	}
	exe := cfg.Executable
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return res, err
		}
	}
	if exe, err := filepath.EvalSymlinks(exe); err == nil {
		cfg.Executable = exe
	} else {
		return res, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var creds []connect.Credential
	for _, name := range job.Permissions.Connections {
		if cfg.Credentials == nil {
			return res, fmt.Errorf("connection %s: no connections are available here", name)
		}
		cr, err := cfg.Credentials(ctx, name)
		if err != nil {
			return res, fmt.Errorf("connection %s: %w", name, err)
		}
		creds = append(creds, cr)
	}

	cmd, err := sandboxed(ctx, cfg.Executable, cfg.Args)
	if err != nil {
		return res, err
	}
	cmd.Env = []string{workerEnvVar + "=" + workerEnvVarMark, "GOMEMLIMIT=256MiB", "PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return res, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("start code worker: %w", err)
	}
	h := &host{cfg: cfg, perms: job.Permissions, res: &res, creds: creds}
	runErr := h.serve(ctx, json.NewEncoder(stdin), json.NewDecoder(stdout), job)
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("code step timed out after %s", timeout)
	}
	if runErr != nil {
		return res, runErr
	}
	if waitErr != nil && res.Output == nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return res, fmt.Errorf("code worker failed: %s", msg)
	}
	return res, nil
}

type host struct {
	cfg   Config
	perms Permissions
	res   *Result
	calls int
	creds []connect.Credential
}

func (h *host) serve(ctx context.Context, enc *json.Encoder, dec *json.Decoder, job Job) error {
	if err := enc.Encode(toWorker{Source: job.Source, Input: job.Input}); err != nil {
		return fmt.Errorf("send code to worker: %w", err)
	}
	for {
		var m fromWorker
		if err := dec.Decode(&m); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("code worker stopped without a result")
		}
		switch m.Type {
		case "log":
			if len(h.res.Logs) < MaxLogLines {
				t := m.Text
				if len(t) > MaxLogLineBytes {
					t = t[:MaxLogLineBytes] + "..."
				}
				h.res.Logs = append(h.res.Logs, t)
			}
		case "call":
			h.calls++
			var reply toWorker
			if h.calls > MaxCalls {
				reply = toWorker{ID: m.ID, Error: fmt.Sprintf("more than %d host calls", MaxCalls)}
			} else {
				v, err := h.call(ctx, m.Kind, m.Args)
				reply = toWorker{ID: m.ID, Value: v}
				if err != nil {
					reply = toWorker{ID: m.ID, Error: err.Error()}
				}
			}
			if err := enc.Encode(reply); err != nil {
				return fmt.Errorf("reply to worker: %w", err)
			}
		case "done":
			if len(m.Output) > MaxOutputBytes {
				return fmt.Errorf("code output is %d bytes; the limit is %d", len(m.Output), MaxOutputBytes)
			}
			var obj map[string]any
			if err := json.Unmarshal(m.Output, &obj); err != nil || obj == nil {
				return errors.New("main(input) must return a JSON object")
			}
			h.res.Output = m.Output
			return nil
		case "error":
			return fmt.Errorf("code failed: %s", m.Message)
		default:
			return fmt.Errorf("unexpected message %q from code worker", m.Type)
		}
	}
}

// call performs one host call after checking permissions, and records it.
func (h *host) call(ctx context.Context, kind string, args json.RawMessage) (json.RawMessage, error) {
	start := time.Now()
	rec := Call{Kind: kind}
	defer func() {
		rec.DurationMS = time.Since(start).Milliseconds()
		h.res.Calls = append(h.res.Calls, rec)
	}()
	deny := func(format string, a ...any) error {
		rec.Denied, rec.Error = true, "permission denied: "+fmt.Sprintf(format, a...)
		return errors.New(rec.Error)
	}
	fail := func(err error) error {
		rec.Error = err.Error()
		return err
	}
	switch kind {
	case "fetch":
		var a struct {
			URL     string            `json:"url"`
			Method  string            `json:"method"`
			Headers map[string]string `json:"headers"`
			Body    *string           `json:"body"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fail(err)
		}
		rec.Target = a.URL
		u, err := url.Parse(a.URL)
		if err != nil {
			return nil, fail(fmt.Errorf("invalid URL: %v", err))
		}
		if a.Method == "" {
			a.Method = "GET"
		}
		a.Method = strings.ToUpper(a.Method)
		if reason := h.hostDenied(u, a.Method); reason != "" {
			return nil, deny("%s", reason)
		}
		v, status, err := h.fetch(ctx, u, a.Method, a.Headers, a.Body, deny, &rec)
		rec.Status = status
		if err != nil {
			if rec.Denied {
				return nil, err
			}
			return nil, fail(err)
		}
		return v, nil
	case "read_file":
		var a struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fail(err)
		}
		rec.Target = a.Path
		resolved, reason := h.readAllowed(a.Path)
		if reason != "" {
			return nil, deny("%s", reason)
		}
		f, err := os.Open(resolved)
		if err != nil {
			return nil, fail(err)
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			return nil, fail(fmt.Errorf("%s is not a regular file", a.Path))
		}
		b, err := io.ReadAll(io.LimitReader(f, MaxReadBytes+1))
		if err != nil {
			return nil, fail(err)
		}
		if len(b) > MaxReadBytes {
			return nil, fail(fmt.Errorf("%s is larger than %d bytes", a.Path, MaxReadBytes))
		}
		out, _ := json.Marshal(string(b))
		return out, nil
	case "read_skill_file":
		var a struct {
			Skill string `json:"skill"`
			Path  string `json:"path"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fail(err)
		}
		rec.Target = a.Skill + ":" + a.Path
		allowed := false
		for _, k := range h.perms.Skills {
			allowed = allowed || k == a.Skill
		}
		if !allowed {
			return nil, deny("skill %s is not in this step's permissions", a.Skill)
		}
		if h.cfg.SkillFile == nil {
			return nil, fail(errors.New("no skills are available"))
		}
		text, err := h.cfg.SkillFile(ctx, a.Skill, a.Path)
		if err != nil {
			return nil, fail(err)
		}
		out, _ := json.Marshal(text)
		return out, nil
	case "op":
		var a struct {
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, fail(err)
		}
		rec.Target = a.Name
		allowed := false
		for _, o := range h.perms.Ops {
			allowed = allowed || o == a.Name
		}
		if !allowed {
			return nil, deny("operation %s is not in this step's permissions", a.Name)
		}
		if h.cfg.Ops == nil {
			return nil, fail(errors.New("no operations are available"))
		}
		if a.Input == nil {
			a.Input = map[string]any{}
		}
		out, err := h.cfg.Ops.CallOp(ctx, a.Name, a.Input)
		if err != nil {
			return nil, fail(err)
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, fail(err)
		}
		return b, nil
	}
	return nil, fail(fmt.Errorf("unknown host call %q", kind))
}

// hostDenied returns why a URL may not be fetched with method, or "".
func (h *host) hostDenied(u *url.URL, method string) string {
	if u.Scheme != "https" {
		return fmt.Sprintf("only https URLs may be fetched, not %q", u.Scheme)
	}
	if u.User != nil {
		return "URLs with credentials are not allowed"
	}
	name := strings.ToLower(u.Hostname())
	port := u.Port()
	match := func(list []string) bool {
		for _, p := range list {
			ph, pp, hasPort := strings.Cut(p, ":")
			if ph == name && ((!hasPort && (port == "" || port == "443")) || (hasPort && pp == port)) {
				return true
			}
		}
		return false
	}
	if match(h.perms.WriteHosts) {
		return ""
	}
	if match(h.perms.Hosts) {
		if method == "GET" || method == "HEAD" {
			return ""
		}
		return fmt.Sprintf("host %s is declared read-only (GET and HEAD); %s needs it in write_hosts", u.Host, method)
	}
	return fmt.Sprintf("host %s is not in this step's permissions", u.Host)
}

// credentialFor returns the connection credential for a URL's host, if any.
func (h *host) credentialFor(u *url.URL) *connect.Credential {
	for i, c := range h.creds {
		ch, cp, hasPort := strings.Cut(c.Host, ":")
		port := u.Port()
		if strings.EqualFold(u.Hostname(), ch) && ((!hasPort && (port == "" || port == "443")) || (hasPort && cp == port)) {
			return &h.creds[i]
		}
	}
	return nil
}

func (h *host) fetch(ctx context.Context, u *url.URL, method string, headers map[string]string, body *string, deny func(string, ...any) error, rec *Call) (json.RawMessage, int, error) {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(*body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cr := h.credentialFor(u); cr != nil {
		// Replaces any value the code set, so the code cannot choose what
		// is sent under the connection's header.
		req.Header.Set(cr.Header, cr.Value)
		rec.Connection = cr.Name
	}
	base := h.cfg.HTTPClient
	if base == nil {
		base = &http.Client{Timeout: 30 * time.Second}
	}
	client := *base
	var redirectDenied error
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if reason := h.hostDenied(r.URL, r.Method); reason != "" {
			redirectDenied = deny("redirect to %s: %s", r.URL.Redacted(), reason)
			return redirectDenied
		}
		// Send a connection's credential only to its own host. Go keeps
		// custom headers on a redirect to another host, so remove it.
		for _, c := range h.creds {
			r.Header.Del(c.Header)
		}
		if cr := h.credentialFor(r.URL); cr != nil {
			r.Header.Set(cr.Header, cr.Value)
		}
		return nil
	}
	resp, err := client.Do(req)
	if redirectDenied != nil {
		return nil, 0, redirectDenied
	}
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxFetchBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(b) > MaxFetchBytes {
		return nil, resp.StatusCode, fmt.Errorf("response is larger than %d bytes", MaxFetchBytes)
	}
	hdr := map[string]string{}
	for k := range resp.Header {
		hdr[strings.ToLower(k)] = resp.Header.Get(k)
	}
	out, _ := json.Marshal(map[string]any{"status": resp.StatusCode, "headers": hdr, "body": string(b)})
	return out, resp.StatusCode, nil
}

// readAllowed resolves path and checks it lies within a declared read path.
// The code cannot create files or links, so it cannot plant a symlink to
// change what a checked path points to.
func (h *host) readAllowed(path string) (string, string) {
	if !filepath.IsAbs(path) {
		return "", fmt.Sprintf("path %q must be absolute", path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		resolved = filepath.Clean(path)
	}
	for _, p := range h.perms.ReadPaths {
		root, err := filepath.EvalSymlinks(p)
		if err != nil {
			root = p
		}
		if resolved == root || strings.HasPrefix(resolved, strings.TrimSuffix(root, "/")+"/") {
			return resolved, ""
		}
	}
	return "", fmt.Sprintf("path %s is not in this step's permissions", path)
}

type limitedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := stderrKeepBytes - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// IsWorker reports whether this process was started as a code worker.
func IsWorker() bool { return os.Getenv(workerEnvVar) == workerEnvVarMark }
