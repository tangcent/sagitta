package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tangcent/sagitta/internal/coderun"
	"github.com/tangcent/sagitta/internal/connect"
	"github.com/tangcent/sagitta/internal/model"
)

const settingConnections = "connections"

// checkTimeout bounds one sign-in check.
const checkTimeout = 15 * time.Second

// ConnectionConfig is the user's sign-in for one integration. KeyRef says
// where the credential lives; the credential itself is never stored.
type ConnectionConfig struct {
	Name   string `json:"name"`
	KeyRef string `json:"key_ref"`
	// Host overrides the integration's API host, such as a GitHub
	// Enterprise server.
	Host string `json:"host,omitempty"`
}

// Connection statuses.
const (
	ConnSignedIn    = "signed_in"
	ConnNotSetUp    = "not_set_up"
	ConnRejected    = "rejected"
	ConnUnavailable = "unavailable"
)

// ConnectionView is one catalog integration with the user's connection.
type ConnectionView struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Host     string `json:"host"`
	KeyRef   string `json:"key_ref,omitempty"`
	SetupURL string `json:"setup_url"`
	Help     string `json:"help"`
	// Status is set by a check: signed_in, not_set_up, rejected (the
	// integration refused the credential) or unavailable (the credential
	// or the integration could not be reached).
	Status string `json:"status,omitempty"`
	Reason string `json:"reason,omitempty"`
}

var connHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

func (c *Core) connectionConfigs() ([]ConnectionConfig, error) {
	var cs []ConnectionConfig
	if _, err := c.cfg.Store.GetSetting(settingConnections, &cs); err != nil {
		return nil, err
	}
	return cs, nil
}

func viewConnection(in connect.Integration, cc *ConnectionConfig) ConnectionView {
	v := ConnectionView{Name: in.Name, Title: in.Title, Host: in.DefaultHost, SetupURL: in.SetupURL, Help: in.Help}
	if cc != nil {
		v.KeyRef = cc.KeyRef
		if cc.Host != "" {
			v.Host = cc.Host
		}
	}
	return v
}

// Connections lists every catalog integration with the user's connection,
// without checking them.
func (c *Core) Connections() ([]ConnectionView, error) {
	cs, err := c.connectionConfigs()
	if err != nil {
		return nil, err
	}
	var out []ConnectionView
	for _, in := range connect.List() {
		var cc *ConnectionConfig
		for i := range cs {
			if cs[i].Name == in.Name {
				cc = &cs[i]
			}
		}
		out = append(out, viewConnection(in, cc))
	}
	return out, nil
}

func (c *Core) connection(name string) (connect.Integration, *ConnectionConfig, error) {
	in, ok := connect.Lookup(name)
	if !ok {
		return in, nil, &Error{Code: CodeInvalid, Message: connect.CheckName(name).Error()}
	}
	cs, err := c.connectionConfigs()
	if err != nil {
		return in, nil, err
	}
	for i := range cs {
		if cs[i].Name == name {
			return in, &cs[i], nil
		}
	}
	return in, nil, nil
}

// SetConnection adds or replaces the user's connection to an integration,
// then checks it. The connection is saved even if the check fails, so the
// user can fix the credential and check again.
func (c *Core) SetConnection(ctx context.Context, cc ConnectionConfig) (ConnectionView, error) {
	if err := connect.CheckName(cc.Name); err != nil {
		return ConnectionView{}, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	if _, _, err := splitRef(cc.KeyRef); err != nil {
		return ConnectionView{}, &Error{Code: CodeInvalid, Message: err.Error()}
	}
	if cc.Host != "" && !connHostPattern.MatchString(cc.Host) {
		return ConnectionView{}, errf(CodeInvalid, "host %q must be a lowercase host name or host:port, without scheme", cc.Host)
	}
	cs, err := c.connectionConfigs()
	if err != nil {
		return ConnectionView{}, err
	}
	out := []ConnectionConfig{cc}
	for _, x := range cs {
		if x.Name != cc.Name {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	if err := c.cfg.Store.PutSetting(settingConnections, out, c.now()); err != nil {
		return ConnectionView{}, err
	}
	c.cfg.Logf("connection %s set (credential %s)", cc.Name, cc.KeyRef)
	return c.CheckConnection(ctx, cc.Name)
}

// RemoveConnection signs out of an integration. Later runs that use it
// fail before their code starts.
func (c *Core) RemoveConnection(name string) error {
	in, cc, err := c.connection(name)
	if err != nil {
		return err
	}
	if cc == nil {
		return errf(CodeNotFound, "no %s connection is set up", in.Title)
	}
	cs, err := c.connectionConfigs()
	if err != nil {
		return err
	}
	var out []ConnectionConfig
	for _, x := range cs {
		if x.Name != name {
			out = append(out, x)
		}
	}
	c.cfg.Logf("connection %s removed", name)
	return c.cfg.Store.PutSetting(settingConnections, out, c.now())
}

// CheckConnection verifies the credential with the integration.
func (c *Core) CheckConnection(ctx context.Context, name string) (ConnectionView, error) {
	in, cc, err := c.connection(name)
	if err != nil {
		return ConnectionView{}, err
	}
	v := viewConnection(in, cc)
	if cc == nil {
		v.Status, v.Reason = ConnNotSetUp, fmt.Sprintf("no %s connection is set up", in.Title)
		return v, nil
	}
	cred, err := resolveCredential(in, *cc)
	if err != nil {
		v.Status, v.Reason = ConnUnavailable, err.Error()
		return v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+v.Host+in.CheckPath, nil)
	if err != nil {
		v.Status, v.Reason = ConnUnavailable, err.Error()
		return v, nil
	}
	req.Header.Set(cred.Header, cred.Value)
	client := c.cfg.Code.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: checkTimeout}
	}
	// Never follow a redirect with the credential.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		v.Status, v.Reason = ConnUnavailable, fmt.Sprintf("could not reach %s: %v", v.Host, err)
		return v, nil
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		v.Status = ConnSignedIn
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		v.Status, v.Reason = ConnRejected, fmt.Sprintf("%s refused the credential (HTTP %d); create a new one", in.Title, resp.StatusCode)
	default:
		v.Status, v.Reason = ConnUnavailable, fmt.Sprintf("%s returned HTTP %d to the sign-in check", in.Title, resp.StatusCode)
	}
	return v, nil
}

func resolveCredential(in connect.Integration, cc ConnectionConfig) (connect.Credential, error) {
	secret, err := model.ResolveSecret(cc.KeyRef)
	if err != nil {
		return connect.Credential{}, err
	}
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return connect.Credential{}, fmt.Errorf("credential %s is empty", cc.KeyRef)
	}
	host := in.DefaultHost
	if cc.Host != "" {
		host = cc.Host
	}
	return connect.Credential{Name: in.Name, Host: host, Header: in.Header, Value: in.Prefix + secret}, nil
}

// codeConfig is the code runtime configuration with this core's
// connections available to code steps.
func (c *Core) codeConfig() coderun.Config {
	cfg := c.cfg.Code
	cfg.Credentials = c.credential
	cfg.SkillFile = c.skillFile
	return cfg
}

// credential resolves a connection for a running code step.
func (c *Core) credential(_ context.Context, name string) (connect.Credential, error) {
	in, cc, err := c.connection(name)
	if err != nil {
		return connect.Credential{}, err
	}
	if cc == nil {
		return connect.Credential{}, fmt.Errorf("you are not signed in to %s; set it up with `sagitta connection set %s --key-ref keychain:<service>`", in.Title, name)
	}
	return resolveCredential(in, *cc)
}

// ConnectionNeed is a connection a draft needs before it can be
// registered.
type ConnectionNeed struct {
	ConnectionView
	// Setup is how to store a credential and connect it.
	Setup []string `json:"setup"`
}

// connectionNeeds checks each named connection and returns those that are
// not signed in.
func (c *Core) connectionNeeds(ctx context.Context, names []string) ([]ConnectionNeed, error) {
	var out []ConnectionNeed
	for _, n := range names {
		v, err := c.CheckConnection(ctx, n)
		if err != nil {
			return nil, err
		}
		if v.Status == ConnSignedIn {
			continue
		}
		svc := "sagitta-" + n
		out = append(out, ConnectionNeed{ConnectionView: v, Setup: []string{
			fmt.Sprintf("security add-generic-password -s %s -a sagitta -w", svc),
			fmt.Sprintf("sagitta connection set %s --key-ref keychain:%s", n, svc),
		}})
	}
	return out, nil
}

func signInAction(id string, rev int, needs []ConnectionNeed) NextAction {
	var parts []string
	for _, n := range needs {
		parts = append(parts, fmt.Sprintf("%s (%s)", n.Title, n.Reason))
	}
	a := NextAction{Type: "sign_in",
		Message: "Sign in before registering: " + strings.Join(parts, "; ") + ". Follow each one's setup commands (a connection's credential is created at its link), then recheck the draft.",
		URL:     needs[0].SetupURL, Connections: needs,
		Call: fmt.Sprintf("sagitta draft recheck %s --revision %d", id, rev)}
	return a
}
