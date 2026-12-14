package service

import (
	"context"
	"net/http"
	"time"

	"github.com/tangcent/sagitta/internal/core"
)

func (h *handler) listModelProfiles(w http.ResponseWriter, _ *http.Request) {
	profiles, err := h.c.ModelProfiles()
	write(w, profiles, err)
}

func (h *handler) setModelProfile(w http.ResponseWriter, r *http.Request) {
	var profile core.ModelProfile
	if err := decodeInto(r, &profile); err != nil {
		write(w, nil, err)
		return
	}
	profiles, err := h.c.SetModelProfile(profile)
	write(w, profiles, err)
}

func (h *handler) removeModelProfile(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	profiles, err := h.c.RemoveModelProfile(query.Get("type"), query.Get("model"))
	write(w, profiles, err)
}

func (h *handler) modelProfileReport(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	report, err := h.c.CheckModelProfiles(ctx)
	write(w, report, err)
}

// ProfileRefreshRequest limits a lookup and says whether to save it.
type ProfileRefreshRequest struct {
	Type  string `json:"type,omitempty"`
	Model string `json:"model,omitempty"`
	Apply bool   `json:"apply,omitempty"`
}

func (h *handler) refreshModelProfiles(w http.ResponseWriter, r *http.Request) {
	var req ProfileRefreshRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	result, err := h.c.RefreshModelProfiles(ctx, core.ProfileRefreshOptions{ProviderType: req.Type, Model: req.Model, Apply: req.Apply})
	write(w, result, err)
}
