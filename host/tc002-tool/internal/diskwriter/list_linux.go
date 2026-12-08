package diskwriter

import (
	"context"
	"strings"
)

// List returns every whole disk with its mounts. MOUNTPOINTS needs
// util-linux 2.37; older lsblk versions are queried with MOUNTPOINT only.
func List(ctx context.Context) ([]Disk, error) {
	out, err := runCommand(ctx, "lsblk", "-J", "-b", "-o", LsblkColumns)
	if err != nil && strings.Contains(err.Error(), "MOUNTPOINTS") {
		out, err = runCommand(ctx, "lsblk", "-J", "-b", "-o", strings.TrimSuffix(LsblkColumns, ",MOUNTPOINTS"))
	}
	if err != nil {
		return nil, err
	}
	return parseLsblk(out)
}

func systemMounts() []string { return linuxSystemMounts }
