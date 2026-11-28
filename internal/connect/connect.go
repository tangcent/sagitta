// Package connect describes the integrations Sagitta can sign in to and
// how their credentials are attached to requests. A connection is the
// user's sign-in for one integration. It stores where the credential lives
// (env:NAME or keychain:SERVICE), never the credential itself.
//
// Generated code never sees a credential: a code step declares the
// connections it uses, and the service adds the credential to the step's
// requests to that integration's hosts.
package connect

import (
	"fmt"
	"regexp"
	"sort"
)

// Integration is one entry in the curated catalog.
type Integration struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// DefaultHost is the API host the credential is sent to. A connection
	// can name another host, such as a GitHub Enterprise server.
	DefaultHost string `json:"default_host"`
	// Header and Prefix build the request header: Header: Prefix+secret.
	Header string `json:"header"`
	Prefix string `json:"prefix"`
	// CheckPath is fetched with GET on the host to verify the credential;
	// 2xx means signed in.
	CheckPath string `json:"check_path"`
	// SetupURL is where the user creates the credential.
	SetupURL string `json:"setup_url"`
	// Help tells the user what to create there.
	Help string `json:"help"`
}

var catalog = map[string]Integration{
	"github": {
		Name: "github", Title: "GitHub", DefaultHost: "api.github.com",
		Header: "Authorization", Prefix: "Bearer ", CheckPath: "/user",
		SetupURL: "https://github.com/settings/personal-access-tokens/new",
		Help:     "Create a fine-grained personal access token for the repositories the task uses, with the permissions its steps need (for example Pull requests and Checks: read, Contents: write to merge).",
	},
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Lookup returns a catalog integration.
func Lookup(name string) (Integration, bool) {
	i, ok := catalog[name]
	return i, ok
}

// List returns the catalog sorted by name.
func List() []Integration {
	out := make([]Integration, 0, len(catalog))
	for _, i := range catalog {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// CheckName reports whether name is a catalog integration.
func CheckName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("connection %q must be a lowercase name", name)
	}
	if _, ok := catalog[name]; !ok {
		names := ""
		for i, in := range List() {
			if i > 0 {
				names += ", "
			}
			names += in.Name
		}
		return fmt.Errorf("connection %q is not a known integration (known: %s)", name, names)
	}
	return nil
}

// Credential is a resolved connection, ready to attach to requests. It is
// held only in the service process for the length of one step.
type Credential struct {
	Name   string
	Host   string // host or host:port the credential is sent to
	Header string
	Value  string
}
