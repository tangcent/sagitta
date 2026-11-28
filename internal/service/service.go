// Package service exposes Sagitta Core over HTTP on a Unix domain socket in
// a user-private directory. The API is private to Sagitta's own clients.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/workflow"
)

// APIVersion is the CLI-to-service contract version.
const APIVersion = "1"

// Listen prepares the socket at path. The parent directory is created with
// mode 0700 and the socket with 0600. A stale socket file is removed; a live
// one means another service is running.
func Listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("another Sagitta service is already listening on %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Handler returns the HTTP handler for c.
func Handler(c *core.Core) http.Handler {
	mux := http.NewServeMux()
	h := &handler{c: c}
	mux.HandleFunc("GET /v1/health", h.health)
	mux.HandleFunc("GET /v1/ops", h.ops)
	mux.HandleFunc("POST /v1/review", h.review)
	mux.HandleFunc("GET /v1/tasks", h.listTasks)
	mux.HandleFunc("POST /v1/tasks", h.createTask)
	mux.HandleFunc("GET /v1/tasks/{ref}", h.getTask)
	mux.HandleFunc("PUT /v1/tasks/{ref}", h.editTask)
	mux.HandleFunc("DELETE /v1/tasks/{ref}", h.deleteTask)
	mux.HandleFunc("POST /v1/tasks/{ref}/pause", h.pause)
	mux.HandleFunc("POST /v1/tasks/{ref}/resume", h.resume)
	mux.HandleFunc("POST /v1/tasks/{ref}/run", h.runNow)
	mux.HandleFunc("GET /v1/runs", h.listRuns)
	mux.HandleFunc("GET /v1/runs/{id}", h.getRun)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", h.cancelRun)
	return mux
}

type handler struct{ c *core.Core }

// ErrorBody is the JSON error envelope.
type ErrorBody struct {
	Error core.Error `json:"error"`
}

func write(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		var ce *core.Error
		status := http.StatusInternalServerError
		body := ErrorBody{Error: core.Error{Code: "internal", Message: err.Error()}}
		if errors.As(err, &ce) {
			body.Error = *ce
			switch ce.Code {
			case core.CodeInvalid:
				status = http.StatusBadRequest
			case core.CodeNotFound:
				status = http.StatusNotFound
			case core.CodeConflict, core.CodeNotActive:
				status = http.StatusConflict
			}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// DefinitionRequest carries a workflow definition.
type DefinitionRequest struct {
	Definition workflow.Definition `json:"definition"`
	ApprovedBy string              `json:"approved_by,omitempty"`
}

func decode(r *http.Request) (DefinitionRequest, error) {
	var req DefinitionRequest
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, &core.Error{Code: core.CodeInvalid, Message: "invalid request body: " + err.Error()}
	}
	if req.ApprovedBy == "" {
		req.ApprovedBy = "cli"
	}
	return req, nil
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	write(w, map[string]string{"status": "ok", "api_version": APIVersion}, nil)
}

func (h *handler) ops(w http.ResponseWriter, r *http.Request) {
	write(w, h.c.Ops(), nil)
}

func (h *handler) review(w http.ResponseWriter, r *http.Request) {
	req, err := decode(r)
	if err != nil {
		write(w, nil, err)
		return
	}
	norm, rev, err := h.c.Review(req.Definition)
	write(w, map[string]any{"definition": norm, "review": rev}, err)
}

func (h *handler) listTasks(w http.ResponseWriter, r *http.Request) {
	ts, err := h.c.List(r.URL.Query().Get("deleted") == "1")
	write(w, ts, err)
}

func (h *handler) createTask(w http.ResponseWriter, r *http.Request) {
	req, err := decode(r)
	if err != nil {
		write(w, nil, err)
		return
	}
	res, err := h.c.Create(req.Definition, req.ApprovedBy)
	write(w, res, err)
}

func (h *handler) getTask(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.Get(r.PathValue("ref"))
	write(w, v, err)
}

func (h *handler) editTask(w http.ResponseWriter, r *http.Request) {
	req, err := decode(r)
	if err != nil {
		write(w, nil, err)
		return
	}
	res, err := h.c.Edit(r.PathValue("ref"), req.Definition, req.ApprovedBy)
	write(w, res, err)
}

func (h *handler) deleteTask(w http.ResponseWriter, r *http.Request) {
	t, err := h.c.Delete(r.PathValue("ref"))
	write(w, t, err)
}

func (h *handler) pause(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.Pause(r.PathValue("ref"))
	write(w, v, err)
}

func (h *handler) resume(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.Resume(r.PathValue("ref"))
	write(w, v, err)
}

func (h *handler) runNow(w http.ResponseWriter, r *http.Request) {
	run, err := h.c.RunNow(r.PathValue("ref"))
	if err == nil && r.URL.Query().Get("wait") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		run, err = h.c.WaitRun(ctx, run.ID)
	}
	write(w, run, err)
}

func (h *handler) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.c.ListRuns(r.URL.Query().Get("task"), limit)
	write(w, runs, err)
}

func (h *handler) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := h.c.GetRun(r.PathValue("id"))
	write(w, run, err)
}

func (h *handler) cancelRun(w http.ResponseWriter, r *http.Request) {
	run, err := h.c.CancelRun(r.PathValue("id"))
	write(w, run, err)
}
