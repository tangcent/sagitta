// Package runner executes one validated workflow version.
//
// The runner is pure with respect to storage: it takes a snapshot of task
// state and returns the new state, which the caller commits only when the
// run succeeded. Step progress is reported through a callback so the caller
// can persist it as the run goes, which lets restart recovery tell whether a
// write action had already begun.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/model"
	"github.com/tangcent/sagitta/internal/ops"
	"github.com/tangcent/sagitta/internal/schema"
	"github.com/tangcent/sagitta/internal/workflow"
)

// Run and step statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusSkipped   = "skipped"
)

// DefaultStepTimeout applies to steps without timeout_seconds.
const DefaultStepTimeout = 5 * time.Minute

// StepRecord is the outcome of one step.
type StepRecord struct {
	Index        int             `json:"index"`
	ID           string          `json:"id"`
	Uses         string          `json:"uses"`
	Effect       workflow.Effect `json:"effect"`
	Status       string          `json:"status"`
	Attempts     int             `json:"attempts"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   time.Time       `json:"finished_at,omitempty"`
	Error        string          `json:"error,omitempty"`
	ModelCalls   int             `json:"model_calls"`
	ModelUsed    model.Selection `json:"model_used,omitzero"`
	InputTokens  *int64          `json:"input_tokens,omitempty"`
	OutputTokens *int64          `json:"output_tokens,omitempty"`
	UsageKnown   bool            `json:"usage_known"`
	Output       map[string]any  `json:"output,omitempty"`
	// Calls and Logs are a code step's host calls (denied ones marked)
	// and console output.
	Calls []coderun.Call `json:"calls,omitempty"`
	Logs  []string       `json:"logs,omitempty"`
}

// Denials returns a code step's refused host calls.
func (s StepRecord) Denials() []coderun.Call {
	return coderun.Result{Calls: s.Calls}.Denials()
}

// Result is the outcome of a run.
type Result struct {
	Status        string         `json:"status"`
	Error         string         `json:"error,omitempty"`
	Steps         []StepRecord   `json:"steps"`
	Outputs       []any          `json:"outputs"`
	State         map[string]any `json:"-"`
	ModelCalls    int            `json:"model_calls"`
	InputTokens   int64          `json:"input_tokens"`
	OutputTokens  int64          `json:"output_tokens"`
	UsageComplete bool           `json:"usage_complete"`
	// EffectStarted is true if a write step had begun before the run ended.
	EffectStarted bool `json:"effect_started"`
}

// Runner executes workflows.
type Runner struct {
	Ops      *ops.Registry
	Provider model.Provider // nil means model steps fail
	// Progress, if set, is called when a step starts and when it ends.
	Progress func(StepRecord)
	// RetryDelay is the pause before retrying a transient failure.
	RetryDelay time.Duration
	Now        func() time.Time
	// Code configures the isolated code runtime; the zero value runs this
	// executable as the worker.
	Code coderun.Config
}

// DefaultCodeTimeout applies to code steps without timeout_seconds.
const DefaultCodeTimeout = coderun.DefaultTimeout

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) progress(s StepRecord) {
	if r.Progress != nil {
		r.Progress(s)
	}
}

// Run executes def with the given state snapshot.
func (r *Runner) Run(ctx context.Context, def workflow.Definition, state map[string]any) Result {
	return r.RunWithInputs(ctx, def, state, nil)
}

// RunWithInputs exposes the supplied source values to steps as read-only references.
func (r *Runner) RunWithInputs(ctx context.Context, def workflow.Definition, state map[string]any, inputs map[string]map[string]any) Result {
	res := Result{Status: StatusSucceeded, UsageComplete: true, Outputs: []any{}}
	working := deepCopy(state)
	outputs := make(map[string]map[string]any, len(inputs)+len(def.Steps))
	for name, value := range inputs {
		outputs[name] = value
	}
	env := &ops.Env{State: working, Emit: func(e any) { res.Outputs = append(res.Outputs, e) }, Ops: r.Ops, Code: r.Code}

	for i, step := range def.Steps {
		rec := StepRecord{Index: i, ID: step.ID, StartedAt: r.now()}
		switch {
		case step.Code != nil:
			rec.Uses = "code"
			rec.Effect = workflow.CodeEffect(*step.Code, r.Ops)
		case step.Model != nil:
			rec.Uses = "model"
			rec.Effect = workflow.EffectNone
		default:
			rec.Uses = step.Op
			name, ver := workflow.SplitOp(step.Op)
			if op, ok := r.Ops.Get(name, ver); ok {
				rec.Effect = op.ExecutionEffect()
			}
		}

		if err := ctx.Err(); err != nil {
			res.Status, res.Error = StatusCancelled, "cancelled before step "+step.ID
			break
		}
		if step.When != nil && !conditionHolds(*step.When, outputs) {
			rec.Status, rec.FinishedAt = StatusSkipped, r.now()
			res.Steps = append(res.Steps, rec)
			r.progress(rec)
			outputs[step.ID] = nil
			continue
		}
		in, err := resolveInputs(step.Input, outputs)
		if err != nil {
			rec.Status, rec.Error, rec.FinishedAt = StatusFailed, err.Error(), r.now()
			res.Steps = append(res.Steps, rec)
			r.progress(rec)
			res.Status, res.Error = StatusFailed, fmt.Sprintf("step %s: %v", step.ID, err)
			break
		}

		env.Trace = func(calls []coderun.Call, logs []string) {
			rec.Calls = append(rec.Calls, calls...)
			rec.Logs = append(rec.Logs, logs...)
		}
		rec.Status = StatusRunning
		r.progress(rec)
		if rec.Effect == workflow.EffectWrite {
			res.EffectStarted = true
		}
		timeout := DefaultStepTimeout
		if step.Code != nil {
			timeout = DefaultCodeTimeout
		}
		if step.TimeoutSeconds > 0 {
			timeout = time.Duration(step.TimeoutSeconds) * time.Second
		}
		sctx, cancel := context.WithTimeout(ctx, timeout)
		var out map[string]any
		switch {
		case step.Code != nil:
			out, err = r.runCode(sctx, step, in, env, timeout, &rec)
		case step.Model != nil:
			out, err = r.runModel(sctx, step, in, &rec)
		default:
			out, err = r.runOp(sctx, step, in, env, &rec)
		}
		cancel()
		rec.FinishedAt = r.now()
		if rec.ModelCalls > 0 {
			res.ModelCalls += rec.ModelCalls
			if rec.UsageKnown {
				res.InputTokens += *rec.InputTokens
				res.OutputTokens += *rec.OutputTokens
			} else {
				res.UsageComplete = false
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				rec.Status, rec.Error = StatusCancelled, "cancelled"
				res.Status, res.Error = StatusCancelled, "cancelled during step "+step.ID
			} else {
				if errors.Is(err, context.DeadlineExceeded) {
					err = fmt.Errorf("timed out after %s", timeout)
				}
				rec.Status, rec.Error = StatusFailed, err.Error()
				res.Status, res.Error = StatusFailed, fmt.Sprintf("step %s: %v", step.ID, err)
			}
			res.Steps = append(res.Steps, rec)
			r.progress(rec)
			break
		}
		rec.Status, rec.Output = StatusSucceeded, out
		res.Steps = append(res.Steps, rec)
		r.progress(rec)
		outputs[step.ID] = out
	}
	if res.Status == StatusSucceeded {
		res.State = working
	}
	return res
}

func (r *Runner) runOp(ctx context.Context, step workflow.Step, in map[string]any, env *ops.Env, rec *StepRecord) (map[string]any, error) {
	name, ver := workflow.SplitOp(step.Op)
	op, ok := r.Ops.Get(name, ver)
	if !ok {
		return nil, fmt.Errorf("operation %s is not installed (this version pins it)", step.Op)
	}
	attempts := 1
	if op.SafeToRepeat && (op.Tool == nil || op.ExecutionEffect() != workflow.EffectWrite) {
		attempts = 3
	}
	var err error
	for a := 1; a <= attempts; a++ {
		rec.Attempts = a
		var out map[string]any
		out, err = op.Run(ctx, env, in)
		if err == nil {
			return out, nil
		}
		if !ops.IsTransient(err) || a == attempts || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(r.RetryDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, err
}

func (r *Runner) runCode(ctx context.Context, step workflow.Step, in map[string]any, env *ops.Env, timeout time.Duration, rec *StepRecord) (map[string]any, error) {
	sc, err := schema.Parse(step.Code.OutputSchema)
	if err != nil {
		return nil, err
	}
	input, _ := json.Marshal(in)
	cfg := r.Code
	cfg.Ops = ops.Caller{Env: env}
	cfg.Timeout = timeout
	rec.Attempts = 1
	res, err := coderun.Run(ctx, cfg, coderun.Job{Source: step.Code.Source, Input: input, Permissions: step.Code.Permissions})
	rec.Calls, rec.Logs = append(rec.Calls, res.Calls...), append(rec.Logs, res.Logs...)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(res.Output, &v); err != nil {
		return nil, err
	}
	if err := sc.Validate(v); err != nil {
		return nil, fmt.Errorf("code output does not match output_schema: %v", err)
	}
	return v.(map[string]any), nil
}

func (r *Runner) runModel(ctx context.Context, step workflow.Step, in map[string]any, rec *StepRecord) (map[string]any, error) {
	if r.Provider == nil {
		return nil, errors.New("no model provider is configured")
	}
	sc, err := schema.Parse(step.Model.OutputSchema)
	if err != nil {
		return nil, err
	}
	input, _ := json.Marshal(in)
	req := model.Request{Instructions: step.Model.Instructions, Input: input, OutputSchema: step.Model.OutputSchema, Provider: step.Model.Provider}
	var inTok, outTok int64
	known := true
	defer func() {
		rec.UsageKnown = known && rec.ModelCalls > 0
		if rec.UsageKnown {
			rec.InputTokens, rec.OutputTokens = &inTok, &outTok
		}
	}()
	for attempt := 1; attempt <= 2; attempt++ {
		rec.Attempts = attempt
		resp, err := r.Provider.Complete(ctx, req)
		rec.ModelCalls++
		if err != nil {
			known = false
			return nil, fmt.Errorf("model call failed: %w", err)
		}
		if resp.Usage.Known {
			inTok += resp.Usage.InputTokens
			outTok += resp.Usage.OutputTokens
		} else {
			known = false
		}
		var v any
		verr := json.Unmarshal([]byte(resp.Text), &v)
		if verr == nil {
			verr = sc.Validate(v)
		} else {
			verr = fmt.Errorf("reply is not valid JSON: %v", verr)
		}
		if verr == nil {
			rec.ModelUsed = resp.Selection
			return v.(map[string]any), nil
		}
		if attempt == 2 {
			return nil, fmt.Errorf("model output failed validation twice: %v", verr)
		}
		req.ValidationError = verr.Error()
	}
	panic("unreachable")
}

func resolveInputs(raw map[string]json.RawMessage, outputs map[string]map[string]any) (map[string]any, error) {
	in := map[string]any{}
	for k, v := range raw {
		ref, isRef, err := workflow.ParseRef(v)
		if err != nil {
			return nil, err
		}
		if isRef {
			in[k] = lookup(ref, outputs)
			continue
		}
		var lit any
		if err := json.Unmarshal(v, &lit); err != nil {
			return nil, fmt.Errorf("input %s: %v", k, err)
		}
		in[k] = lit
	}
	return in, nil
}

func lookup(ref workflow.Ref, outputs map[string]map[string]any) any {
	if o := outputs[ref.Step]; o != nil {
		return o[ref.Field]
	}
	return nil
}

func conditionHolds(c workflow.Condition, outputs map[string]map[string]any) bool {
	ref := workflow.Ref{}
	if i := indexDot(c.Ref); i > 0 {
		ref = workflow.Ref{Step: c.Ref[:i], Field: c.Ref[i+1:]}
	}
	v := lookup(ref, outputs)
	empty := v == nil
	switch x := v.(type) {
	case []any:
		empty = len(x) == 0
	case map[string]any:
		empty = len(x) == 0
	case string:
		empty = x == ""
	case float64:
		empty = x == 0
	case bool:
		empty = !x
	}
	switch c.Is {
	case "nonempty", "true":
		return !empty
	case "empty", "false":
		return empty
	}
	return false
}

func indexDot(s string) int {
	for i := range s {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}

func deepCopy(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	b, _ := json.Marshal(m)
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return out
}
