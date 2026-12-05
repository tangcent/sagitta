package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRootRunInstallsLatest(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.1.0", "linux", "amd64", map[string]string{"v1.1.0": "new"}, &downloads)
	defer srv.Close()

	res, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.UpdateAvailable || !res.Updated || res.Restarted {
		t.Fatalf("result: %+v", res)
	}
	if got := readFile(t, exe); got != "new" {
		t.Fatalf("executable content %q, want new", got)
	}
	if downloads.Load() != 2 {
		t.Fatalf("downloads %d, want archive and checksums", downloads.Load())
	}
	assertNoSiblings(t, exe)
}

func TestRunCheckDoesNotDownload(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.1.0", "linux", "amd64", map[string]string{"v1.1.0": "new"}, &downloads)
	defer srv.Close()

	res, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Check:          true,
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.UpdateAvailable || res.Updated || res.Latest != "v1.1.0" {
		t.Fatalf("result: %+v", res)
	}
	if downloads.Load() != 0 {
		t.Fatalf("downloads %d, want none", downloads.Load())
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable content %q, want old", got)
	}
}

func TestRunUpToDateDoesNothing(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.0.0", "linux", "amd64", nil, &downloads)
	defer srv.Close()

	res, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.UpdateAvailable || res.Updated {
		t.Fatalf("result: %+v", res)
	}
	if downloads.Load() != 0 {
		t.Fatalf("downloads %d, want none", downloads.Load())
	}
}

func TestRunForceReinstallsSameVersion(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.0.0", "linux", "amd64", map[string]string{"v1.0.0": "new"}, &downloads)
	defer srv.Close()

	res, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Force:          true,
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.UpdateAvailable || !res.Updated {
		t.Fatalf("result: %+v", res)
	}
	if got := readFile(t, exe); got != "new" {
		t.Fatalf("executable content %q, want new", got)
	}
}

func TestRunPinnedOlderTagNeedsForce(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.0.0", "linux", "amd64", map[string]string{"v0.9.0": "new"}, &downloads)
	defer srv.Close()

	o := Options{
		CurrentVersion: "v1.0.0",
		Tag:            "v0.9.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Updated || downloads.Load() != 0 {
		t.Fatalf("result: %+v downloads %d", res, downloads.Load())
	}
	o.Force = true
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatalf("Run with force: %v", err)
	}
	if got := readFile(t, exe); got != "new" {
		t.Fatalf("executable content %q, want new", got)
	}
}

func TestRunExtractsWindowsZip(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.1.0", "windows", "amd64", map[string]string{"v1.1.0": "new"}, &downloads)
	defer srv.Close()

	if _, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "windows",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := readFile(t, exe); got != "new" {
		t.Fatalf("executable content %q, want new", got)
	}
}

func TestRunRejectsBadChecksum(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "v1.1.0"})
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
			_, _ = io.WriteString(w, strings.Repeat("0", 64)+"  sagitta-v1.1.0-linux-amd64.tar.gz\n")
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			_, _ = w.Write(tarGz(t, "sagitta", "new"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	_, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("error %v, want checksum failure", err)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable content %q, want old", got)
	}
}

func TestRunRollsBackWhenServiceFails(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.1.0", "linux", "amd64", map[string]string{"v1.1.0": "new"}, &downloads)
	defer srv.Close()
	svc := &fakeService{loaded: true, err: errors.New("service did not start")}

	res, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Service:        svc,
		Validate:       func(path, tag string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "service did not start") {
		t.Fatalf("error %v, want service failure", err)
	}
	if res.Updated {
		t.Fatalf("result: %+v", res)
	}
	if svc.restarts != 1 {
		t.Fatalf("restarts %d, want 1", svc.restarts)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable content %q, want restored old", got)
	}
	assertNoSiblings(t, exe)
}

func TestRunKeepsOldExecutableWhenValidationFails(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	var downloads atomic.Int32
	srv := releaseServer(t, "v1.1.0", "linux", "amd64", map[string]string{"v1.1.0": "new"}, &downloads)
	defer srv.Close()

	_, err := Run(context.Background(), Options{
		CurrentVersion: "v1.0.0",
		Exe:            exe,
		OS:             "linux",
		Arch:           "amd64",
		Repo:           "o/r",
		APIBase:        srv.URL,
		DownloadBase:   srv.URL + "/download",
		Client:         srv.Client(),
		Validate:       func(path, tag string) error { return errors.New("reports the wrong version") },
	})
	if err == nil || !strings.Contains(err.Error(), "self-check") {
		t.Fatalf("error %v, want self-check failure", err)
	}
	if got := readFile(t, exe); got != "old" {
		t.Fatalf("executable content %q, want old", got)
	}
	assertNoSiblings(t, exe)
}

func TestRunRejectsInvalidTag(t *testing.T) {
	exe := writeTestExecutable(t, "old")
	_, err := Run(context.Background(), Options{CurrentVersion: "v1.0.0", Tag: "latest", Exe: exe})
	if err == nil || !strings.Contains(err.Error(), "vMAJOR.MINOR.PATCH") {
		t.Fatalf("error %v, want tag error", err)
	}
}

func TestNewerThan(t *testing.T) {
	cases := []struct {
		candidate, current string
		want               bool
	}{
		{"v1.1.0", "v1.0.0", true},
		{"v1.0.1", "v1.0.0", true},
		{"v2.0.0", "v1.9.9", true},
		{"v1.0.0", "v1.0.0", false},
		{"v1.0.0", "v1.1.0", false},
		{"v1.0.0", "0.4.0-dev", true},
		{"v1.0.0", "dev", true},
		{"v1.0.0", "v1.0.0-dev", true},
		{"v1.0.0", "v1.0.0-rc1", true},
	}
	for _, tc := range cases {
		if got := newerThan(tc.candidate, tc.current); got != tc.want {
			t.Errorf("newerThan(%q, %q) = %v, want %v", tc.candidate, tc.current, got, tc.want)
		}
	}
}

func TestArchiveName(t *testing.T) {
	if got := archiveName("v1.2.3", "linux", "amd64"); got != "sagitta-v1.2.3-linux-amd64.tar.gz" {
		t.Errorf("linux archive %q", got)
	}
	if got := archiveName("v1.2.3", "windows", "arm64"); got != "sagitta-v1.2.3-windows-arm64.zip" {
		t.Errorf("windows archive %q", got)
	}
}

func TestChecksumFor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SHA256SUMS")
	content := strings.Repeat("a", 64) + "  sagitta-v1.0.0-linux-amd64.tar.gz\n" +
		strings.Repeat("b", 64) + "  sagitta-v1.0.0-windows-amd64.zip\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := checksumFor(path, "sagitta-v1.0.0-windows-amd64.zip")
	if err != nil {
		t.Fatalf("checksumFor: %v", err)
	}
	if got != strings.Repeat("b", 64) {
		t.Fatalf("checksum %q", got)
	}
	if _, err := checksumFor(path, "missing.tar.gz"); err == nil {
		t.Fatal("want an error for a missing entry")
	}
}

type fakeService struct {
	loaded   bool
	err      error
	restarts int
}

func (f *fakeService) Loaded() bool { return f.loaded }

func (f *fakeService) Restart() error {
	f.restarts++
	return f.err
}

func writeTestExecutable(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sagitta")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// assertNoSiblings checks that no backup or staging file is left next to the
// executable.
func assertNoSiblings(t *testing.T, exe string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(exe) {
			t.Errorf("leftover file %q", entry.Name())
		}
	}
}

// releaseServer serves the latest-release endpoint, one archive per tag, and
// a matching SHA256SUMS. contents maps a tag to the executable payload.
func releaseServer(t *testing.T, latest, goos, goarch string, contents map[string]string, downloads *atomic.Int32) *httptest.Server {
	t.Helper()
	archives := make(map[string][]byte, len(contents))
	var sums strings.Builder
	for tag, payload := range contents {
		body := archive(t, goos, payload)
		archives[tag] = body
		sum := sha256.Sum256(body)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), archiveName(tag, goos, goarch))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": latest})
	})
	mux.HandleFunc("/download/o/r/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		rest := strings.TrimPrefix(r.URL.Path, "/download/o/r/releases/download/")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		tag, name := parts[0], parts[1]
		switch {
		case name == archiveName(tag, goos, goarch):
			_, _ = w.Write(archives[tag])
		case name == "SHA256SUMS":
			_, _ = io.WriteString(w, sums.String())
		default:
			http.NotFound(w, r)
		}
	})
	return httptest.NewServer(mux)
}

func archive(t *testing.T, goos, payload string) []byte {
	t.Helper()
	if goos == "windows" {
		return zipArchive(t, "sagitta.exe", payload)
	}
	return tarGz(t, "sagitta", payload)
}

func tarGz(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipArchive(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
