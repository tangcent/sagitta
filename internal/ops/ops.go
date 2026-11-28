// Package ops holds the registry of fixed operations that workflow steps can
// call, and the built-in operations the first workflow needs.
package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Env is what an operation may touch during a run.
type Env struct {
	// State is the run's working copy of the task's key-value state. The
	// runner commits it only when the whole run succeeds.
	State map[string]any
	// Emit appends a result entry to the run's history.
	Emit func(entry any)
	// Ops is the catalog the run uses, for operations that call others
	// (code steps and reusable tools).
	Ops *Registry
	// Code configures the isolated code runtime for code-backed
	// operations.
	Code coderun.Config
	// Trace, if set, receives a code-backed operation's host calls and
	// console output for the current step's record.
	Trace func(calls []coderun.Call, logs []string)
}

// Caller lets code call registered operations with the run's environment.
// The code runtime has already checked the step's permissions.
type Caller struct{ Env *Env }

// CallOp implements coderun.OpCaller.
func (c Caller) CallOp(ctx context.Context, ref string, in map[string]any) (map[string]any, error) {
	name, ver := workflow.SplitOp(ref)
	op, ok := c.Env.Ops.Get(name, ver)
	if !ok {
		return nil, fmt.Errorf("operation %s is not installed", ref)
	}
	return op.Run(ctx, c.Env, in)
}

// Func implements an operation.
type Func func(ctx context.Context, env *Env, in map[string]any) (map[string]any, error)

// Op is one registered operation version.
type Op struct {
	workflow.OpSpec
	Run Func
}

// TransientError marks a failure that is worth retrying for operations that
// are safe to repeat.
type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// IsTransient reports whether err is transient.
func IsTransient(err error) bool {
	var t *TransientError
	return errors.As(err, &t)
}

// Registry maps "name@version" to operations.
type Registry struct {
	ops    map[string]Op
	latest map[string]string
	skills map[string]workflow.SkillSpec
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{ops: map[string]Op{}, latest: map[string]string{}, skills: map[string]workflow.SkillSpec{}}
}

// AddSkill adds a stored skill version to the catalog.
func (r *Registry) AddSkill(k workflow.SkillSpec) { r.skills[k.Ref()] = k }

// LookupSkill implements workflow.SkillCatalog.
func (r *Registry) LookupSkill(name string, version int) (workflow.SkillSpec, bool) {
	k, ok := r.skills[workflow.SkillSpec{Name: name, Version: version}.Ref()]
	return k, ok
}

// Clone returns a copy that can be extended without changing r.
func (r *Registry) Clone() *Registry {
	c := NewRegistry()
	for k, v := range r.ops {
		c.ops[k] = v
	}
	for k, v := range r.latest {
		c.latest[k] = v
	}
	for k, v := range r.skills {
		c.skills[k] = v
	}
	return c
}

// Has reports whether any version of name is registered.
func (r *Registry) Has(name string) bool {
	_, ok := r.latest[name]
	return ok
}

// Register adds an operation version. Versions are positive integers.
func (r *Registry) Register(op Op) {
	ref := op.Ref()
	if _, dup := r.ops[ref]; dup {
		panic("duplicate operation " + ref)
	}
	r.ops[ref] = op
	if cur, ok := r.latest[op.Name]; !ok || versionLess(cur, op.Version) {
		r.latest[op.Name] = op.Version
	}
}

func versionLess(a, b string) bool {
	ai, _ := strconv.Atoi(a)
	bi, _ := strconv.Atoi(b)
	return ai < bi
}

// Lookup implements workflow.Catalog.
func (r *Registry) Lookup(name, version string) (workflow.OpSpec, bool) {
	op, ok := r.Get(name, version)
	return op.OpSpec, ok
}

// Get returns the operation; an empty version means the latest.
func (r *Registry) Get(name, version string) (Op, bool) {
	if version == "" {
		var ok bool
		if version, ok = r.latest[name]; !ok {
			return Op{}, false
		}
	}
	op, ok := r.ops[name+"@"+version]
	return op, ok
}

// List returns every registered operation version, sorted.
func (r *Registry) List() []workflow.OpSpec {
	out := make([]workflow.OpSpec, 0, len(r.ops))
	for _, op := range r.ops {
		out = append(out, op.OpSpec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref() < out[j].Ref() })
	return out
}

// Builtin returns a registry with the built-in operations.
func Builtin() *Registry {
	r := NewRegistry()
	for _, op := range builtins {
		r.Register(op)
	}
	return r
}

type (
	P = workflow.Param
	T = workflow.Type
)

var builtins = []Op{
	{
		OpSpec: workflow.OpSpec{
			Name: "fixture.read_items", Version: "1",
			Description: "Read a list of items from a local JSON fixture file (an array, or an object with an \"items\" array). Read-only.",
			Inputs: map[string]P{
				"path": {Type: workflow.TypeString, Required: true, LiteralOnly: true, Description: "absolute path of the fixture file"},
			},
			Outputs:      map[string]T{"items": workflow.TypeList, "count": workflow.TypeNumber},
			Effect:       workflow.EffectRead,
			SafeToRepeat: true,
		},
		Run: readFixture,
	},
	{
		OpSpec: workflow.OpSpec{
			Name: "state.filter_unseen", Version: "1",
			Description: "Keep the items whose key is not yet in the named set in task state.",
			Inputs: map[string]P{
				"items": {Type: workflow.TypeList, Required: true},
				"key":   {Type: workflow.TypeString, LiteralOnly: true, Description: "item field holding the identity (default \"id\")"},
				"set":   {Type: workflow.TypeString, LiteralOnly: true, Description: "state key of the seen set (default \"seen\")"},
			},
			Outputs:      map[string]T{"items": workflow.TypeList, "count": workflow.TypeNumber},
			Effect:       workflow.EffectRead,
			SafeToRepeat: true,
		},
		Run: filterUnseen,
	},
	{
		OpSpec: workflow.OpSpec{
			Name: "state.mark_seen", Version: "1",
			Description: "Add the items' keys to the named set in task state. Committed only if the run succeeds.",
			Inputs: map[string]P{
				"items": {Type: workflow.TypeList, Required: true},
				"key":   {Type: workflow.TypeString, LiteralOnly: true},
				"set":   {Type: workflow.TypeString, LiteralOnly: true},
			},
			Outputs:      map[string]T{"count": workflow.TypeNumber},
			Effect:       workflow.EffectState,
			SafeToRepeat: true,
		},
		Run: markSeen,
	},
	{
		OpSpec: workflow.OpSpec{
			Name: "list.filter", Version: "1",
			Description: "Keep the items whose field equals the given value; \"rest\" holds the others.",
			Inputs: map[string]P{
				"items":  {Type: workflow.TypeList, Required: true},
				"field":  {Type: workflow.TypeString, Required: true, LiteralOnly: true},
				"equals": {Type: workflow.TypeAny, Required: true},
			},
			Outputs:      map[string]T{"items": workflow.TypeList, "rest": workflow.TypeList, "count": workflow.TypeNumber},
			Effect:       workflow.EffectNone,
			SafeToRepeat: true,
		},
		Run: listFilter,
	},
	{
		OpSpec: workflow.OpSpec{
			Name: "result.log", Version: "1",
			Description: "Record a result entry in the run's history (the local result destination).",
			Inputs: map[string]P{
				"label": {Type: workflow.TypeString, LiteralOnly: true},
				"value": {Type: workflow.TypeAny, Required: true},
			},
			Outputs:      map[string]T{"logged": workflow.TypeBool},
			Effect:       workflow.EffectWrite,
			SafeToRepeat: false,
		},
		Run: resultLog,
	},
	{
		OpSpec: workflow.OpSpec{
			Name: "util.sleep", Version: "1",
			Description: "Wait for the given number of seconds (useful for testing cancellation and overlap).",
			Inputs: map[string]P{
				"seconds": {Type: workflow.TypeNumber, Required: true},
			},
			Outputs:      map[string]T{"slept": workflow.TypeNumber},
			Effect:       workflow.EffectNone,
			SafeToRepeat: true,
		},
		Run: sleep,
	},
}

func readFixture(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	path, _ := in["path"].(string)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read fixture: %w", err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("fixture %s is not valid JSON: %w", path, err)
	}
	if m, ok := v.(map[string]any); ok {
		v = m["items"]
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("fixture %s must be an array or an object with an \"items\" array", path)
	}
	return map[string]any{"items": items, "count": float64(len(items))}, nil
}

func strOr(in map[string]any, k, def string) string {
	if s, ok := in[k].(string); ok && s != "" {
		return s
	}
	return def
}

func listOf(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("expected a list, got %T", v)
	}
	return l, nil
}

func itemKey(item any, key string) (string, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return "", fmt.Errorf("item is not an object")
	}
	switch k := m[key].(type) {
	case string:
		return k, nil
	case float64:
		return strconv.FormatFloat(k, 'f', -1, 64), nil
	}
	return "", fmt.Errorf("item has no string or number field %q", key)
}

func seenSet(env *Env, set string) map[string]any {
	if m, ok := env.State[set].(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func filterUnseen(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	items, err := listOf(in["items"])
	if err != nil {
		return nil, err
	}
	key, set := strOr(in, "key", "id"), strOr(in, "set", "seen")
	seen := seenSet(env, set)
	out := []any{}
	for _, it := range items {
		k, err := itemKey(it, key)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[k]; !ok {
			out = append(out, it)
		}
	}
	return map[string]any{"items": out, "count": float64(len(out))}, nil
}

func markSeen(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	items, err := listOf(in["items"])
	if err != nil {
		return nil, err
	}
	key, set := strOr(in, "key", "id"), strOr(in, "set", "seen")
	seen := map[string]any{}
	for k, v := range seenSet(env, set) {
		seen[k] = v
	}
	n := 0
	for _, it := range items {
		k, err := itemKey(it, key)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[k]; !ok {
			n++
		}
		seen[k] = true
	}
	env.State[set] = seen
	return map[string]any{"count": float64(n)}, nil
}

func listFilter(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	items, err := listOf(in["items"])
	if err != nil {
		return nil, err
	}
	field := strOr(in, "field", "")
	want, _ := json.Marshal(in["equals"])
	match, rest := []any{}, []any{}
	for _, it := range items {
		m, _ := it.(map[string]any)
		got, _ := json.Marshal(m[field])
		if string(got) == string(want) {
			match = append(match, it)
		} else {
			rest = append(rest, it)
		}
	}
	return map[string]any{"items": match, "rest": rest, "count": float64(len(match))}, nil
}

func resultLog(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	entry := map[string]any{"value": in["value"]}
	if l := strOr(in, "label", ""); l != "" {
		entry["label"] = l
	}
	env.Emit(entry)
	return map[string]any{"logged": true}, nil
}

func sleep(ctx context.Context, env *Env, in map[string]any) (map[string]any, error) {
	secs, _ := in["seconds"].(float64)
	select {
	case <-time.After(time.Duration(secs * float64(time.Second))):
		return map[string]any{"slept": secs}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
