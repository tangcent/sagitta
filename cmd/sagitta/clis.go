package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/cliint"
)

func cliCmd(g globals, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sagitta cli list|check <name>")
	}
	c := client.New(g.socket())
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New("usage: sagitta cli list")
		}
		var ss []cliint.Status
		raw, err := c.Do("GET", "/v1/clis", nil, nil, &ss)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tTITLE\tSTATUS\tPATH\tOPERATIONS")
			for _, s := range ss {
				path := s.Path
				if path == "" {
					path = "-"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.Title, s.Status, path, strings.Join(s.Operations, ", "))
			}
			tw.Flush()
		})
	case "check":
		if len(args) != 2 {
			return errors.New("usage: sagitta cli check <name>")
		}
		var s cliint.Status
		raw, err := c.Do("POST", "/v1/clis/"+url.PathEscape(args[1])+"/check", nil, nil, &s)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "%s (%s): %s\n", s.Title, s.Name, s.Status)
			if s.Path != "" {
				fmt.Fprintf(w, "  program: %s", s.Path)
				if s.Version != "" {
					fmt.Fprintf(w, " (%s)", s.Version)
				}
				fmt.Fprintln(w)
			}
			if s.Reason != "" {
				fmt.Fprintf(w, "  %s\n", s.Reason)
			}
		})
	}
	return fmt.Errorf("unknown cli command %q; use list or check", args[0])
}
