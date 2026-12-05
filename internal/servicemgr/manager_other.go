//go:build !darwin && !linux && !windows

package servicemgr

import (
	"fmt"
	"runtime"
)

type manager struct{ spec Spec }

func newManager(s Spec) Manager { return &manager{spec: s} }

func (m *manager) Definition() string {
	return fmt.Sprintf("# No service manager backend for %s; run `sagitta serve` under your own supervisor.\n", runtime.GOOS)
}
func (m *manager) DefinitionPath() (string, error) {
	return "", fmt.Errorf("no service manager backend for %s", runtime.GOOS)
}
func (m *manager) Install() (string, error) {
	return "", fmt.Errorf("no service manager backend for %s; run `sagitta serve` under your own supervisor", runtime.GOOS)
}
func (m *manager) Uninstall() (string, error) { return m.Install() }
func (m *manager) Restart() error             { return nil }
func (m *manager) Loaded() bool               { return false }
func (m *manager) Kind() string               { return "unsupported" }
func (m *manager) Logs() string               { return LogFile(m.spec.Home) }
