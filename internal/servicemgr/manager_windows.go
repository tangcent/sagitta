//go:build windows

package servicemgr

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type manager struct{ spec Spec }

func newManager(s Spec) Manager { return &manager{spec: s} }

func taskName(label string) string { return "\\Sagitta\\" + label }

func (m *manager) Definition() string { return taskXML(m.spec) }

func (m *manager) DefinitionPath() (string, error) {
	return filepath.Join(m.spec.Home, "sagitta-task.xml"), nil
}

func schtasks(args ...string) ([]byte, error) {
	return exec.Command("schtasks", args...).CombinedOutput()
}

// remove stops a running instance and deletes the task, if it exists.
func (m *manager) remove() error {
	if !m.Loaded() {
		return nil
	}
	// /End fails when the task is not running; that is fine.
	_, _ = schtasks("/End", "/TN", taskName(m.spec.Label))
	if out, err := schtasks("/Delete", "/TN", taskName(m.spec.Label), "/F"); err != nil {
		return fmt.Errorf("schtasks /Delete: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Install registers the logon task and starts it now, so the service is
// running without waiting for the next logon.
func (m *manager) Install() (string, error) {
	path, err := m.DefinitionPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(m.spec.Home, "logs"), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, utf16LE(m.Definition()), 0o600); err != nil {
		return "", err
	}
	if err := m.remove(); err != nil {
		return path, err
	}
	if out, err := schtasks("/Create", "/TN", taskName(m.spec.Label), "/XML", path); err != nil {
		return path, fmt.Errorf("schtasks /Create: %v: %s", err, bytes.TrimSpace(out))
	}
	if out, err := schtasks("/Run", "/TN", taskName(m.spec.Label)); err != nil {
		return path, fmt.Errorf("schtasks /Run: %v: %s", err, bytes.TrimSpace(out))
	}
	return path, nil
}

func (m *manager) Uninstall() (string, error) {
	path, err := m.DefinitionPath()
	if err != nil {
		return "", err
	}
	if err := m.remove(); err != nil {
		return path, err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return path, err
	}
	return path, nil
}

// Restart ends the running instance and starts the task again, which loads
// the executable at the task's path. /End reports an error when the task is
// not running, which is fine here.
func (m *manager) Restart() error {
	if !m.Loaded() {
		return nil
	}
	_, _ = schtasks("/End", "/TN", taskName(m.spec.Label))
	// /End returns while the old process may still be exiting, so /Run can
	// briefly report the task as already running.
	var out []byte
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		if out, err = schtasks("/Run", "/TN", taskName(m.spec.Label)); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("schtasks /Run: %v: %s", err, bytes.TrimSpace(out))
}

func (m *manager) Loaded() bool {
	out, err := schtasks("/Query", "/TN", taskName(m.spec.Label), "/FO", "CSV", "/NH")
	return err == nil && strings.Contains(strings.ToLower(string(out)), strings.ToLower(m.spec.Label))
}

func (m *manager) Kind() string { return "scheduled task" }
func (m *manager) Logs() string { return LogFile(m.spec.Home) }
