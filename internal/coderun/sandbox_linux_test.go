//go:build linux

package coderun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBwrap puts an executable stub named bwrap on PATH so sandboxed can be
// exercised without bubblewrap installed. The stub is never run: the tests
// only inspect the command that sandboxed builds.
func fakeBwrap(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, bwrapName)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return path
}

func TestSandboxedRefusesWithoutBubblewrap(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cmd, err := sandboxed(context.Background(), "/usr/bin/true", nil)
	if cmd != nil {
		t.Fatalf("cmd = %v, want nil", cmd)
	}
	if !errors.Is(err, ErrNoIsolation) {
		t.Fatalf("err = %v, want ErrNoIsolation", err)
	}
	if !strings.Contains(err.Error(), "bubblewrap") {
		t.Fatalf("err = %q, want a bubblewrap install hint", err)
	}
}

func TestSandboxedBuildsBwrapCommand(t *testing.T) {
	path := fakeBwrap(t)
	exe := "/opt/sagitta/bin/sagitta"
	cmd, err := sandboxed(context.Background(), exe, []string{"--worker", "escape-probe"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != path {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, path)
	}
	joined := strings.Join(cmd.Args, "\x00")
	for _, want := range []string{
		"--unshare-net", "--unshare-pid", "--die-with-parent",
		"--cap-drop", "--dev", "--tmpfs",
		"--ro-bind", exe, workerInside,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", cmd.Args, want)
		}
	}
	if tail := cmd.Args[len(cmd.Args)-3:]; len(tail) != 3 || tail[0] != workerInside || tail[1] != "--worker" || tail[2] != "escape-probe" {
		t.Fatalf("command tail = %q, want %q with worker args", tail, workerInside)
	}
}

func TestSandboxedRejectsUnsafeWorkerPath(t *testing.T) {
	fakeBwrap(t)
	cmd, err := sandboxed(context.Background(), "/bad\npath", nil)
	if cmd != nil {
		t.Fatalf("cmd = %v, want nil", cmd)
	}
	if err == nil || !strings.Contains(err.Error(), "unusable worker path") {
		t.Fatalf("err = %v, want unusable worker path error", err)
	}
}
