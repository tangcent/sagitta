package dashboard

import (
	"context"
	"net/http"
	"time"

	"github.com/tangcent/sagitta/internal/core"
)

func (b *browser) draftProviderRoutes(w http.ResponseWriter, r *http.Request) {
	values, err := formValues(w, r)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	revision, err := formRevision(values)
	if err != nil {
		b.revisionFailure(w, r, http.StatusBadRequest, err)
		return
	}
	id := r.PathValue("id")
	d, err := b.core.GetDraft(id)
	if err != nil {
		pageError(w, err)
		return
	}
	if d.Revision != revision {
		b.renderDraftError(w, r, d, draftFormFrom(d), &core.Error{
			Code: core.CodeStale, Message: "The draft changed since that revision. Review the current draft.",
		})
		return
	}
	if !d.NextAction.PlannerSetup {
		b.renderFormError(w, r, d, draftFormFrom(d), &core.Error{
			Code: core.CodeInvalid, Message: "This draft is no longer waiting for planner setup.",
		})
		return
	}

	allowSlowWrite(w)
	form := draftFormFrom(d)
	switch values.Get("action") {
	case "discover":
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		inventory, discoveryErr := b.core.DiscoverProviderModels(ctx)
		form.ProviderInventory, err = &inventory, discoveryErr
	case "preview":
		preview, token, previewErr := b.core.PreviewDraftProviderRoutes(r.Context(), id, revision)
		form.ProviderInventory, err = &preview.Inventory, previewErr
		if err == nil {
			form.ProviderPreview, form.ProviderPreviewID = &preview, token
		}
	case "apply":
		_, err = b.core.ApplyDraftProviderRoutes(r.Context(), id, revision, values.Get("preview"))
		if err == nil {
			http.Redirect(w, r, draftPath(id), http.StatusSeeOther)
			return
		}
		d, getErr := b.core.GetDraft(id)
		if getErr != nil {
			pageError(w, getErr)
			return
		}
		b.renderDraftError(w, r, d, draftFormFrom(d), err)
		return
	default:
		err = &core.Error{Code: core.CodeInvalid, Message: "Choose an account setup action."}
	}
	if err != nil {
		b.renderDraftError(w, r, d, form, err)
		return
	}
	b.renderDraft(w, r, http.StatusOK, d, form, nil)
}
