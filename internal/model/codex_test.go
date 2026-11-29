package model

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexUsesExistingLoginAndStructuredOutput(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "not-for-the-child")
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	script := `#!/bin/sh
set -eu
test -z "${OPENAI_API_KEY:-}"
test "$PWD" != "$(dirname "$0")"
if [ "$*" = "login status" ]; then
    if [ -e "$0.signed-out" ]; then
        echo private-account-data >&2
        exit 1
    fi
    exit 0
fi
case " $* " in *" --ignore-user-config "*" --disable shell_tool "*" --model=example "*) ;; *) exit 2 ;; esac
grep -q 'input-marker'
cat <<'EVENTS'
{"type":"item.completed","item":{"type":"agent_message","text":"{\"json\":\"{\\\"value\\\":true}\"}"}}
{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":3}}
EVENTS
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	p := NewCodex("local", "", "example", []string{dir})
	req := Request{Input: []byte(`{"note":"input-marker"}`), OutputSchema: []byte(`{"type":"object"}`)}
	got, err := p.Complete(t.Context(), req)
	want := Response{Text: `{"value":true}`, Usage: Usage{InputTokens: 11, OutputTokens: 3, Known: true}, Selection: Selection{Provider: "local", Model: "example"}}
	if err != nil || got != want {
		t.Fatalf("completion: %+v, %v", got, err)
	}
	if err := os.WriteFile(path+".signed-out", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Complete(t.Context(), req); err == nil || !strings.Contains(err.Error(), "codex login") || strings.Contains(err.Error(), "private-account-data") {
		t.Fatalf("sign-in diagnostic: %v", err)
	}
}

func TestCodexRejectsToolEvents(t *testing.T) {
	var events codexEvents
	_, _ = events.Write([]byte(`{"type":"item.started","item":{"type":"command_execution"}}`))
	if _, err := events.response(); err == nil || !strings.Contains(err.Error(), "attempted to use a tool") {
		t.Fatalf("tool event: %v", err)
	}
}

func TestCodexFailedTurnDistinguishesAvailabilityFromRejection(t *testing.T) {
	for _, test := range []struct {
		event    string
		rejected bool
	}{
		{`{"type":"turn.failed","error":{"message":"You have hit your usage limit."}}`, false},
		{`{"type":"turn.failed","error":{"message":"The request was rejected."}}`, true},
		{`{"type":"error","message":"The account is rate limited."}`, false},
		{`{"type":"turn.failed","error":{"message":"Something unexpected happened."}}`, false},
		{`{"type":"turn.completed"}`, false},
	} {
		var events codexEvents
		_, _ = events.Write([]byte(test.event))
		_, err := events.response()
		if err == nil || errors.Is(err, ErrRequestRejected) != test.rejected {
			t.Fatalf("event %s: %v", test.event, err)
		}
	}
}
