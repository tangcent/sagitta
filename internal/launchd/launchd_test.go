package launchd

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestPlist(t *testing.T) {
	a := Agent{Label: "dev.sagitta.test", Executable: "/opt/sagitta & co/sagitta", Home: "/Users/x/Library/Application Support/Sagitta", ExtraArgs: []string{"--model", "fake"}}
	p := a.Plist()
	// Well-formed XML with escaped values.
	dec := xml.NewDecoder(strings.NewReader(p))
	dec.Strict = false
	for {
		if _, err := dec.Token(); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("invalid XML: %v\n%s", err, p)
		}
	}
	for _, want := range []string{
		"<string>dev.sagitta.test</string>",
		"<string>/opt/sagitta &amp; co/sagitta</string>",
		"<string>serve</string>",
		"<string>--home</string>",
		"<string>--model</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist missing %s", want)
		}
	}
}
