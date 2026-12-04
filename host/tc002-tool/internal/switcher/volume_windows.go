package switcher

import (
	"errors"
	"golang.org/x/sys/windows"
	"path/filepath"
)

func verifyVolume(root string) error {
	if root != filepath.VolumeName(root)+"\\" {
		return errors.New("expected TC002BOOT drive root")
	}
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	var label, fs [256]uint16
	err = windows.GetVolumeInformation(p, &label[0], 256, nil, nil, nil, &fs[0], 256)
	if err != nil {
		return err
	}
	format := windows.UTF16ToString(fs[:])
	if windows.UTF16ToString(label[:]) != "TC002BOOT" || (format != "FAT" && format != "FAT32") {
		return errors.New("expected TC002BOOT FAT volume")
	}
	return nil
}
func lockDir(dir string) (func(), error) {
	p, err := windows.UTF16PtrFromString(filepath.Join(dir, ".switcher-host-lock"))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}
func commit(src, dst, dir string) error {
	s, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	d, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(s, d, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
