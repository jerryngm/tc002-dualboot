package diskwriter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ioctl requests from <sys/disk.h>.
const (
	dkiocGetBlockSize  = 0x40046418 // _IOR('d', 24, uint32_t)
	dkiocGetBlockCount = 0x40086419 // _IOR('d', 25, uint64_t)
	dkiocSyncCache     = 0x20006416 // DKIOCSYNCHRONIZECACHE, _IO('d', 22)
)

// rawDevice is an open /dev/rdiskN. os.File.Sync uses F_FULLFSYNC, which a
// raw disk rejects with ENOTTY, so Sync asks the drive to flush its cache
// instead.
type rawDevice struct{ *os.File }

func (d rawDevice) Sync() error {
	fd := int(d.Fd())
	return syncRawDisk(
		func() error { return unix.IoctlSetInt(fd, dkiocSyncCache, 0) },
		func() error { return unix.Fsync(fd) },
	)
}

var darwinDiskPath = regexp.MustCompile(`^/dev/disk[0-9]+$`)

type darwinPlatform struct{}

func nativePlatform() platform { return darwinPlatform{} }

func (darwinPlatform) List(ctx context.Context) ([]Disk, error) { return List(ctx) }

func (darwinPlatform) Protection(extra []string) Protection { return DefaultProtection(extra...) }

func (darwinPlatform) Unmount(ctx context.Context, d Disk) (func(), error) {
	if !darwinDiskPath.MatchString(d.Path) {
		return nil, fmt.Errorf("unexpected device path %q", d.Path)
	}
	if _, err := runCommand(ctx, "diskutil", "unmountDisk", d.Path); err != nil {
		return nil, fmt.Errorf("could not unmount the drive; close any windows or apps using it and try again (%w)", err)
	}
	return func() {}, nil
}

func (darwinPlatform) Open(ctx context.Context, d Disk) (Device, int64, error) {
	if !darwinDiskPath.MatchString(d.Path) {
		return nil, 0, fmt.Errorf("unexpected device path %q", d.Path)
	}
	raw := rawDiskPath(d.Path)
	var f *os.File
	var err error
	if os.Geteuid() == 0 {
		f, err = os.OpenFile(raw, os.O_RDWR, 0)
	} else {
		f, err = authopen(ctx, raw)
	}
	if err != nil {
		return nil, 0, err
	}
	fd := int(f.Fd())
	block, err := unix.IoctlGetInt(fd, dkiocGetBlockSize)
	if err == nil && (block <= 0 || block > alignment || alignment%block != 0) {
		err = fmt.Errorf("unsupported block size %d", block)
	}
	var count int
	if err == nil {
		count, err = unix.IoctlGetInt(fd, dkiocGetBlockCount)
	}
	if err != nil {
		f.Close()
		return nil, 0, fmt.Errorf("read the drive size: %w", err)
	}
	return rawDevice{f}, int64(block) * int64(count), nil
}

// rawDiskPath returns the character device (/dev/rdiskN) of /dev/diskN.
func rawDiskPath(path string) string { return "/dev/r" + strings.TrimPrefix(path, "/dev/") }

// SameDevice compares the descriptor authopen handed back with the raw node
// of the drive as it is listed now.
func (darwinPlatform) SameDevice(dev Device, d Disk) error {
	if !darwinDiskPath.MatchString(d.Path) {
		return fmt.Errorf("unexpected device path %q", d.Path)
	}
	return sameDeviceNode(dev, rawDiskPath(d.Path))
}

// The raw device (/dev/rdiskN) bypasses the buffer cache, so the readback
// comes from the drive.
func (darwinPlatform) DropCache(Device) error { return nil }

func (darwinPlatform) Reread(Device) {}

// authopen asks /usr/libexec/authopen to open path read-write. authopen shows
// the system authorization dialog and sends the descriptor back over a
// socket pair (SCM_RIGHTS), so this process never runs as root.
func authopen(ctx context.Context, path string) (*os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, fmt.Errorf("authopen: %w", err)
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	defer unix.Close(fds[0])
	child := os.NewFile(uintptr(fds[1]), "authopen-pipe")
	cmd := exec.CommandContext(ctx, "/usr/libexec/authopen", "-stdoutpipe", "-o", strconv.Itoa(unix.O_RDWR), path)
	cmd.Stdout = child
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Start()
	child.Close()
	if err != nil {
		return nil, fmt.Errorf("authopen: %w", err)
	}
	fd, recvErr := receiveFD(fds[0])
	waitErr := cmd.Wait()
	if recvErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if waitErr != nil {
			detail = strings.TrimSpace(waitErr.Error() + " " + detail)
		}
		return nil, fmt.Errorf("authopen did not grant access to %s (%v %s)", path, recvErr, detail)
	}
	return os.NewFile(uintptr(fd), path), nil
}

func receiveFD(sock int) (int, error) {
	buf := make([]byte, 64)
	oob := make([]byte, unix.CmsgSpace(4))
	for {
		n, oobn, _, _, err := unix.Recvmsg(sock, buf, oob, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return -1, err
		}
		if oobn > 0 {
			msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
			if err != nil {
				return -1, err
			}
			for i := range msgs {
				fds, err := unix.ParseUnixRights(&msgs[i])
				if err != nil || len(fds) == 0 {
					continue
				}
				for _, extra := range fds[1:] {
					unix.Close(extra)
				}
				return fds[0], nil
			}
		}
		if n == 0 {
			return -1, errors.New("cancelled or denied")
		}
	}
}
