//go:build darwin

package platform

import (
	"bytes"
	"fmt"
	"os/exec"
)

func resolveKeychain(ref, service string) (string, error) {
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("%w: credential reference %s: not found in the login keychain (add it with `security add-generic-password -s %s -a sagitta -w`)", ErrCredentials, ref, service)
	}
	return string(bytes.TrimSpace(out)), nil
}
