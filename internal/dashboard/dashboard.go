// Package dashboard serves Sagitta's optional local browser interface.
package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tangcent/sagitta/internal/core"
	"github.com/tangcent/sagitta/internal/service"
)

const (
	Address         = "127.0.0.1:47659"
	linkLifetime    = 2 * time.Minute
	sessionLifetime = 30 * 24 * time.Hour
	sessionCookie   = "sagitta_session"
)

type Dashboard struct {
	core    *core.Core
	marker  string
	address string

	mu      sync.Mutex
	browser *browser
}

func New(c *core.Core, home, address string) *Dashboard {
	return &Dashboard{core: c, marker: filepath.Join(home, "web.enabled"), address: address}
}

// Restore starts the browser listener if it was enabled on a previous start.
func (d *Dashboard) Restore() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := os.Stat(d.marker); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return d.start()
}

// Close closes the browser listener without changing the saved setting.
func (d *Dashboard) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.close()
}

func (d *Dashboard) close() {
	if d.browser != nil {
		_ = d.browser.server.Close()
		d.browser = nil
	}
}

func (d *Dashboard) start() error {
	if d.browser != nil {
		return nil
	}
	listener, err := net.Listen("tcp4", d.address)
	if err != nil {
		hint := ""
		if errors.Is(err, syscall.EADDRINUSE) {
			hint = portConflictHint(d.address)
		}
		return fmt.Errorf("start the web dashboard on %s: %w%s", d.address, err, hint)
	}
	b := newBrowser(d.core, listener.Addr().String())
	d.browser = b
	go b.server.Serve(listener)
	return nil
}

// portConflictHint names the process holding addr when it can be found, so a
// conflict is actionable instead of only reported.
func portConflictHint(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	check := fmt.Sprintf("; check the listener with \"lsof -nP -iTCP:%s -sTCP:LISTEN\"", port)
	if runtime.GOOS != "darwin" {
		return check
	}
	// The caller holds d.mu, so a slow lsof must only cost the hint.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-t").Output()
	if err != nil {
		return check
	}
	for _, pid := range strings.Fields(string(out)) {
		comm, err := exec.CommandContext(ctx, "ps", "-o", "comm=", "-p", pid).Output()
		if err != nil {
			continue
		}
		if filepath.Base(strings.TrimSpace(string(comm))) == "sagitta" {
			return fmt.Sprintf("; another Sagitta service (pid %s) holds this port, stop that process or turn its dashboard off%s", pid, check)
		}
	}
	return check
}

// LocalControl adds dashboard controls to the private Unix-socket handler.
func (d *Dashboard) LocalControl(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/web/enable", d.enable)
	mux.HandleFunc("POST /v1/web/open", d.open)
	mux.HandleFunc("POST /v1/web/disable", d.disable)
	mux.Handle("/", next)
	return mux
}

func (d *Dashboard) enable(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	wasRunning := d.browser != nil
	if err := d.start(); err != nil {
		controlError(w, http.StatusConflict, err)
		return
	}
	if err := os.WriteFile(d.marker, nil, 0o600); err != nil {
		if !wasRunning {
			d.close()
		}
		controlError(w, http.StatusInternalServerError, err)
		return
	}
	d.signInLink(w)
}

func (d *Dashboard) open(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.browser == nil {
		// The dashboard is enabled but did not start, such as when the port
		// was taken at boot. Retry so the real reason reaches the user.
		if _, err := os.Stat(d.marker); err != nil {
			controlError(w, http.StatusConflict, errors.New("web dashboard is offline; run sagitta install web"))
			return
		}
		if err := d.start(); err != nil {
			controlError(w, http.StatusConflict, err)
			return
		}
	}
	d.signInLink(w)
}

func (d *Dashboard) signInLink(w http.ResponseWriter) {
	link := d.browser.issueLink()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"url": link})
}

func (d *Dashboard) disable(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.Remove(d.marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		controlError(w, http.StatusInternalServerError, err)
		return
	}
	d.close()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"enabled": false})
}

func controlError(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(service.ErrorBody{Error: core.Error{Code: "web", Message: err.Error()}})
}

type browser struct {
	core   *core.Core
	host   string
	server *http.Server

	mu       sync.Mutex
	links    map[string]time.Time
	sessions map[string]time.Time
}

func newBrowser(c *core.Core, host string) *browser {
	b := &browser{core: c, host: host, links: map[string]time.Time{}, sessions: map[string]time.Time{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /signin", b.signIn)
	mux.HandleFunc("GET /style.css", stylesheet)
	mux.HandleFunc("GET /{$}", b.signedIn(b.tasks))
	mux.HandleFunc("GET /tasks/{id}", b.signedIn(b.task))
	mux.HandleFunc("GET /tasks/{id}/edit", b.signedIn(b.editTask))
	mux.HandleFunc("POST /tasks/{id}/edit", b.signedIn(b.createEditDraft))
	mux.HandleFunc("POST /tasks/{id}/plan", b.signedIn(b.planEdit))
	mux.HandleFunc("POST /tasks/{id}/pause", b.signedIn(b.scheduleAction(c.Pause, "Sagitta could not pause this schedule.")))
	mux.HandleFunc("POST /tasks/{id}/resume", b.signedIn(b.scheduleAction(c.Resume, "Sagitta could not resume this schedule.")))
	mux.HandleFunc("POST /tasks/{id}/run", b.signedIn(b.runTask))
	mux.HandleFunc("GET /runs", b.signedIn(b.runs))
	mux.HandleFunc("GET /runs/{id}", b.signedIn(b.run))
	mux.HandleFunc("POST /runs/{id}/cancel", b.signedIn(b.cancelRun))
	mux.HandleFunc("GET /drafts", b.signedIn(b.drafts))
	mux.HandleFunc("GET /drafts/new", b.signedIn(b.newDraft))
	mux.HandleFunc("POST /drafts", b.signedIn(b.createDraft))
	mux.HandleFunc("POST /drafts/plan", b.signedIn(b.planDraft))
	mux.HandleFunc("GET /drafts/{id}", b.signedIn(b.draft))
	mux.HandleFunc("POST /drafts/{id}/answer", b.signedIn(b.answerDraftForm))
	mux.HandleFunc("POST /drafts/{id}/retry-plan", b.signedIn(b.retryDraftPlanForm))
	mux.HandleFunc("POST /drafts/{id}/provider-routes", b.signedIn(b.draftProviderRoutes))
	mux.HandleFunc("POST /drafts/{id}/use-codex-runtime", b.signedIn(b.useCodexRuntimeForm))
	mux.HandleFunc("POST /drafts/{id}/steps", b.signedIn(b.editDraftSteps))
	mux.HandleFunc("POST /drafts/{id}/submit", b.signedIn(b.submitDraftForm))
	mux.HandleFunc("POST /drafts/{id}/test", b.signedIn(b.testDraftForm))
	mux.HandleFunc("POST /drafts/{id}/register", b.signedIn(b.registerDraftForm))
	mux.HandleFunc("GET /tools", b.signedIn(b.tools))
	mux.HandleFunc("POST /tools", b.signedIn(b.toolForm))
	mux.HandleFunc("GET /providers", b.signedIn(b.providers))
	mux.HandleFunc("POST /providers", b.signedIn(b.addProviderForm))
	mux.HandleFunc("POST /providers/routes", b.signedIn(b.saveProviderRoutesForm))
	mux.HandleFunc("POST /providers/roles", b.signedIn(b.saveProviderRolesForm))
	mux.HandleFunc("POST /providers/{name}/edit", b.signedIn(b.editProviderForm))
	mux.HandleFunc("POST /providers/{name}/remove", b.signedIn(b.removeProviderForm))
	b.server = &http.Server{
		Handler:           b.localOnly(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
	}
	return b
}

func (b *browser) localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Cache-Control", "no-store")
		// A no-referrer policy would send Origin: null on form submissions.
		// Keep it on the sign-in page, where the URL contains a one-time token.
		referrerPolicy := "same-origin"
		if r.URL.Path == "/signin" {
			referrerPolicy = "no-referrer"
		}
		w.Header().Set("Referrer-Policy", referrerPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origins := r.Header.Values("Origin")
		validOrigin := len(origins) == 1 && origins[0] == "http://"+b.host
		if r.Host != b.host || (!validOrigin && (r.Method == http.MethodPost || len(origins) != 0)) {
			http.Error(w, "Invalid dashboard address or origin.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (b *browser) issueLink() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for token, expires := range b.links {
		if !expires.After(now) {
			delete(b.links, token)
		}
	}
	token := rand.Text()
	b.links[token] = now.Add(linkLifetime)
	return "http://" + b.host + "/signin?token=" + token
}

func (b *browser) signIn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("token")
	b.mu.Lock()
	defer b.mu.Unlock()
	expires := b.links[token]
	delete(b.links, token)
	now := time.Now()
	if !expires.After(now) {
		render(w, http.StatusUnauthorized, "signin", "Sign in", "This sign-in link is expired or has already been used.")
		return
	}
	for session, expires := range b.sessions {
		if !expires.After(now) {
			delete(b.sessions, session)
		}
	}
	if old, err := r.Cookie(sessionCookie); err == nil {
		delete(b.sessions, old.Value)
	}
	session := rand.Text()
	b.sessions[session] = now.Add(sessionLifetime)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: session, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLifetime.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (b *browser) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err == nil {
			b.mu.Lock()
			expires := b.sessions[cookie.Value]
			b.mu.Unlock()
			if expires.After(time.Now()) {
				next(w, r)
				return
			}
		}
		render(w, http.StatusUnauthorized, "signin", "Sign in", "Open a one-time sign-in link to view your tasks and runs.")
	}
}
