package diskwriter

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// launchHelper relaunches the helper with the "runas" verb, which shows the
// UAC prompt. ShellExecute gives no process handle, so the GUI relies on the
// helper connecting back within the timeout.
func launchHelper(exe string, args []string) (*helperProcess, error) {
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return nil, err
	}
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	params, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{HelperCommand}, args...)))
	if err != nil {
		return nil, err
	}
	err = windows.ShellExecute(0, verb, file, params, nil, windows.SW_HIDE)
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return nil, errors.New("you declined the administrator prompt; nothing was written")
	}
	if err != nil {
		return nil, fmt.Errorf("start the writer helper: %w", err)
	}
	return &helperProcess{}, nil
}
