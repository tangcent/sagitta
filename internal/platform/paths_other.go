//go:build !darwin && !linux && !windows

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
)

const pathSeparator = ":"

var ChildEnvKeys = []string{"HOME", "USER", "LOGNAME", "LANG", "TMPDIR"}

func ProgramDirs(home string) []string {
	return []string{"/usr/local/bin",
		filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin")}
}

func defaultHome(home string) string {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "sagitta")
	}
	return filepath.Join(home, ".local", "share", "sagitta")
}

func OpenBrowser(url string) error {
	return exec.Command("xdg-open", url).Run()
}

func Executable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}
