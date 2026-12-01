// Package model defines the provider interface used by runtime model steps
// and a deterministic fake provider for tests and local development.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/tangcent/sagitta/internal/platform"
	"github.com/tangcent/sagitta/internal/schema"
)

// ErrCredentials identifies a missing credential or a rejected API login.
// It is the platform package's sentinel so credential errors from either
// package satisfy the same errors.Is check.
var ErrCredentials = platform.ErrCredentials

// ErrRequestRejected marks a failure caused by the request itself (a 4xx
// other than auth or rate limiting, a refusal, a reply cut off by the token
// limit or a content filter). Another account of the same provider would
// fail the same way, so failover does not retry it.
var ErrRequestRejected = errors.New("the model request was rejected")

type rejectedError struct{ err error }

func (e rejectedError) Error() string        { return e.err.Error() }
func (e rejectedError) Unwrap() error        { return e.err }
func (e rejectedError) Is(target error) bool { return target == ErrRequestRejected }

// rejected wraps err so errors.Is(err, ErrRequestRejected) reports true
// without changing its message.
func rejected(err error) error { return rejectedError{err} }

// rejectedStatus reports whether an HTTP status means the request itself
// was refused rather than the account, quota or service.
func rejectedStatus(code int) bool {
	return code >= 400 && code < 500 && code != 401 && code != 403 && code != 408 && code != 429
}

// Request is one model call.
type Request struct {
	Instructions string          `json:"instructions"`
	Input        json.RawMessage `json:"input"`
	OutputSchema json.RawMessage `json:"output_schema"`
	// ValidationError is set on the retry after a reply failed the schema.
	ValidationError string `json:"validation_error,omitempty"`
	// Provider names the configured provider to use; empty means the
	// default. Only Router reads it.
	Provider string `json:"provider,omitempty"`
}

// Usage is provider-reported token usage. Known is false when the provider
// did not report it; Sagitta then shows usage as unknown, never as zero.
type Usage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	Known        bool  `json:"known"`
}

// Selection identifies one account and model used by a route.
type Selection struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// Response is the provider's raw reply text, expected to be JSON.
type Response struct {
	Text      string    `json:"text"`
	Usage     Usage     `json:"usage"`
	Selection Selection `json:"selection,omitzero"`
}

// Provider makes model calls.
type Provider interface {
	Name() string
	Complete(ctx context.Context, req Request) (Response, error)
}

// Fake is a provider that returns scripted replies in order, then falls back
// to a value generated from the output schema. It records every request.
type Fake struct {
	mu      sync.Mutex
	Replies []string
	// Usage reported for each call; zero value means "unknown".
	Usage    Usage
	Requests []Request
}

// Name implements Provider.
func (f *Fake) Name() string { return "fake" }

// Complete implements Provider.
func (f *Fake) Complete(ctx context.Context, req Request) (Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, req)
	if len(f.Replies) > 0 {
		r := f.Replies[0]
		f.Replies = f.Replies[1:]
		return Response{Text: r, Usage: f.Usage}, nil
	}
	sc, err := schema.Parse(req.OutputSchema)
	if err != nil {
		return Response{}, err
	}
	hint := fmt.Sprintf("fake summary of %d bytes of input", len(req.Input))
	b, _ := json.Marshal(sc.Example(hint))
	return Response{Text: string(b), Usage: f.Usage}, nil
}

// Calls returns how many requests the fake has received.
func (f *Fake) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Requests)
}

// Router dispatches each request to the provider its Provider field names.
type Router struct {
	Resolve func(name string) (Provider, error)
}

// Name implements Provider.
func (r *Router) Name() string { return "router" }

// Complete implements Provider.
func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	p, err := r.Resolve(req.Provider)
	if err != nil {
		return Response{}, err
	}
	return p.Complete(ctx, req)
}
