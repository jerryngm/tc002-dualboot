package diskwriter

import (
	"context"
	"regexp"
	"strings"
)

var windowsDiskNumber = regexp.MustCompile(`^[0-9]+$`)

// windowsLocateScript finds the TC002BOOT partition on disk N and assigns a
// drive letter when Windows did not. Assigning a letter may need
// administrator rights; the poll keeps trying while Windows mounts it.
const windowsLocateScript = `$ErrorActionPreference='SilentlyContinue'
Update-HostStorageCache
$p = Get-Partition -DiskNumber DISK | Where-Object { (Get-Volume -Partition $_).FileSystemLabel -eq 'TC002BOOT' } | Select-Object -First 1
if ($p -and -not ([string]$p.DriveLetter).Trim([char]0)) {
  Add-PartitionAccessPath -DiskNumber DISK -PartitionNumber $p.PartitionNumber -AssignDriveLetter
  $p = Get-Partition -DiskNumber DISK -PartitionNumber $p.PartitionNumber
}
if ($p) { ([string]$p.DriveLetter).Trim([char]0) }`

func locateBoot(ctx context.Context, d Disk, _ int) (string, error) {
	if !windowsDiskNumber.MatchString(d.ID) {
		return "", errUnexpectedPath(d.ID)
	}
	out, err := runCommand(ctx, powershellExe(), powershell(strings.ReplaceAll(windowsLocateScript, "DISK", d.ID))...)
	if err != nil {
		return "", err
	}
	return driveRoot(string(out)), nil
}
