package switcher

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
)

func verifyVolume(root string) error {
	plist, err := exec.Command("/usr/sbin/diskutil", "info", "-plist", root).Output()
	if err != nil {
		return err
	}
	for key, want := range map[string]string{"MountPoint": root, "VolumeName": "TC002BOOT", "FilesystemType": "msdos"} {
		cmd := exec.Command("/usr/bin/plutil", "-extract", key, "raw", "-o", "-", "-")
		cmd.Stdin = bytes.NewReader(plist)
		out, err := cmd.Output()
		if err != nil || strings.TrimSuffix(string(out), "\n") != want {
			return errors.New("expected root of mounted TC002BOOT FAT volume")
		}
	}
	return nil
}
