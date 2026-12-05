// Package update replaces the running Sagitta executable with a release from
// GitHub. It checks the release tag, verifies the archive against the
// release's SHA256SUMS, runs the new executable once before installing it,
// and keeps the previous executable for a rollback when the service cannot
// start again.
package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRepo is the GitHub repository that publishes Sagitta releases.
	DefaultRepo = "tangcent/sagitta"
	// DefaultAPIBase resolves the latest release.
	DefaultAPIBase = "https://api.github.com"
	// DefaultDownloadBase serves the release assets.
	DefaultDownloadBase = "https://github.com"

	maxArchiveSize    = 256 << 20
	maxExecutableSize = 256 << 20
)

// Service is the registered background service, when there is one. Restart
// returns after the service is ready to accept requests.
type Service interface {
	Loaded() bool
	Restart() error
}

// Options describes one update attempt.
type Options struct {
	CurrentVersion string
	Tag            string // empty means the latest release
	Check          bool   // report what would happen without installing
	Force          bool   // install the tag even when it is not newer
	Exe            string // resolved path of the running executable
	OS             string // defaults to the build target
	Arch           string // defaults to the build target

	Repo         string
	APIBase      string
	DownloadBase string
	Client       *http.Client
	Service      Service
	// Validate runs the downloaded executable once and checks its reported
	// version. Tests replace it; Run defaults to validateVersion.
	Validate func(exe, tag string) error
	// Logf receives progress messages when set.
	Logf func(format string, args ...any)
}

// Result describes what Run found or did.
type Result struct {
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Updated         bool   `json:"updated"`
	Restarted       bool   `json:"restarted,omitempty"`
	Path            string `json:"path,omitempty"`
}

// Run checks for a release and, unless check is set, installs it over o.Exe.
func Run(ctx context.Context, o Options) (Result, error) {
	if o.Exe == "" {
		return Result{}, errors.New("the running executable path is unknown")
	}
	if o.OS == "" {
		o.OS = runtime.GOOS
	}
	if o.Arch == "" {
		o.Arch = runtime.GOARCH
	}
	if o.Repo == "" {
		o.Repo = DefaultRepo
	}
	if o.APIBase == "" {
		o.APIBase = DefaultAPIBase
	}
	if o.DownloadBase == "" {
		o.DownloadBase = DefaultDownloadBase
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 5 * time.Minute}
	}
	if o.Validate == nil {
		o.Validate = validateVersion
	}

	res := Result{Current: o.CurrentVersion}
	tag := normalizeTag(o.Tag)
	if tag == "" {
		latest, err := latestRelease(ctx, o)
		if err != nil {
			return res, err
		}
		tag = latest
	}
	if !validTag(tag) {
		return res, fmt.Errorf("release tag %q must have the form vMAJOR.MINOR.PATCH", o.Tag)
	}
	res.Latest = tag
	res.UpdateAvailable = newerThan(tag, o.CurrentVersion)
	if o.Check || (!res.UpdateAvailable && !o.Force) {
		return res, nil
	}
	if o.Logf != nil {
		o.Logf("installing Sagitta %s over %s", tag, o.CurrentVersion)
	}

	staged, err := stageExecutable(o.Exe)
	if err != nil {
		return res, err
	}
	stagedPath := staged
	defer os.Remove(stagedPath)

	work, err := os.MkdirTemp("", "sagitta-update-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(work)

	name := archiveName(tag, o.OS, o.Arch)
	if o.Logf != nil {
		o.Logf("downloading %s", name)
	}
	base := fmt.Sprintf("%s/%s/releases/download/%s", strings.TrimRight(o.DownloadBase, "/"), o.Repo, tag)
	archivePath := filepath.Join(work, name)
	sumsPath := filepath.Join(work, "SHA256SUMS")
	if err := download(ctx, o.Client, base+"/"+name, archivePath); err != nil {
		return res, err
	}
	if err := download(ctx, o.Client, base+"/SHA256SUMS", sumsPath); err != nil {
		return res, err
	}
	want, err := checksumFor(sumsPath, name)
	if err != nil {
		return res, err
	}
	if err := verifyFile(archivePath, want); err != nil {
		return res, err
	}
	if err := extractExecutable(archivePath, name, stagedPath); err != nil {
		return res, err
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return res, fmt.Errorf("make the new executable runnable: %w", err)
	}
	if err := o.Validate(stagedPath, tag); err != nil {
		return res, fmt.Errorf("%s failed its self-check before installation: %w", tag, err)
	}

	backup, err := replace(o.Exe, stagedPath)
	if err != nil {
		return res, err
	}
	if o.Service != nil && o.Service.Loaded() {
		if err := o.Service.Restart(); err != nil {
			return res, rollback(o.Exe, backup, fmt.Errorf("start the updated service: %w", err))
		}
		res.Restarted = true
	}
	// Windows cannot remove the previous executable while this process still
	// runs it; the next update tries again.
	_ = os.Remove(backup)
	res.Updated = true
	res.Path = o.Exe
	return res, nil
}

// latestRelease asks GitHub for the newest published tag.
func latestRelease(ctx context.Context, o Options) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	url := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(o.APIBase, "/"), o.Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "sagitta-update")
	resp, err := o.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("find the latest release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("find the latest release: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil {
		return "", fmt.Errorf("read the latest release: %w", err)
	}
	tag := normalizeTag(release.TagName)
	if !validTag(tag) {
		return "", fmt.Errorf("the latest release has no usable tag (%q)", release.TagName)
	}
	return tag, nil
}

// normalizeTag accepts "1.2.3" as well as "v1.2.3" and returns "" for an
// empty tag.
func normalizeTag(tag string) string {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return ""
	}
	if !strings.HasPrefix(tag, "v") {
		return "v" + tag
	}
	return tag
}

// validTag reports whether tag is vMAJOR.MINOR.PATCH, optionally with a
// pre-release suffix such as -dev. Release assets only use plain tags.
func validTag(tag string) bool {
	_, ok := parseSemver(tag)
	if !ok {
		return false
	}
	// A pre-release tag has no published archive under that name.
	return !strings.Contains(tag, "-")
}

type semver struct {
	major, minor, patch int
	pre                 string
}

func parseSemver(s string) (semver, bool) {
	var v semver
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	core, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, false
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" {
			return v, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return v, false
		}
		nums[i] = n
	}
	if hasPre {
		if pre == "" {
			return v, false
		}
		v.pre = pre
	}
	v.major, v.minor, v.patch = nums[0], nums[1], nums[2]
	return v, true
}

// newerThan reports whether candidate is a later release than current. A
// current version that is not a release, such as "0.4.0-dev" or a source
// build, is always older than a release tag.
func newerThan(candidate, current string) bool {
	next, ok := parseSemver(candidate)
	if !ok {
		return false
	}
	cur, ok := parseSemver(current)
	if !ok {
		return true
	}
	if next.major != cur.major {
		return next.major > cur.major
	}
	if next.minor != cur.minor {
		return next.minor > cur.minor
	}
	if next.patch != cur.patch {
		return next.patch > cur.patch
	}
	// A release supersedes a pre-release of the same version.
	return next.pre == "" && cur.pre != ""
}

func archiveName(tag, goos, goarch string) string {
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("sagitta-%s-%s-%s.%s", tag, goos, goarch, ext)
}

func download(ctx context.Context, c *http.Client, url, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "sagitta-update")
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", filepath.Base(path), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", filepath.Base(path), resp.Status)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxArchiveSize+1))
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("download %s: %w", filepath.Base(path), copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if n > maxArchiveSize {
		return fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), maxArchiveSize)
	}
	return nil
}

// checksumFor reads the SHA-256 for name from a SHA256SUMS file.
func checksumFor(path, name string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "./") != name {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != sha256.Size*2 {
			return "", fmt.Errorf("invalid checksum for %s", name)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", fmt.Errorf("invalid checksum for %s", name)
		}
		return sum, nil
	}
	return "", fmt.Errorf("SHA256SUMS has no entry for %s", name)
}

func verifyFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum verification failed for %s", filepath.Base(path))
	}
	return nil
}

func extractExecutable(archivePath, name, dest string) error {
	if strings.HasSuffix(name, ".zip") {
		return extractZip(archivePath, dest)
	}
	return extractTarGz(archivePath, dest)
}

func extractTarGz(archivePath, dest string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Base(archivePath), err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", filepath.Base(archivePath), err)
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != "sagitta" {
			continue
		}
		return writeExecutable(dest, tr)
	}
	return fmt.Errorf("%s has no Sagitta executable", filepath.Base(archivePath))
}

func extractZip(archivePath, dest string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Base(archivePath), err)
	}
	defer zr.Close()
	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() || filepath.Base(entry.Name) != "sagitta.exe" {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeExecutable(dest, rc)
		rc.Close()
		return err
	}
	return fmt.Errorf("%s has no Sagitta executable", filepath.Base(archivePath))
}

func writeExecutable(dest string, r io.Reader) error {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, maxExecutableSize+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > maxExecutableSize {
		return fmt.Errorf("the executable is larger than %d bytes", maxExecutableSize)
	}
	if n == 0 {
		return errors.New("the archive contains an empty executable")
	}
	return nil
}

// stageExecutable reserves a temporary file next to the executable, which
// keeps the replacement and any rollback on one filesystem.
func stageExecutable(exe string) (string, error) {
	dir := filepath.Dir(exe)
	cleanupStale(exe)
	f, err := os.CreateTemp(dir, ".sagitta-update-*")
	if err != nil {
		return "", fmt.Errorf("write to %s: %w", dir, err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// replace moves the current executable aside and puts staged in its place.
// It returns the backup path, or "" when there was nothing to back up.
func replace(exe, staged string) (string, error) {
	backup := exe + ".old"
	if err := os.Remove(backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A previous run, or a file locked by a running image, can hold the
		// plain backup name; fall back to a unique one.
		backup = fmt.Sprintf("%s.old.%d", exe, os.Getpid())
		_ = os.Remove(backup)
	}
	if _, err := os.Lstat(exe); errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(staged, exe); err != nil {
			return "", fmt.Errorf("install the new executable: %w", err)
		}
		return "", nil
	} else if err != nil {
		return "", err
	}
	if err := os.Rename(exe, backup); err != nil {
		return "", fmt.Errorf("move the current executable aside: %w", err)
	}
	if err := os.Rename(staged, exe); err != nil {
		_ = os.Rename(backup, exe)
		return "", fmt.Errorf("install the new executable: %w", err)
	}
	return backup, nil
}

// rollback restores the backup and leaves the failed executable aside for
// inspection or removal.
func rollback(exe, backup string, cause error) error {
	if backup == "" {
		return cause
	}
	aside := fmt.Sprintf("%s.failed.%d", exe, os.Getpid())
	_ = os.Remove(aside)
	if err := os.Rename(exe, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%v; moving the failed executable aside also failed: %w", cause, err)
	}
	if err := os.Rename(backup, exe); err != nil {
		return fmt.Errorf("%v; restoring the previous executable also failed: %w", cause, err)
	}
	_ = os.Remove(aside)
	return cause
}

// cleanupStale removes files left by an earlier update. On Windows the
// previous executable stays until the process running it exits, so a failed
// removal here is expected.
func cleanupStale(exe string) {
	dir := filepath.Dir(exe)
	base := filepath.Base(exe)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, base+".old") || strings.HasPrefix(name, base+".failed.") ||
			strings.HasPrefix(name, ".sagitta-update-") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// validateVersion runs the downloaded executable and compares the version it
// reports with the release tag.
func validateVersion(exe, tag string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "version", "--json").Output()
	if err != nil {
		// Releases from before the version command still have to start. The
		// checksum already ties the archive to the tag in that case.
		checkCtx, checkCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer checkCancel()
		if _, helpErr := exec.CommandContext(checkCtx, exe, "help").Output(); helpErr != nil {
			return err
		}
		return nil
	}
	var reported struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &reported); err != nil {
		return fmt.Errorf("read the version of the downloaded executable: %w", err)
	}
	if normalizeTag(reported.Version) != tag {
		return fmt.Errorf("the downloaded executable reports version %q", reported.Version)
	}
	return nil
}
