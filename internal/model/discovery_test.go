package model

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDiscoverLocalClients(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("client fixture requires a POSIX shell")
	}

	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "service-secret")
	t.Setenv("OPENAI_API_KEY", "service-secret")
	t.Setenv("CODEX_API_KEY", "service-secret")
	makeClient := func(name, args, exit string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		src := `#!/bin/sh
[ "$*" = "` + args + `" ] || exit 90
[ "$PWD" -ef "$HOME" ] || exit 91
[ -z "${ANTHROPIC_API_KEY-}${OPENAI_API_KEY-}${CODEX_API_KEY-}" ] || exit 92
printf 'synthetic-account-metadata\n'
printf 'synthetic-token-fragment\n' >&2
exit ` + exit + "\n"
		if err := os.WriteFile(path, []byte(src), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	claude := makeClient("claude", "auth status", "1")
	codex := makeClient("codex", "login status", "0")
	got := DiscoverLocalClients(t.Context(), []string{dir}, "")
	if len(got) != 2 ||
		got[0].Name != "claude" || got[0].Path != claude || got[0].Status != "sign_in_unconfirmed" ||
		got[1].Name != "codex" || got[1].Path != codex || got[1].Status != "signed_in" {
		t.Fatalf("discovered clients: %+v", got)
	}
	if got[0].UnattendedRuntime != "not_integrated" || got[1].UnattendedRuntime != "supported" {
		t.Fatalf("unexpected runtime support: %+v", got)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "synthetic-") {
		t.Fatalf("client output was exposed: %s", data)
	}

	makeClient("codex", "login status", "7")
	if got := DiscoverLocalClients(t.Context(), []string{dir}, ""); got[1].Status != "check_failed" {
		t.Fatalf("failing executable status: %+v", got[1])
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, status := range DiscoverLocalClients(ctx, []string{dir}, "") {
		if status.Status != "check_failed" {
			t.Fatalf("canceled status check: %+v", status)
		}
	}
}
