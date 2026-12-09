package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"tc002-tool/internal/adb"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/lanscan"
	"tc002-tool/internal/switcher"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func usage() {
	fmt.Fprintf(os.Stderr, `tc002-tool — Cross-platform host tool for the Ulanzi TC002 dual-boot platform

Usage:
  tc002-tool <command> --host <ip[:port]> [flags]

Commands:
  status          Inspect device dual-boot state, softboot flag, and hashes
  plan            Dry-run structural U-Boot ENV patch plan (no flash writes)
  backup          Back up mtd0..mtd5 with SHA256SUMS.txt to OS user data dir
  install         Run the 5-step safe dual-boot install
  switcher-password Set or change the switcher password on local TC002BOOT (--volume)
  upgrade-stage1  Atomically upgrade /data/tc002/stage1 (zero mtd0 writes)
  ram-unlock      Toggle optional factory-mode +16 MB RAM unlock (--enable|--disable)
  uninstall       Restore factory mtd0 block 4 from backup and remove /data/tc002/
  restore-block4  H1 recovery: restore mtd0 block 4 from verified backup
  ramlog-dump     Dump persistent kernel ramlog from Factory Mode
  rootfs          Recover the USB persistent root filesystem: reset it, boot once without it, or resume it after a hold (TC002BOOT only)
  setup           Choose USB apps, toolbox, Wi-Fi and SSH key; stage them on TC002BOOT (no device access)
  toolbox         Install, remove or check the nshbox tools on the clock's internal storage (stock mode, ADB)
  internal        Experimental: build and install Atomicstack on internal storage, or restore the stock res (stock mode, ADB)

Common flags (the IP may also be given as a positional argument):
  --host <ip[:port]>   Device address (all commands except switcher-password)

Per-command flags:
  status          --json
  plan            --json, --unlock-ram | --keep-ram
  backup          --backup-dir <dir>
  install         --unlock-ram, --switcher-volume <TC002BOOT root>, --backup-dir <dir>,
                  --skip-reboot, --i-accept-uboot-erase-window, --yes, --no-scan
  switcher-password --volume <TC002BOOT root>
  upgrade-stage1  --no-scan
  ram-unlock      --enable | --disable, --i-accept-uboot-erase-window, --yes, --no-scan
  uninstall       --backup <mtd0-BOOT0.bin>, --i-accept-uboot-erase-window, --yes, --no-scan
  restore-block4  --backup <mtd0-BOOT0.bin>, --i-accept-uboot-erase-window, --yes
  setup           --dry-run, --usb-apps awtrix,atomicstack|none, --usb-default keep|stock|awtrix|atomicstack,
                  --usb-app stock|awtrix|atomicstack (alias), --atomicstack-timezone <zone>,
                  --atomicstack-ntp <ipv4>, --toolbox usb|neither,
                  --mcu-update --mcu-clock ID, --experimental, --json,
                  --usb-volume <TC002BOOT root>, --ssh-key <public key file>, --ssh-generate-drive-key,
                  --awtrix-version vX.Y.Z, --awtrix-web-update on|off (on needs --experimental),
                  --rootfs keep|clean|persistent
  rootfs          reset | safe-boot | resume --usb-volume <TC002BOOT root> [--dry-run]
  toolbox         install | remove | status, --yes (install, remove), --json
  internal        build --out <file> [--backup <dir> | --stock-backup <mtd3-res.bin> | --host] [--runtime <tar.gz>],
                  install --build [--backup <dir>] [--runtime <tar.gz>] [--no-mount-check] --experimental,
                  install --image <res.bin> --stock-backup <mtd3-res.bin> --experimental,
                  restore --stock-backup <mtd3-res.bin>; install/restore: --yes (the clock always restarts), --no-scan

After a restart the clock may get a new address from DHCP. Commands that wait
for it (install, internal install/restore) then also look for it on this
computer's private local networks (TCP 5555, at most the /24 around this
computer) and continue only where the same device_id answers; the new address
is printed. --no-scan waits at the given address only.

Wi-Fi ADB (:5555) Note:
  Stock factory firmware exposes Wi-Fi ADB on TCP :5555.
  Units already running AWTRIX NG disable :5555 at boot — connect via USB or
  install/enable Dropbear SSH on the clock for easier Wi-Fi updates.
`)
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage()
		return 0
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-version" || args[0] == "-v" {
		fmt.Printf("tc002-tool %s\n", toolVersion)
		return 0
	}

	cmd := args[0]
	rest := args[1:]
	ctx := context.Background()

	switch cmd {
	case "status":
		fs := flag.NewFlagSet("status", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port (default port 5555)")
		asJSON := fs.Bool("json", false, "Output raw JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstaller(target, false, !*asJSON)
		st, err := inst.Status(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(st)
		} else {
			fmt.Printf("State:        %s\nHook Version: %d\nSoftboot:     %v\nRAM Unlocked: %v\nDevice ID:    %s\nKernel:       %s\nmtd0 SHA-256: %s\nstage1 SHA:   %s\n",
				st.State, st.HookVersion, st.Softboot, st.RamUnlocked, st.DeviceID, st.UnameV, st.MTD0SHA256, st.Stage1SHA256)
		}
		return 0

	case "plan":
		fs := flag.NewFlagSet("plan", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		asJSON := fs.Bool("json", false, "Output raw JSON")
		unlockRAM := fs.Bool("unlock-ram", false, "Plan with factory-mode +16 MB RAM unlock")
		keepRAM := fs.Bool("keep-ram", false, "Plan keeping factory-mode mma_heap untouched (default)")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *unlockRAM && *keepRAM {
			fmt.Fprintln(os.Stderr, "error: --unlock-ram and --keep-ram are mutually exclusive")
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstaller(target, false, !*asJSON)
		pl, err := inst.Plan(ctx, installer.PlanOptions{UnlockRAM: *unlockRAM})
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(pl)
		} else {
			fmt.Printf("State:               %s\nAction:              %s\nRAM Unlock Current:  %v\nRAM Unlock Target:   %v\nU-Boot Tail Safe:    %v\nCurrent mtd0 SHA:    %s\nExpected mtd0 SHA:   %s\nBootargs Before:     %s\nBootargs After:      %s\n",
				pl.State, pl.Action, pl.RamUnlockedCurrent, pl.RamUnlockedTarget, pl.UbootTailInvariant,
				pl.CurrentMTD0SHA256, pl.ExpectedMTD0SHA256, pl.BootargsBefore, pl.BootargsAfter)
		}
		return 0

	case "backup":
		fs := flag.NewFlagSet("backup", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		backupDir := fs.String("backup-dir", "", "Override backup output directory")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstaller(target, false, true)
		m, err := inst.Backup(ctx, *backupDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		fmt.Printf("Backup complete: %s (mtd0 sha256=%s)\n", m.Dir, m.MTD0SHA256)
		return 0

	case "switcher-password":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		volume := fs.String("volume", "", "Root of the physically attached TC002BOOT volume")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *volume == "" || fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "supply --volume with the TC002BOOT mount root")
			return 2
		}
		pw, err := readPassword()
		if err == nil {
			defer clear(pw)
			err = switcher.SetPassword(*volume, pw, false)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Switcher password saved on TC002BOOT.")
		return 0

	case "install":
		fs := flag.NewFlagSet("install", flag.ContinueOnError)
		volume := fs.String("switcher-volume", "", "Set an initial switcher password on a locally mounted TC002BOOT volume")
		host := fs.String("host", "", "TC002 IP or host:port")
		unlockRAM := fs.Bool("unlock-ram", false, "Also enable factory-mode +16 MB RAM unlock")
		backupDir := fs.String("backup-dir", "", "Override backup output directory")
		skipReboot := fs.Bool("skip-reboot", false, "Do not reboot automatically after flashing")
		acceptErase := fs.Bool("i-accept-uboot-erase-window", false, "Explicitly accept C3 mtd0 block-4 erase window")
		yes := fs.Bool("yes", false, "Non-interactive power confirmation (still requires --i-accept-uboot-erase-window)")
		noScan := scanFlag(fs)
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstallerScan(target, *yes, true, !*noScan)
		var password []byte
		if *volume != "" {
			var err error
			password, err = readPassword()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			defer clear(password)
		}
		res, err := inst.Install(ctx, installer.InstallOptions{
			UnlockRAM:      *unlockRAM,
			BackupDir:      *backupDir,
			SwitcherVolume: *volume, SwitcherPassword: password,
			SkipReboot:             *skipReboot,
			AcceptPowerConfirm:     *yes,
			AcceptUBootEraseWindow: *acceptErase,
		})
		printMoved(os.Stdout, target, inst)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		fmt.Printf("Install complete. Backup: %s\n", res.Backup.Dir)
		return 0

	case "upgrade-stage1":
		fs := flag.NewFlagSet("upgrade-stage1", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		noScan := scanFlag(fs)
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstallerScan(target, false, true, !*noScan)
		err := inst.UpgradeStage1(ctx)
		printMoved(os.Stdout, target, inst)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0

	case "ram-unlock":
		fs := flag.NewFlagSet("ram-unlock", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		enable := fs.Bool("enable", false, "Enable factory-mode +16 MB RAM unlock")
		disable := fs.Bool("disable", false, "Restore stock factory mma_heap")
		acceptErase := fs.Bool("i-accept-uboot-erase-window", false, "Explicitly accept C3 mtd0 block-4 erase window")
		yes := fs.Bool("yes", false, "Non-interactive mode (requires --i-accept-uboot-erase-window)")
		noScan := scanFlag(fs)
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *enable == *disable {
			fmt.Fprintln(os.Stderr, "error: specify exactly one of --enable or --disable")
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstallerScan(target, *yes, true, !*noScan)
		err := inst.RamUnlock(ctx, installer.RamUnlockOptions{
			Enable:                 *enable,
			AcceptUBootEraseWindow: *acceptErase,
		})
		printMoved(os.Stdout, target, inst)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0

	case "uninstall":
		fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		backupPath := fs.String("backup", "", "Path to backed-up factory mtd0-BOOT0.bin")
		acceptErase := fs.Bool("i-accept-uboot-erase-window", false, "Explicitly accept C3 mtd0 block-4 erase window")
		yes := fs.Bool("yes", false, "Non-interactive mode (requires --i-accept-uboot-erase-window)")
		noScan := scanFlag(fs)
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" || *backupPath == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> and --backup <mtd0.bin> are required")
			return 2
		}
		inst := newCLIInstallerScan(target, *yes, true, !*noScan)
		err := inst.Uninstall(ctx, installer.UninstallOptions{
			BackupMTD0Path:         *backupPath,
			AcceptUBootEraseWindow: *acceptErase,
		})
		printMoved(os.Stdout, target, inst)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0

	case "restore-block4":
		fs := flag.NewFlagSet("restore-block4", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		backupPath := fs.String("backup", "", "Path to backed-up factory mtd0-BOOT0.bin")
		acceptErase := fs.Bool("i-accept-uboot-erase-window", false, "Explicitly accept C3 mtd0 block-4 erase window")
		yes := fs.Bool("yes", false, "Non-interactive mode (requires --i-accept-uboot-erase-window)")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" || *backupPath == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> and --backup <mtd0.bin> are required")
			return 2
		}
		inst := newCLIInstaller(target, *yes, true)
		if err := inst.RestoreBlock4(ctx, installer.RestoreBlock4Options{
			BackupMTD0Path:         *backupPath,
			AcceptUBootEraseWindow: *acceptErase,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0

	case "ramlog-dump":
		fs := flag.NewFlagSet("ramlog-dump", flag.ContinueOnError)
		host := fs.String("host", "", "TC002 IP or host:port")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		target, ok := hostArg(fs, *host)
		if !ok {
			return 2
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "error: --host <ip> is required")
			return 2
		}
		inst := newCLIInstaller(target, false, true)
		out, err := inst.RamlogDump(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		fmt.Println(out)
		return 0

	case "setup":
		return runSetup(ctx, rest)

	case "rootfs":
		return runRootfs(rest, os.Stdout, os.Stderr)

	case "internal":
		return runInternal(ctx, rest)

	case "toolbox":
		return runToolboxCmd(ctx, rest)

	default:
		fmt.Fprintf(os.Stderr, "error: unknown command %q\n\n", cmd)
		usage()
		return 2
	}
}

// resolveHost returns the device address from --host or a single positional
// argument. Go's flag package stops parsing at the first non-flag argument, so
// anything after a positional IP would otherwise be silently dropped (code
// review H2). Reject extra positionals and any leftover flag-like argument.
func resolveHost(flagHost string, positional []string) (string, error) {
	for _, a := range positional {
		if strings.HasPrefix(a, "-") {
			return "", fmt.Errorf("flag %q must come before the positional device address", a)
		}
	}
	if len(positional) > 1 {
		return "", fmt.Errorf("expected at most one positional device address, got %d (%s)", len(positional), strings.Join(positional, " "))
	}
	if fh := strings.TrimSpace(flagHost); fh != "" {
		return fh, nil
	}
	if len(positional) == 1 {
		return strings.TrimSpace(positional[0]), nil
	}
	return "", nil
}

// hostArg resolves the address for a parsed FlagSet and prints a usage error.
// ok is false when the command must exit with status 2.
func hostArg(fs *flag.FlagSet, flagHost string) (string, bool) {
	target, err := resolveHost(flagHost, fs.Args())
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return "", false
	}
	return target, true
}

// cliScanInterval spaces LAN scans while a restarted clock is awaited.
const cliScanInterval = 15 * time.Second

// cliRediscover lets the engine look for a restarted clock on the local
// networks when its address changed; nil (wait at the old address only)
// without scan.
func cliRediscover(scan bool) func(context.Context) ([]string, error) {
	if !scan {
		return nil
	}
	return lanscan.Every(cliScanInterval, lanscan.Scan)
}

// scanFlag adds --no-scan to a command that may restart the clock.
func scanFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("no-scan", false, "Wait for the clock at --host only; do not look for it on the local network if a restart changes its address")
}

// printMoved tells the user the clock's new address after a restart moved it.
func printMoved(w io.Writer, target string, inst *installer.Installer) {
	if now := adb.NormalizeAddr(inst.Addr()); now != adb.NormalizeAddr(target) {
		fmt.Fprintf(w, "The clock's address changed during the restart: it is now at %s (was %s). Use --host %s from now on.\n",
			now, adb.NormalizeAddr(target), now)
	}
}

func newCLIInstaller(addr string, nonInteractive bool, verbose bool) *installer.Installer {
	return newCLIInstallerScan(addr, nonInteractive, verbose, false)
}

// newCLIInstallerScan is newCLIInstaller that, with scan, follows the clock
// to a new address after a restart.
func newCLIInstallerScan(addr string, nonInteractive, verbose, scan bool) *installer.Installer {
	cfg := installer.Config{
		Addr:       addr,
		Rediscover: cliRediscover(scan),
	}
	if verbose {
		cfg.OnProgress = func(ev installer.ProgressEvent) {
			if ev.Total > 0 {
				fmt.Fprintf(os.Stderr, "[%s] %s (%d/%d bytes)\n", ev.Step, ev.Message, ev.Current, ev.Total)
				return
			}
			fmt.Fprintf(os.Stderr, "[%s] %s: %s\n", ev.Step, strings.ToUpper(string(ev.Level)), ev.Message)
		}
	}
	if !nonInteractive {
		cfg.Confirm = promptConfirm
	}
	return installer.New(cfg)
}

// stdinReader is shared by every prompt so piped answers are not swallowed by
// a reader that is discarded after the first prompt (code review L1).
var stdinReader = bufio.NewReader(os.Stdin)

func promptConfirm(req installer.ConfirmRequest) (bool, error) {
	fmt.Fprintf(os.Stderr, "\n=== %s ===\n%s\n", req.Title, req.Message)
	if req.Plan != nil {
		fmt.Fprintf(os.Stderr, "Action: %s | RAM unlock: %v -> %v | U-Boot tail invariant: %v\n",
			req.Plan.Action, req.Plan.RamUnlockedCurrent, req.Plan.RamUnlockedTarget, req.Plan.UbootTailInvariant)
		fmt.Fprintf(os.Stderr, "Expected mtd0 SHA-256: %s\n", req.Plan.ExpectedMTD0SHA256)
	}
	fmt.Fprint(os.Stderr, "Type 'yes' to continue: ")
	line, err := stdinReader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return false, err
	}
	return strings.EqualFold(strings.TrimSpace(line), "yes"), nil
}

func printJSON(v any) {
	_ = jsonEncoder(os.Stdout).Encode(v)
}

func jsonEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc
}

func readPassword() ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, fmt.Errorf("password setup requires an interactive terminal")
	}
	fmt.Fprint(os.Stderr, "New switcher password: ")
	first, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		clear(first)
		return nil, err
	}
	fmt.Fprint(os.Stderr, "Confirm switcher password: ")
	second, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	defer clear(second)
	if err != nil {
		clear(first)
		return nil, err
	}
	if !bytes.Equal(first, second) {
		clear(first)
		return nil, fmt.Errorf("passwords differ")
	}
	if err := switcher.ValidatePassword(first); err != nil {
		clear(first)
		return nil, err
	}
	return first, nil
}
