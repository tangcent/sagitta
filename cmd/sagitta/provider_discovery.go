package main

import (
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/model"
)

func providerDiscoverCmd(g globals, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: sagitta provider discover")
	}
	var clients []model.LocalClientStatus
	raw, err := client.New(g.socket()).Do("GET", "/v1/providers/discover", nil, nil, &clients)
	if err != nil {
		return err
	}
	return emitRaw(g, raw, func(w io.Writer) {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "CLIENT	SIGN-IN STATUS	UNATTENDED RUNTIME	PATH")
		for _, c := range clients {
			fmt.Fprintf(tw, "%s	%s	%s	%s\n", c.Title, c.Status, c.UnattendedRuntime, c.Path)
		}
		tw.Flush()
		fmt.Fprintln(w, "Checked from the Sagitta service. Configure scheduled model steps with sagitta provider set.")
	})
}
