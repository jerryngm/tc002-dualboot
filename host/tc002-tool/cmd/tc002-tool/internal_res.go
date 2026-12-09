package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer"
)

const internalUsage = `usage:
  tc002-tool internal build   --out <file> [--backup <dir> | --stock-backup <mtd3-res.bin> | --host <ip>] [--runtime <tar.gz>]
  tc002-tool internal install --host <ip> --build [--backup <dir> | --stock-backup <mtd3-res.bin>] [--runtime <tar.gz>]
                              --experimental [--no-mount-check] [--yes]
  tc002-tool internal install --host <ip> --image <res.bin> --stock-backup <mtd3-res.bin> --experimental [--yes]
  tc002-tool internal restore --host <ip> --stock-backup <mtd3-res.bin> [--yes]

install and restore always restart the clock: the write stops its interface,
which also turns its Wi-Fi off, so the clock writes on its own and restarts.`

// Test seams: the installer for an address, the runtime source and the
// backup directory.
var (
	internalInstaller = func(addr string, yes, scan bool) *installer.Installer {
		return newCLIInstallerScan(addr, yes, true, scan)
	}
	resBuildOptions = func() installer.ResBuildOptions { return installer.ResBuildOptions{} }
	resBackupBase   = backup.BaseDir
)

// runInternal builds, installs or restores the clock's internal res
// partition. Atomicstack images are built in-app from this clock's own stock
// res backup and the reviewed Atomicstack runtime; they are never shared.
func runInternal(ctx context.Context, args []string) int {
	return runInternalRes(ctx, args, os.Stdout, os.Stderr)
}

func runInternalRes(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "build" && args[0] != "install" && args[0] != "restore") {
		fmt.Fprintln(stderr, internalUsage)
		return 2
	}
	op := args[0]
	fs := flag.NewFlagSet("internal "+op, flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "TC002 IP or host:port (stock mode, ADB)")
	image := fs.String("image", "", "A ready Atomicstack res image (install)")
	stock := fs.String("stock-backup", "", "This clock's stock res backup file (mtd3-res.bin)")
	backupDir := fs.String("backup", "", "This clock's backup directory (mtd3-res.bin verified by SHA256SUMS.txt)")
	build := fs.Bool("build", false, "Build the Atomicstack image in-app (install)")
	runtimeTgz := fs.String("runtime", "", "Local copy of the reviewed Atomicstack runtime tarball (offline build)")
	out := fs.String("out", "", "Where to write the built image (build)")
	experimental := fs.Bool("experimental", false, "Allow the gated internal Atomicstack install")
	noMountCheck := fs.Bool("no-mount-check", false, "Skip the on-clock kernel mount check of a built image")
	noReboot := fs.Bool("no-reboot", false, "No longer supported: the clock always restarts after a res write")
	yes := fs.Bool("yes", false, "Skip the confirmation prompt")
	noScan := scanFlag(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	target, err := resolveHost(*host, fs.Args())
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	usageErr := func(msg string) int {
		fmt.Fprintf(stderr, "error: %s\n%s\n", msg, internalUsage)
		return 2
	}
	building := op == "build" || *build
	switch {
	case *backupDir != "" && *stock != "":
		return usageErr("use either --backup or --stock-backup")
	case op == "build" && *out == "":
		return usageErr("internal build needs --out")
	case op != "build" && *out != "":
		return usageErr("--out is for internal build")
	case op == "build" && (*image != "" || *build):
		return usageErr("internal build takes no --image or --build")
	case op != "build" && target == "":
		return usageErr("--host is required")
	case op == "install" && !*experimental:
		return usageErr("internal install needs --experimental (internal Atomicstack is not yet proven on hardware)")
	case op == "install" && *build == (*image != ""):
		return usageErr("internal install needs either --build or --image")
	case op == "install" && *image != "" && *stock == "":
		return usageErr("internal install --image needs --stock-backup, the way back")
	case op == "restore" && (*image != "" || *build || *backupDir != ""):
		return usageErr("restore writes --stock-backup only")
	case op == "restore" && *stock == "":
		return usageErr("internal restore needs --stock-backup")
	case !building && *runtimeTgz != "":
		return usageErr("--runtime is for building")
	case *noReboot:
		return usageErr("--no-reboot is no longer supported: writing res stops the clock's interface and Wi-Fi, so the clock always restarts afterwards")
	case op == "build" && target == "" && *backupDir == "" && *stock == "":
		return usageErr("internal build needs --backup, --stock-backup, or --host to pick this clock's newest backup")
	}

	inst := internalInstaller(target, *yes, !*noScan)
	// The stock backup must be usable before anything is written: it is the way back.
	sb, err := selectStockBackup(ctx, inst, *backupDir, *stock, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: stock backup: %v\n", err)
		return 2
	}
	img := sb.Image
	switch {
	case building:
		opts := resBuildOptions()
		if *runtimeTgz != "" {
			if opts.Runtime, err = readBounded(*runtimeTgz, 32<<20); err != nil {
				fmt.Fprintf(stderr, "error: runtime: %v\n", err)
				return 2
			}
		}
		built, err := inst.BuildRes(ctx, sb.Image, opts)
		if err != nil {
			fmt.Fprintf(stderr, "error: build: %v\n", err)
			return 1
		}
		img = built.Image
		if op == "build" {
			if err := os.WriteFile(*out, img, 0o600); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "Wrote %s: Atomicstack %s for this clock, SquashFS %d bytes, SHA-256 %s.\n",
				*out, built.RuntimeTag, built.Report.SquashfsSize, built.Report.SHA256)
			fmt.Fprintln(stdout, "This image holds this clock's own interface files. Do not share it.")
			return 0
		}
		if !*noMountCheck {
			res, err := inst.ResMountCheck(ctx, img)
			if err != nil {
				fmt.Fprintf(stderr, "error: kernel mount check: %v\nNothing was written.\n", err)
				return 1
			}
			if res.Skipped {
				fmt.Fprintf(stderr, "Kernel mount check skipped: %s\n", res.Reason)
			}
		}
	case op == "install":
		if img, err = installer.ReadResImage(*image); err == nil {
			var kind installer.ResKind
			if kind, err = installer.CheckResImage(img); err == nil && kind != installer.ResAtomicstack {
				err = fmt.Errorf("%w: %s does not start Atomicstack", installer.ErrResImage, *image)
			}
		}
		if err != nil {
			fmt.Fprintf(stderr, "error: image: %v\n", err)
			return 2
		}
	}

	fmt.Fprintln(stderr, "Phases: staging the image -> writing on the clock (it stops its interface and Wi-Fi) -> waiting for its restart -> verifying.")
	res, err := inst.WriteRes(ctx, installer.WriteResOptions{Image: img, Accept: *yes})
	printMoved(stdout, target, inst)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		switch {
		case errors.Is(err, installer.ErrResRestoreNeeded):
			fmt.Fprintln(stderr, "When the clock is reachable again, run: tc002-tool internal restore --host <ip> --stock-backup "+sb.path())
		case errors.Is(err, installer.ErrResOutcomeUnknown):
			fmt.Fprintln(stderr, "Ctrl-C or a lost connection cannot stop the clock once it writes: keep it powered until it restarts, then check it.")
		}
		return 1
	}
	fmt.Fprintf(stdout, "Internal res now starts %s (SHA-256 %s).\n", res.Kind, res.ResSHA256)
	if res.Kind == installer.ResAtomicstack {
		fmt.Fprintln(stdout, "Without the USB drive the clock starts Atomicstack. To go back: tc002-tool internal restore --host <ip> --stock-backup "+sb.path())
	}
	return 0
}

type cliStockBackup struct {
	*installer.StockResBackup
}

func (b cliStockBackup) path() string {
	if b.Dir != "" {
		return filepath.Join(b.Dir, installer.ResBackupFile)
	}
	return b.Name
}

// selectStockBackup loads the stock res from --backup, --stock-backup, or the
// newest verified backup of the connected clock.
func selectStockBackup(ctx context.Context, inst *installer.Installer, dir, file string, stderr io.Writer) (cliStockBackup, error) {
	var sb *installer.StockResBackup
	var err error
	switch {
	case dir != "":
		sb, err = installer.LoadStockResBackup(dir)
	case file != "":
		if sb, err = installer.LoadStockResFile(file); err == nil {
			sb.Name = file
		}
	default:
		var st *installer.StatusResult
		if st, err = inst.Status(ctx); err != nil {
			return cliStockBackup{}, err
		}
		base, berr := resBackupBase()
		if berr != nil {
			return cliStockBackup{}, berr
		}
		var skipped []installer.SkippedBackup
		sb, skipped, err = installer.FindStockResBackup(ctx, base, st.DeviceID)
		for _, s := range skipped {
			fmt.Fprintf(stderr, "Skipped backup %s: %s\n", s.Name, s.Reason)
		}
	}
	if err != nil {
		return cliStockBackup{}, err
	}
	verified := "not verifiable (no SHA256SUMS.txt)"
	if sb.Verified {
		verified = "verified against SHA256SUMS.txt"
	}
	when := ""
	if !sb.Time.IsZero() {
		when = ", saved " + sb.Time.Format("2006-01-02 15:04 UTC")
	}
	fmt.Fprintf(stderr, "Stock backup %s%s, %s (SHA-256 %s). Structural checks cannot prove it is this clock's factory image.\n",
		sb.Name, when, verified, sb.SHA256)
	return cliStockBackup{sb}, nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New(path + " is not a file of a plausible size")
	}
	return os.ReadFile(path)
}
