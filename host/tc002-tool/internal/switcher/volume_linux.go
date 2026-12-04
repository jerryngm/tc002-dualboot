package switcher

import (
	"errors"
	"os"
	"os/exec"
	"strings"
)

func findmntBinary() (string, error) {
	for _, candidate := range []string{"/usr/bin/findmnt", "/bin/findmnt"} {
		st, err := os.Stat(candidate)
		if err == nil && st.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", errors.New("findmnt not found at /usr/bin/findmnt or /bin/findmnt")
}

func verifyVolume(root string) error {
	bin, err := findmntBinary()
	if err != nil {
		return err
	}
	out, err := exec.Command(bin, "--noheadings", "--raw", "--mountpoint", root, "--output", "FSTYPE,LABEL,FSROOT").Output()
	if err != nil || strings.TrimSpace(string(out)) != "vfat TC002BOOT /" {
		return errors.New("expected root of mounted TC002BOOT FAT volume (findmnt required)")
	}
	return nil
}
