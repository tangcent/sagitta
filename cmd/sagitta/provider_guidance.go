package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/workflow"
)

func interactive(g globals) bool {
	return !g.json && isatty.IsTerminal(os.Stdin.Fd()) &&
		isatty.IsTerminal(os.Stdout.Fd()) && isatty.IsTerminal(os.Stderr.Fd())
}

func providerHint(g globals, cmd string, args []string) {
	if !interactive(g) || len(args) == 0 {
		return
	}
	switch cmd {
	case "task", "run", "runs", "draft", "tool", "tools", "source", "sources",
		"connection", "connections", "cli", "clis", "mcp-server", "mcp-servers", "skill", "skills":
		if args[0] != "list" && args[0] != "show" {
			return
		}
	case "ops":
		if args[0] != "list" {
			return
		}
	default:
		return
	}
	showProviderGuidance(client.New(g.socket()), "", true)
}

func prepareWorkflowModels(g globals, c *client.Client, def *workflow.Definition) {
	if !interactive(g) || def == nil {
		return
	}
	seen := make(map[string]bool)
	for _, step := range def.Steps {
		if step.Model != nil && !seen[step.Model.Provider] {
			seen[step.Model.Provider] = true
			showProviderGuidance(c, step.Model.Provider, false)
		}
	}
}

func prepareSavedTask(g globals, c *client.Client, ref string) {
	if !interactive(g) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var task core.TaskView
	if _, err := c.DoContext(ctx, "GET", "/v1/tasks/"+ref, nil, nil, &task); err == nil {
		prepareWorkflowModels(g, c, &task.Definition)
	}
}

func prepareDraftModels(g globals, c *client.Client, id string, revision int) {
	if !interactive(g) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var draft core.DraftView
	if _, err := c.DoContext(ctx, "GET", "/v1/drafts/"+id, nil, nil, &draft); err == nil &&
		draft.State == "ready_for_review" && (revision == 0 || draft.Revision == revision) {
		for _, guidance := range draft.ProviderGuidance {
			renderProviderGuidance(c, guidance, false)
		}
	}
}

func showProviderGuidance(c *client.Client, name string, passive bool) {
	timeout := 6 * time.Second
	if passive {
		timeout = time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	var guidance core.ProviderGuidance
	_, err := c.DoContext(ctx, "POST", "/v1/providers/guidance", nil,
		service.ProviderGuidanceRequest{Provider: name, Passive: passive}, &guidance)
	cancel()
	if err == nil {
		renderProviderGuidance(c, guidance, passive)
	}
}

func renderProviderGuidance(c *client.Client, guidance core.ProviderGuidance, passive bool) {
	if guidance.Message == "" {
		return
	}
	fmt.Fprintln(os.Stderr, "Sagitta:", guidance.Message)
	if guidance.CodexPath == "" {
		if guidance.Runtime == "" {
			fmt.Fprintln(os.Stderr, "Run `sagitta provider discover` to check local clients, or `sagitta provider set` to configure one.")
		}
		return
	}
	if passive {
		fmt.Fprintln(os.Stderr, "A signed-in Codex CLI is available. Sagitta can offer it when a task uses a model.")
		return
	}
	fmt.Fprint(os.Stderr, "Use the signed-in Codex CLI as Sagitta's default runtime provider? [y/N] ")
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var settings core.ProviderSettings
		if _, err := c.DoContext(ctx, "POST", "/v1/providers/use-codex", nil, guidance, &settings); err != nil {
			fmt.Fprintln(os.Stderr, "Sagitta could not enable Codex:", err)
			return
		}
		fmt.Fprintf(os.Stderr, "Sagitta now uses %s for model steps without an explicit provider.\n", settings.Runtime)
	}
}

func providerCheckCmd(g globals, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: sagitta provider check [name]")
	}
	var req service.ProviderGuidanceRequest
	if len(args) == 1 {
		req.Provider = args[0]
	}
	c := client.New(g.socket())
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var guidance core.ProviderGuidance
	raw, err := c.DoContext(ctx, "POST", "/v1/providers/guidance", nil, req, &guidance)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		if guidance.Message == "" {
			fmt.Fprintln(w, "No provider setup problem detected.")
			return
		}
		fmt.Fprintln(w, guidance.Message)
		if guidance.CodexPath != "" {
			fmt.Fprintln(w, "A signed-in Codex CLI is available. Run a model task interactively to use the setup prompt.")
		}
	})
}

func providerUseCodexCmd(g globals, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: sagitta provider use-codex <approved-offer.json or ->")
	}
	var data []byte
	var err error
	if args[0] == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(args[0])
	}
	if err != nil {
		return err
	}
	var guidance core.ProviderGuidance
	if err := json.Unmarshal(data, &guidance); err != nil {
		return fmt.Errorf("invalid provider offer: %w", err)
	}
	c := client.New(g.socket())
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var settings core.ProviderSettings
	raw, err := c.DoContext(ctx, "POST", "/v1/providers/use-codex", nil, guidance, &settings)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		fmt.Fprintf(w, "Sagitta now uses %s for model steps without an explicit provider.\n", settings.Runtime)
	})
}
