//go:build darwin

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
)

const pathSeparator = ":"

// ChildEnvKeys are the environment variables a child process receives.
var ChildEnvKeys = []string{"HOME", "USER", "LOGNAME", "LANG", "TMPDIR"}

// ProgramDirs are the extra folders searched for CLI programs.
func ProgramDirs(home string) []string {
	return []string{"/opt/homebrew/bin", "/usr/local/bin",
		filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin")}
}

func defaultHome(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Sagitta")
}

// OpenBrowser opens a URL in the user's browser.
func OpenBrowser(url string) error {
	return exec.Command("open", url).Run()
}

// Executable reports whether path is a runnable regular file.
func Executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}
