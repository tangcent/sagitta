package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/tangcent/sagitta/internal/launchd"
	"github.com/tangcent/sagitta/internal/servicemgr"
	"github.com/tangcent/sagitta/internal/update"
)

type versionCmd struct{}

func runVersion(g globals) error {
	return emit(g,
		map[string]any{"version": version, "os": runtime.GOOS, "arch": runtime.GOARCH},
		fmt.Sprintf("sagitta %s\n", version))
}

type updateCmd struct {
	Version string `arg:"" optional:"" help:"release tag to install (default: the latest release)"`
	Check   bool   `help:"report whether a newer release exists without installing it"`
	Force   bool   `help:"install the requested version even when it is not newer"`
}

func runUpdate(g globals, c *updateCmd) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	mgr := servicemgr.New(servicemgr.Spec{
		Label: launchd.DefaultLabel, Executable: exe, Home: g.home,
	})
	res, err := update.Run(context.Background(), update.Options{
		CurrentVersion: version,
		Tag:            c.Version,
		Check:          c.Check,
		Force:          c.Force,
		Exe:            exe,
		Service:        serviceRestarter{manager: mgr, socket: g.socket()},
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "sagitta: "+format+"\n", args...)
		},
	})
	if err != nil {
		return err
	}
	if c.Check {
		if res.UpdateAvailable {
			return emit(g, res, fmt.Sprintf("Sagitta %s is available (current %s).\nRun sagitta update to install it.\n", res.Latest, res.Current))
		}
		if res.Latest != res.Current {
			return emit(g, res, fmt.Sprintf("Sagitta %s is installed; %s is older.\nPass --force to install that release.\n", res.Current, res.Latest))
		}
		return emit(g, res, fmt.Sprintf("Sagitta %s is up to date.\n", res.Current))
	}
	if !res.Updated {
		if res.Latest != res.Current {
			return emit(g, res, fmt.Sprintf("Sagitta %s is installed; %s is older.\nPass --force to install that release.\n", res.Current, res.Latest))
		}
		return emit(g, res, fmt.Sprintf("Sagitta %s is already installed.\n", res.Current))
	}
	text := fmt.Sprintf("Updated Sagitta from %s to %s at %s.\n", res.Current, res.Latest, res.Path)
	if res.Restarted {
		text += "The background service was restarted with the new version.\n"
	} else {
		text += "The background service was not registered, so nothing was restarted.\n"
	}
	return emit(g, res, text)
}

// serviceRestarter restarts the registered service and waits until it answers
// on the socket, so a broken release is rolled back before update returns.
type serviceRestarter struct {
	manager servicemgr.Manager
	socket  string
}

func (s serviceRestarter) Loaded() bool { return s.manager.Loaded() }

func (s serviceRestarter) Restart() error {
	if err := s.manager.Restart(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return waitForService(ctx, s.socket)
}
