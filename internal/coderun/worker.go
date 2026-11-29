package coderun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dop251/goja"
)

// Worker runs one code job read from r, sending host calls and the result
// to w. The process must be started by Run; it is the sandboxed side.
//
// The code sees `input`, `console.log`, and a `sagitta` object with
// fetch(url, {method, headers, body}), readFile(path),
// readSkillFile(skill, path) and op(name, input).
// Each host call blocks until the service replies, and throws an Error if
// the call was denied or failed. The interpreter itself has no file,
// network, timer or module access.
func Worker(r io.Reader, w io.Writer) error {
	dec := json.NewDecoder(r)
	enc := json.NewEncoder(w)
	var job toWorker
	if err := dec.Decode(&job); err != nil {
		return fmt.Errorf("read job: %w", err)
	}
	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	nextID := 0
	hostCall := func(kind string, args any) goja.Value {
		nextID++
		raw, _ := json.Marshal(args)
		if err := enc.Encode(fromWorker{Type: "call", ID: nextID, Kind: kind, Args: raw}); err != nil {
			panic(vm.NewGoError(err))
		}
		var reply toWorker
		if err := dec.Decode(&reply); err != nil {
			panic(vm.NewGoError(errors.New("lost connection to the service")))
		}
		if reply.Error != "" {
			panic(vm.NewGoError(errors.New(reply.Error)))
		}
		var v any
		if err := json.Unmarshal(reply.Value, &v); err != nil {
			panic(vm.NewGoError(err))
		}
		return vm.ToValue(v)
	}
	sg := vm.NewObject()
	_ = sg.Set("fetch", func(url string, opts map[string]any) goja.Value {
		args := map[string]any{"url": url}
		for _, k := range []string{"method", "headers", "body"} {
			if v, ok := opts[k]; ok {
				args[k] = v
			}
		}
		return hostCall("fetch", args)
	})
	_ = sg.Set("readFile", func(path string) goja.Value {
		return hostCall("read_file", map[string]any{"path": path})
	})
	_ = sg.Set("readSkillFile", func(skill, path string) goja.Value {
		return hostCall("read_skill_file", map[string]any{"skill": skill, "path": path})
	})
	_ = sg.Set("op", func(name string, input map[string]any) goja.Value {
		return hostCall("op", map[string]any{"name": name, "input": input})
	})
	console := vm.NewObject()
	_ = console.Set("log", func(call goja.FunctionCall) goja.Value {
		parts := make([]string, len(call.Arguments))
		for i, a := range call.Arguments {
			if s, ok := a.Export().(string); ok {
				parts[i] = s
			} else if b, err := json.Marshal(a.Export()); err == nil {
				parts[i] = string(b)
			} else {
				parts[i] = a.String()
			}
		}
		_ = enc.Encode(fromWorker{Type: "log", Text: strings.Join(parts, " ")})
		return goja.Undefined()
	})
	_ = vm.Set("sagitta", sg)
	_ = vm.Set("console", console)

	fail := func(err error) error {
		msg := err.Error()
		if ex, ok := err.(*goja.Exception); ok {
			msg = ex.Value().String()
		}
		return enc.Encode(fromWorker{Type: "error", Message: msg})
	}
	var input any
	if err := json.Unmarshal(job.Input, &input); err != nil {
		return fail(fmt.Errorf("input is not JSON: %v", err))
	}
	_ = vm.Set("input", input)
	if _, err := vm.RunScript("step.js", job.Source); err != nil {
		return fail(err)
	}
	main, ok := goja.AssertFunction(vm.Get("main"))
	if !ok {
		return fail(errors.New("the code must define function main(input)"))
	}
	v, err := main(goja.Undefined(), vm.Get("input"))
	if err != nil {
		return fail(err)
	}
	if p, ok := v.Export().(*goja.Promise); ok {
		switch p.State() {
		case goja.PromiseStateFulfilled:
			v = p.Result()
		case goja.PromiseStateRejected:
			return fail(fmt.Errorf("%s", p.Result().String()))
		default:
			return fail(errors.New("main returned a promise that never settled; host calls are synchronous, so main need not be async"))
		}
	}
	out, err := json.Marshal(v.Export())
	if err != nil {
		return fail(fmt.Errorf("main must return a JSON object: %v", err))
	}
	return enc.Encode(fromWorker{Type: "done", Output: out})
}
