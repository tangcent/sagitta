// Package platform holds the small operating-system differences between the
// macOS, Linux and Windows builds. It keeps the CLI, service and helpers on
// one code path while each OS supplies its own data directory, browser
// opener and credential store.
package platform

import (
	"errors"
	"fmt"
	"os"
)

// ErrCredentials identifies a missing credential. It is shared with the
// model package so callers can keep checking errors.Is(err, model.ErrCredentials).
var ErrCredentials = errors.New("model credentials need attention")

// Credential kinds are the two reference schemes accepted in configs. The
// keychain scheme keeps its name on every OS: it means the user's local
// credential store, which is the login keychain on macOS, the Credential
// Manager on Windows and libsecret on Linux.
const (
	EnvKind      = "env"
	KeychainKind = "keychain"
)

// SplitRef splits a credential reference into its kind and argument.
func SplitRef(ref string) (string, string, error) {
	for _, k := range []string{EnvKind + ":", KeychainKind + ":"} {
		if len(ref) > len(k) && ref[:len(k)] == k {
			return k[:len(k)-1], ref[len(k):], nil
		}
	}
	return "", "", fmt.Errorf("credential reference %q must be env:NAME or keychain:SERVICE", ref)
}

// ResolveSecret reads a secret reference. Error messages name the reference,
// never the value. The keychain backend is supplied by the platform file.
func ResolveSecret(ref string) (string, error) {
	kind, arg, err := SplitRef(ref)
	if err != nil {
		return "", err
	}
	switch kind {
	case EnvKind:
		v := os.Getenv(arg)
		if v == "" {
			return "", fmt.Errorf("%w: credential reference %s: environment variable is not set for the service", ErrCredentials, ref)
		}
		return v, nil
	case KeychainKind:
		return resolveKeychain(ref, arg)
	}
	return "", fmt.Errorf("credential reference %q: unknown kind %q", ref, kind)
}
