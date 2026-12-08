package diskwriter

import (
	"context"
	"strings"
)

func lsblkDisk(ctx context.Context, path string) ([]byte, error) {
	out, err := runCommand(ctx, "lsblk", "-J", "-b", "-o", LsblkColumns, path)
	if err != nil && strings.Contains(err.Error(), "MOUNTPOINTS") {
		out, err = runCommand(ctx, "lsblk", "-J", "-b", "-o", strings.TrimSuffix(LsblkColumns, ",MOUNTPOINTS"), path)
	}
	return out, err
}

func locateBoot(ctx context.Context, d Disk, attempt int) (string, error) {
	if !linuxDiskPath.MatchString(d.Path) {
		return "", errUnexpectedPath(d.Path)
	}
	out, err := lsblkDisk(ctx, d.Path)
	if err != nil {
		return "", err
	}
	mount, device, err := bootVolumeFromLsblk(out)
	if err != nil || mount != "" || device == "" {
		return mount, err
	}
	if attempt%4 == 0 {
		// Mount it the way a file manager would, without root.
		runCommand(ctx, "udisksctl", "mount", "--no-user-interaction", "-b", device)
	}
	return "", nil
}
