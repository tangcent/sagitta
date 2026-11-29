package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

type providerInventoryCmd struct{}

func runProviderInventory(g globals, c *providerInventoryCmd) error {
	var inventory core.ProviderInventory
	raw, err := client.New(g.socket()).Do("GET", "/v1/providers/inventory", nil, nil, &inventory)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printProviderInventory(w, inventory) })
}

type providerRoutesCmd struct {
	File string `help:"replace both route orders with a JSON file"`
}

func runProviderRoutes(g globals, c *providerRoutesCmd) error {
	cl := client.New(g.socket())
	var routes core.ProviderRoutes
	if c.File != "" {
		input, err := os.Open(c.File)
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
		if _, err := cl.Do("PUT", "/v1/providers/routes", nil, routes, nil); err != nil {
			return err
		}
	}
	raw, err := cl.Do("GET", "/v1/providers/routes", nil, nil, &routes)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) { printProviderRoutes(w, routes) })
}

type providerInitCmd struct {
	Apply bool `help:"save the previewed route proposal, or generate and save one"`
}

func runProviderInit(g globals, c *providerInitCmd) error {
	var init core.ProviderInitialization
	raw, err := client.New(g.socket()).Do("POST", "/v1/providers/init", nil, service.ProviderInitRequest{Apply: c.Apply}, &init)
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
