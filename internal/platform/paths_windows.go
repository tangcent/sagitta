//go:build windows

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const pathSeparator = ";"

// Windows children need the system root and profile folders to run at all.
// No model API key or GH_TOKEN is in this list.
var ChildEnvKeys = []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "SystemRoot", "COMSPEC", "USERNAME", "TEMP", "TMP"}

func ProgramDirs(home string) []string {
	var dirs []string
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		dirs = append(dirs, filepath.Join(local, "Programs"))
	}
	return append(dirs, filepath.Join(home, "AppData", "Local", "Programs"), filepath.Join(home, "bin"))
}

func defaultHome(home string) string {
	if appData := os.Getenv("APPDATA"); appData != "" {
		return filepath.Join(appData, "Sagitta")
	}
	return filepath.Join(home, "AppData", "Roaming", "Sagitta")
}

// OpenBrowser uses the shell's URL handler. rundll32 avoids cmd.exe quoting
// issues with URLs containing & or ?.
func OpenBrowser(url string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Run()
}

// Executable checks the extension on Windows, where mode bits do not say
// whether a file can be run.
func Executable(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".exe" || ext == ".cmd" || ext == ".bat" || ext == ".ps1"
}
