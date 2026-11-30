//go:build linux

package platform

import (
	"bytes"
	"fmt"
	"os/exec"
)

// resolveKeychain reads a generic password from libsecret through
// secret-tool, the standard CLI shipped with libsecret-tools. The service
// name maps to the "service" attribute so the same reference works as on
// macOS. secret-tool never echoes the value on error.
func resolveKeychain(ref, service string) (string, error) {
	out, err := exec.Command("secret-tool", "lookup", "service", service, "account", "sagitta").Output()
	if err != nil {
		return "", fmt.Errorf("%w: credential reference %s: not found in the secret service (add it with `secret-tool store --label='Sagitta %s' service %s account sagitta`)", ErrCredentials, ref, service, service)
	}
	return string(bytes.TrimSpace(out)), nil
}
