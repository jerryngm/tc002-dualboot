package installer

import (
	"os"
	"runtime"
	"strings"
)

// HostTimezone returns this computer's time zone as an IANA name (or the POSIX
// rule in TZ) when it can be determined, else "". It reads TZ, then the
// /etc/localtime symlink target. Windows zone names are not IANA names, so
// nothing is guessed there.
func HostTimezone() string {
	return hostTimezone(runtime.GOOS, os.Getenv, os.Readlink)
}

func hostTimezone(goos string, getenv func(string) string, readlink func(string) (string, error)) string {
	if goos == "windows" {
		return ""
	}
	if tz := zoneFromValue(getenv("TZ")); tz != "" {
		return tz
	}
	target, err := readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	return zoneFromValue(target)
}

// zoneFromValue accepts a TZ value (":Area/City", "Area/City", a POSIX rule)
// or a zoneinfo path and returns a name valid for the provisioning request.
func zoneFromValue(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), ":")
	if _, after, ok := strings.Cut(v, "zoneinfo/"); ok {
		v = strings.TrimPrefix(strings.TrimPrefix(after, "posix/"), "right/")
	} else if strings.HasPrefix(v, "/") {
		return ""
	}
	if v == "" || !ValidAtomicstackTimezone(v) {
		return ""
	}
	return v
}
