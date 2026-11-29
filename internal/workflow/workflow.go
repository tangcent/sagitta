// Package workflow defines Sagitta's stored workflow format and validates it
// against the catalog of registered operations.
//
// A workflow is an ordered list of steps. Each step calls a registered
// operation ("op"), makes an explicit model call ("model"), or runs
// generated JavaScript in the isolated code runtime ("code"). Step inputs are
// literal JSON values or references to an earlier step's output, written as
// {"$ref": "<step>.<field>"}. A step may carry a "when" condition on an
// earlier output; a step whose condition is false is skipped, and its outputs
// read as null downstream.
package workflow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/cron"
	"github.com/tangcent/sagitta/internal/schema"
)

// Definition is one workflow as submitted and stored.
type Definition struct {
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	Trigger     Trigger `json:"trigger"`
	Steps       []Step  `json:"steps"`
}

// Trigger says when the service starts a run.
type Trigger struct {
	// Type selects the source that starts the workflow.
	Type     string `json:"type"`
	Schedule string `json:"schedule,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	At       string `json:"at,omitempty"`
	Poll     *Poll  `json:"poll,omitempty"`
	Source   string `json:"source,omitempty"` // Named source for a listener.
	// Missed is "catch_up_once" (default) or "skip".
	Missed string `json:"missed,omitempty"`
	// Overlap is "skip" (default and only policy): a trigger that fires while
	// the previous run is active is recorded as skipped.
	Overlap string `json:"overlap,omitempty"`
}

// Poll describes one read-only check. Core owns its schedule and cursor.
type Poll struct {
	IntervalSeconds int  `json:"interval_seconds"`
	TimeoutSeconds  int  `json:"timeout_seconds,omitempty"`
	EmitInitial     bool `json:"emit_initial,omitempty"`
	Check           Step `json:"check"`
}

const TriggerEvent = "trigger_event"
const PollState = "poll_state"

// EventItem is a stable source identity and the data supplied to the workflow.
type EventItem struct {
	ID      string         `json:"id"`
	Payload map[string]any `json:"payload,omitempty"`
}

// AtTime parses a one-time trigger's absolute timestamp.
func (t Trigger) AtTime() (time.Time, error) {
	at, err := time.Parse(time.RFC3339, t.At)
	if err != nil {
		return time.Time{}, fmt.Errorf("at must be an RFC 3339 date and time with an explicit offset")
	}
	if at.Nanosecond()%int(time.Millisecond) != 0 {
		return time.Time{}, fmt.Errorf("at supports at most millisecond precision")
	}
	return at, nil
}

// Step is one unit of work.
type Step struct {
	ID             string                     `json:"id"`
	Op             string                     `json:"op,omitempty"`
	Model          *ModelStep                 `json:"model,omitempty"`
	Code           *CodeStep                  `json:"code,omitempty"`
	Input          map[string]json.RawMessage `json:"input,omitempty"`
	When           *Condition                 `json:"when,omitempty"`
	TimeoutSeconds int                        `json:"timeout_seconds,omitempty"`
}

// ModelStep is an explicit model call. The step's inputs are sent to the
// provider as JSON; the reply must validate against OutputSchema, whose
// top-level properties become the step's outputs.
type ModelStep struct {
	Instructions string          `json:"instructions"`
	OutputSchema json.RawMessage `json:"output_schema"`
	Provider     string          `json:"provider,omitempty"`
}

// CodeStep is generated JavaScript run in the isolated code runtime. The
// step's inputs are passed to main(input); its return value must validate
// against OutputSchema, whose top-level properties become the step's
// outputs. Permissions list everything the code may reach; the approval
// covers the source and the permissions together.
type CodeStep struct {
	Source       string              `json:"source"`
	OutputSchema json.RawMessage     `json:"output_schema"`
	Permissions  coderun.Permissions `json:"permissions"`
}

// CodeEffect is the strongest effect a code step's permissions allow.
func CodeEffect(c CodeStep, cat Catalog) Effect {
	rank := map[Effect]int{EffectNone: 0, EffectRead: 1, EffectState: 2, EffectWrite: 3}
	e := EffectNone
	raise := func(x Effect) {
		if rank[x] > rank[e] {
			e = x
		}
	}
	if len(c.Permissions.Hosts) > 0 || len(c.Permissions.ReadPaths) > 0 || len(c.Permissions.Skills) > 0 {
		raise(EffectRead)
	}
	if len(c.Permissions.WriteHosts) > 0 {
		raise(EffectWrite)
	}
	for _, o := range c.Permissions.Ops {
		name, ver := SplitOp(o)
		if spec, ok := cat.Lookup(name, ver); ok {
			raise(spec.ExecutionEffect())
		} else {
			raise(EffectWrite)
		}
	}
	return e
}

// Condition gates a step on an earlier output.
type Condition struct {
	Ref string `json:"ref"`
	// Is is one of "nonempty", "empty", "true", "false".
	Is string `json:"is"`
}

// Type is a value type used for step inputs and outputs.
type Type string

const (
	TypeAny    Type = "any"
	TypeString Type = "string"
	TypeNumber Type = "number"
	TypeBool   Type = "bool"
	TypeList   Type = "list"
	TypeObject Type = "object"
)

// Param describes one operation input.
type Param struct {
	Type        Type   `json:"type"`
	Required    bool   `json:"required,omitempty"`
	LiteralOnly bool   `json:"literal_only,omitempty"`
	Description string `json:"description,omitempty"`
}

// Effect classifies what an operation may change.
type Effect string

const (
	EffectNone  Effect = "none"  // pure computation
	EffectRead  Effect = "read"  // reads a source or task state
	EffectState Effect = "state" // changes task state (committed only on success)
	EffectWrite Effect = "write" // writes a result or sends something
)

// OpSpec is the catalog's description of one operation version.
type OpSpec struct {
	Name         string           `json:"name"`
	Version      string           `json:"version"`
	Description  string           `json:"description"`
	Inputs       map[string]Param `json:"inputs"`
	Outputs      map[string]Type  `json:"outputs"`
	Effect       Effect           `json:"effect"`
	SafeToRepeat bool             `json:"safe_to_repeat"`
	// Tool is set for reusable tools: approved, versioned code with its
	// own permissions, run in the isolated code runtime.
	Tool *ToolInfo `json:"tool,omitempty"`
	// MCP is set for a tool on a registered MCP server.
	MCP *MCPInfo `json:"mcp,omitempty"`
	// CLI is set for an operation of a curated command-line program.
	CLI *CLIInfo `json:"cli,omitempty"`
}

// ExecutionEffect reports the strongest effect Core must account for.
// An MCP tool's read-only annotation is metadata from an unsandboxed process.
func (o OpSpec) ExecutionEffect() Effect {
	if o.MCP != nil {
		return EffectWrite
	}
	return o.Effect
}

// CLIInfo describes an operation that runs a curated command-line program.
type CLIInfo struct {
	// Integration names the program's entry, which must be installed and
	// signed in before a workflow that uses it is registered.
	Integration string `json:"integration"`
	Title       string `json:"title"`
	Program     string `json:"program"`
	// Command is the argument template, shown at review: the program runs
	// as the user, outside the code sandbox, with its own sign-in.
	Command string `json:"command"`
}

// MCPInfo describes an MCP server tool in the catalog.
type MCPInfo struct {
	Server        string `json:"server"`
	ServerVersion int    `json:"server_version"`
	// Command is how the service starts the server, shown at review: it
	// runs as the user, outside the code sandbox.
	Command string `json:"command"`
	Tool    string `json:"tool"`
	// ReadOnlyHint and DestructiveHint are the server's own claims.
	ReadOnlyHint    bool `json:"read_only_hint,omitempty"`
	DestructiveHint bool `json:"destructive_hint,omitempty"`
	// Removed is set once the user removed the server: new workflows
	// cannot use it and runs that pin it fail.
	Removed bool `json:"removed,omitempty"`
}

// ToolInfo describes what a reusable tool version may reach.
type ToolInfo struct {
	Permissions coderun.Permissions `json:"permissions"`
	ContentHash string              `json:"content_hash"`
}

// Ref returns "name@version".
func (o OpSpec) Ref() string { return o.Name + "@" + o.Version }

// SkillSpec describes one stored skill version: a copy of an installed
// skill's text files taken when it was added.
type SkillSpec struct {
	Name        string `json:"name"`
	Version     int    `json:"version"`
	Description string `json:"description"`
	// SourceDir is the folder the copy was taken from. Later changes
	// there do not reach this version.
	SourceDir   string `json:"source_dir"`
	Files       int    `json:"files"`
	ContentHash string `json:"content_hash"`
	// Removed is set once the user removed the skill: new workflows
	// cannot pin it, and tasks that pin it keep their approved copy.
	Removed bool `json:"removed,omitempty"`
}

// Ref returns "name@version".
func (k SkillSpec) Ref() string { return fmt.Sprintf("%s@%d", k.Name, k.Version) }

// SkillCatalog resolves stored skill versions. A catalog that does not
// implement it has no skills.
type SkillCatalog interface {
	LookupSkill(name string, version int) (SkillSpec, bool)
}

// LookupSkill resolves "name@version" in cat.
func LookupSkill(cat Catalog, ref string) (SkillSpec, bool) {
	sc, ok := cat.(SkillCatalog)
	if !ok {
		return SkillSpec{}, false
	}
	name, ver := SplitOp(ref)
	n, err := strconv.Atoi(ver)
	if err != nil || n < 1 {
		return SkillSpec{}, false
	}
	return sc.LookupSkill(name, n)
}

// CheckSkills lists the problems with the skills a permission list pins:
// each must be a stored, not removed, version, listed once.
func CheckSkills(p coderun.Permissions, cat Catalog) []string {
	var out []string
	seen := map[string]bool{}
	for _, ref := range p.Skills {
		if seen[ref] {
			out = append(out, fmt.Sprintf("skill %q is listed twice", ref))
			continue
		}
		seen[ref] = true
		k, ok := LookupSkill(cat, ref)
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("unknown skill %q; installed skills are added with `sagitta skill add <folder>`, and `sagitta skill list` shows their versions", ref))
		case k.Removed:
			out = append(out, fmt.Sprintf("skill %s was removed; add it again with `sagitta skill add %s`", k.Name, k.SourceDir))
		}
	}
	return out
}

// Catalog resolves operation references.
type Catalog interface {
	// Lookup resolves name and an optional version ("" means latest).
	Lookup(name, version string) (OpSpec, bool)
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Ref is a parsed {"$ref": "step.field"}.
type Ref struct{ Step, Field string }

// ParseRef parses a raw input value; ok is false for literals.
func ParseRef(raw json.RawMessage) (Ref, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return Ref{}, false, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return Ref{}, false, nil
	}
	r, ok := m["$ref"]
	if !ok {
		return Ref{}, false, nil
	}
	if len(m) != 1 {
		return Ref{}, true, fmt.Errorf("a $ref object must not have other keys")
	}
	var s string
	if err := json.Unmarshal(r, &s); err != nil {
		return Ref{}, true, fmt.Errorf("$ref must be a string")
	}
	ref, err := parseRefString(s)
	return ref, true, err
}

func parseRefString(s string) (Ref, error) {
	parts := strings.Split(s, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Ref{}, fmt.Errorf("reference %q must look like <step>.<field>", s)
	}
	return Ref{parts[0], parts[1]}, nil
}

// SplitOp splits "name@version".
func SplitOp(s string) (name, version string) {
	if i := strings.LastIndex(s, "@"); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// Validate checks d and returns a normalized copy in which every op is
// pinned to "name@version" and defaults are filled in.
func Validate(d Definition, cat Catalog) (Definition, error) {
	var errs []string
	fail := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }

	if strings.TrimSpace(d.Name) == "" {
		fail("name is required")
	}
	t := d.Trigger
	if t.Type != "poll" && t.Poll != nil {
		fail("trigger.poll is only valid for poll")
	}
	if t.Type != "listener" && t.Source != "" {
		fail("trigger.source is only valid for listener")
	}
	switch t.Type {
	case "cron":
		if t.At != "" {
			fail("trigger: cron uses schedule, not at")
		}
		if _, err := cron.Parse(t.Schedule, t.Timezone); err != nil {
			fail("trigger: %v", err)
		}
	case "at":
		if t.Schedule != "" || t.Timezone != "" {
			fail("trigger: at uses a timestamp with its own offset, without schedule or timezone")
		}
		if _, err := t.AtTime(); err != nil {
			fail("trigger: %v", err)
		}
	case "poll":
		if t.Schedule != "" || t.Timezone != "" || t.At != "" {
			fail("poll uses interval_seconds instead of a calendar schedule")
		}
		if t.Poll == nil {
			fail("trigger.poll is required")
		} else {
			p, err := ValidatePoll(*t.Poll, cat)
			if err != nil {
				fail("trigger.poll: %v", err)
			}
			t.Poll = &p
		}
	case "listener":
		if t.Schedule != "" || t.Timezone != "" || t.At != "" || !idPattern.MatchString(t.Source) {
			fail("listener requires a source matching %s and has no schedule", idPattern)
		}
	case "manual":
		if t.Schedule != "" || t.At != "" {
			fail("trigger: a manual trigger has no schedule or timestamp")
		}
	default:
		fail("trigger.type must be cron, at, manual, poll or listener")
	}
	if t.Type == "poll" || t.Type == "listener" {
		if t.Missed != "" || t.Overlap != "" {
			fail("poll and listener manage source retries without missed or overlap options")
		}
	} else {
		switch t.Missed {
		case "":
			t.Missed = "catch_up_once"
		case "catch_up_once", "skip":
		default:
			fail("trigger.missed must be \"catch_up_once\" or \"skip\"")
		}
		switch t.Overlap {
		case "":
			t.Overlap = "skip"
		case "skip":
		default:
			fail("trigger.overlap must be \"skip\"")
		}
	}
	d.Trigger = t

	if len(d.Steps) == 0 {
		fail("at least one step is required")
	}
	outputs := map[string]map[string]Type{}
	if t.Type == "poll" || t.Type == "listener" {
		outputs[TriggerEvent] = map[string]Type{"items": TypeList}
	}
	steps, problems := validateSteps(d.Steps, cat, outputs)
	errs = append(errs, problems...)
	d.Steps = steps
	if len(errs) > 0 {
		return Definition{}, &ValidationError{Problems: errs}
	}
	return d, nil
}

// ValidatePoll also runs before a background check, against the current catalog.
func ValidatePoll(p Poll, cat Catalog) (Poll, error) {
	if p.IntervalSeconds < 1 || p.IntervalSeconds > 86400 {
		return p, fmt.Errorf("interval_seconds must be between 1 and 86400")
	}
	if p.TimeoutSeconds == 0 {
		p.TimeoutSeconds = min(30, p.IntervalSeconds)
	}
	if p.TimeoutSeconds < 1 || p.TimeoutSeconds > 60 || p.TimeoutSeconds > p.IntervalSeconds {
		return p, fmt.Errorf("timeout_seconds must be between 1 and 60 and no greater than the interval")
	}
	if p.Check.Model != nil || p.Check.When != nil {
		return p, fmt.Errorf("check must be an unconditional read-only op or code step")
	}
	p.Check.ID = "poll_check"
	p.Check.TimeoutSeconds = p.TimeoutSeconds
	outputs := map[string]map[string]Type{PollState: {"cursor": TypeString}}
	steps, problems := validateSteps([]Step{p.Check}, cat, outputs)
	if len(problems) != 0 {
		return p, &ValidationError{Problems: problems}
	}
	p.Check = steps[0]
	var effect Effect
	if p.Check.Code != nil {
		effect = CodeEffect(*p.Check.Code, cat)
	} else {
		name, version := SplitOp(p.Check.Op)
		spec, _ := cat.Lookup(name, version)
		effect = spec.ExecutionEffect()
	}
	if effect != EffectRead && effect != EffectNone {
		return p, fmt.Errorf("check has %s effect; only read-only operations and code are allowed", effect)
	}
	if outputs[p.Check.ID]["items"] != TypeList {
		return p, fmt.Errorf("check must return an items array")
	}
	if cursor, ok := outputs[p.Check.ID]["cursor"]; ok && cursor != TypeString {
		return p, fmt.Errorf("check cursor output must be a string")
	}
	return p, nil
}

func validateSteps(input []Step, cat Catalog, outputs map[string]map[string]Type) ([]Step, []string) {
	var errs []string
	fail := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	steps := make([]Step, len(input))
	for i, s := range input {
		where := fmt.Sprintf("step %d", i+1)
		if s.ID != "" {
			where = fmt.Sprintf("step %q", s.ID)
		}
		if !idPattern.MatchString(s.ID) {
			fail("%s: id must match %s", where, idPattern)
		} else if _, dup := outputs[s.ID]; dup {
			fail("%s: duplicate step id", where)
		}
		if s.TimeoutSeconds < 0 {
			fail("%s: timeout_seconds must not be negative", where)
		}
		var params map[string]Param
		var outs map[string]Type
		kinds := 0
		for _, set := range []bool{s.Op != "", s.Model != nil, s.Code != nil} {
			if set {
				kinds++
			}
		}
		switch {
		case kinds > 1:
			fail("%s: set exactly one of op, model or code", where)
		case s.Code != nil:
			c := *s.Code
			c.Permissions.Ops = append([]string(nil), c.Permissions.Ops...)
			s.Code = &c
			if err := coderun.Check(s.Code.Source); err != nil {
				fail("%s: code.source: %v", where, err)
			}
			if err := s.Code.Permissions.Validate(); err != nil {
				fail("%s: code.permissions: %v", where, err)
			}
			for j, o := range s.Code.Permissions.Ops {
				name, ver := SplitOp(o)
				if ver == "" {
					fail("%s: code.permissions.ops: %q must pin a version (name@version)", where, o)
					continue
				}
				spec, ok := cat.Lookup(name, ver)
				if !ok {
					fail("%s: code.permissions.ops: unknown operation %q", where, o)
					continue
				}
				s.Code.Permissions.Ops[j] = spec.Ref()
			}
			for _, p := range CheckSkills(s.Code.Permissions, cat) {
				fail("%s: code.permissions.skills: %s", where, p)
			}
			sc, err := schema.Parse(s.Code.OutputSchema)
			if err != nil {
				fail("%s: code.output_schema: %v", where, err)
				break
			}
			if sc.Type != "object" || len(sc.Properties) == 0 {
				fail("%s: code.output_schema must be an object schema with properties", where)
				break
			}
			outs = map[string]Type{}
			for k, p := range sc.Properties {
				outs[k] = schemaType(p.Type)
			}
		case s.Op != "":
			name, ver := SplitOp(s.Op)
			spec, ok := cat.Lookup(name, ver)
			if !ok {
				fail("%s: unknown operation %q", where, s.Op)
				break
			}
			if spec.MCP != nil && spec.MCP.Removed {
				fail("%s: %s is a tool of MCP server %s, which was removed; add the server again with `sagitta mcp-server add`", where, s.Op, spec.MCP.Server)
				break
			}
			s.Op = spec.Ref()
			params, outs = spec.Inputs, spec.Outputs
		case s.Model != nil:
			if strings.TrimSpace(s.Model.Instructions) == "" {
				fail("%s: model.instructions is required", where)
			}
			sc, err := schema.Parse(s.Model.OutputSchema)
			if err != nil {
				fail("%s: model.output_schema: %v", where, err)
				break
			}
			if sc.Type != "object" || len(sc.Properties) == 0 {
				fail("%s: model.output_schema must be an object schema with properties", where)
				break
			}
			outs = map[string]Type{}
			for k, p := range sc.Properties {
				outs[k] = schemaType(p.Type)
			}
		default:
			fail("%s: set op, model or code", where)
		}

		for name, raw := range s.Input {
			ref, isRef, err := ParseRef(raw)
			if err != nil {
				fail("%s: input %q: %v", where, name, err)
				continue
			}
			var p Param
			if params != nil {
				var ok bool
				if p, ok = params[name]; !ok {
					fail("%s: operation has no input %q", where, name)
					continue
				}
			} else {
				p = Param{Type: TypeAny}
			}
			if isRef {
				if p.LiteralOnly {
					fail("%s: input %q must be a literal value", where, name)
					continue
				}
				got, err := refType(ref, outputs)
				if err != nil {
					fail("%s: input %q: %v", where, name, err)
					continue
				}
				if !compatible(p.Type, got) {
					fail("%s: input %q expects %s but %s.%s is %s", where, name, p.Type, ref.Step, ref.Field, got)
				}
				continue
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				fail("%s: input %q is not valid JSON", where, name)
				continue
			}
			if got := valueType(v); !compatible(p.Type, got) {
				fail("%s: input %q expects %s, got %s", where, name, p.Type, got)
			}
		}
		for name, p := range params {
			if _, ok := s.Input[name]; p.Required && !ok {
				fail("%s: missing required input %q", where, name)
			}
		}
		if s.When != nil {
			switch s.When.Is {
			case "nonempty", "empty", "true", "false":
			default:
				fail("%s: when.is must be nonempty, empty, true or false", where)
			}
			if ref, err := parseRefString(s.When.Ref); err != nil {
				fail("%s: when: %v", where, err)
			} else if _, err := refType(ref, outputs); err != nil {
				fail("%s: when: %v", where, err)
			}
		}
		if s.ID != "" {
			outputs[s.ID] = outs
		}
		steps[i] = s
	}
	return steps, errs
}

// ValidationError lists every problem found in a definition.
type ValidationError struct{ Problems []string }

func (e *ValidationError) Error() string {
	return "invalid workflow:\n  - " + strings.Join(e.Problems, "\n  - ")
}

func refType(r Ref, outputs map[string]map[string]Type) (Type, error) {
	outs, ok := outputs[r.Step]
	if !ok {
		return "", fmt.Errorf("%q is not an earlier step", r.Step)
	}
	t, ok := outs[r.Field]
	if !ok {
		return "", fmt.Errorf("step %q has no output %q", r.Step, r.Field)
	}
	return t, nil
}

func compatible(want, got Type) bool {
	return want == TypeAny || got == TypeAny || want == got
}

// SchemaType maps a JSON Schema type to a step value type.
func SchemaType(t string) Type { return schemaType(t) }

func schemaType(t string) Type {
	switch t {
	case "string":
		return TypeString
	case "number", "integer":
		return TypeNumber
	case "boolean":
		return TypeBool
	case "array":
		return TypeList
	case "object":
		return TypeObject
	}
	return TypeAny
}

func valueType(v any) Type {
	switch v.(type) {
	case string:
		return TypeString
	case float64:
		return TypeNumber
	case bool:
		return TypeBool
	case []any:
		return TypeList
	case map[string]any:
		return TypeObject
	}
	return TypeAny
}

// ContentHash identifies the runnable content of a definition: its steps
// with pinned operation versions, the poll check, and the listener source.
// A schedule-only edit keeps the existing approval.
func ContentHash(d Definition) string {
	var content any = d.Steps
	if d.Trigger.Type == "listener" {
		content = struct {
			Source string `json:"listener_source"`
			Steps  []Step `json:"steps"`
		}{d.Trigger.Source, d.Steps}
	}
	if d.Trigger.Poll != nil {
		check := d.Trigger.Poll.Check
		check.TimeoutSeconds = 0
		content = struct {
			Check Step   `json:"check"`
			Steps []Step `json:"steps"`
		}{check, d.Steps}
	}
	b, err := json.Marshal(content)
	if err != nil {
		panic(err)
	}
	var v any
	_ = json.Unmarshal(b, &v)
	canon, _ := json.Marshal(v) // map keys are sorted by encoding/json
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// Review summarizes what a definition will do, for the person approving it.
type Review struct {
	Name       string       `json:"name"`
	Trigger    string       `json:"trigger"`
	Steps      []ReviewStep `json:"steps"`
	Effects    []string     `json:"effects"`
	ModelSteps int          `json:"model_steps"`
	// Code lists each code step's source and permissions in full: the
	// approval covers exactly this code.
	Code         []ReviewCode `json:"code,omitempty"`
	Dependencies []string     `json:"dependencies"`
	// Connections are the integrations whose credentials the workflow's
	// code and tools use. Each must be signed in before registration.
	Connections []string `json:"connections,omitempty"`
	// CLIs are the curated command-line programs the workflow runs, by
	// integration name. Each must be installed and signed in before
	// registration.
	CLIs []string `json:"clis,omitempty"`
	// Skills are the stored skill versions whose files the workflow's
	// code reads, as "name@version".
	Skills      []string `json:"skills,omitempty"`
	ContentHash string   `json:"content_hash"`
}

// ReviewStep is one step in a Review.
type ReviewStep struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Uses   string `json:"uses"`
	Effect Effect `json:"effect"`
	When   string `json:"when,omitempty"`
}

// ReviewCode is one code step's source and what it may reach.
type ReviewCode struct {
	ID          string              `json:"id"`
	Source      string              `json:"source"`
	Permissions coderun.Permissions `json:"permissions"`
}

// BuildReview describes a validated definition.
func BuildReview(d Definition, cat Catalog) Review {
	r := Review{Name: d.Name, Trigger: DescribeTrigger(d.Trigger), ContentHash: ContentHash(d)}
	deps := map[string]bool{}
	conns := map[string]bool{}
	clis := map[string]bool{}
	skills := map[string]bool{}
	useCLI := func(ref string) {
		name, ver := SplitOp(ref)
		if spec, ok := cat.Lookup(name, ver); ok && spec.CLI != nil {
			clis[spec.CLI.Integration] = true
		}
	}
	steps := d.Steps
	if d.Trigger.Poll != nil {
		steps = append([]Step{d.Trigger.Poll.Check}, steps...)
	}
	for i, s := range steps {
		isCheck := d.Trigger.Poll != nil && i == 0
		if isCheck {
			s.ID = "trigger.poll_check"
		}
		rs := ReviewStep{ID: s.ID}
		if s.When != nil {
			rs.When = s.When.Ref + " is " + s.When.Is
		}
		if s.Code != nil {
			lines := strings.Count(strings.TrimRight(s.Code.Source, "\n"), "\n") + 1
			rs.Kind, rs.Uses, rs.Effect = "code", fmt.Sprintf("code (%d lines)", lines), CodeEffect(*s.Code, cat)
			p := s.Code.Permissions
			for _, e := range PermissionEffects(p, cat) {
				r.Effects = append(r.Effects, s.ID+" "+e)
			}
			for _, o := range p.Ops {
				deps[o] = true
				useCLI(o)
			}
			for _, c := range p.Connections {
				conns[c] = true
			}
			for _, k := range p.Skills {
				skills[k] = true
			}
			r.Code = append(r.Code, ReviewCode{ID: s.ID, Source: s.Code.Source, Permissions: p})
		} else if s.Model != nil {
			rs.Kind, rs.Uses, rs.Effect = "model", "model provider", EffectNone
			if s.Model.Provider != "" {
				rs.Uses = "model provider " + s.Model.Provider
			}
			r.ModelSteps++
		} else {
			name, ver := SplitOp(s.Op)
			spec, _ := cat.Lookup(name, ver)
			rs.Kind, rs.Uses, rs.Effect = "op", s.Op, spec.ExecutionEffect()
			deps[s.Op] = true
			useCLI(s.Op)
			if spec.Effect == EffectWrite || spec.Effect == EffectState || spec.Effect == EffectRead {
				detail := s.Op
				if p, ok := s.Input["path"]; ok {
					detail += " " + string(p)
				}
				r.Effects = append(r.Effects, fmt.Sprintf("%s (%s): %s", s.ID, spec.Effect, detail))
			}
			if spec.MCP != nil {
				rs.Kind = "mcp"
				claim := "the server marks it as changing things"
				if spec.MCP.ReadOnlyHint {
					claim = "the server marks it read-only"
				}
				if spec.MCP.DestructiveHint {
					claim = "the server marks it destructive"
				}
				r.Effects = append(r.Effects, fmt.Sprintf("%s (%s): starts MCP server %s v%d (%s) as you, outside the code sandbox, and calls its tool %q; %s", s.ID, rs.Effect, spec.MCP.Server, spec.MCP.ServerVersion, spec.MCP.Command, spec.MCP.Tool, claim))
			}
			if spec.CLI != nil {
				rs.Kind = "cli"
				command := spec.CLI.Command
				if args, ok := s.Input["args"]; ok {
					command += " with arguments " + string(args)
				}
				r.Effects = append(r.Effects, fmt.Sprintf("%s (%s): runs %s (%s) as you, outside the code sandbox, with its own sign-in: %s", s.ID, spec.Effect, spec.CLI.Program, spec.CLI.Title, command))
			}
			if spec.Tool != nil {
				rs.Kind = "tool"
				for _, o := range spec.Tool.Permissions.Ops {
					useCLI(o)
				}
				for _, e := range PermissionEffects(spec.Tool.Permissions, cat) {
					r.Effects = append(r.Effects, s.ID+" "+e+" (through "+s.Op+")")
				}
				for _, c := range spec.Tool.Permissions.Connections {
					conns[c] = true
				}
				for _, k := range spec.Tool.Permissions.Skills {
					skills[k] = true
				}
			}
		}
		r.Steps = append(r.Steps, rs)
	}
	for k := range deps {
		r.Dependencies = append(r.Dependencies, k)
	}
	sort.Strings(r.Dependencies)
	for k := range conns {
		r.Connections = append(r.Connections, k)
	}
	sort.Strings(r.Connections)
	for k := range clis {
		r.CLIs = append(r.CLIs, k)
	}
	sort.Strings(r.CLIs)
	for k := range skills {
		r.Skills = append(r.Skills, k)
	}
	sort.Strings(r.Skills)
	return r
}

// PermissionEffects lists what code with these permissions may reach, one
// line each, as "(effect): what".
func PermissionEffects(p coderun.Permissions, cat Catalog) []string {
	var out []string
	for _, h := range p.Hosts {
		out = append(out, fmt.Sprintf("(read): fetch GET/HEAD https://%s", h))
	}
	for _, h := range p.WriteHosts {
		out = append(out, fmt.Sprintf("(write): fetch any method https://%s", h))
	}
	for _, f := range p.ReadPaths {
		out = append(out, fmt.Sprintf("(read): read files in %s", f))
	}
	for _, ref := range p.Skills {
		line := fmt.Sprintf("(read): read the files of skill %s", ref)
		if k, ok := LookupSkill(cat, ref); ok {
			line += fmt.Sprintf(", a copy of %d files taken from %s when it was added", k.Files, k.SourceDir)
		}
		out = append(out, line)
	}
	for _, o := range p.Ops {
		name, ver := SplitOp(o)
		spec, _ := cat.Lookup(name, ver)
		line := fmt.Sprintf("(%s): call %s with any input", spec.ExecutionEffect(), o)
		if spec.MCP != nil {
			line += fmt.Sprintf(", which starts MCP server %s v%d (%s) as you, outside the code sandbox", spec.MCP.Server, spec.MCP.ServerVersion, spec.MCP.Command)
		}
		if spec.CLI != nil {
			line += fmt.Sprintf(", which runs %s as you, outside the code sandbox, with its own sign-in", spec.CLI.Program)
		}
		out = append(out, line)
	}
	for _, c := range p.Connections {
		out = append(out, fmt.Sprintf("(credential): signed in as your %s connection on its host; the code never sees the credential", c))
	}
	return out
}

// DescribeTrigger renders a trigger in one line.
func DescribeTrigger(t Trigger) string {
	if t.Type == "poll" && t.Poll != nil {
		return fmt.Sprintf("Poll every %d seconds (read-only, %d-second timeout)", t.Poll.IntervalSeconds, t.Poll.TimeoutSeconds)
	}
	if t.Type == "listener" {
		return "Listen for events from " + t.Source
	}
	if t.Type == "manual" {
		return "manual (run now only)"
	}
	missed := t.Missed
	if missed == "" {
		missed = "catch_up_once"
	}
	if t.Type == "at" {
		return fmt.Sprintf("Once at %s; missed: %s; overlap: skip", t.At, missed)
	}
	tz := t.Timezone
	if tz == "" {
		tz = "UTC"
	}
	return fmt.Sprintf("cron %q in %s; missed: %s; overlap: skip", t.Schedule, tz, missed)
}
