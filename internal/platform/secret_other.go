//go:build !darwin && !linux && !windows

package platform

import "fmt"

func resolveKeychain(ref, _ string) (string, error) {
	return "", fmt.Errorf("%w: credential reference %s: keychain is only supported on macOS (security), Linux (secret-tool) and Windows (Credential Manager); use env:NAME on this platform", ErrCredentials, ref)
}
