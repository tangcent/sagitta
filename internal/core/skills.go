package core

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/skills"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/workflow"
)

// SkillView is one stored skill version.
type SkillView struct {
	workflow.SkillSpec
	Latest     bool          `json:"latest"`
	FileList   []skills.File `json:"file_list"`
	Skipped    []string      `json:"skipped,omitempty"`
	ApprovedBy string        `json:"approved_by,omitempty"`
	// Created is false when the folder matched the latest version, which
	// is returned instead of a new one.
	Created bool `json:"created"`
}

func skillSpec(v store.SkillVersion) workflow.SkillSpec {
	return workflow.SkillSpec{Name: v.Name, Version: v.Version, Description: v.Description, SourceDir: v.SourceDir,
		Files: len(v.Files), ContentHash: v.Hash, Removed: v.Removed}
}

func viewSkill(v store.SkillVersion, latest bool) SkillView {
	out := SkillView{SkillSpec: skillSpec(v), Latest: latest, Skipped: v.Skipped, ApprovedBy: v.ApprovedBy, FileList: []skills.File{}}
	for p, n := range v.Files {
		out.FileList = append(out.FileList, skills.File{Path: p, Size: n})
	}
	sort.Slice(out.FileList, func(a, b int) bool { return out.FileList[a].Path < out.FileList[b].Path })
	return out
}

func (c *Core) addSkills(reg *ops.Registry) error {
	vs, err := c.cfg.Store.ListSkillVersions()
	if err != nil {
		return err
	}
	for _, v := range vs {
		reg.AddSkill(skillSpec(v))
	}
	return nil
}

// readSkill reads a skill folder and checks the name it will be stored
// under: name if given, else the name in its front matter.
func readSkill(dir, name string) (skills.Snapshot, error) {
	s, err := skills.Read(dir)
	if err != nil {
		return s, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	if name != "" {
		s.Name = name
	}
	if s.Name == "" {
		return s, errf(CodeInvalid, "%s/SKILL.md has no name in its front matter; give one with --name", s.Dir)
	}
	if err := skills.CheckName(s.Name); err != nil {
		return s, errf(CodeInvalid, "%v; give another with --name", err)
	}
	return s, nil
}

func snapshotView(s skills.Snapshot, version int) SkillView {
	v := SkillView{SkillSpec: workflow.SkillSpec{Name: s.Name, Version: version, Description: s.Description, SourceDir: s.Dir,
		Files: len(s.Files), ContentHash: s.Hash()}, Latest: true, Skipped: s.Skipped, FileList: []skills.File{}}
	for _, f := range s.Files {
		v.FileList = append(v.FileList, skills.File{Path: f.Path, Size: f.Size})
	}
	return v
}

// ReviewSkill reads a skill folder and shows the version adding it would
// store, without storing anything.
func (c *Core) ReviewSkill(dir, name string) (SkillView, error) {
	s, err := readSkill(dir, name)
	if err != nil {
		return SkillView{}, err
	}
	vs, err := c.cfg.Store.ListSkillVersions()
	if err != nil {
		return SkillView{}, err
	}
	next, hash := 1, s.Hash()
	for _, v := range vs {
		if v.Name == s.Name {
			next = v.Version + 1
			if v.Hash == hash {
				next = v.Version
			}
		}
	}
	return snapshotView(s, next), nil
}

// AddSkill copies a skill folder's text files into the store as a new
// version, approved by approvedBy. If the files match the latest version,
// that version is returned. Workflows pin a version, so a later change to
// the folder reaches a task only when it is edited and approved again.
func (c *Core) AddSkill(dir, name, approvedBy string) (SkillView, error) {
	s, err := readSkill(dir, name)
	if err != nil {
		return SkillView{}, err
	}
	files := make([]store.SkillFileContent, len(s.Files))
	for i, f := range s.Files {
		files[i] = store.SkillFileContent{Path: f.Path, Content: f.Content}
	}
	ver, reused, err := c.cfg.Store.AddSkillVersion(store.SkillVersion{Name: s.Name, Description: s.Description, SourceDir: s.Dir,
		Skipped: s.Skipped, Hash: s.Hash(), ApprovedBy: approvedBy}, files, c.now())
	if err != nil {
		return SkillView{}, err
	}
	c.invalidateRegistry()
	if !reused {
		c.cfg.Logf("skill %s v%d added from %s (%d files, approved by %s)", s.Name, ver, s.Dir, len(s.Files), approvedBy)
	}
	v, err := c.GetSkill(s.Name, ver)
	v.Created = !reused
	return v, err
}

// ListSkills returns the latest version of each stored skill.
func (c *Core) ListSkills() ([]SkillView, error) {
	vs, err := c.cfg.Store.ListSkillVersions()
	if err != nil {
		return nil, err
	}
	latest := map[string]store.SkillVersion{}
	for _, v := range vs {
		if v.Version > latest[v.Name].Version {
			latest[v.Name] = v
		}
	}
	out := []SkillView{}
	for _, v := range latest {
		out = append(out, viewSkill(v, true))
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// GetSkill returns a stored skill version; version 0 means the latest.
func (c *Core) GetSkill(name string, version int) (SkillView, error) {
	vs, err := c.cfg.Store.ListSkillVersions()
	if err != nil {
		return SkillView{}, err
	}
	var found *store.SkillVersion
	latest := 0
	for i, v := range vs {
		if v.Name != name {
			continue
		}
		latest = max(latest, v.Version)
		if version == 0 && (found == nil || v.Version > found.Version) || v.Version == version {
			found = &vs[i]
		}
	}
	if found == nil {
		if latest > 0 {
			return SkillView{}, errf(CodeNotFound, "skill %s has no version %d; the latest is %d", name, version, latest)
		}
		return SkillView{}, errf(CodeNotFound, "no skill %q is stored; add it with `sagitta skill add <folder>`", name)
	}
	return viewSkill(*found, found.Version == latest), nil
}

// RemoveSkill removes a skill from planning: new workflows cannot pin it.
// Tasks that pin a version keep the copy they were approved with.
func (c *Core) RemoveSkill(name string) error {
	ok, err := c.cfg.Store.RemoveSkill(name, c.now())
	if err != nil {
		return err
	}
	if !ok {
		return errf(CodeNotFound, "no skill %q is stored", name)
	}
	c.invalidateRegistry()
	c.cfg.Logf("skill %s removed", name)
	return nil
}

// AvailableSkill is a skill folder found in an agent client's skills
// folder, with what Sagitta has stored from it.
type AvailableSkill struct {
	skills.Found
	// Stored is the latest stored version of a skill with this name, as
	// "name@version", or empty.
	Stored string `json:"stored,omitempty"`
	// Changed is set when the folder's files differ from that version.
	Changed bool `json:"changed,omitempty"`
	// Add is the command that stores (or updates) it.
	Add string `json:"add,omitempty"`
}

// AvailableSkills lists the skills installed for the agent clients Sagitta
// knows. Only front matter is read, except for stored skills, whose files
// are compared with their latest version. Nothing is stored.
func (c *Core) AvailableSkills() ([]AvailableSkill, error) {
	dirs := c.cfg.SkillDirs
	if dirs == nil {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dirs = skills.DefaultDirs(home)
	}
	stored, err := c.ListSkills()
	if err != nil {
		return nil, err
	}
	byName := map[string]SkillView{}
	for _, s := range stored {
		if !s.Removed {
			byName[s.Name] = s
		}
	}
	out := []AvailableSkill{}
	for _, f := range skills.Discover(dirs) {
		a := AvailableSkill{Found: f}
		if f.Problem == "" {
			a.Add = "sagitta skill add " + shellQuote(f.Dir)
		}
		if s, ok := byName[f.Name]; ok {
			a.Stored = s.Ref()
			if snap, err := skills.Read(f.Dir); err != nil || snap.Hash() != s.ContentHash {
				a.Changed = true
			} else {
				a.Add = ""
			}
		}
		out = append(out, a)
	}
	return out, nil
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-~") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// skillFile returns a stored skill file for a running code step. The
// version is the one the step pinned, removed or not.
func (c *Core) skillFile(_ context.Context, ref, path string) (string, error) {
	name, ver := workflow.SplitOp(ref)
	n, err := strconv.Atoi(ver)
	if err != nil {
		return "", fmt.Errorf("skill %q must be written name@version", ref)
	}
	p, err := skills.CleanPath(path)
	if err != nil {
		return "", err
	}
	b, ok, err := c.cfg.Store.ReadSkillFile(name, n, p)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("skill %s has no file %q", ref, p)
	}
	return string(b), nil
}

// plannerSkills describes the stored skills for planning: the latest
// version of each that is not removed, with its SKILL.md instructions.
func (c *Core) plannerSkills() ([]planner.Skill, error) {
	list, err := c.ListSkills()
	if err != nil {
		return nil, err
	}
	out := []planner.Skill{}
	for _, s := range list {
		if s.Removed {
			continue
		}
		k := planner.Skill{Ref: s.Ref(), Description: s.Description, Files: []string{}}
		for _, f := range s.FileList {
			k.Files = append(k.Files, f.Path)
		}
		b, ok, err := c.cfg.Store.ReadSkillFile(s.Name, s.Version, "SKILL.md")
		if err != nil {
			return nil, err
		}
		if ok {
			k.Instructions, k.Truncated = skills.Body(b, skills.MaxBriefBytes)
		}
		out = append(out, k)
	}
	return out, nil
}

// SkillFileView is one stored file with its text.
type SkillFileView struct {
	Skill   string `json:"skill"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

// SkillFile returns a stored file of a skill version (0 means the
// latest), exactly as code steps that pin that version read it.
func (c *Core) SkillFile(name string, version int, path string) (SkillFileView, error) {
	v, err := c.GetSkill(name, version)
	if err != nil {
		return SkillFileView{}, err
	}
	p, err := skills.CleanPath(path)
	if err != nil {
		return SkillFileView{}, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	b, ok, err := c.cfg.Store.ReadSkillFile(v.Name, v.Version, p)
	if err != nil {
		return SkillFileView{}, err
	}
	if !ok {
		return SkillFileView{}, errf(CodeNotFound, "skill %s has no file %q", v.Ref(), p)
	}
	return SkillFileView{Skill: v.Ref(), Path: p, Content: string(b)}, nil
}
