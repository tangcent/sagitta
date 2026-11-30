//go:build !darwin && !linux

package coderun

import (
	"context"
	"os/exec"
	"runtime"
)

// sandboxed refuses to run on platforms without an OS isolation backend.
// Running the worker naked would break the security model, so rejection is
// the only safe outcome here.
func sandboxed(ctx context.Context, exe string, args []string) (*exec.Cmd, error) {
	return nil, noIsolation("no OS sandbox is implemented on " + runtime.GOOS + "; use macOS (sandbox-exec) or Linux (bubblewrap) instead")
}
