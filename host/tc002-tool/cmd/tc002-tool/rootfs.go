package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
)

// rootfsVerifyVolume is replaced in tests to skip OS volume identity checks.
var rootfsVerifyVolume func(root string) error

// runRootfs implements `tc002-tool rootfs <reset|safe-boot|resume> --usb-volume PATH [--dry-run]`.
func runRootfs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rootfs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	volume := fs.String("usb-volume", "", "Mounted TC002BOOT drive (root of the volume)")
	dryRun := fs.Bool("dry-run", false, "Print the files that would be written and write nothing")
	// The action comes first; flags after it are still parsed.
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: usage: tc002-tool rootfs <reset|safe-boot|resume> --usb-volume PATH [--dry-run]")
		return 2
	}
	action := installer.RootfsAction(args[0])
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q (flags go after the action: rootfs %s --usb-volume PATH)\n", fs.Arg(0), action)
		return 2
	}
	if _, err := installer.RootfsFiles(action); err != nil {
		fmt.Fprintf(stderr, "error: unknown rootfs action %q (reset|safe-boot|resume)\n", args[0])
		return 2
	}
	if *volume == "" {
		fmt.Fprintln(stderr, "error: --usb-volume PATH (the mounted TC002BOOT drive) is required")
		return 2
	}
	paths, err := installer.RootfsRecovery{VolumeRoot: *volume, Action: action, DryRun: *dryRun, VerifyVolume: rootfsVerifyVolume}.Run()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		if errors.Is(err, installer.ErrInvalidSelection) {
			return 2
		}
		return 1
	}
	verb := "Wrote"
	if *dryRun {
		verb = "Would write (dry run, nothing was changed)"
	}
	fmt.Fprintf(stdout, "%s:\n", verb)
	for _, p := range paths {
		fmt.Fprintf(stdout, "  %s/%s\n", *volume, p)
	}
	if *dryRun {
		return 0
	}
	switch action {
	case installer.RootfsReset:
		fmt.Fprintln(stdout, "Next: eject the drive and boot the clock from USB. The USB system discards the persistent root filesystem layer on that boot.")
	case installer.RootfsSafeBoot:
		fmt.Fprintln(stdout, "Next: eject the drive and boot the clock from USB. It boots once without the persistent layer.")
	case installer.RootfsResume:
		fmt.Fprintln(stdout, "Next: eject the drive and boot the clock from USB. The USB system releases the hold on the persistent layer and uses it again on that boot.")
	}
	fmt.Fprintln(stdout, "The result appears as a rootfs= line in tc002boot/provision/result.txt.")
	return 0
}
