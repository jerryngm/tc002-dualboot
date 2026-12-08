package diskwriter

import (
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideWindow keeps console tools such as PowerShell from flashing a window:
// the desktop app is linked as a GUI program.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// powershellExe is Windows PowerShell in the system directory the OS reports.
// The helper runs as administrator, so it never looks powershell.exe up on
// PATH or through an environment variable the user controls.
func powershellExe() string {
	dir, err := windows.GetSystemDirectory()
	if err != nil || dir == "" {
		dir = `C:\Windows\System32`
	}
	return filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe")
}

// powershell runs a script without profiles or prompts.
func powershell(script string) []string {
	return []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script}
}
