package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
)

// setupResolver is replaced in tests to keep them offline.
var setupResolver installer.Resolver = installer.GitHubResolver{}

func runSetup(ctx context.Context, args []string) int {
	return setupCmd(ctx, args, os.Stdout, os.Stderr)
}

func setupCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	def := installer.DefaultGuidedSelection()
	dryRun := fs.Bool("dry-run", false, "Resolve packages and print the plan without touching the device")
	usbApp := fs.String("usb-app", string(def.USBApp), "USB panel app: stock|awtrix|atomicstack")
	internalApp := fs.String("internal-app", string(def.InternalApp), "Internal panel app: stock|atomicstack")
	toolbox := fs.String("toolbox", string(def.Toolbox), "nshbox placement: usb|stock|both|neither")
	mcu := fs.Bool("mcu-update", false, "Explicitly opt into the persistent shared microphone MCU update (USB AWTRIX only)")
	experimental := fs.Bool("experimental", false, "Allow gated Atomicstack choices")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if !*dryRun {
		fmt.Fprintln(stderr, "error: package installation is not implemented yet; run `setup --dry-run` to preview a selection")
		return 2
	}
	sel := installer.Selection{
		USBApp:       installer.USBAppChoice(*usbApp),
		InternalApp:  installer.InternalAppChoice(*internalApp),
		Toolbox:      installer.ToolboxTarget(*toolbox),
		MCUUpdate:    *mcu,
		Experimental: *experimental,
	}
	if err := sel.Validate(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	p, err := installer.PreviewSetup(ctx, sel, setupResolver, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := jsonEncoder(stdout)
		_ = enc.Encode(p)
		return 0
	}
	fmt.Fprintf(stdout, "Setup preview (dry run, no device writes)\n")
	fmt.Fprintf(stdout, "  USB boot:       %s\n  Unplugged boot: %s\n", p.USBBoot, p.UnpluggedBoot)
	for _, d := range p.Destinations {
		fmt.Fprintf(stdout, "  [%s] %s -> %s", d.Target, d.What, d.Path)
		if d.Note != "" {
			fmt.Fprintf(stdout, " (%s)", d.Note)
		}
		fmt.Fprintln(stdout)
	}
	for _, a := range p.Packages {
		fmt.Fprintf(stdout, "  package %s %s: %s, %d bytes, sha256 %s\n", a.Repo, a.Tag, a.AssetName, a.Size, a.SHA256)
	}
	fmt.Fprintf(stdout, "  Download total: %d bytes\n", p.DownloadBytes)
	for _, m := range p.Media {
		fmt.Fprintf(stdout, "  Requires: %s\n", m)
	}
	for _, w := range p.Warnings {
		fmt.Fprintf(stdout, "  Note: %s\n", w)
	}
	return 0
}
