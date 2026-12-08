package diskwriter

import "context"

// ejectDisk unmounts every partition and powers the drive off through
// udisks, as a file manager does, without root.
func ejectDisk(ctx context.Context, d Disk) error {
	if !linuxDiskPath.MatchString(d.Path) {
		return errUnexpectedPath(d.Path)
	}
	out, err := lsblkDisk(ctx, d.Path)
	if err != nil {
		return err
	}
	parts, err := lsblkMountedPartitions(out)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := runCommand(ctx, "udisksctl", "unmount", "--no-user-interaction", "-b", p); err != nil {
			return err
		}
	}
	_, err = runCommand(ctx, "udisksctl", "power-off", "--no-user-interaction", "-b", d.Path)
	return err
}
