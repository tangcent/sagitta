package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/tangcent/sagitta/internal/client"
	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

func skillCmd(g globals, args []string) error {
	const usageLine = "usage: sagitta skill review|add <folder> [--name N] | list [--available] | show <name>[@version] [--file <path>] | remove <name>"
	if len(args) == 0 {
		return errors.New(usageLine)
	}
	c := client.New(g.socket())
	sub := args[0]
	fs := flag.NewFlagSet("skill "+sub, flag.ContinueOnError)
	name := fs.String("name", "", "store the skill under this name instead of the one in its SKILL.md")
	available := fs.Bool("available", false, "list the skills installed for agent clients, and which are stored")
	file := fs.String("file", "", "print one stored file, as code steps read it")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		if len(pos) != 0 {
			return errors.New(usageLine)
		}
		if *available {
			var as []core.AvailableSkill
			raw, err := c.Do("GET", "/v1/skills/available", nil, nil, &as)
			if err != nil {
				return err
			}
			return emitRaw(g, raw, func(w io.Writer) { printAvailableSkills(w, as) })
		}
		var ss []core.SkillView
		raw, err := c.Do("GET", "/v1/skills", nil, nil, &ss)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			if len(ss) == 0 {
				fmt.Fprintln(w, "No skills stored. `sagitta skill list --available` shows the skills installed for your agents, and `sagitta skill add <folder>` stores one.")
				return
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tVERSION\tFILES\tSTATUS\tFROM")
			for _, s := range ss {
				st := "active"
				if s.Removed {
					st = "removed"
				}
				fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\n", s.Name, s.Version, s.Files, st, s.SourceDir)
			}
			tw.Flush()
		})
	case "review", "add":
		if len(pos) != 1 {
			return errors.New(usageLine)
		}
		// The service does not share this folder's working directory.
		dir, err := filepath.Abs(pos[0])
		if err != nil {
			return err
		}
		req := service.SkillRequest{Dir: dir, Name: *name}
		var v core.SkillView
		var raw json.RawMessage
		if sub == "review" {
			raw, err = c.Do("POST", "/v1/skills/review", nil, req, &v)
		} else {
			raw, err = c.Do("POST", "/v1/skills", nil, req, &v)
		}
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) { printSkill(w, sub, v) })
	case "show":
		if len(pos) != 1 {
			return errors.New(usageLine)
		}
		n, ver, _ := strings.Cut(pos[0], "@")
		q := url.Values{}
		if ver != "" {
			if _, err := strconv.Atoi(ver); err != nil {
				return fmt.Errorf("version %q must be a number", ver)
			}
			q.Set("version", ver)
		}
		if *file != "" {
			q.Set("path", *file)
			var f core.SkillFileView
			raw, err := c.Do("GET", "/v1/skills/"+url.PathEscape(n)+"/file", q, nil, &f)
			if err != nil {
				return err
			}
			return emitRaw(g, raw, func(w io.Writer) { fmt.Fprint(w, f.Content) })
		}
		var v core.SkillView
		raw, err := c.Do("GET", "/v1/skills/"+url.PathEscape(n), q, nil, &v)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) { printSkill(w, sub, v) })
	case "remove":
		if len(pos) != 1 {
			return errors.New(usageLine)
		}
		raw, err := c.Do("DELETE", "/v1/skills/"+url.PathEscape(pos[0]), nil, nil, nil)
		if err != nil {
			return err
		}
		return emitRaw(g, raw, func(w io.Writer) {
			fmt.Fprintf(w, "Removed skill %s. New workflows cannot use it; tasks that already use it keep the copy they were approved with.\n", pos[0])
		})
	}
	return fmt.Errorf("unknown skill command %q; %s", sub, usageLine)
}

func printSkill(w io.Writer, sub string, v core.SkillView) {
	switch {
	case sub == "review":
		fmt.Fprintf(w, "Skill %s would be stored as version %d. Nothing is stored yet.\n", v.Name, v.Version)
	case sub == "add" && !v.Created:
		fmt.Fprintf(w, "Skill %s is unchanged at version %d.\n", v.Name, v.Version)
	case sub == "add":
		fmt.Fprintf(w, "Stored skill %s version %d. Tasks keep the version they were approved with; add the folder again after it changes.\n", v.Name, v.Version)
	default:
		fmt.Fprintf(w, "Skill %s version %d", v.Name, v.Version)
		if v.Removed {
			fmt.Fprint(w, " (removed)")
		} else if !v.Latest {
			fmt.Fprint(w, " (not the latest)")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  %s\n", v.Description)
	fmt.Fprintf(w, "  from: %s\n", v.SourceDir)
	fmt.Fprintf(w, "  content hash: %s\n", v.ContentHash)
	fmt.Fprintln(w, "  files (code steps that list this skill can read them; nothing in it runs):")
	for _, f := range v.FileList {
		fmt.Fprintf(w, "    %s (%d bytes)\n", f.Path, f.Size)
	}
	for _, s := range v.Skipped {
		fmt.Fprintf(w, "  not stored: %s\n", s)
	}
}

func printAvailableSkills(w io.Writer, as []core.AvailableSkill) {
	if len(as) == 0 {
		fmt.Fprintln(w, "No skills found in your agents' skills folders.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTORED\tFOLDER")
	for _, a := range as {
		st := "-"
		switch {
		case a.Stored != "" && a.Changed:
			st = a.Stored + " (folder changed)"
		case a.Stored != "":
			st = a.Stored
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", a.Name, st, a.Dir)
	}
	tw.Flush()
	for _, a := range as {
		if a.Problem != "" {
			fmt.Fprintf(w, "%s: %s\n", a.Dir, a.Problem)
		}
	}
	fmt.Fprintln(w, "Store one for planning with `sagitta skill add <folder>`; add a changed folder again to store a new version.")
}
