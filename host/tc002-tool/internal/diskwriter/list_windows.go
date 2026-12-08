package diskwriter

import (
	"context"
	"os"
)

// List returns every disk with its drive letters and volume paths.
func List(ctx context.Context) ([]Disk, error) {
	out, err := runCommand(ctx, powershellExe(), powershell(windowsListScript)...)
	if err != nil {
		return nil, err
	}
	return parseGetDisk(out)
}

func systemMounts() []string {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	return []string{drive}
}
