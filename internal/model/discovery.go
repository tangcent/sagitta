package model

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/tangcent/sagitta/internal/cliint"
)

// LocalClientStatus describes the CLI the service can see. A CLI sign-in
// does not configure a provider or verify unattended execution.
type LocalClientStatus struct {
	Name              string `json:"name"`
	Title             string `json:"title"`
	Path              string `json:"path,omitempty"`
	Status            string `json:"status"`
	UnattendedRuntime string `json:"unattended_runtime"`
}

type localClient struct {
	name, title string
	statusArgs  []string
}

// DiscoverLocalClients runs documented sign-in status checks with the
// service's own API keys excluded from the child environment.
func DiscoverLocalClients(ctx context.Context, dirs []string, codexPath string) []LocalClientStatus {
	claude := localClient{name: "claude", title: "Claude Code", statusArgs: []string{"auth", "status"}}
	path, _ := cliint.Locate(claude.name, dirs)
	return []LocalClientStatus{
		claude.status(ctx, path, "not_integrated"),
		DetectCodex(ctx, dirs, codexPath),
	}
}

// DetectCodex checks the Codex login without probing other clients.
func DetectCodex(ctx context.Context, dirs []string, path string) LocalClientStatus {
	codex := localClient{name: "codex", title: "Codex", statusArgs: []string{"login", "status"}}
	return codex.status(ctx, locateCodex(path, dirs), "supported")
}

func locateCodex(path string, dirs []string) string {
	if path != "" {
		return path
	}
	if path, _ := cliint.Locate("codex", dirs); path != "" {
		return path
	}
	// n installs global npm executables here by default. A launch agent
	// does not inherit the login shell's PATH.
	if home, err := os.UserHomeDir(); err == nil {
		path := filepath.Join(home, ".n", "bin", "codex")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return path
		}
	}
	return ""
}

func (c localClient) status(ctx context.Context, path, runtime string) LocalClientStatus {
	s := LocalClientStatus{Name: c.name, Title: c.title, Path: path, Status: "not_installed", UnattendedRuntime: runtime}
	if path != "" {
		s.Status = c.check(ctx, path)
	}
	return s
}

func (c localClient) check(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, c.statusArgs...)
	cmd.Env = cliint.Env(path)
	// Avoid loading project configuration from the service's working directory.
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	// Leave stdout and stderr disconnected. Status output may contain account
	// metadata or masked credentials, and the documented exit code suffices.
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "signed_in"
	case ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1:
		return "sign_in_unconfirmed"
	default:
		return "check_failed"
	}
}
