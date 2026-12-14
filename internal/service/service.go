// Package service exposes Sagitta Core over HTTP on a Unix domain socket in
// a user-private directory. The API is private to Sagitta's own clients.
package service

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/planner"
	"github.com/tangcent/sagitta/internal/tools"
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
	mux.HandleFunc("GET /v1/tools", h.listTools)
	mux.HandleFunc("POST /v1/tools", h.createTool)
	mux.HandleFunc("POST /v1/tools/review", h.reviewTool)
	mux.HandleFunc("GET /v1/tools/{ref}", h.getTool)
	mux.HandleFunc("GET /v1/tasks", h.listTasks)
	mux.HandleFunc("POST /v1/tasks", h.createTask)
	mux.HandleFunc("GET /v1/tasks/{ref}", h.getTask)
	mux.HandleFunc("PUT /v1/tasks/{ref}", h.editTask)
	mux.HandleFunc("DELETE /v1/tasks/{ref}", h.deleteTask)
	mux.HandleFunc("POST /v1/tasks/{ref}/pause", h.pause)
	mux.HandleFunc("POST /v1/tasks/{ref}/resume", h.resume)
	mux.HandleFunc("POST /v1/tasks/{ref}/run", h.runNow)
	mux.HandleFunc("POST /v1/tasks/{ref}/events", h.receiveEvent)
	mux.HandleFunc("GET /v1/runs", h.listRuns)
	mux.HandleFunc("GET /v1/runs/{id}", h.getRun)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", h.cancelRun)
	mux.HandleFunc("GET /v1/providers", h.listProviders)
	mux.HandleFunc("POST /v1/providers", h.addProvider)
	mux.HandleFunc("GET /v1/providers/discover", h.discoverProviderClients)
	mux.HandleFunc("GET /v1/providers/inventory", h.discoverProviderModels)
	mux.HandleFunc("GET /v1/providers/planner-setup", h.discoverPlannerSetup)
	mux.HandleFunc("GET /v1/providers/routes", h.providerRoutes)
	mux.HandleFunc("PUT /v1/providers/routes", h.setProviderRoutes)
	mux.HandleFunc("POST /v1/providers/init", h.initializeProviders)
	mux.HandleFunc("POST /v1/providers/guidance", h.providerGuidance)
	mux.HandleFunc("POST /v1/providers/use-codex", h.useCodex)
	mux.HandleFunc("PUT /v1/providers/roles", h.setProviderRoles)
	mux.HandleFunc("PUT /v1/providers/{name}", h.setProvider)
	mux.HandleFunc("DELETE /v1/providers/{name}", h.removeProvider)
	mux.HandleFunc("GET /v1/model-profiles", h.listModelProfiles)
	mux.HandleFunc("PUT /v1/model-profiles", h.setModelProfile)
	mux.HandleFunc("DELETE /v1/model-profiles", h.removeModelProfile)
	mux.HandleFunc("GET /v1/model-profiles/report", h.modelProfileReport)
	mux.HandleFunc("POST /v1/model-profiles/refresh", h.refreshModelProfiles)
	mux.HandleFunc("POST /v1/model-evaluations", h.evaluateModels)
	mux.HandleFunc("GET /v1/sources", h.listSources)
	mux.HandleFunc("PUT /v1/sources/{name}", h.addSource)
	mux.HandleFunc("DELETE /v1/sources/{name}", h.removeSource)
	mux.HandleFunc("GET /v1/mcp-servers", h.listMCPServers)
	mux.HandleFunc("POST /v1/mcp-servers/review", h.reviewMCPServer)
	mux.HandleFunc("PUT /v1/mcp-servers/{name}", h.addMCPServer)
	mux.HandleFunc("GET /v1/mcp-servers/{name}", h.getMCPServer)
	mux.HandleFunc("POST /v1/mcp-servers/{name}/refresh", h.refreshMCPServer)
	mux.HandleFunc("DELETE /v1/mcp-servers/{name}", h.removeMCPServer)
	mux.HandleFunc("GET /v1/skills", h.listSkills)
	mux.HandleFunc("GET /v1/skills/available", h.availableSkills)
	mux.HandleFunc("POST /v1/skills/review", h.reviewSkill)
	mux.HandleFunc("POST /v1/skills", h.addSkill)
	mux.HandleFunc("GET /v1/skills/{name}", h.getSkill)
	mux.HandleFunc("GET /v1/skills/{name}/file", h.skillFile)
	mux.HandleFunc("DELETE /v1/skills/{name}", h.removeSkill)
	mux.HandleFunc("GET /v1/clis", h.listCLIs)
	mux.HandleFunc("POST /v1/clis/{name}/check", h.checkCLI)
	mux.HandleFunc("GET /v1/connections", h.listConnections)
	mux.HandleFunc("PUT /v1/connections/{name}", h.setConnection)
	mux.HandleFunc("POST /v1/connections/{name}/check", h.checkConnection)
	mux.HandleFunc("DELETE /v1/connections/{name}", h.removeConnection)
	mux.HandleFunc("POST /v1/drafts/{id}/recheck", h.recheckDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/require", h.requireDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/decide", h.decideDraft)
	mux.HandleFunc("GET /v1/drafts", h.listDrafts)
	mux.HandleFunc("POST /v1/drafts", h.createDraft)
	mux.HandleFunc("GET /v1/drafts/{id}", h.getDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/answer", h.answerDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/retry-plan", h.retryDraftPlan)
	mux.HandleFunc("POST /v1/drafts/{id}/register", h.registerDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/test", h.testDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/test-run", h.testDraftWithOptions)
	mux.HandleFunc("GET /v1/drafts/{id}/brief", h.briefDraft)
	mux.HandleFunc("POST /v1/drafts/{id}/submit", h.submitDraft)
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
			case core.CodeConflict, core.CodeNotActive, core.CodeStale, core.CodeSignIn, core.CodeDraftTestWrites:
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
	specs, err := h.c.Ops()
	write(w, specs, err)
}

// ToolReviewResponse is a tool review, and whether an identical latest
// version already exists.
type ToolReviewResponse struct {
	Review   tools.Review `json:"review"`
	Existing bool         `json:"existing"`
}

// ToolCreateResponse is a published tool version.
type ToolCreateResponse struct {
	Tool    core.ToolView `json:"tool"`
	Created bool          `json:"created"`
}

func (h *handler) listTools(w http.ResponseWriter, r *http.Request) {
	ts, err := h.c.ListTools()
	write(w, ts, err)
}

func (h *handler) getTool(w http.ResponseWriter, r *http.Request) {
	t, err := h.c.GetTool(r.PathValue("ref"))
	write(w, t, err)
}

func (h *handler) reviewTool(w http.ResponseWriter, r *http.Request) {
	var d tools.Def
	if err := decodeInto(r, &d); err != nil {
		write(w, nil, err)
		return
	}
	rev, existing, err := h.c.ReviewTool(d)
	write(w, ToolReviewResponse{Review: rev, Existing: existing}, err)
}

func (h *handler) createTool(w http.ResponseWriter, r *http.Request) {
	var d tools.Def
	if err := decodeInto(r, &d); err != nil {
		write(w, nil, err)
		return
	}
	t, created, err := h.c.CreateTool(d, "cli")
	write(w, ToolCreateResponse{Tool: t, Created: created}, err)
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

// EventRequest is the private socket contract for a local event producer.
type EventRequest struct {
	Source string             `json:"source"`
	Item   workflow.EventItem `json:"item"`
}

func (h *handler) receiveEvent(w http.ResponseWriter, r *http.Request) {
	var req EventRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		write(w, nil, &core.Error{Code: core.CodeInvalid, Message: "expected one event JSON object within 1 MiB"})
		return
	}
	receipt, err := h.c.ReceiveEvent(r.PathValue("ref"), req.Source, req.Item)
	write(w, receipt, err)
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

func decodeInto(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &core.Error{Code: core.CodeInvalid, Message: "invalid request body: " + err.Error()}
	}
	return nil
}

// ProviderRequest sets a provider. Token is accepted only on the request so
// it never appears in the settings returned by GET /v1/providers. ClearToken
// removes a stored inline token; omitting Token keeps it.
type ProviderRequest struct {
	core.ProviderConfig
	Token      string `json:"token,omitempty"`
	ClearToken bool   `json:"clear_token,omitempty"`
	Planner    bool   `json:"planner,omitempty"`
	Runtime    bool   `json:"runtime,omitempty"`
}

// ProviderRolesRequest updates both default roles at once.
type ProviderRolesRequest struct {
	Planner string `json:"planner,omitempty"`
	Runtime string `json:"runtime,omitempty"`
}

func (h *handler) discoverProviderClients(w http.ResponseWriter, r *http.Request) {
	clients, err := h.c.DiscoverProviderClients(r.Context())
	write(w, clients, err)
}

func (h *handler) discoverProviderModels(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	inventory, err := h.c.DiscoverProviderModels(ctx)
	write(w, inventory, err)
}

func (h *handler) providerRoutes(w http.ResponseWriter, _ *http.Request) {
	ps, err := h.c.Providers()
	write(w, ps.Routes, err)
}

func (h *handler) setProviderRoutes(w http.ResponseWriter, r *http.Request) {
	var routes core.ProviderRoutes
	if err := decodeInto(r, &routes); err != nil {
		write(w, nil, err)
		return
	}
	ps, err := h.c.SetProviderRoutes(routes)
	write(w, ps.Routes, err)
}

type ProviderInitRequest struct {
	Apply bool `json:"apply"`
}

func (h *handler) discoverPlannerSetup(w http.ResponseWriter, r *http.Request) {
	setup, err := h.c.DiscoverPlannerSetup(r.Context())
	write(w, setup, err)
}

func (h *handler) initializeProviders(w http.ResponseWriter, r *http.Request) {
	var req ProviderInitRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	result, err := h.c.InitializeProviders(r.Context(), req.Apply)
	write(w, result, err)
}

func (h *handler) listProviders(w http.ResponseWriter, r *http.Request) {
	ps, err := h.c.Providers()
	write(w, ps, err)
}

type ProviderGuidanceRequest struct {
	Provider string `json:"provider,omitempty"`
	Passive  bool   `json:"passive,omitempty"`
}

func (h *handler) providerGuidance(w http.ResponseWriter, r *http.Request) {
	var req ProviderGuidanceRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	guidance, err := h.c.ModelProviderGuidance(r.Context(), req.Provider, req.Passive)
	write(w, guidance, err)
}

func (h *handler) useCodex(w http.ResponseWriter, r *http.Request) {
	var offer core.ProviderGuidance
	if err := decodeInto(r, &offer); err != nil {
		write(w, nil, err)
		return
	}
	ps, err := h.c.UseCodex(r.Context(), offer)
	write(w, ps, err)
}

// addProvider lets the core assign a unique name, so several accounts of
// the same type can be configured; an explicit name that already exists is
// a conflict. PUT keeps the explicit replace semantics.
func (h *handler) addProvider(w http.ResponseWriter, r *http.Request) {
	var req ProviderRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	req.ProviderConfig.Token = req.Token
	req.ProviderConfig.ClearToken = req.ClearToken
	ps, err := h.c.AddProvider(req.ProviderConfig, req.Planner, req.Runtime)
	write(w, ps, err)
}

func (h *handler) setProvider(w http.ResponseWriter, r *http.Request) {
	var req ProviderRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	req.Name = r.PathValue("name")
	req.ProviderConfig.Token = req.Token
	req.ProviderConfig.ClearToken = req.ClearToken
	ps, err := h.c.SetProvider(req.ProviderConfig, req.Planner, req.Runtime)
	write(w, ps, err)
}

func (h *handler) setProviderRoles(w http.ResponseWriter, r *http.Request) {
	var req ProviderRolesRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	ps, err := h.c.SetProviderRoles(req.Planner, req.Runtime)
	write(w, ps, err)
}

func (h *handler) removeProvider(w http.ResponseWriter, r *http.Request) {
	ps, err := h.c.RemoveProvider(r.PathValue("name"))
	write(w, ps, err)
}

func (h *handler) listSources(w http.ResponseWriter, r *http.Request) {
	ss, err := h.c.Sources()
	write(w, ss, err)
}

func (h *handler) addSource(w http.ResponseWriter, r *http.Request) {
	var s planner.Source
	if err := decodeInto(r, &s); err != nil {
		write(w, nil, err)
		return
	}
	s.Name = r.PathValue("name")
	ss, err := h.c.AddSource(s)
	write(w, ss, err)
}

func (h *handler) removeSource(w http.ResponseWriter, r *http.Request) {
	ss, err := h.c.RemoveSource(r.PathValue("name"))
	write(w, ss, err)
}

func (h *handler) listMCPServers(w http.ResponseWriter, r *http.Request) {
	ss, err := h.c.ListMCPServers()
	write(w, ss, err)
}

func (h *handler) reviewMCPServer(w http.ResponseWriter, r *http.Request) {
	var cfg core.MCPServerConfig
	if err := decodeInto(r, &cfg); err != nil {
		write(w, nil, err)
		return
	}
	v, err := h.c.ReviewMCPServer(r.Context(), cfg)
	write(w, v, err)
}

func (h *handler) addMCPServer(w http.ResponseWriter, r *http.Request) {
	var cfg core.MCPServerConfig
	if err := decodeInto(r, &cfg); err != nil {
		write(w, nil, err)
		return
	}
	cfg.Name = r.PathValue("name")
	v, err := h.c.AddMCPServer(r.Context(), cfg, "cli")
	write(w, v, err)
}

func (h *handler) getMCPServer(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.GetMCPServer(r.PathValue("name"))
	write(w, v, err)
}

func (h *handler) refreshMCPServer(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.RefreshMCPServer(r.Context(), r.PathValue("name"), "cli")
	write(w, v, err)
}

func (h *handler) removeMCPServer(w http.ResponseWriter, r *http.Request) {
	err := h.c.RemoveMCPServer(r.PathValue("name"))
	write(w, map[string]bool{"removed": err == nil}, err)
}

// SkillRequest names a skill folder to review or add. Dir must be
// absolute: the service does not share the caller's working folder.
type SkillRequest struct {
	Dir  string `json:"dir"`
	Name string `json:"name,omitempty"`
}

func (h *handler) skillRequest(w http.ResponseWriter, r *http.Request) (SkillRequest, bool) {
	var req SkillRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return req, false
	}
	if !filepath.IsAbs(req.Dir) {
		write(w, nil, &core.Error{Code: core.CodeInvalid, Message: "dir must be an absolute path"})
		return req, false
	}
	return req, true
}

func (h *handler) listSkills(w http.ResponseWriter, r *http.Request) {
	ss, err := h.c.ListSkills()
	write(w, ss, err)
}

func (h *handler) availableSkills(w http.ResponseWriter, r *http.Request) {
	ss, err := h.c.AvailableSkills()
	write(w, ss, err)
}

func (h *handler) reviewSkill(w http.ResponseWriter, r *http.Request) {
	if req, ok := h.skillRequest(w, r); ok {
		v, err := h.c.ReviewSkill(req.Dir, req.Name)
		write(w, v, err)
	}
}

func (h *handler) addSkill(w http.ResponseWriter, r *http.Request) {
	if req, ok := h.skillRequest(w, r); ok {
		v, err := h.c.AddSkill(req.Dir, req.Name, "cli")
		write(w, v, err)
	}
}

func skillVersion(r *http.Request) (int, error) {
	q := r.URL.Query().Get("version")
	if q == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(q)
	if err != nil || n < 1 {
		return 0, &core.Error{Code: core.CodeInvalid, Message: "version must be a positive number"}
	}
	return n, nil
}

func (h *handler) getSkill(w http.ResponseWriter, r *http.Request) {
	ver, err := skillVersion(r)
	if err != nil {
		write(w, nil, err)
		return
	}
	v, err := h.c.GetSkill(r.PathValue("name"), ver)
	write(w, v, err)
}

func (h *handler) skillFile(w http.ResponseWriter, r *http.Request) {
	ver, err := skillVersion(r)
	if err != nil {
		write(w, nil, err)
		return
	}
	f, err := h.c.SkillFile(r.PathValue("name"), ver, r.URL.Query().Get("path"))
	write(w, f, err)
}

func (h *handler) removeSkill(w http.ResponseWriter, r *http.Request) {
	err := h.c.RemoveSkill(r.PathValue("name"))
	write(w, map[string]bool{"removed": err == nil}, err)
}

func (h *handler) listCLIs(w http.ResponseWriter, r *http.Request) {
	write(w, h.c.CLIs(r.Context()), nil)
}

func (h *handler) checkCLI(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.CheckCLI(r.Context(), r.PathValue("name"))
	write(w, v, err)
}

func (h *handler) listConnections(w http.ResponseWriter, r *http.Request) {
	cs, err := h.c.Connections()
	write(w, cs, err)
}

func (h *handler) setConnection(w http.ResponseWriter, r *http.Request) {
	var cc core.ConnectionConfig
	if err := decodeInto(r, &cc); err != nil {
		write(w, nil, err)
		return
	}
	cc.Name = r.PathValue("name")
	v, err := h.c.SetConnection(r.Context(), cc)
	write(w, v, err)
}

func (h *handler) checkConnection(w http.ResponseWriter, r *http.Request) {
	v, err := h.c.CheckConnection(r.Context(), r.PathValue("name"))
	write(w, v, err)
}

func (h *handler) removeConnection(w http.ResponseWriter, r *http.Request) {
	err := h.c.RemoveConnection(r.PathValue("name"))
	write(w, map[string]bool{"removed": err == nil}, err)
}

func (h *handler) recheckDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftAnswer
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.RecheckDraftWith(r.PathValue("id"), req.Revision, req.Program)
	h.writeDraft(w, r, d, err)
}

// DraftRequest starts a draft.
type DraftRequest struct {
	Request string `json:"request"`
	Task    string `json:"task,omitempty"`
	// Planner is "service", "agent" or empty (service when a planner
	// provider is configured, agent otherwise).
	Planner string `json:"planner,omitempty"`
}

// DraftSubmit is a workflow planned by an agent session for a draft.
type DraftSubmit struct {
	Revision int                 `json:"revision"`
	Summary  string              `json:"summary"`
	Workflow workflow.Definition `json:"workflow"`
	// Tools are reusable tools proposed with the workflow.
	Tools []tools.Def `json:"tools,omitempty"`
}

// DraftAnswer answers or registers a draft at a revision.
type DraftAnswer struct {
	Revision int    `json:"revision"`
	Text     string `json:"text,omitempty"`
	// Program is, for a recheck of an install action, where the caller
	// found the program on its own PATH.
	Program string `json:"program,omitempty"`
}

// DraftRequire asks for a missing capability.
type DraftRequire struct {
	Revision   int    `json:"revision"`
	Capability string `json:"capability"`
	Reason     string `json:"reason"`
}

// DraftDecide answers a choose or install action for a capability.
type DraftDecide struct {
	Revision int    `json:"revision"`
	Choose   string `json:"choose,omitempty"`
	Decline  bool   `json:"decline,omitempty"`
}

func (h *handler) requireDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftRequire
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.RequireCapability(r.PathValue("id"), req.Revision, req.Capability, req.Reason)
	write(w, d, err)
}

func (h *handler) decideDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftDecide
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.DecideDraft(r.PathValue("id"), req.Revision, req.Choose, req.Decline)
	write(w, d, err)
}

func (h *handler) listDrafts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := h.c.ListDrafts(limit)
	write(w, ds, err)
}

func (h *handler) createDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.CreateDraft(r.Context(), req.Request, req.Task, req.Planner)
	h.writeDraft(w, r, d, err)
}

func (h *handler) getDraft(w http.ResponseWriter, r *http.Request) {
	d, err := h.c.GetDraft(r.PathValue("id"))
	h.writeDraft(w, r, d, err)
}

func (h *handler) answerDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftAnswer
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.AnswerDraft(r.Context(), r.PathValue("id"), req.Revision, req.Text)
	h.writeDraft(w, r, d, err)
}

type DraftPlanRetry struct {
	Revision int    `json:"revision"`
	Option   string `json:"option,omitempty"`
}

func (h *handler) retryDraftPlan(w http.ResponseWriter, r *http.Request) {
	var req DraftPlanRetry
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.RetryDraftPlanWithSetup(r.Context(), r.PathValue("id"), req.Revision, req.Option, "")
	h.writeDraft(w, r, d, err)
}

// RegisterResponse is the draft plus the registration result.
type RegisterResponse struct {
	Draft    core.DraftView       `json:"draft"`
	Register *core.RegisterResult `json:"registration,omitempty"`
}

func (h *handler) registerDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftAnswer
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, res, err := h.c.RegisterDraft(r.PathValue("id"), req.Revision)
	write(w, RegisterResponse{Draft: d, Register: res}, err)
}

func (h *handler) testDraft(w http.ResponseWriter, r *http.Request) {
	res, err := h.c.TestDraft(r.Context(), r.PathValue("id"))
	write(w, res, err)
}

// New clients use a separate route because older services ignore the body
// on /test and would execute writes even without explicit confirmation.
func (h *handler) testDraftWithOptions(w http.ResponseWriter, r *http.Request) {
	var opts core.DraftTestOptions
	if err := decodeInto(r, &opts); err != nil {
		write(w, nil, err)
		return
	}
	res, err := h.c.TestDraftWithOptions(r.Context(), r.PathValue("id"), opts)
	write(w, res, err)
}

func (h *handler) briefDraft(w http.ResponseWriter, r *http.Request) {
	b, err := h.c.Brief(r.PathValue("id"))
	write(w, b, err)
}

func (h *handler) submitDraft(w http.ResponseWriter, r *http.Request) {
	var req DraftSubmit
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	d, err := h.c.SubmitDraft(r.PathValue("id"), req.Revision, req.Workflow, req.Summary, req.Tools)
	h.writeDraft(w, r, d, err)
}

func (h *handler) writeDraft(w http.ResponseWriter, r *http.Request, d core.DraftView, err error) {
	if err == nil {
		h.c.AddDraftProviderReview(r.Context(), &d)
	}
	write(w, d, err)
}
