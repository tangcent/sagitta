//go:build linux

package coderun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const (
	bwrapName       = "bwrap"
	workerInsideDir = "/sandbox"
	workerInside    = workerInsideDir + "/worker"
)

const linuxSandboxHint = "install bubblewrap (bwrap), e.g. 'apt-get install bubblewrap' or 'dnf install bubblewrap', and enable unprivileged user namespaces"

// sandboxed runs the worker inside a bubblewrap sandbox. The sandbox is
// deny-by-default: only the worker binary and a minimal set of system
// directories are visible, /tmp and the home directory are empty tmpfs
// mounts, and every namespace kind (including network and PID) is unshared.
// The worker is PID 1 in its own PID namespace, so it cannot signal host
// processes, and --die-with-parent ties its lifetime to this process. It
// reaches the service only through the inherited stdin/stdout host calls.
//
// If bubblewrap is missing, ErrNoIsolation is returned and the caller
// refuses the code step. A bwrap that cannot set up its namespaces fails to
// start the worker, which is equally fail-closed.
func sandboxed(ctx context.Context, exe string, args []string) (*exec.Cmd, error) {
	bwrap, err := exec.LookPath(bwrapName)
	if err != nil {
		return nil, noIsolation(linuxSandboxHint)
	}
	if strings.ContainsAny(exe, "\x00\n") {
		return nil, fmt.Errorf("unusable worker path %q", exe)
	}

	argv := []string{
		"--unshare-user",
		"--unshare-ipc",
		"--unshare-pid",
		"--unshare-net",
		"--unshare-uts",
		"--unshare-cgroup-try",
		"--die-with-parent",
		"--cap-drop", "ALL",
		"--dev", "/dev",
	}
	argv = append(argv, systemBinds()...)
	argv = append(argv,
		"--tmpfs", "/tmp",
		"--dir", "/home",
		"--tmpfs", "/home",
		"--dir", workerInsideDir,
		"--ro-bind", exe, workerInside,
		"--",
		workerInside,
	)
	argv = append(argv, args...)
	return exec.CommandContext(ctx, bwrap, argv...), nil
}

// systemBinds exposes only the directories a dynamically linked Go worker
// may need at startup, read-only. Host symlinks (for example /bin -> /usr/bin
// on merged-/usr distributions) are recreated inside the sandbox rather than
// dereferenced, so the paths the runtime looks up still resolve. Missing
// directories are skipped instead of being created empty.
func systemBinds() []string {
	var out []string
	for _, dir := range []string{"/usr", "/lib", "/lib64", "/bin", "/sbin"} {
		st, err := os.Lstat(dir)
		if err != nil {
			continue
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(dir)
			if err != nil {
				continue
			}
			out = append(out, "--symlink", target, dir)
			continue
		}
		out = append(out, "--ro-bind", dir, dir)
	}
	return out
}
