package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/tangcent/sagitta/internal/mcp"
	"github.com/tangcent/sagitta/skills"
)

// version is reported to MCP clients.
const version = "0.4.0-dev"

type mcpCmd struct{}

// runMCP serves MCP on stdin and stdout. Each tool call runs this same
// binary as the CLI with --json, against the same data directory.
func runMCP(g globals, c *mcpCmd) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	run := func(ctx context.Context, cli []string) ([]byte, bool, error) {
		full := append([]string{"--json", "--home=" + g.home}, cli...)
		cmd := exec.CommandContext(ctx, exe, full...)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if out.Len() == 0 {
				return nil, false, fmt.Errorf("%s", bytes.TrimSpace(errOut.Bytes()))
			}
			return out.Bytes(), false, nil
		}
		return out.Bytes(), err == nil, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return (&mcp.Server{Run: run, Version: version}).Serve(ctx, os.Stdin, os.Stdout)
}

// installCmd adds optional components for browsers and agent clients.
type installCmd struct {
	Skills installSkillsCmd `cmd:"" aliases:"skill" help:"install the Sagitta skill for agent clients"`
	MCP    installMCPCmd    `cmd:"" name:"mcp" help:"show how to add the MCP server to agent clients"`
	Web    installWebCmd    `cmd:"" help:"turn on the local dashboard and open it"`
}

type installSkillsCmd struct {
	Dir   string `help:"install into this skills folder instead of the shared ~/.agents/skills"`
	Print bool   `help:"print the skill instead of installing it"`
}

type installMCPCmd struct{}

type installWebCmd struct {
	Print bool `help:"print a one-time link instead of opening the browser"`
}

// runInstall adds optional components for browsers and agent clients.
func runInstall(g globals, c *installCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "install ")
	switch sub {
	case "web":
		return webLink(g, "enable", c.Web.Print)
	case "skills":
		if c.Skills.Print {
			fmt.Print(skills.Sagitta)
			return nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		return installSkill(home, c.Skills.Dir, os.Stdout)
	case "mcp":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if p, err := filepath.EvalSymlinks(exe); err == nil {
			exe = p
		}
		// Each client keeps its own MCP configuration, so the client adds
		// the server; these are the commands for the common ones.
		fmt.Printf(`The Sagitta MCP server runs as "%[1]s mcp" over stdio. Add it to your agent client:

  Claude Code:  claude mcp add --scope user sagitta -- %[1]s mcp
  Codex:        codex mcp add sagitta -- %[1]s mcp

Other clients: a stdio server with command %[1]q and argument "mcp".
`, exe)
		return nil
	}
	return fmt.Errorf("unknown install component %q (skills, mcp)", sub)
}

// installSkill writes the skill to the shared agents folder and, when Claude
// Code is set up, makes its skills folder reach the same copy. A client that
// cannot create links, such as Windows without Developer Mode, gets a copy
// instead.
func installSkill(home, dir string, out io.Writer) error {
	if dir != "" {
		target := filepath.Join(dir, "sagitta")
		if err := writeSkillDir(target); err != nil {
			return err
		}
		fmt.Fprintf(out, "Installed the Sagitta skill at %s.\n", filepath.Join(target, "SKILL.md"))
		return nil
	}

	shared := filepath.Join(home, ".agents", "skills", "sagitta")
	if err := writeSkillDir(shared); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed the Sagitta skill at %s.\n", filepath.Join(shared, "SKILL.md"))

	if !claudeInstalled(home) {
		return nil
	}
	claudeSkill := filepath.Join(claudeConfigDir(home), "skills", "sagitta")
	if samePath(claudeSkill, shared) {
		fmt.Fprintf(out, "Claude Code reads the shared copy through %s.\n", claudeSkill)
		return nil
	}
	if err := linkSkillDir(claudeSkill, shared); err != nil {
		if copyErr := writeSkillDir(claudeSkill); copyErr != nil {
			return fmt.Errorf("link %s to %s: %v; copy: %v", claudeSkill, shared, err, copyErr)
		}
		fmt.Fprintf(out, "Copied the Sagitta skill to %s; it could not be linked to the shared copy: %v\n",
			filepath.Join(claudeSkill, "SKILL.md"), err)
		return nil
	}
	fmt.Fprintf(out, "Linked %s to the shared copy.\n", claudeSkill)
	return nil
}

// writeSkillDir writes the embedded skill into dir, replacing its SKILL.md.
func writeSkillDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skills.Sagitta), 0o644)
}

// linkSkillDir replaces whatever occupies link with a link to target. An
// existing folder is replaced only when it holds nothing but this skill, so a
// user's own files are never deleted.
func linkSkillDir(link, target string) error {
	info, err := os.Lstat(link)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		if err := os.Remove(link); err != nil {
			return err
		}
	case err == nil && info.IsDir():
		if !holdsOnlySagittaSkill(link) {
			return fmt.Errorf("%s holds other files", link)
		}
		if err := os.RemoveAll(link); err != nil {
			return err
		}
	case err == nil:
		return fmt.Errorf("%s exists and is not a folder", link)
	case !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, link)
}

// holdsOnlySagittaSkill reports whether dir is an earlier copy of this skill.
func holdsOnlySagittaSkill(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "SKILL.md" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	return err == nil && string(b) == skills.Sagitta
}

// claudeConfigDir is where Claude Code keeps its configuration.
func claudeConfigDir(home string) string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(home, ".claude")
}

// claudeInstalled reports whether Claude Code is set up on this machine.
func claudeInstalled(home string) bool {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		info, err := os.Stat(dir)
		return err == nil && info.IsDir()
	}
	if info, err := os.Stat(filepath.Join(home, ".claude")); err == nil && info.IsDir() {
		return true
	}
	_, err := exec.LookPath("claude")
	return err == nil
}

// samePath reports whether two paths reach the same file.
func samePath(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(ra), filepath.Clean(rb))
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// httpClientWithCA trusts the system roots plus the PEM certificates in
// file, for an integration behind a private CA.
func httpClientWithCA(file string) (*http.Client, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no PEM certificates", file)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}, nil
}
