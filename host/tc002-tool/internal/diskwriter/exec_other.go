//go:build !windows

package diskwriter

import "os/exec"

func hideWindow(*exec.Cmd) {}
