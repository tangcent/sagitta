package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tangcent/sagitta/internal/mcp"
	"github.com/tangcent/sagitta/skills"
)

// version is reported to MCP clients.
const version = "0.4.0-dev"

// mcpCmd serves MCP on stdin and stdout. Each tool call runs this same
// binary as the CLI with --json, against the same data directory.
func mcpCmd(g globals, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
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
func installCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta install skills [--dir DIR] [--print] | sagitta install mcp | sagitta install web [--print]")
	}
	switch args[0] {
	case "web":
		return webLink(g, "enable", args[1:])
	case "skills", "skill":
		fs := flag.NewFlagSet("install skills", flag.ContinueOnError)
		home, _ := os.UserHomeDir()
		dir := fs.String("dir", filepath.Join(home, ".claude", "skills"), "the skills directory of your agent client")
		printOnly := fs.Bool("print", false, "print the skill instead of installing it")
		if _, err := parseFlags(fs, args[1:]); err != nil {
			return err
		}
		if *printOnly {
			fmt.Print(skills.Sagitta)
			return nil
		}
		target := filepath.Join(*dir, "sagitta", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(skills.Sagitta), 0o644); err != nil {
			return err
		}
		fmt.Printf("Installed the Sagitta skill at %s.\n", target)
		return nil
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
	return fmt.Errorf("unknown install component %q (skills, mcp)", args[0])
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
