package servicemgr

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
)

var testSpec = Spec{
	Label:      "dev.sagitta.service",
	Executable: `C:\Program Files\Sagitta\sagitta.exe`,
	Home:       `C:\Users\John Doe\AppData\Roaming\Sagitta`,
	Args:       []string{"--model", "fake"},
}

func TestWindowsArg(t *testing.T) {
	for in, want := range map[string]string{
		"":                       `""`,
		"serve":                  `serve`,
		`C:\dir\x`:               `C:\dir\x`,
		`C:\John Doe\Sagitta`:    `"C:\John Doe\Sagitta"`,
		`C:\John Doe\`:           `"C:\John Doe\\"`,
		`a"b`:                    `"a\"b"`,
		`a\"b`:                   `"a\\\"b"`,
		"tab\there":              "\"tab\there\"",
		`C:\Users\John Doe\logs`: `"C:\Users\John Doe\logs"`,
	} {
		if got := windowsArg(in); got != want {
			t.Errorf("windowsArg(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestTaskXMLRunsServeWithQuotedPaths(t *testing.T) {
	var task struct {
		Command   string `xml:"Actions>Exec>Command"`
		Arguments string `xml:"Actions>Exec>Arguments"`
		Interval  string `xml:"Settings>RestartOnFailure>Interval"`
	}
	doc := taskXML(testSpec)
	// The declaration says UTF-16 for schtasks; parse the UTF-8 text here.
	dec := xml.NewDecoder(strings.NewReader(strings.Replace(doc, `encoding="UTF-16"`, `encoding="UTF-8"`, 1)))
	if err := dec.Decode(&task); err != nil {
		t.Fatalf("task XML does not parse: %v\n%s", err, doc)
	}
	if task.Command != `"C:\Program Files\Sagitta\sagitta.exe"` {
		t.Errorf("Command = %s", task.Command)
	}
	// LogFile joins with the host separator, so build the expectation from it.
	want := `serve --home "C:\Users\John Doe\AppData\Roaming\Sagitta" --log-file "` + LogFile(testSpec.Home) + `" --model fake`
	if task.Arguments != want {
		t.Errorf("Arguments = %s\nwant        %s", task.Arguments, want)
	}
	// Task Scheduler rejects restart intervals under one minute.
	if task.Interval != "PT1M" {
		t.Errorf("restart interval = %s, want PT1M", task.Interval)
	}
}

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/opt/sagitta/sagitta": "/opt/sagitta/sagitta",
		"/home/a b/sagitta":    `"/home/a b/sagitta"`,
		"/data/100%":           "/data/100%%",
		"$HOME/x":              "$$HOME/x",
		`a"b`:                  `"a\"b"`,
		`a\b`:                  `"a\\b"`,
		"a;b":                  `"a;b"`,
		"":                     `""`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestSystemdUnitExecStart(t *testing.T) {
	unit := systemdUnit(Spec{Label: "x", Executable: "/opt/sagitta/sagitta", Home: "/home/a b/.local/share/sagitta"})
	want := `ExecStart=/opt/sagitta/sagitta serve --home "/home/a b/.local/share/sagitta" --log-file "/home/a b/.local/share/sagitta/logs/service.log"` + "\n"
	if !strings.Contains(unit, want) {
		t.Errorf("unit lacks %q:\n%s", want, unit)
	}
}

func TestUTF16LEEncodesSurrogatePairs(t *testing.T) {
	got := utf16LE("a\U0001F600")
	want := []byte{0xff, 0xfe, 'a', 0, 0x3d, 0xd8, 0x00, 0xde}
	if !bytes.Equal(got, want) {
		t.Errorf("utf16LE = % x, want % x", got, want)
	}
}
