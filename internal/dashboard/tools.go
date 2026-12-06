package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/tools"
)

func (b *browser) tools(w http.ResponseWriter, _ *http.Request) {
	all, err := b.core.ListTools()
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "tools", "Tools", toolsPage{Tools: latestToolViews(all)})
}

func (b *browser) toolForm(w http.ResponseWriter, r *http.Request) {
	// Load the catalog first so a rejected submission still shows what is
	// already published instead of the empty state.
	all, err := b.core.ListTools()
	if err != nil {
		pageError(w, err)
		return
	}
	page := toolsPage{Tools: latestToolViews(all)}
	values, err := formValues(w, r)
	if err != nil {
		page.Error = err.Error()
		render(w, http.StatusBadRequest, "tools", "Tools", page)
		return
	}
	page.Definition = values.Get("definition")
	action := values.Get("action")
	if action != "review" && action != "publish" {
		page.Error = "Choose Review or Publish."
		render(w, http.StatusBadRequest, "tools", "Tools", page)
		return
	}
	def, err := decodeToolDefinition(page.Definition)
	if err != nil {
		page.Error = err.Error()
		render(w, http.StatusBadRequest, "tools", "Tools", page)
		return
	}
	switch action {
	case "review":
		review, existing, err := b.core.ReviewTool(def)
		if err != nil {
			page.Error = err.Error()
			render(w, draftStatus(err), "tools", "Tools", page)
			return
		}
		page.Review, page.Existing = &review, existing
	case "publish":
		tool, created, err := b.core.CreateTool(def, "cli")
		if err != nil {
			page.Error = err.Error()
			render(w, draftStatus(err), "tools", "Tools", page)
			return
		}
		page.Result = &toolPublishResult{Ref: fmt.Sprintf("%s@%d", tool.Name, tool.Version), Created: created}
	}
	all, err = b.core.ListTools()
	if err != nil {
		pageError(w, err)
		return
	}
	page.Tools = latestToolViews(all)
	render(w, http.StatusOK, "tools", "Tools", page)
}

func decodeToolDefinition(text string) (tools.Def, error) {
	var def tools.Def
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&def); err != nil {
		return tools.Def{}, fmt.Errorf("tool JSON is invalid: %w", err)
	}
	return def, nil
}

func latestToolViews(all []core.ToolView) []core.ToolView {
	views := make([]core.ToolView, 0, len(all))
	for _, tool := range all {
		if tool.Latest {
			views = append(views, tool)
		}
	}
	return views
}
