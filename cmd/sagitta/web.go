package main

import (
	"fmt"
	"net/http"
	"os/exec"
	"runtime"

	"github.com/tangcent/sagitta/internal/client"
)

func webLink(g globals, action string, printOnly bool) error {
	var link struct {
		URL string `json:"url"`
	}
	if _, err := client.New(g.socket()).Do(http.MethodPost, "/v1/web/"+action, nil, nil, &link); err != nil {
		return err
	}
	if g.json || printOnly {
		return emit(g, link, link.URL+"\n")
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if err := exec.Command(opener, link.URL).Run(); err != nil {
		return fmt.Errorf("open the browser: %w; get a new link with sagitta web open --print", err)
	}
	return nil
}

type webCmd struct {
	Open webOpenCmd `cmd:"" default:"withargs" help:"open a fresh dashboard sign-in link"`
}

type webOpenCmd struct {
	Print bool `help:"print a one-time link instead of opening the browser"`
}

func runWeb(g globals, c *webCmd) error {
	return webLink(g, "open", c.Open.Print)
}

type uninstallCmd struct {
	Web uninstallWebCmd `cmd:"" help:"turn off the dashboard and revoke browser sessions"`
}

type uninstallWebCmd struct{}

func runUninstall(g globals, c *uninstallCmd) error {
	var result map[string]bool
	if _, err := client.New(g.socket()).Do(http.MethodPost, "/v1/web/disable", nil, nil, &result); err != nil {
		return err
	}
	return emit(g, result, "Web dashboard disabled.\n")
}
