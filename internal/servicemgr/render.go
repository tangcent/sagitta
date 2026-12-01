package servicemgr

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// LogFile is the service log inside the data directory. launchd redirects
// the service's output there itself; on Linux and Windows the service is
// started with --log-file pointing at the same file.
func LogFile(home string) string { return filepath.Join(home, "logs", "service.log") }

// serveArgs are the arguments after the executable for the backends that
// do not redirect the service's output themselves.
func serveArgs(s Spec) []string {
	args := []string{"serve", "--home", s.Home, "--log-file", LogFile(s.Home)}
	return append(args, s.Args...)
}

// systemdUnit renders the systemd user unit for s.
func systemdUnit(s Spec) string {
	args := append([]string{s.Executable}, serveArgs(s)...)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = systemdQuote(a)
	}
	return fmt.Sprintf(`[Unit]
Description=Sagitta background service

[Service]
Type=simple
ExecStart=%s
Restart=always
RestartSec=2

[Install]
WantedBy=default.target
`, strings.Join(quoted, " "))
}

// systemdQuote quotes one ExecStart word. systemd expands % specifiers and
// $VARIABLES even inside quotes, so those are always escaped; a word with
// whitespace, quotes, backslashes or a semicolon is double-quoted with
// C-style escapes.
func systemdQuote(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	s = strings.ReplaceAll(s, "$", "$$")
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\;") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

// taskXML renders a Task Scheduler 1.2 document. The task runs at logon as
// the current user and restarts on failure.
func taskXML(s Spec) string {
	args := serveArgs(s)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = windowsArg(a)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Sagitta background service</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled></LogonTrigger></Triggers>
  <Principals><Principal id="Author"><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEsc(windowsArg(s.Executable)), xmlEsc(strings.Join(quoted, " ")))
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return strings.ReplaceAll(b.String(), "&#x9;", "&#9;")
}

// windowsArg quotes one argument so CommandLineToArgvW reads it back
// unchanged (the same rules as syscall.EscapeArg on Windows).
func windowsArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(c)
	}
	b.WriteString(strings.Repeat(`\`, slashes))
	b.WriteByte('"')
	return b.String()
}

// utf16LE encodes s as UTF-16LE with a byte-order mark, the encoding
// schtasks expects for /XML files.
func utf16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 2, 2+2*len(units))
	out[0], out[1] = 0xff, 0xfe
	for _, u := range units {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}
