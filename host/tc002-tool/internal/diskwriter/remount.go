package diskwriter

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/usbimage"
)

const remountTimeout = 15 * time.Second

var remountEvery = 500 * time.Millisecond

// Remount waits up to 15 seconds for the freshly written TC002BOOT volume on
// d to be mounted, mounting it when the OS does not, and returns its path.
func Remount(ctx context.Context, d Disk) (string, error) {
	return waitForVolume(ctx, remountTimeout, remountEvery, func(attempt int) (string, error) {
		return locateBoot(ctx, d, attempt)
	})
}

func waitForVolume(ctx context.Context, timeout, every time.Duration, locate func(attempt int) (string, error)) (string, error) {
	deadline := time.Now().Add(timeout)
	var last error
	for attempt := 0; ; attempt++ {
		volume, err := locate(attempt)
		if err == nil && volume != "" {
			return volume, nil
		}
		if err != nil {
			last = err
		}
		if time.Now().Add(every).After(deadline) {
			msg := fmt.Sprintf("%s did not appear within %s; unplug the drive, plug it in again and choose it in USB setup", usbimage.BootLabel, timeout)
			if last != nil {
				return "", fmt.Errorf("%s (%w)", msg, last)
			}
			return "", errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(every):
		}
	}
}

// bootVolumeFromDiskutil returns the mount point of the TC002BOOT partition
// in `diskutil list -plist /dev/diskN` output, and its identifier.
func bootVolumeFromDiskutil(out []byte) (mount, id string, err error) {
	v, err := parsePlist(out)
	if err != nil {
		return "", "", err
	}
	for _, e := range asDict(v).list("AllDisksAndPartitions") {
		for _, p := range e.list("Partitions") {
			if p.str("VolumeName") == usbimage.BootLabel {
				return p.str("MountPoint"), p.str("DeviceIdentifier"), nil
			}
		}
	}
	return "", "", nil
}

// bootVolumeFromLsblk returns the mount point and device of the TC002BOOT
// partition in lsblk JSON for one disk.
func bootVolumeFromLsblk(out []byte) (mount, device string, err error) {
	devices, err := parseLsblkTree(out)
	if err != nil {
		return "", "", err
	}
	for _, d := range devices {
		walkLsblk(d, func(n lsblkDevice) {
			if device == "" && n.Type == "part" && n.Label == usbimage.BootLabel {
				device = n.Path
				if m := n.mounts(); len(m) > 0 {
					mount = m[0]
				}
			}
		})
	}
	return mount, device, nil
}

// lsblkMountedPartitions lists partition devices of a disk that have a mount.
func lsblkMountedPartitions(out []byte) ([]string, error) {
	devices, err := parseLsblkTree(out)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, d := range devices {
		walkLsblk(d, func(n lsblkDevice) {
			if n.Type != "disk" && len(n.mounts()) > 0 {
				parts = append(parts, n.Path)
			}
		})
	}
	return parts, nil
}

// ejectRefusal returns why a disk must not be ejected by this app, or "".
func ejectRefusal(d Disk, p Protection) string {
	if d.Internal || d.System {
		return "it is part of this computer"
	}
	for _, m := range d.Mounts {
		if what, ok := p.heldBy(m); ok {
			return "it holds " + what
		}
	}
	return ""
}

// EjectDisk ejects the disk with id after checking it is safe to eject.
func EjectDisk(ctx context.Context, id string) error {
	disks, err := List(ctx)
	if err != nil {
		return err
	}
	d, ok := Find(disks, id)
	if !ok {
		return errors.New("the drive is no longer connected")
	}
	return ejectChecked(ctx, d)
}

// EjectVolume ejects the disk that holds the mounted volume.
func EjectVolume(ctx context.Context, volume string) error {
	disks, err := List(ctx)
	if err != nil {
		return err
	}
	p := DefaultProtection()
	want := p.normalize(volume)
	for _, d := range disks {
		for _, m := range d.Mounts {
			if want != "" && p.normalize(m) == want {
				return ejectChecked(ctx, d)
			}
		}
	}
	return fmt.Errorf("no drive is mounted at %s", volume)
}

func ejectChecked(ctx context.Context, d Disk) error {
	if reason := ejectRefusal(d, DefaultProtection()); reason != "" {
		return fmt.Errorf("refusing to eject %s: %s", d.Path, reason)
	}
	return ejectDisk(ctx, d)
}
