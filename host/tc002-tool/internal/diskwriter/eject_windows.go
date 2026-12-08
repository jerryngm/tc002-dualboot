package diskwriter

import (
	"context"
	"errors"
)

// ejectDisk invokes the Explorer "Eject" verb on each drive letter of the
// disk, the same action as Eject in File Explorer.
func ejectDisk(ctx context.Context, d Disk) error {
	ejected := false
	for _, m := range d.Mounts {
		root := driveRoot(m)
		if root == "" {
			continue
		}
		script := `(New-Object -ComObject Shell.Application).Namespace(17).ParseName('` + root[:2] + `').InvokeVerb('Eject')`
		if _, err := runCommand(ctx, powershellExe(), powershell(script)...); err != nil {
			return err
		}
		ejected = true
	}
	if !ejected {
		return errors.New("the drive has no drive letter to eject; use Safely Remove Hardware")
	}
	return nil
}
