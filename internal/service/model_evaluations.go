package service

import (
	"context"
	"net/http"
	"time"

	"github.com/tangcent/sagitta/internal/core"
)

// ModelEvaluationRequest asks for a fixture comparison of eligible models.
type ModelEvaluationRequest struct {
	Type     string                   `json:"type,omitempty"`
	Model    string                   `json:"model,omitempty"`
	Fixtures []core.EvaluationFixture `json:"fixtures"`
}

func (h *handler) evaluateModels(w http.ResponseWriter, r *http.Request) {
	var req ModelEvaluationRequest
	if err := decodeInto(r, &req); err != nil {
		write(w, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	report, err := h.c.EvaluateModels(ctx, core.ModelEvaluationOptions{
		ProviderType: req.Type,
		Model:        req.Model,
		Fixtures:     req.Fixtures,
	})
	write(w, report, err)
}
