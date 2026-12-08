package diskwriter

import "context"

// List returns every physical disk with its mounts. USB serial numbers come
// from the I/O Registry; when that lookup fails every serial stays empty, so
// two listings either agree or differ in a way the identity check refuses.
func List(ctx context.Context) ([]Disk, error) {
	list, err := runCommand(ctx, "diskutil", "list", "-plist")
	if err != nil {
		return nil, err
	}
	disks, err := parseDiskutil(list, func(id string) ([]byte, error) {
		return runCommand(ctx, "diskutil", "info", "-plist", id)
	})
	if err != nil {
		return nil, err
	}
	if out, err := runCommand(ctx, "/usr/sbin/ioreg", ioregUSBArgs...); err == nil {
		if serials, err := parseIoregUSBSerials(out); err == nil {
			applyUSBSerials(disks, serials)
		}
	}
	return disks, nil
}

func systemMounts() []string { return darwinSystemMounts }
