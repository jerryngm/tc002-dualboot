package diskwriter

import "context"

func locateBoot(ctx context.Context, d Disk, attempt int) (string, error) {
	if !darwinDiskPath.MatchString(d.Path) {
		return "", errUnexpectedPath(d.Path)
	}
	if attempt%4 == 0 {
		// macOS usually mounts the new volume by itself; ask again every two
		// seconds in case it did not.
		runCommand(ctx, "diskutil", "mountDisk", d.Path)
	}
	out, err := runCommand(ctx, "diskutil", "list", "-plist", d.Path)
	if err != nil {
		return "", err
	}
	mount, _, err := bootVolumeFromDiskutil(out)
	return mount, err
}
