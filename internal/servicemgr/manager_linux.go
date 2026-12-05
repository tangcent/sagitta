//go:build linux

package servicemgr

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type manager struct{ spec Spec }

func newManager(s Spec) Manager { return &manager{spec: s} }

func unitName(label string) string { return label + ".service" }

func (m *manager) Definition() string { return systemdUnit(m.spec) }

func (m *manager) DefinitionPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", unitName(m.spec.Label)), nil
}

func systemd(args ...string) ([]byte, error) {
	return exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
}

func (m *manager) Install() (string, error) {
	path, err := m.DefinitionPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(m.spec.Home, "logs"), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(m.Definition()), 0o644); err != nil {
		return "", err
	}
	if out, err := systemd("daemon-reload"); err != nil {
		return path, fmt.Errorf("systemctl daemon-reload: %v: %s", err, bytes.TrimSpace(out))
	}
	if out, err := systemd("enable", unitName(m.spec.Label)); err != nil {
		return path, fmt.Errorf("systemctl enable: %v: %s", err, bytes.TrimSpace(out))
	}
	// restart (not start) so a reinstall picks up the new unit.
	if out, err := systemd("restart", unitName(m.spec.Label)); err != nil {
		return path, fmt.Errorf("systemctl restart: %v: %s", err, bytes.TrimSpace(out))
	}
	return path, nil
}

func (m *manager) Uninstall() (string, error) {
	path, err := m.DefinitionPath()
	if err != nil {
		return "", err
	}
	if m.Loaded() {
		if out, err := systemd("disable", "--now", unitName(m.spec.Label)); err != nil {
			return path, fmt.Errorf("systemctl disable: %v: %s", err, bytes.TrimSpace(out))
		}
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return path, err
	}
	if out, err := systemd("daemon-reload"); err != nil {
		return path, fmt.Errorf("systemctl daemon-reload: %v: %s", err, bytes.TrimSpace(out))
	}
	return path, nil
}

func (m *manager) Restart() error {
	if !m.Loaded() {
		return nil
	}
	if out, err := systemd("restart", unitName(m.spec.Label)); err != nil {
		return fmt.Errorf("systemctl restart: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (m *manager) Loaded() bool {
	out, err := systemd("is-enabled", unitName(m.spec.Label))
	return err == nil && strings.TrimSpace(string(out)) != "disabled"
}

func (m *manager) Kind() string { return "systemd user service" }
func (m *manager) Logs() string { return LogFile(m.spec.Home) }
