//go:build darwin || linux

package diskwriter

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// sameDeviceNode returns ErrIdentityChanged unless dev is an open descriptor
// of the device node at path: same file type and same device number.
func sameDeviceNode(dev Device, path string) error {
	f, ok := dev.(interface{ Fd() uintptr })
	if !ok {
		return fmt.Errorf("%w (the opened drive cannot be compared with %s)", ErrIdentityChanged, path)
	}
	var opened, named unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &opened); err != nil {
		return fmt.Errorf("%w (check the opened drive: %v)", ErrIdentityChanged, err)
	}
	if err := unix.Stat(path, &named); err != nil {
		return fmt.Errorf("%w (check %s: %v)", ErrIdentityChanged, path, err)
	}
	if opened.Mode&unix.S_IFMT != named.Mode&unix.S_IFMT || opened.Rdev != named.Rdev {
		return fmt.Errorf("%w (the opened device is not %s)", ErrIdentityChanged, path)
	}
	return nil
}
