package diskwriter

import (
	"errors"
	"os/exec"
)

// launchHelper relaunches the helper through pkexec. pkexec clears the
// environment, so everything travels in argv. Without pkexec, or without a
// polkit agent (pkexec exits 127), the GUI shows the equivalent sudo command
// and keeps waiting for the helper to connect.
func launchHelper(exe string, args []string) (*helperProcess, error) {
	full := append([]string{exe, HelperCommand}, args...)
	manual := "sudo " + shellJoin(full)
	pkexec, err := exec.LookPath("pkexec")
	if err != nil {
		return &helperProcess{manual: manual}, nil
	}
	p, err := startProcess(exec.Command(pkexec, full...))
	if err != nil {
		return nil, err
	}
	p.manual = manual
	p.fallback = func(err error) bool {
		var exit *exec.ExitError
		return errors.As(err, &exit) && exit.ExitCode() == 127
	}
	return p, nil
}
