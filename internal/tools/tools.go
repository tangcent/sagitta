// Package tools defines reusable tools: approved, versioned code with typed
// inputs, an output schema and its own permissions. A registered tool
// version appears in the operation catalog as "name@version" and runs in
// the isolated code runtime when a workflow step calls it.
//
// Versions are immutable. A workflow pins the version it was approved
// with, so publishing a new version never changes an existing workflow.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/schema"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Def is a tool as submitted.
type Def struct {
	Name         string                    `json:"name"`
	Description  string                    `json:"description"`
	Inputs       map[string]workflow.Param `json:"inputs"`
	OutputSchema json.RawMessage           `json:"output_schema"`
	Source       string                    `json:"source"`
	Permissions  coderun.Permissions       `json:"permissions"`
	// SafeToRepeat lets a failed call be retried on transient errors.
	// It cannot be set on a tool that writes.
	SafeToRepeat bool `json:"safe_to_repeat,omitempty"`
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}\.[a-z][a-z0-9_]{0,63}$`)

var validTypes = map[workflow.Type]bool{
	workflow.TypeAny: true, workflow.TypeString: true, workflow.TypeNumber: true,
	workflow.TypeBool: true, workflow.TypeList: true, workflow.TypeObject: true,
}

// Validate checks d against cat, which must not yet contain the new
// version. Builtin names cannot be reused. It returns a normalized copy
// with permitted operations pinned.
func Validate(d Def, cat workflow.Catalog, builtin func(name string) bool) (Def, error) {
	var errs []string
	fail := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	if !namePattern.MatchString(d.Name) {
		fail("name must look like group.name (lowercase letters, digits, underscores), e.g. github.ci_status")
	} else if builtin(d.Name) {
		fail("name %q is a built-in operation", d.Name)
	}
	if strings.TrimSpace(d.Description) == "" {
		fail("description is required: one sentence on what the tool does, for future planning")
	}
	for name, p := range d.Inputs {
		if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`).MatchString(name) {
			fail("input %q: names are lowercase letters, digits and underscores", name)
		}
		if !validTypes[p.Type] {
			fail("input %q: type must be any, string, number, bool, list or object", name)
		}
	}
	if err := coderun.Check(d.Source); err != nil {
		fail("source: %v", err)
	}
	if err := d.Permissions.Validate(); err != nil {
		fail("permissions: %v", err)
	}
	d.Permissions.Ops = append([]string(nil), d.Permissions.Ops...)
	for i, o := range d.Permissions.Ops {
		name, ver := workflow.SplitOp(o)
		if ver == "" {
			fail("permissions.ops: %q must pin a version (name@version)", o)
			continue
		}
		spec, ok := cat.Lookup(name, ver)
		if !ok {
			fail("permissions.ops: unknown operation %q", o)
			continue
		}
		d.Permissions.Ops[i] = spec.Ref()
	}
	for _, p := range workflow.CheckSkills(d.Permissions, cat) {
		fail("permissions.skills: %s", p)
	}
	if _, err := outputs(d.OutputSchema); err != nil {
		fail("output_schema: %v", err)
	}
	if d.SafeToRepeat && workflow.CodeEffect(codeStep(d), cat) == workflow.EffectWrite {
		fail("safe_to_repeat cannot be set on a tool that writes")
	}
	if len(errs) > 0 {
		return Def{}, &workflow.ValidationError{Problems: errs}
	}
	return d, nil
}

func outputs(raw json.RawMessage) (map[string]workflow.Type, error) {
	sc, err := schema.Parse(raw)
	if err != nil {
		return nil, err
	}
	if sc.Type != "object" || len(sc.Properties) == 0 {
		return nil, errors.New("must be an object schema with properties")
	}
	out := map[string]workflow.Type{}
	for k, p := range sc.Properties {
		out[k] = workflow.SchemaType(p.Type)
	}
	return out, nil
}

func codeStep(d Def) workflow.CodeStep {
	return workflow.CodeStep{Source: d.Source, OutputSchema: d.OutputSchema, Permissions: d.Permissions}
}

// Hash identifies a tool's runnable content: everything but the name and
// description.
func Hash(d Def) string {
	b, _ := json.Marshal(struct {
		Inputs       map[string]workflow.Param `json:"inputs"`
		OutputSchema json.RawMessage           `json:"output_schema"`
		Source       string                    `json:"source"`
		Permissions  coderun.Permissions       `json:"permissions"`
		SafeToRepeat bool                      `json:"safe_to_repeat"`
	}{d.Inputs, d.OutputSchema, d.Source, d.Permissions, d.SafeToRepeat})
	var v any
	_ = json.Unmarshal(b, &v)
	canon, _ := json.Marshal(v)
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// Spec is the catalog entry for version of d.
func Spec(d Def, version int, cat workflow.Catalog) workflow.OpSpec {
	outs, _ := outputs(d.OutputSchema)
	inputs := d.Inputs
	if inputs == nil {
		inputs = map[string]workflow.Param{}
	}
	return workflow.OpSpec{
		Name: d.Name, Version: strconv.Itoa(version), Description: d.Description,
		Inputs: inputs, Outputs: outs, Effect: workflow.CodeEffect(codeStep(d), cat), SafeToRepeat: d.SafeToRepeat,
		Tool: &workflow.ToolInfo{Permissions: d.Permissions, ContentHash: Hash(d)},
	}
}

// Op returns the runnable operation for version of d.
func Op(d Def, version int, cat workflow.Catalog) ops.Op {
	spec := Spec(d, version, cat)
	sc, _ := schema.Parse(d.OutputSchema)
	return ops.Op{OpSpec: spec, Run: func(ctx context.Context, env *ops.Env, in map[string]any) (map[string]any, error) {
		input, _ := json.Marshal(in)
		cfg := env.Code
		cfg.Ops = ops.Caller{Env: env}
		res, err := coderun.Run(ctx, cfg, coderun.Job{Source: d.Source, Input: input, Permissions: d.Permissions})
		if env.Trace != nil {
			env.Trace(res.Calls, res.Logs)
		}
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", spec.Ref(), err)
		}
		var v any
		if err := json.Unmarshal(res.Output, &v); err != nil {
			return nil, err
		}
		if err := sc.Validate(v); err != nil {
			return nil, fmt.Errorf("tool %s: output does not match its output_schema: %v", spec.Ref(), err)
		}
		return v.(map[string]any), nil
	}}
}

// Version is one stored tool version.
type Version struct {
	Def        Def    `json:"definition"`
	Version    int    `json:"version"`
	Hash       string `json:"content_hash"`
	ApprovedBy string `json:"approved_by"`
}

// Extend returns a copy of base with the tool versions added. Versions
// must be in creation order, so each tool sees the operations it was
// validated against.
func Extend(base *ops.Registry, versions []Version) *ops.Registry {
	r := base.Clone()
	for _, v := range versions {
		r.Register(Op(v.Def, v.Version, r))
	}
	return r
}

// Review describes a tool version for the person approving it.
type Review struct {
	Ref         string                    `json:"ref"`
	Description string                    `json:"description"`
	Inputs      map[string]workflow.Param `json:"inputs"`
	Outputs     map[string]workflow.Type  `json:"outputs"`
	Effect      workflow.Effect           `json:"effect"`
	Effects     []string                  `json:"effects"`
	Source      string                    `json:"source"`
	Permissions coderun.Permissions       `json:"permissions"`
	ContentHash string                    `json:"content_hash"`
}

// BuildReview describes version of a validated d.
func BuildReview(d Def, version int, cat workflow.Catalog) Review {
	spec := Spec(d, version, cat)
	r := Review{Ref: spec.Ref(), Description: d.Description, Inputs: spec.Inputs, Outputs: spec.Outputs, Effect: spec.Effect,
		Source: d.Source, Permissions: d.Permissions, ContentHash: Hash(d)}
	r.Effects = workflow.PermissionEffects(d.Permissions, cat)
	return r
}
