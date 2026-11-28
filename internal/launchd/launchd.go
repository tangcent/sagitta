// Package launchd installs the Sagitta service as a per-user macOS launch
// agent, so the schedule keeps running after the CLI exits and across
// logins.
package launchd

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// DefaultLabel is the launch agent label.
const DefaultLabel = "dev.sagitta.service"

// Agent describes the launch agent.
type Agent struct {
	Label      string
	Executable string
	Home       string // Sagitta data directory passed to `serve --home`
	ExtraArgs  []string
}

func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Plist renders the property list.
func (a Agent) Plist() string {
	args := append([]string{a.Executable, "serve", "--home", a.Home}, a.ExtraArgs...)
	var argXML bytes.Buffer
	for _, x := range args {
		fmt.Fprintf(&argXML, "\t\t<string>%s</string>\n", esc(x))
	}
	logDir := filepath.Join(a.Home, "logs")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, esc(a.Label), argXML.String(), esc(filepath.Join(logDir, "service.log")), esc(filepath.Join(logDir, "service.log")))
}

// PlistPath is where the agent's plist lives.
func (a Agent) PlistPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "Library", "LaunchAgents", a.Label+".plist"), nil
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// Install writes the plist and loads it with launchctl, replacing an
// existing agent with the same label.
func (a Agent) Install() (string, error) {
	path, err := a.PlistPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(a.Home, "logs"), 0o700); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+a.Label).Run()
	if err := os.WriteFile(path, []byte(a.Plist()), 0o644); err != nil {
		return "", err
	}
	if out, err := exec.Command("launchctl", "bootstrap", domain(), path).CombinedOutput(); err != nil {
		return path, fmt.Errorf("launchctl bootstrap: %v: %s", err, bytes.TrimSpace(out))
	}
	return path, nil
}

// Uninstall unloads the agent and removes its plist.
func (a Agent) Uninstall() (string, error) {
	path, err := a.PlistPath()
	if err != nil {
		return "", err
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+a.Label).Run()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return path, err
	}
	return path, nil
}

// Loaded reports whether launchd knows the agent.
func (a Agent) Loaded() bool {
	return exec.Command("launchctl", "print", domain()+"/"+a.Label).Run() == nil
}
