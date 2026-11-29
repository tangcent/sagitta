package dashboard

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/tangcent/sagitta/internal/core"
)

type actionFailure struct {
	Message string
	Back    string
}

func (b *browser) scheduleAction(update func(string) (core.TaskView, error), failure string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		task, err := update(id)
		if err != nil {
			actionError(w, err, failure, "/tasks/"+url.PathEscape(id))
			return
		}
		http.Redirect(w, r, "/tasks/"+url.PathEscape(task.Task.ID), http.StatusSeeOther)
	}
}

func (b *browser) runTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	run, err := b.core.RunNow(id)
	if err != nil {
		actionError(w, err, "Sagitta could not start this run.", "/tasks/"+url.PathEscape(id))
		return
	}
	http.Redirect(w, r, "/runs/"+url.PathEscape(run.ID), http.StatusSeeOther)
}

func (b *browser) cancelRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path := "/runs/" + url.PathEscape(id)
	if _, err := b.core.CancelRun(id); err != nil {
		actionError(w, err, "Sagitta could not request cancellation.", path)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func actionError(w http.ResponseWriter, err error, message, back string) {
	status := http.StatusInternalServerError
	var coreErr *core.Error
	if errors.As(err, &coreErr) {
		switch coreErr.Code {
		case core.CodeNotFound:
			pageError(w, err)
			return
		case core.CodeNotActive:
			status, message = http.StatusConflict, "This run is no longer active."
		case core.CodeConflict:
			status = http.StatusConflict
		}
	}
	render(w, status, "action-error", "Action unavailable", actionFailure{Message: message, Back: back})
}
