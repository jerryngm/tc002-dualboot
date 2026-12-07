package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
)

// runInternal installs Atomicstack on the clock's internal res partition, or
// restores the stock res, from stock mode over ADB.
//
//	internal install --host IP --image res-atomicstack.bin --stock-backup mtd3-res.bin --experimental
//	internal restore --host IP --stock-backup mtd3-res.bin
//
// The Atomicstack image is built from this clock's own backup with
// platform/tc002-res/build-res-image.sh; per-unit images are never shared.
func runInternal(ctx context.Context, args []string) int {
	if len(args) == 0 || (args[0] != "install" && args[0] != "restore") {
		fmt.Fprintln(os.Stderr, "usage: tc002-tool internal install|restore --host <ip> --stock-backup <mtd3-res.bin> [--image <res.bin>] [--experimental] [--no-reboot] [--yes]")
		return 2
	}
	op := args[0]
	fs := flag.NewFlagSet("internal "+op, flag.ContinueOnError)
	host := fs.String("host", "", "TC002 IP or host:port (stock mode, ADB)")
	image := fs.String("image", "", "Atomicstack res image built from this clock's backup (install)")
	stock := fs.String("stock-backup", "", "This clock's stock res backup (mtd3-res.bin)")
	experimental := fs.Bool("experimental", false, "Allow the gated internal Atomicstack install")
	noReboot := fs.Bool("no-reboot", false, "Do not restart the clock after the write")
	yes := fs.Bool("yes", false, "Skip the confirmation prompt")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	target, ok := hostArg(fs, *host)
	if !ok {
		return 2
	}
	if target == "" || *stock == "" {
		fmt.Fprintln(os.Stderr, "error: --host and --stock-backup are required")
		return 2
	}
	if op == "install" && (*image == "" || !*experimental) {
		fmt.Fprintln(os.Stderr, "error: internal install needs --image and --experimental (internal Atomicstack is not yet proven on hardware)")
		return 2
	}
	if op == "restore" && *image != "" {
		fmt.Fprintln(os.Stderr, "error: restore writes --stock-backup; --image is for install")
		return 2
	}

	// The stock backup must be usable before anything is written: it is the way back.
	stockImg, err := installer.ReadResImage(*stock)
	if err == nil && len(stockImg) != installer.ResSize {
		err = fmt.Errorf("%w: a res backup is exactly %d bytes", installer.ErrResImage, installer.ResSize)
	}
	var kind installer.ResKind
	if err == nil {
		kind, err = installer.CheckResImage(stockImg)
	}
	if err == nil && kind != installer.ResStock {
		err = fmt.Errorf("%w: %s starts %s, not the stock UI", installer.ErrResImage, *stock, kind)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: stock backup: %v\n", err)
		return 2
	}
	fmt.Fprintf(os.Stderr, "Stock backup accepted (SHA-256 %s). Structural checks cannot prove it is this clock's factory image.\n",
		installer.ResDigest(stockImg))

	img := stockImg
	if op == "install" {
		if img, err = installer.ReadResImage(*image); err == nil {
			kind, err = installer.CheckResImage(img)
		}
		if err == nil && kind != installer.ResAtomicstack {
			err = fmt.Errorf("%w: %s does not start Atomicstack", installer.ErrResImage, *image)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: image: %v\n", err)
			return 2
		}
	}
	inst := newCLIInstaller(target, *yes, true)
	res, err := inst.WriteRes(ctx, installer.WriteResOptions{Image: img, Accept: *yes, Reboot: !*noReboot})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Printf("Internal res now starts %s (SHA-256 %s).\n", res.Kind, res.ResSHA256)
	if res.Kind == installer.ResAtomicstack {
		fmt.Println("Without the USB drive the clock starts Atomicstack. To go back: tc002-tool internal restore --host <ip> --stock-backup " + *stock)
	}
	return 0
}
