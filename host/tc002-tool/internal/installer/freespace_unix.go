//go:build !windows

package installer

import "golang.org/x/sys/unix"

// availableUSBBytes returns the bytes available to an unprivileged writer.
func availableUSBBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
