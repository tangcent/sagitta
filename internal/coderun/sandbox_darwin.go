package coderun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const sandboxExec = "/usr/bin/sandbox-exec"

// profile is the macOS sandbox for a worker. It denies everything, then
// allows only what the Go runtime needs to start: running and reading the
// worker binary itself, the system libraries and dyld cache, listing "/",
// reading sysctl values, and signalling itself. Network access, file
// writes, other file reads and starting other programs stay denied. The
// worker talks to the service only over its inherited stdin and stdout.
func profile(exe string) string {
	q := quote(exe)
	return strings.Join([]string{
		`(version 1)`,
		`(deny default)`,
		`(allow process-exec (literal ` + q + `))`,
		`(allow file-read* (literal ` + q + `) (subpath "/usr/lib") (subpath "/System") (subpath "/private/var/db/dyld") (literal "/"))`,
		`(allow sysctl-read)`,
		`(allow signal (target self))`,
	}, "\n")
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func sandboxed(ctx context.Context, exe string, args []string) (*exec.Cmd, error) {
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil, noIsolation("macOS sandbox-exec is required; check " + sandboxExec)
	}
	if strings.ContainsAny(exe, "\x00\n") {
		return nil, fmt.Errorf("unusable worker path %q", exe)
	}
	return exec.CommandContext(ctx, sandboxExec, append([]string{"-p", profile(exe), exe}, args...)...), nil
}
