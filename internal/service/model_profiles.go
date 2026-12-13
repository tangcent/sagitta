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
