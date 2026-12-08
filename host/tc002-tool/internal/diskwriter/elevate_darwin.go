package diskwriter

import (
	"os"
	"os/exec"
)

// MacElevationEnv selects the macOS fallback: set it to "osascript" when the
// hardware spike shows that authopen cannot hand out the device on the
// current macOS. The helper then runs as root after the administrator prompt.
const MacElevationEnv = "TC002_MACOS_ELEVATION"

// launchHelper starts the helper unprivileged by default: it asks
// /usr/libexec/authopen for the device, which shows the system password
// dialog and passes back only a file descriptor, so no process runs as root.
func launchHelper(exe string, args []string) (*helperProcess, error) {
	full := append([]string{exe, HelperCommand}, args...)
	if os.Getenv(MacElevationEnv) == "osascript" {
		script := "do shell script " + appleScriptString(shellJoin(full)) + " with administrator privileges"
		return startProcess(exec.Command("/usr/bin/osascript", "-e", script))
	}
	return startProcess(exec.Command(exe, full[1:]...))
}
