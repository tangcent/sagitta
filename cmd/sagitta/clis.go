package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/cliint"
)

type cliCmd struct {
	List  cliListCmd  `cmd:"" help:"show the command-line programs workflows can run (gh) and their sign-in"`
	Check cliCheckCmd `cmd:"" help:"check one from the service, where runs use it"`
}

type cliListCmd struct{}

type cliCheckCmd struct {
	Name string `arg:"" help:"program name"`
}

func runCLI(g globals, c *cliCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "cli ")
	cl := client.New(g.socket())
	switch sub {
	case "list":
		var ss []cliint.Status
		raw, err := cl.Do("GET", "/v1/clis", nil, nil, &ss)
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
		var s cliint.Status
		raw, err := cl.Do("POST", "/v1/clis/"+url.PathEscape(c.Check.Name)+"/check", nil, nil, &s)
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
	return fmt.Errorf("unknown cli command %q; use list or check", sub)
}
