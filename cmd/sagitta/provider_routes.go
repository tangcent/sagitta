package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

func providerInventoryCmd(g globals, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: sagitta provider inventory")
	}
	var inventory core.ProviderInventory
	raw, err := client.New(g.socket()).Do("GET", "/v1/providers/inventory", nil, nil, &inventory)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printProviderInventory(w, inventory) })
}

func providerRoutesCmd(g globals, args []string) error {
	fs := flag.NewFlagSet("provider routes", flag.ContinueOnError)
	file := fs.String("file", "", "replace both route orders with a JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: sagitta provider routes [--file routes.json]")
	}
	c := client.New(g.socket())
	var routes core.ProviderRoutes
	if *file != "" {
		input, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer input.Close()
		decoder := json.NewDecoder(input)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&routes); err != nil {
			return fmt.Errorf("read routes: %w", err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return errors.New("routes file must contain one JSON object")
		}
		if _, err := c.Do("PUT", "/v1/providers/routes", nil, routes, nil); err != nil {
			return err
		}
	}
	raw, err := c.Do("GET", "/v1/providers/routes", nil, nil, &routes)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printProviderRoutes(w, routes) })
}

func providerInitCmd(g globals, args []string) error {
	fs := flag.NewFlagSet("provider init", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "save the previewed route proposal, or generate and save one")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: sagitta provider init [--apply]")
	}
	var init core.ProviderInitialization
	raw, err := client.New(g.socket()).Do("POST", "/v1/providers/init", nil, service.ProviderInitRequest{Apply: *apply}, &init)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		printProviderInventory(w, init.Inventory)
		fmt.Fprintf(w, "\nRouting planner: %s/%s\n", init.Bootstrap.Provider, init.Bootstrap.Model)
		printProviderRoutes(w, init.Routes)
		fmt.Fprintln(w, init.Reason)
		if init.Applied {
			fmt.Fprintln(w, "Saved both provider routes.")
		} else {
			fmt.Fprintln(w, "Preview only. Run sagitta provider init --apply within 30 minutes to save this proposal.")
		}
	})
}

func printProviderInventory(w io.Writer, inventory core.ProviderInventory) {
	for _, local := range inventory.Clients {
		fmt.Fprintf(w, "%s: %s (unattended runtime: %s)\n", local.Title, local.Status, local.UnattendedRuntime)
	}
	for _, account := range inventory.Accounts {
		fmt.Fprintf(w, "\n%s (%s)\n", account.Provider, account.Type)
		if account.Error != "" {
			fmt.Fprintf(w, "  %s\n", account.Error)
		}
		for _, m := range account.Models {
			label := ""
			if !m.StructuredOutput {
				label = " (structured output unavailable)"
			}
			fmt.Fprintf(w, "  %s%s\n", m.ID, label)
		}
	}
	if len(inventory.Accounts) == 0 {
		fmt.Fprintln(w, "No provider accounts are available to query.")
	}
}

func printProviderRoutes(w io.Writer, routes core.ProviderRoutes) {
	for _, role := range []string{"Planner", "Runtime"} {
		route := routes.Planner
		if role == "Runtime" {
			route = routes.Runtime
		}
		if len(route) == 0 {
			fmt.Fprintf(w, "%s: existing provider default\n", role)
			continue
		}
		targets := make([]string, 0, len(route))
		for _, target := range route {
			targets = append(targets, target.Provider+"/"+target.Model)
		}
		fmt.Fprintf(w, "%s: %s\n", role, strings.Join(targets, " → "))
	}
}
