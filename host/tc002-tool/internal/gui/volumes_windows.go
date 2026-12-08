package gui

import (
	"context"

	"golang.org/x/sys/windows"
)

func volumeCandidates(ctx context.Context) ([]string, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, err
	}
	var paths []string
	for i := 0; i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + ":\\"
		p, _ := windows.UTF16PtrFromString(root)
		var label [256]uint16
		if windows.GetVolumeInformation(p, &label[0], 256, nil, nil, nil, nil, 0) == nil && windows.UTF16ToString(label[:]) == "TC002BOOT" {
			paths = append(paths, root)
		}
	}
	return paths, ctx.Err()
}
