//go:build darwin

package servicemgr

import "github.com/tangcent/sagitta/internal/launchd"

type manager struct{ agent launchd.Agent }

func newManager(s Spec) Manager {
	return &manager{agent: launchd.Agent{
		Label: s.Label, Executable: s.Executable, Home: s.Home, ExtraArgs: s.Args,
	}}
}

func (m *manager) Definition() string              { return m.agent.Plist() }
func (m *manager) DefinitionPath() (string, error) { return m.agent.PlistPath() }
func (m *manager) Install() (string, error)        { return m.agent.Install() }
func (m *manager) Uninstall() (string, error)      { return m.agent.Uninstall() }
func (m *manager) Restart() error                  { return m.agent.Restart() }
func (m *manager) Loaded() bool                    { return m.agent.Loaded() }
func (m *manager) Kind() string                    { return "launch agent" }
func (m *manager) Logs() string                    { return LogFile(m.agent.Home) }
