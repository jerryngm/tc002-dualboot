package diskwriter

import (
	"fmt"
	"strings"
)

func errUnexpectedPath(p string) error { return fmt.Errorf("unexpected device %q", p) }

// driveRoot returns "E:\" for "E", "E:" or "E:\" (surrounding space and
// NUL ignored), or "" for anything else.
func driveRoot(s string) string {
	s = strings.ToUpper(strings.Trim(s, " \t\r\n\x00"))
	s = strings.TrimSuffix(strings.TrimSuffix(s, `\`), ":")
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' {
		return s + `:\`
	}
	return ""
}
