package platform

import (
	"os"
	"path/filepath"
	"runtime"
)

// DefaultHome returns the data directory when SAGITTA_HOME is unset. The
// OS-specific part is supplied by each platform file so all builds share
// the override logic.
func DefaultHome() string {
	if h := os.Getenv("SAGITTA_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return defaultHome(home)
}

// SocketFile is the CLI-to-service socket inside the data directory.
func SocketFile(home string) string {
	return filepath.Join(home, "sagitta.sock")
}

// PathSeparator separates the entries of the PATH variable.
func PathSeparator() string { return pathSeparator }

// ProgramNames are the file names to try for program in a folder. Windows
// needs an extension to run a file, so a bare name gets the usual ones.
func ProgramNames(program string) []string {
	if !IsWindows() || filepath.Ext(program) != "" {
		return []string{program}
	}
	return []string{program + ".exe", program + ".cmd", program + ".bat"}
}

// IsWindows reports the build target.
func IsWindows() bool { return runtime.GOOS == "windows" }
