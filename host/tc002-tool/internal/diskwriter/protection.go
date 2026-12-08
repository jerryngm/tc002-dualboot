package diskwriter

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
)

// Mount points owned by the operating system, beyond what the OS reports as
// boot or system disks. "/" only matches itself; the others match anything
// mounted at or below them.
var (
	darwinSystemMounts = []string{"/", "/System", "/private/var/vm"}
	linuxSystemMounts  = []string{"/", "/boot", "/usr", "/var", "/home", "/etc", "/opt", "/srv", "[SWAP]"}
)

// DefaultProtection guards the running system, the user's home folder, this
// app and any extra paths. The elevated helper also guards the home folder of
// the user who started it, because its own home is root's.
func DefaultProtection(extra ...string) Protection {
	p := Protection{Windows: runtime.GOOS == "windows", SystemMounts: systemMounts()}
	if home, err := os.UserHomeDir(); err == nil {
		p.Guards = append(p.Guards, Guard{home, "your home folder"})
	}
	if home := invokingUserHome(); home != "" {
		p.Guards = append(p.Guards, Guard{home, "your home folder"})
	}
	if exe, err := os.Executable(); err == nil {
		p.Guards = append(p.Guards, Guard{exe, "this app"})
		if real, err := filepath.EvalSymlinks(exe); err == nil && real != exe {
			p.Guards = append(p.Guards, Guard{real, "this app"})
		}
	}
	for _, path := range extra {
		if path != "" {
			p.Guards = append(p.Guards, Guard{path, "a folder this app protects"})
		}
	}
	return p
}

func invokingUserHome() string {
	for _, env := range []string{"PKEXEC_UID", "SUDO_UID"} {
		if uid := os.Getenv(env); uid != "" {
			if u, err := user.LookupId(uid); err == nil {
				return u.HomeDir
			}
		}
	}
	return ""
}
