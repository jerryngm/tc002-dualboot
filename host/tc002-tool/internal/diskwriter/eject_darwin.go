package diskwriter

import "context"

func ejectDisk(ctx context.Context, d Disk) error {
	if !darwinDiskPath.MatchString(d.Path) {
		return errUnexpectedPath(d.Path)
	}
	_, err := runCommand(ctx, "diskutil", "eject", d.Path)
	return err
}
