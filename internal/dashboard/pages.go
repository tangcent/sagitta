package dashboard

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/store"
	"github.com/tangcent/sagitta/internal/tools"
)

const historyLimit = 50

type taskPage struct {
	core.TaskView
	Runs []store.Run
}

type toolsPage struct {
	Tools      []core.ToolView
	Definition string
	Review     *tools.Review
	Existing   bool
	Result     *toolPublishResult
	Error      string
}

type toolPublishResult struct {
	Ref     string
	Created bool
}

type providerPage struct {
	Settings core.ProviderSettings
	Add      providerForm
	Edit     map[string]providerForm
	Routes   providerRoutesForm
	Roles    providerRolesForm
	Notice   string
	Error    string
}

type providerForm struct {
	Name             string
	PathName         string
	Type             string
	Model            string
	Effort           string
	APIKeyRef        string
	BaseURL          string
	CLIPath          string
	Planner          bool
	Runtime          bool
	InlineCredential bool
	ClearToken       bool
}

type providerRoutesForm struct {
	Planner []routeTargetForm
	Runtime []routeTargetForm
}

type routeTargetForm struct {
	Provider string
	Model    string
}

type providerRolesForm struct {
	Planner string
	Runtime string
}

type page struct {
	Name  string
	Title string
	Data  any
}

//go:embed pages.html
var pageHTML string

//go:embed style.css
var css string

var pages = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"clock": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.Local().Format("Jan 2, 2006 · 15:04 MST")
	},
	"optionalTime": func(t *time.Time) time.Time {
		if t == nil {
			return time.Time{}
		}
		return *t
	},
	"label": func(value string) string {
		return strings.ReplaceAll(value, "_", " ")
	},
	"json": func(value any) (string, error) {
		data, err := json.MarshalIndent(value, "", "  ")
		return string(data), err
	},
}).Parse(pageHTML))

func render(w http.ResponseWriter, status int, name, title string, data any) {
	var body bytes.Buffer
	if err := pages.ExecuteTemplate(&body, "layout", page{Name: name, Title: title, Data: data}); err != nil {
		http.Error(w, "Unable to render the dashboard.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

func stylesheet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(css))
}

func (b *browser) tasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := b.core.List(false)
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "tasks", "Tasks", tasks)
}

func (b *browser) task(w http.ResponseWriter, r *http.Request) {
	task, err := b.core.Get(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	runs, err := b.core.ListRuns(task.Task.ID, historyLimit)
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "task", task.Task.Name, taskPage{TaskView: task, Runs: runs})
}

func (b *browser) runs(w http.ResponseWriter, r *http.Request) {
	runs, err := b.core.ListRuns("", historyLimit)
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "runs", "Run history", runs)
}

func (b *browser) run(w http.ResponseWriter, r *http.Request) {
	run, err := b.core.GetRun(r.PathValue("id"))
	if err != nil {
		pageError(w, err)
		return
	}
	render(w, http.StatusOK, "run", "Run details", run)
}

func pageError(w http.ResponseWriter, err error) {
	var coreErr *core.Error
	if errors.As(err, &coreErr) && coreErr.Code == core.CodeNotFound {
		render(w, http.StatusNotFound, "error", "Page unavailable", "That task or run could not be found.")
		return
	}
	render(w, http.StatusInternalServerError, "error", "Page unavailable", "Sagitta could not load this page.")
}
