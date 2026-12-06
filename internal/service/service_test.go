package service_test

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/testutil"
)

func TestCLIContractOverSocket(t *testing.T) {
	// Unix socket paths are limited to ~104 bytes on macOS, so avoid the
	// long per-test temp directory.
	dir, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	c := core.New(core.Config{Store: st, Ops: ops.Builtin(), Provider: &model.Fake{}})
	sock := filepath.Join(dir, "private", "s.sock")
	l, err := service.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: service.Handler(c)}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close(); c.Wait(); st.Close() })

	for path, want := range map[string]os.FileMode{filepath.Dir(sock): 0o700, sock: 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: mode %v, want %v (%v)", path, fi.Mode().Perm(), want, err)
		}
	}
	if _, err := service.Listen(sock); err == nil {
		t.Fatal("second service on the same socket was allowed")
	}

	cl := client.New(sock)
	def, fx := testutil.ReviewRequests(t, dir)
	fx.Set(t, testutil.Explicit("r1"), testutil.Ambiguous("c1"))

	var reg core.RegisterResult
	if _, err := cl.Do("POST", "/v1/tasks", nil, service.DefinitionRequest{Definition: def}, &reg); err != nil {
		t.Fatal(err)
	}
	var run store.Run
	if _, err := cl.Do("POST", "/v1/tasks/review-requests/run", url.Values{"wait": {"1"}}, nil, &run); err != nil {
		t.Fatal(err)
	}
	if run.Status != "succeeded" || run.ModelCalls != 1 || len(run.Outputs) != 2 {
		t.Fatalf("run: %+v", run)
	}

	var ce *core.Error
	_, err = cl.Do("POST", "/v1/tasks", nil, service.DefinitionRequest{Definition: def}, nil)
	if !errors.As(err, &ce) || ce.Code != core.CodeConflict {
		t.Fatalf("duplicate name: %v", err)
	}
	_, err = cl.Do("GET", "/v1/tasks/nope", nil, nil, nil)
	if !errors.As(err, &ce) || ce.Code != core.CodeNotFound {
		t.Fatalf("missing task: %v", err)
	}
	_, err = cl.Do("POST", "/v1/runs/"+run.ID+"/cancel", nil, nil, nil)
	if !errors.As(err, &ce) || ce.Code != core.CodeNotActive {
		t.Fatalf("cancel finished run: %v", err)
	}

	if _, err := cl.Do("DELETE", "/v1/tasks/"+reg.Task.ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var runs []store.Run
	if _, err := cl.Do("GET", "/v1/runs", url.Values{"task": {reg.Task.ID}}, nil, &runs); err != nil || len(runs) != 1 {
		t.Fatalf("history after delete: %v %v", runs, err)
	}

	_, err = client.New(filepath.Join(dir, "missing.sock")).Do("GET", "/v1/health", nil, nil, nil)
	if !errors.Is(err, client.ErrNotRunning) {
		t.Fatalf("missing socket: %v", err)
	}
	msg := err.Error()
	statusAt := strings.Index(msg, "sagitta service status")
	installAt := strings.Index(msg, "sagitta service install")
	if statusAt < 0 || installAt < 0 || statusAt > installAt || strings.Contains(msg, "sagitta serve") {
		t.Fatalf("missing socket: %v", err)
	}
}
