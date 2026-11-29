package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
	"github.com/tangcent/sagitta/internal/tools"
)

func readTool(path string) (tools.Def, error) {
	var d tools.Def
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return d, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("%s is not a valid tool document: %v", path, err)
	}
	return d, nil
}

type toolCmd struct {
	Review toolReviewCmd `cmd:"" help:"check a reusable tool version"`
	Create toolCreateCmd `cmd:"" help:"publish and approve a reusable tool version"`
	List   toolListCmd   `cmd:"" help:"list published tools"`
	Show   toolShowCmd   `cmd:"" help:"show a tool"`
}

type toolReviewCmd struct {
	File string `name:"f" short:"f" help:"tool JSON file (- for stdin)"`
}

type toolCreateCmd struct {
	File string `name:"f" short:"f" help:"tool JSON file (- for stdin)"`
}

type toolListCmd struct{}

type toolShowCmd struct {
	Name string `arg:"" help:"tool name[@version]"`
}

func runTool(g globals, c *toolCmd, cmd string) error {
	sub := strings.TrimPrefix(cmd, "tool ")
	cl := client.New(g.socket())
	switch sub {
	case "review", "create":
		file := c.Review.File
		if sub == "create" {
			file = c.Create.File
		}
		if file == "" {
			return errors.New("-f tool.json is required")
		}
		d, err := readTool(file)
		if err != nil {
			return err
		}
		if sub == "review" {
			var res service.ToolReviewResponse
			raw, err := cl.Do("POST", "/v1/tools/review", nil, d, &res)
			if err != nil {
				return err
			}
			return emitRaw(g, raw, func(w io.Writer) {
				printToolReview(w, res.Review, res.Existing)
				fmt.Fprintln(w, "\nNothing is published until you run `sagitta tool create`.")
			})
		}
		var res service.ToolCreateResponse
		raw, err := cl.Do("POST", "/v1/tools", nil, d, &res)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			ref := fmt.Sprintf("%s@%d", res.Tool.Name, res.Tool.Version)
			if res.Created {
				fmt.Fprintf(w, "Published tool %s, approved. Workflows can call it as \"op\": %q.\n", ref, ref)
			} else {
				fmt.Fprintf(w, "Tool %s already has this exact content; nothing new was published.\n", ref)
			}
		})
	case "list":
		var ts []core.ToolView
		raw, err := cl.Do("GET", "/v1/tools", nil, nil, &ts)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(ts) == 0 {
				fmt.Fprintln(w, "No tools published.")
				return
			}
			versions := map[string][]string{}
			for _, t := range ts {
				versions[t.Name] = append(versions[t.Name], fmt.Sprint(t.Version))
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "TOOL\tLATEST\tVERSIONS\tEFFECT\tDESCRIPTION")
			for _, t := range ts {
				if t.Latest {
					fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", t.Name, t.Version, strings.Join(versions[t.Name], ","), t.Effect, t.Description)
				}
			}
			tw.Flush()
		})
	case "show":
		var t core.ToolView
		raw, err := cl.Do("GET", "/v1/tools/"+url.PathEscape(c.Show.Name), nil, nil, &t)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			printToolReview(w, t.Review, false)
			fmt.Fprintf(w, "  approved by %s on %s\n", t.ApprovedBy, t.CreatedAt.Local().Format("2006-01-02 15:04"))
		})
	}
	return fmt.Errorf("unknown tool command %q", sub)
}

func printToolReview(w io.Writer, r tools.Review, existing bool) {
	fmt.Fprintf(w, "Tool %s: %s\n", r.Ref, r.Description)
	if existing {
		fmt.Fprintln(w, "  (identical to the published version; nothing new would be stored)")
	}
	fmt.Fprintf(w, "  effect: %s\n", r.Effect)
	names := make([]string, 0, len(r.Inputs))
	for k := range r.Inputs {
		names = append(names, k)
	}
	sort.Strings(names)
	fmt.Fprintln(w, "  inputs:")
	for _, k := range names {
		p := r.Inputs[k]
		req := ""
		if p.Required {
			req = ", required"
		}
		fmt.Fprintf(w, "    - %s (%s%s) %s\n", k, p.Type, req, p.Description)
	}
	outs := make([]string, 0, len(r.Outputs))
	for k, t := range r.Outputs {
		outs = append(outs, fmt.Sprintf("%s (%s)", k, t))
	}
	sort.Strings(outs)
	fmt.Fprintf(w, "  outputs: %s\n", strings.Join(outs, ", "))
	if len(r.Effects) == 0 {
		fmt.Fprintln(w, "  may reach: nothing (no network, files or operations)")
	} else {
		fmt.Fprintln(w, "  may reach:")
		for _, e := range r.Effects {
			fmt.Fprintf(w, "    - %s\n", e)
		}
	}
	fmt.Fprintln(w, "  code (approving this version approves exactly this code):")
	for i, line := range strings.Split(strings.TrimRight(r.Source, "\n"), "\n") {
		fmt.Fprintf(w, "    %3d | %s\n", i+1, line)
	}
	fmt.Fprintf(w, "  content hash: %s\n", r.ContentHash[:12])
}
