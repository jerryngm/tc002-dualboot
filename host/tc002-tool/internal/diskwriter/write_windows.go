package diskwriter

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Device I/O control codes from winioctl.h.
const (
	fsctlLockVolume           = 0x00090018
	fsctlDismountVolume       = 0x00090020
	fsctlAllowExtendedDasdIO  = 0x00090083
	ioctlDiskGetLengthInfo    = 0x0007405C
	ioctlDiskUpdateProperties = 0x00070140
	ioctlStorageGetDeviceNum  = 0x002D1080
)

var (
	windowsDiskPath   = regexp.MustCompile(`^\\\\\.\\PhysicalDrive[0-9]+$`)
	windowsVolumePath = regexp.MustCompile(`^\\\\\?\\Volume\{[0-9A-Fa-f-]+\}\\?$`)
)

type windowsPlatform struct{}

func nativePlatform() platform { return windowsPlatform{} }

func (windowsPlatform) List(ctx context.Context) ([]Disk, error) { return List(ctx) }

func (windowsPlatform) Protection(extra []string) Protection { return DefaultProtection(extra...) }

// Unmount locks and dismounts every volume on the disk and keeps the locks
// until release, so Windows cannot remount them during the write.
func (windowsPlatform) Unmount(ctx context.Context, d Disk) (func(), error) {
	var handles []windows.Handle
	release := func() {
		for _, h := range handles {
			windows.CloseHandle(h)
		}
	}
	for _, v := range d.Volumes {
		if !windowsVolumePath.MatchString(v) {
			release()
			return nil, fmt.Errorf("unexpected volume path %q", v)
		}
		h, err := openHandle(strings.TrimSuffix(v, `\`), 0)
		if err != nil {
			release()
			return nil, fmt.Errorf("open volume %s: %w", v, err)
		}
		handles = append(handles, h)
		if err := lockVolume(ctx, h); err != nil {
			release()
			return nil, fmt.Errorf("the drive is in use; close any File Explorer windows or apps showing it and try again (%w)", err)
		}
		if err := ioctl(h, fsctlDismountVolume, nil, nil); err != nil {
			release()
			return nil, fmt.Errorf("dismount volume %s: %w", v, err)
		}
	}
	return release, nil
}

// lockVolume retries for two seconds: Explorer and antivirus tools often
// hold a volume briefly.
func lockVolume(ctx context.Context, h windows.Handle) error {
	var err error
	for i := 0; i < 20; i++ {
		if err = ioctl(h, fsctlLockVolume, nil, nil); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return err
}

// Open opens the physical drive unbuffered with write-through, so the
// readback comes from the drive. Buffers and offsets are sector aligned.
func (windowsPlatform) Open(_ context.Context, d Disk) (Device, int64, error) {
	if !windowsDiskPath.MatchString(d.Path) {
		return nil, 0, fmt.Errorf("unexpected device path %q", d.Path)
	}
	h, err := openHandle(d.Path, windows.FILE_FLAG_NO_BUFFERING|windows.FILE_FLAG_WRITE_THROUGH)
	if err != nil {
		return nil, 0, err
	}
	// Allows I/O up to the end of the disk regardless of the old layout.
	ioctl(h, fsctlAllowExtendedDasdIO, nil, nil)
	var length int64
	if err := ioctl(h, ioctlDiskGetLengthInfo, nil, (*byte)(unsafe.Pointer(&length)), 8); err != nil {
		windows.CloseHandle(h)
		return nil, 0, fmt.Errorf("read the drive size: %w", err)
	}
	return os.NewFile(uintptr(h), d.Path), length, nil
}

// SameDevice asks the opened handle for its disk number and compares it with
// the listed disk. Windows elevates before the helper starts, so no prompt
// sits between the last listing and the open; this guards against reuse of
// the PhysicalDrive number all the same.
func (windowsPlatform) SameDevice(dev Device, d Disk) error {
	f, ok := dev.(*os.File)
	if !ok {
		return fmt.Errorf("%w (the opened drive cannot be compared with %s)", ErrIdentityChanged, d.Path)
	}
	var number struct{ DeviceType, DeviceNumber, PartitionNumber uint32 }
	if err := ioctl(windows.Handle(f.Fd()), ioctlStorageGetDeviceNum, nil, (*byte)(unsafe.Pointer(&number)), uint32(unsafe.Sizeof(number))); err != nil {
		return fmt.Errorf("%w (read the opened disk number: %v)", ErrIdentityChanged, err)
	}
	if strconv.FormatUint(uint64(number.DeviceNumber), 10) != d.ID {
		return fmt.Errorf("%w (the opened device is disk %d, not disk %s)", ErrIdentityChanged, number.DeviceNumber, d.ID)
	}
	return nil
}

func (windowsPlatform) DropCache(Device) error { return nil }

func (windowsPlatform) Reread(dev Device) {
	if f, ok := dev.(*os.File); ok {
		ioctl(windows.Handle(f.Fd()), ioctlDiskUpdateProperties, nil, nil)
	}
}

func openHandle(path string, flags uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
}

// ioctl issues a DeviceIoControl without input. out may be nil.
func ioctl(h windows.Handle, code uint32, in *byte, out *byte, outSize ...uint32) error {
	var size, returned uint32
	if len(outSize) > 0 {
		size = outSize[0]
	}
	return windows.DeviceIoControl(h, code, in, 0, out, size, &returned, nil)
}
