// Package servicemgr installs the Sagitta background service with the
// host's user-level service manager: launchd on macOS, systemd --user on
// Linux and Scheduled Tasks on Windows. All three run the same
// `sagitta serve --home DIR` command as the current user and restart it
// if it stops.
package servicemgr

// Spec describes the service to install. Args are the serve flags after
// the binary name; the manager adds `serve --home <Home>` itself where
// its format needs it.
type Spec struct {
	Label      string
	Executable string
	Home       string
	Args       []string
}

// Manager is the user-level service manager of the current platform.
type Manager interface {
	// Definition renders the unit/plist/task definition for review.
	Definition() string
	// DefinitionPath is where the definition is written on install.
	DefinitionPath() (string, error)
	// Install writes the definition and registers it.
	Install() (string, error)
	// Uninstall deregisters and removes the definition.
	Uninstall() (string, error)
	// Restart stops and starts the registered service, so it picks up a
	// replaced executable. It does nothing when the service is not registered.
	Restart() error
	// Loaded reports whether the service is registered.
	Loaded() bool
	// Kind names the backend in CLI output.
	Kind() string
	// Logs is the path of the service log, when there is one.
	Logs() string
}

// New returns the manager for this platform.
func New(spec Spec) Manager { return newManager(spec) }
