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
	"time"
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
	a.unload()
	if err := os.WriteFile(path, []byte(a.Plist()), 0o644); err != nil {
		return "", err
	}
	// launchd can still refuse the new job for a moment after the old one
	// is gone (bootstrap error 5), so retry briefly.
	var out []byte
	for attempt := 0; ; attempt++ {
		out, err = exec.Command("launchctl", "bootstrap", domain(), path).CombinedOutput()
		if err == nil {
			return path, nil
		}
		if attempt == 10 {
			return path, fmt.Errorf("launchctl bootstrap: %v: %s", err, bytes.TrimSpace(out))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// unload boots out an installed agent and waits until launchd has removed
// it: bootout returns while the old job is still shutting down, and a
// bootstrap of the same label in that window fails.
func (a Agent) unload() {
	if !a.Loaded() {
		return
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+a.Label).Run()
	for i := 0; i < 40 && a.Loaded(); i++ {
		time.Sleep(250 * time.Millisecond)
	}
}

// Restart asks launchd to stop and start the agent, so it loads a replaced
// executable. An unregistered agent is left alone.
func (a Agent) Restart() error {
	if !a.Loaded() {
		return nil
	}
	out, err := exec.Command("launchctl", "kickstart", "-k", domain()+"/"+a.Label).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl kickstart: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Uninstall unloads the agent and removes its plist.
func (a Agent) Uninstall() (string, error) {
	path, err := a.PlistPath()
	if err != nil {
		return "", err
	}
	a.unload()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return path, err
	}
	return path, nil
}

// Loaded reports whether launchd knows the agent.
func (a Agent) Loaded() bool {
	return exec.Command("launchctl", "print", domain()+"/"+a.Label).Run() == nil
}
