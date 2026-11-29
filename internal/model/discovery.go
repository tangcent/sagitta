package model

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	clients := []localClient{
		{name: "claude", title: "Claude Code", statusArgs: []string{"auth", "status"}},
		{name: "codex", title: "Codex", statusArgs: []string{"login", "status"}},
	}
	statuses := make([]LocalClientStatus, 0, len(clients))
	for _, c := range clients {
		var path string
		if c.name == "codex" {
			path = codexPath
		}
		if path == "" {
			path, _ = cliint.Locate(c.name, dirs)
		}
		s := LocalClientStatus{Name: c.name, Title: c.title, Path: path, Status: "not_installed", UnattendedRuntime: "not_integrated"}
		if c.name == "codex" {
			s.UnattendedRuntime = "supported"
		}
		if path != "" {
			s.Status = c.check(ctx, path)
		}
		statuses = append(statuses, s)
	}
	return statuses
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
