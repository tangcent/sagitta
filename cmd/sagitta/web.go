package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"

	"github.com/tangcent/sagitta/internal/client"
)

func webLink(g globals, action string, args []string) error {
	fs := flag.NewFlagSet("web "+action, flag.ContinueOnError)
	printOnly := fs.Bool("print", false, "print a one-time link instead of opening the browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected web argument")
	}
	var link struct {
		URL string `json:"url"`
	}
	if _, err := client.New(g.socket()).Do(http.MethodPost, "/v1/web/"+action, nil, nil, &link); err != nil {
		return err
	}
	if g.json || *printOnly {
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

func webCmd(g globals, args []string) error {
	if len(args) == 0 || args[0] != "open" {
		return errors.New("usage: sagitta web open [--print]")
	}
	return webLink(g, "open", args[1:])
}

func uninstallWeb(g globals, args []string) error {
	if len(args) != 1 || args[0] != "web" {
		return errors.New("usage: sagitta uninstall web")
	}
	var result map[string]bool
	if _, err := client.New(g.socket()).Do(http.MethodPost, "/v1/web/disable", nil, nil, &result); err != nil {
		return err
	}
	return emit(g, result, "Web dashboard disabled.\n")
}
