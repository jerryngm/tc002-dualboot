package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// usbAppsStateLimit bounds the read of tc002boot/usb.apps, a few short lines.
const usbAppsStateLimit = 4096

// ReadInstalledUSBApps returns the panel apps the drive already has, from the
// tc002boot/usb.apps file the clock rewrites on every USB boot. The built-in
// "stock" entry and unknown names are left out. A drive that has never booted
// a provisioning-aware image has no such file: the result is then empty with
// no error.
func ReadInstalledUSBApps(volumeRoot string) ([]USBAppChoice, error) {
	b, err := readRegularBounded(filepath.Join(volumeRoot, "tc002boot", "usb.apps"), usbAppsStateLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read usb.apps: %w", err)
	}
	return parseUSBAppsState(string(b))
}

func parseUSBAppsState(body string) ([]USBAppChoice, error) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "schema=1" {
		return nil, errors.New("usb.apps: unsupported schema")
	}
	var apps []USBAppChoice
	for _, l := range lines[1:] {
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "available=")
		if !ok {
			continue
		}
		for _, want := range usbAppOrder {
			for _, a := range strings.Split(v, ",") {
				if USBAppChoice(strings.TrimSpace(a)) == want {
					apps = append(apps, want)
					break
				}
			}
		}
		break
	}
	return apps, nil
}
