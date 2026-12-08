package diskwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

var linuxDiskPath = regexp.MustCompile(`^/dev/[a-z][a-z0-9]*$`)

type linuxPlatform struct{}

func nativePlatform() platform { return linuxPlatform{} }

func (linuxPlatform) List(ctx context.Context) ([]Disk, error) { return List(ctx) }

func (linuxPlatform) Protection(extra []string) Protection { return DefaultProtection(extra...) }

// Unmount detaches every filesystem on the disk, deepest first.
func (linuxPlatform) Unmount(_ context.Context, d Disk) (func(), error) {
	mounts := slices.Clone(d.Mounts)
	slices.SortFunc(mounts, func(a, b string) int { return len(b) - len(a) })
	for _, m := range mounts {
		if err := unix.Unmount(m, 0); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
			return nil, fmt.Errorf("could not unmount %s; close any windows or apps using the drive and try again (%w)", m, err)
		}
	}
	return func() {}, nil
}

// Open uses O_EXCL, which the kernel refuses while any partition is mounted.
func (linuxPlatform) Open(_ context.Context, d Disk) (Device, int64, error) {
	if !linuxDiskPath.MatchString(d.Path) {
		return nil, 0, fmt.Errorf("unexpected device path %q", d.Path)
	}
	f, err := os.OpenFile(d.Path, os.O_RDWR|unix.O_EXCL|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	var size uint64
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.BLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno != 0 {
		f.Close()
		return nil, 0, fmt.Errorf("read the drive size: %w", errno)
	}
	return f, int64(size), nil
}

func (linuxPlatform) SameDevice(dev Device, d Disk) error { return sameDeviceNode(dev, d.Path) }

// DropCache flushes and drops the block device's page cache so the readback
// comes from the drive, not from memory.
func (linuxPlatform) DropCache(dev Device) error {
	f, ok := dev.(*os.File)
	if !ok {
		return nil
	}
	fd := int(f.Fd())
	if err := unix.IoctlSetInt(fd, unix.BLKFLSBUF, 0); err != nil {
		return err
	}
	return unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
}

func (linuxPlatform) Reread(dev Device) {
	if f, ok := dev.(*os.File); ok {
		unix.IoctlSetInt(int(f.Fd()), unix.BLKRRPART, 0)
	}
}
