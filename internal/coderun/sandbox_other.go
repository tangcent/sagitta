//go:build !darwin

package coderun

import (
	"context"
	"os/exec"
)

func sandboxed(ctx context.Context, exe string, args []string) (*exec.Cmd, error) {
	return nil, ErrNoIsolation
}
