package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/runlog"
	"tc002-tool/internal/setupflow"
	"golang.org/x/term"
)

// toolVersion is set at build time with -ldflags "-X main.toolVersion=...".
var toolVersion = "dev"

// setupResolver is replaced in tests to keep them offline.
var setupResolver installer.Resolver = installer.GitHubResolver{}

// setupStageClient and setupVerifyVolume are replaced in tests to keep staging
// offline and independent of OS volume identity checks. Nil selects defaults.
var (
	setupStageClient  packages.Doer
	setupVerifyVolume func(root string) error
)

// setupHomeDir locates ~/.ssh for guided key discovery; tests replace it.
var setupHomeDir = os.UserHomeDir

// setupIsTerminal decides whether guided prompts are possible.
var setupIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

const awtrixWebUpdateWarning = "Warning: AWTRIX web update on the USB drive is experimental. .awup files are unsigned and this project does not review them; " +
	"with LAN login off, anyone on your network can install a release that runs as root. " +
	"Internal flash and the MCU are never written; a release that fails its health check rolls back."

func runSetup(ctx context.Context, args []string) int {
	return setupCmd(ctx, args, os.Stdin, os.Stdout, os.Stderr)
}

// setupCmd: with any selection flag (or --non-interactive) the run is
// unattended; otherwise, on a terminal, the guided questions are asked.
func setupCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	def := installer.DefaultGuidedSelection()
	dryRun := fs.Bool("dry-run", false, "Resolve packages and print the plan without touching the device")
	usbApps := fs.String("usb-apps", "none", "USB apps to install: awtrix, atomicstack, awtrix,atomicstack or none (keep the drive's apps)")
	usbDefault := fs.String("usb-default", "", "App the USB boot starts: keep|stock|awtrix|atomicstack (default: the installed app, AWTRIX when both, else keep)")
	usbApp := fs.String("usb-app", "", "Compatibility alias: awtrix|atomicstack installs and starts that app; stock keeps the drive's apps")
	atomicTZ := fs.String("atomicstack-timezone", "", "Atomicstack time zone, an IANA name or POSIX TZ rule (default: this computer's zone)")
	atomicNTP := fs.String("atomicstack-ntp", "", "Atomicstack NTP server IPv4 address (default "+installer.DefaultAtomicstackNTP+")")
	internalApp := fs.String("internal-app", string(def.InternalApp), "Internal panel app: stock (unchanged). USB setup never writes internal storage; use `tc002-tool internal install` for Atomicstack")
	toolbox := fs.String("toolbox", string(def.Toolbox), "nshbox on the USB drive: usb|neither (for the clock's internal storage use `tc002-tool toolbox install`)")
	mcu := fs.Bool("mcu-update", false, "Approve the permanent AWTRIX microphone chip update for one stock clock (needs --mcu-clock and --usb-volume)")
	mcuClock := fs.String("mcu-clock", "", "The clock id the MCU update is approved for, as the setup preview shows it (from the drive's tc002boot/mcu.status)")
	rootfs := fs.String("rootfs", installer.RootfsKeep, "USB root filesystem mode: keep|clean|persistent")
	experimental := fs.Bool("experimental", false, "Allow experimental choices (--awtrix-web-update on)")
	wifiSSID := fs.String("wifi-ssid", "", "Pre-enter the clock's Wi-Fi network name for the selected USB apps; the password is read without echo")
	wifiReplace := fs.Bool("wifi-replace", false, "Replace a Wi-Fi network the clock already has (default keeps it)")
	wifiPwFile := fs.String("wifi-password-file", "", "Read the Wi-Fi password from the first line of this file (unattended use)")
	wifiOpen := fs.Bool("wifi-open", false, "The Wi-Fi network is open (no password)")
	sshKey := fs.String("ssh-key", "", "Add this SSH public key (e.g. ~/.ssh/id_ed25519.pub) to the USB system's root login")
	driveKey := fs.Bool("ssh-generate-drive-key", false, "Create a clock-only SSH key, save it in tc002boot/ssh on the drive and add it to the root login (an existing one is reused). Anyone with the drive can log in as root")
	awtrixVersion := fs.String("awtrix-version", "", "Install this AWTRIX release (vX.Y.Z, older ones included) instead of the latest; needs AWTRIX in --usb-apps")
	awtrixWebUpdate := fs.String("awtrix-web-update", "", "Let the AWTRIX web UI install .awup releases on the USB drive: on (needs --experimental) or off (default keeps the drive's choice)")
	nonInteractive := fs.Bool("non-interactive", false, "Never prompt; use flags and defaults")
	usbVolume := fs.String("usb-volume", "", "Mounted TC002BOOT drive to stage packages on (required unless --dry-run)")
	debugLog := fs.String("debug-log", "", "Write a sanitized JSON Lines debug log to this new file")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if msg := internalStorageFlag(*toolbox, *internalApp); msg != "" {
		fmt.Fprintln(stderr, "error: "+msg)
		return 2
	}

	// Start capture before release resolution or the first connection.
	rec := runlog.New(runlog.Options{ToolVersion: toolVersion})
	if *debugLog != "" {
		if err := rec.StreamTo(*debugLog); err != nil {
			fmt.Fprintf(stderr, "error: --debug-log: %v\n", err)
			return 2
		}
	}
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	selectionFlags := explicit["usb-app"] || explicit["usb-apps"] || explicit["usb-default"] ||
		explicit["atomicstack-timezone"] || explicit["atomicstack-ntp"] || explicit["internal-app"] || explicit["toolbox"] || explicit["mcu-update"] || explicit["mcu-clock"] ||
		explicit["wifi-ssid"] || explicit["wifi-replace"] || explicit["wifi-password-file"] || explicit["wifi-open"] ||
		explicit["ssh-key"] || explicit["ssh-generate-drive-key"] || explicit["awtrix-version"] || explicit["awtrix-web-update"] || explicit["rootfs"]
	guided := !*nonInteractive && !selectionFlags && !*asJSON && setupIsTerminal()
	mode := "unattended"
	if guided {
		mode = "guided"
	}
	rec.Add(runlog.Record{Component: "setup", Target: "host", Step: "start", Outcome: runlog.OutcomeInfo,
		Values: map[string]string{"mode": mode, "os": runtime.GOOS, "arch": runtime.GOARCH,
			"experimental": strconv.FormatBool(*experimental)}})

	read := lineReader(stdin)
	apps, appDefault, err := usbAppsFromFlags(explicit, *usbApp, *usbApps, *usbDefault)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		_ = rec.Close()
		return 2
	}
	sel := installer.Selection{
		USBApps: apps, USBDefault: appDefault, InternalApp: installer.InternalAppChoice(*internalApp),
		Toolbox: installer.ToolboxTarget(*toolbox), MCUUpdate: *mcu, MCUClock: strings.TrimSpace(*mcuClock), Rootfs: strings.TrimSpace(*rootfs), Experimental: *experimental,
		AtomicstackTimezone: strings.TrimSpace(*atomicTZ), AtomicstackNTP: strings.TrimSpace(*atomicNTP),
		WifiSSID: *wifiSSID, WifiReplace: *wifiReplace,
		AwtrixWebUpdate: strings.TrimSpace(*awtrixWebUpdate), AwtrixVersion: strings.TrimSpace(*awtrixVersion),
	}
	// An unattended Atomicstack install defaults to this computer's zone.
	if sel.HasUSBApp(installer.USBAppAtomic) && !explicit["atomicstack-timezone"] {
		sel.AtomicstackTimezone = setupHostTimezone()
	}
	if *wifiSSID != "" || *wifiOpen || *wifiPwFile != "" {
		pw, err := wifiPasswordFromFlags(*wifiSSID, *wifiPwFile, *wifiOpen, read)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			_ = rec.Close()
			return 2
		}
		sel.WifiPassword = pw
	}
	defer func() { sel.WifiPassword.Zero() }()
	if sel.AwtrixWebUpdate == installer.AwtrixWebUpdateOn {
		fmt.Fprintln(stderr, awtrixWebUpdateWarning)
	}
	var sshKeys []installer.SSHPublicKey
	var drive *installer.DriveSSHKey
	if *driveKey || (guided && *usbVolume != "") {
		if *usbVolume == "" {
			fmt.Fprintln(stderr, "error: --ssh-generate-drive-key needs --usb-volume (the key is saved on the drive)")
			_ = rec.Close()
			return 2
		}
		if explicit["ssh-key"] {
			fmt.Fprintln(stderr, "error: --ssh-key and --ssh-generate-drive-key cannot be combined")
			_ = rec.Close()
			return 2
		}
		d, err := installer.PrepareDriveSSHKey(*usbVolume)
		if err != nil && *driveKey {
			fmt.Fprintf(stderr, "error: --ssh-generate-drive-key: %v\n", err)
			_ = rec.Close()
			return 2
		}
		drive = d // guided: offered as a choice only when it could be prepared
	}
	if *driveKey {
		sel.SSHKey, sshKeys = drive.Public.Line, []installer.SSHPublicKey{drive.Public}
		fmt.Fprintln(stderr, "Warning: "+installer.DriveKeyWarning)
	} else if explicit["ssh-key"] {
		k, err := installer.LoadSSHPublicKey(*sshKey)
		if err != nil {
			fmt.Fprintf(stderr, "error: --ssh-key: %v\n", err)
			_ = rec.Close()
			return 2
		}
		if k.FromPrivate {
			fmt.Fprintf(stderr, "Using the public key %s; the private key is never copied.\n", displayPath(k.Path))
		}
		sel.SSHKey, sshKeys = k.Line, []installer.SSHPublicKey{k}
	} else if guided {
		if home, err := setupHomeDir(); err == nil {
			sshKeys, _ = installer.FindSSHPublicKeys(home)
		}
		if drive != nil {
			sshKeys = append(sshKeys, drive.Public)
		}
	}
	// A default app that is already on the drive needs the drive's app list.
	if *usbVolume != "" {
		if installed, err := installer.ReadInstalledUSBApps(*usbVolume); err != nil {
			fmt.Fprintf(stderr, "warning: %v; only apps installed in this run can be the default\n", err)
		} else {
			sel.InstalledUSBApps = installed
		}
		if st, err := installer.ReadMCUStatus(*usbVolume); err != nil {
			fmt.Fprintf(stderr, "warning: %v; the microphone chip state is unknown\n", err)
		} else {
			sel.MCUStatus = st
		}
	}
	rc := runSetupFlow(ctx, rec, setupFlow{
		guided: guided, dryRun: *dryRun, volume: *usbVolume, asJSON: *asJSON, read: read, stdout: stdout, stderr: stderr,
		sel: sel, sshKeys: sshKeys, driveKey: drive, timezone: setupHostTimezone(),
	})

	if err := rec.Close(); err != nil {
		// Reported separately from the setup result.
		fmt.Fprintf(stderr, "warning: debug log: %v\n", err)
	}
	if guided && *debugLog == "" {
		offerSaveDebugLog(rec, read, stderr)
	}
	return rc
}

// internalStorageFlag explains, before anything else runs, why a selection
// that writes the clock's internal storage is not a USB setup choice.
func internalStorageFlag(toolbox, internalApp string) string {
	switch installer.ToolboxTarget(toolbox) {
	case installer.ToolboxStock:
		return "--toolbox stock: USB setup only writes the USB drive. Install nshbox on the clock's internal storage over Wi-Fi with `tc002-tool toolbox install --host <ip>` (or Software on the clock in TC002 Setup)."
	case installer.ToolboxBoth:
		return "--toolbox both: USB setup only writes the USB drive. Use --toolbox usb here, then `tc002-tool toolbox install --host <ip>` for the clock's internal storage (or Software on the clock in TC002 Setup)."
	}
	if installer.InternalAppChoice(internalApp) == installer.InternalAppAtomic {
		return "--internal-app atomicstack: USB setup does not change the clock's internal app. Install internal Atomicstack over Wi-Fi with `tc002-tool internal install --host <ip> --build --experimental` (or Software on the clock in TC002 Setup)."
	}
	return ""
}

type setupFlow struct {
	guided, dryRun, asJSON bool
	read                   func() (string, error)
	stdout, stderr         io.Writer
	sel                    installer.Selection
	volume                 string
	// sshKeys are the keys offered in guided mode, or the --ssh-key key; they
	// map a selected key back to its private key for the next-step hint.
	sshKeys []installer.SSHPublicKey
	// driveKey is the clock-only key offered or chosen; it is saved on the
	// drive only when the selection uses it and staging goes ahead.
	driveKey *installer.DriveSSHKey
	// timezone is the suggested Atomicstack time zone in guided mode.
	timezone string
}

// setupHostTimezone detects this computer's time zone; tests replace it.
var setupHostTimezone = installer.HostTimezone

// usbAppsFromFlags turns --usb-apps/--usb-default, or the --usb-app alias,
// into the selection's apps and default app. Values are validated later by
// Selection.Validate, except for the list syntax.
func usbAppsFromFlags(explicit map[string]bool, alias, list, def string) ([]installer.USBAppChoice, installer.USBDefaultChoice, error) {
	if explicit["usb-app"] {
		if explicit["usb-apps"] {
			return nil, "", errors.New("--usb-app and --usb-apps cannot be combined; use --usb-apps with --usb-default")
		}
		var apps []installer.USBAppChoice
		d := installer.USBDefaultChoice(def)
		switch installer.USBAppChoice(alias) {
		case installer.USBAppAwtrix, installer.USBAppAtomic:
			apps = []installer.USBAppChoice{installer.USBAppChoice(alias)}
			if !explicit["usb-default"] {
				d = installer.USBDefaultChoice(alias)
			}
		case installer.USBAppStock:
			if !explicit["usb-default"] {
				d = installer.USBDefaultKeep
			}
		default:
			return nil, "", fmt.Errorf("unknown --usb-app %q (stock|awtrix|atomicstack)", alias)
		}
		return apps, d, nil
	}
	apps := []installer.USBAppChoice{}
	switch l := strings.TrimSpace(list); l {
	case "", "none":
	default:
		for _, a := range strings.Split(l, ",") {
			a = strings.TrimSpace(a)
			if a == "" || a == "none" {
				return nil, "", fmt.Errorf("--usb-apps %q: list awtrix and/or atomicstack separated by commas, or none", list)
			}
			apps = append(apps, installer.USBAppChoice(a))
		}
	}
	return apps, installer.USBDefaultChoice(def), nil
}

func runSetupFlow(ctx context.Context, rec *runlog.Recorder, f setupFlow) int {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var (
		p   *installer.SetupPreview
		sel = f.sel
		err error
	)
	defer func() { sel.WifiPassword.Zero() }()
	if f.guided {
		sel, p, err = setupDeps().Guided(ctx, rec, &cliPrompter{in: f.read, out: f.stderr}, f.sel, f.sshKeys, f.timezone)
	} else {
		end := rec.Step("setup", "host", "validate")
		sel = sel.Normalize()
		err = sel.Validate()
		end(err)
		if err != nil {
			fmt.Fprintf(f.stderr, "error: %v\n", err)
			return 2
		}
		if !f.dryRun && f.volume == "" {
			// Report before contacting the network: nothing can be staged.
			end := rec.Step("setup", "host", "stage")
			end(fmt.Errorf("%w: --usb-volume is required", installer.ErrInvalidSelection))
			fmt.Fprintln(f.stderr, "error: --usb-volume PATH (the mounted TC002BOOT drive) is required unless --dry-run is given")
			return 2
		}
		p, err = setupDeps().Preview(ctx, rec, sel)
	}
	if errors.Is(err, installer.ErrGuidedCancelled) || errors.Is(err, context.Canceled) {
		fmt.Fprintln(f.stderr, "Setup cancelled. Nothing was changed.")
		return 1
	}
	if err != nil {
		fmt.Fprintf(f.stderr, "error: %v\n", err)
		if errors.Is(err, installer.ErrInvalidSelection) || errors.Is(err, installer.ErrInvalidAnswer) {
			return 2
		}
		return 1
	}
	setupflow.RecordSelection(rec, p)
	if f.asJSON {
		_ = jsonEncoder(f.stdout).Encode(p)
	} else {
		printPreview(f.stdout, p)
	}
	if f.dryRun {
		return 0
	}
	if f.guided {
		if f.volume == "" {
			end := rec.Step("setup", "host", "stage")
			end(fmt.Errorf("%w: --usb-volume was not given", installer.ErrInvalidSelection))
			fmt.Fprintln(f.stderr, "Your selection was reviewed. To write it to the USB drive, run again with --usb-volume PATH (the mounted TC002BOOT drive). Nothing was changed.")
			return 2
		}
		fmt.Fprintf(f.stderr, "\nWrite these packages to %s? [y/N] ", f.volume)
		line, _ := f.read()
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			end := rec.Step("setup", "host", "confirm")
			end(installer.ErrConfirmationDeclined)
			fmt.Fprintln(f.stderr, "Nothing was written.")
			return 1
		}
	}
	return stageToVolume(ctx, rec, f, p)
}

// stageToVolume writes the verified packages and the provisioning request.
func stageToVolume(ctx context.Context, rec *runlog.Recorder, f setupFlow, p *installer.SetupPreview) int {
	err := setupDeps().Stage(ctx, rec, f.volume, p, f.driveKey, func(_, msg string, _, _ int64) { fmt.Fprintln(f.stderr, msg) })
	if err != nil {
		fmt.Fprintf(f.stderr, "error: %v\n", err)
		if errors.Is(err, installer.ErrInvalidSelection) {
			return 2
		}
		return 1
	}
	sel := p.Selection
	printStageNextSteps(f.stderr, sel)
	if p.SSHKey != nil {
		printSSHNextSteps(f.stderr, p.SSHKey, setupflow.IdentityFor(f.sshKeys, sel.SSHKey))
	}
	return 0
}

// printStageNextSteps tells the user how the staged apps are applied. An
// SSH-key-only stage prints its own steps instead.
func setupDeps() setupflow.Deps {
	return setupflow.Deps{Resolver: setupResolver, Client: setupStageClient, VerifyVolume: setupVerifyVolume, HomeDir: setupHomeDir, HostTimezone: setupHostTimezone, ToolVersion: toolVersion}
}
func printStageNextSteps(w io.Writer, sel installer.Selection) {
	for _, step := range setupflow.StageNextSteps(sel) {
		fmt.Fprintln(w, step)
	}
}
func printSSHNextSteps(w io.Writer, k *installer.SSHKeySummary, identity string) {
	fmt.Fprintf(w, "\nSSH key staged (%s %s). Next steps:\n", k.Type, k.Fingerprint)
	for i, step := range setupDeps().SSHNextSteps(k, identity) {
		fmt.Fprintf(w, "  %d. %s\n", i+1, step)
	}
}
func displayPath(p string) string { return setupDeps().DisplayPath(p) }

func printPreview(w io.Writer, p *installer.SetupPreview) {
	fmt.Fprintf(w, "Setup preview (no device writes)\n")
	fmt.Fprintf(w, "  USB boot:       %s\n  Unplugged boot: %s\n", p.USBBoot, p.UnpluggedBoot)
	for _, d := range p.Destinations {
		fmt.Fprintf(w, "  [%s] %s -> %s", d.Target, d.What, d.Path)
		if d.Note != "" {
			fmt.Fprintf(w, " (%s)", d.Note)
		}
		fmt.Fprintln(w)
	}
	for _, a := range p.Packages {
		fmt.Fprintf(w, "  package %s %s: %s, %d bytes, sha256 %s\n", a.Repo, a.Tag, a.AssetName, a.Size, a.SHA256)
	}
	fmt.Fprintf(w, "  Download total: %d bytes\n", p.DownloadBytes)
	for _, m := range p.Media {
		fmt.Fprintf(w, "  Requires: %s\n", m)
	}
	for _, n := range p.Warnings {
		fmt.Fprintf(w, "  Note: %s\n", n)
	}
}

// readSecretLine reads one line without echo. On a terminal it uses
// term.ReadPassword; otherwise (piped input, tests) it reads a line.
var readSecretLine = func(read func() (string, error)) ([]byte, error) {
	if setupIsTerminal() {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return b, err
	}
	line, err := read()
	if err != nil && line == "" && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return []byte(strings.TrimRight(line, "\r\n")), nil
}

// wifiPasswordFromFlags resolves the password for --wifi-ssid without ever
// accepting it on the command line: --wifi-password-file, then the
// TC002_WIFI_PASSWORD environment variable, then a no-echo terminal prompt.
// An empty password needs the explicit --wifi-open.
func wifiPasswordFromFlags(ssid, file string, open bool, read func() (string, error)) (installer.Secret, error) {
	if ssid == "" {
		return installer.Secret{}, errors.New("--wifi-password-file and --wifi-open need --wifi-ssid")
	}
	env, haveEnv := os.LookupEnv("TC002_WIFI_PASSWORD")
	if open {
		if file != "" || (haveEnv && env != "") {
			return installer.Secret{}, errors.New("--wifi-open cannot be combined with a Wi-Fi password")
		}
		return installer.Secret{}, nil
	}
	var pw []byte
	switch {
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return installer.Secret{}, fmt.Errorf("--wifi-password-file: %w", err)
		}
		if len(raw) > 4096 {
			clear(raw)
			return installer.Secret{}, errors.New("--wifi-password-file: file is too large")
		}
		line, _, _ := bytes.Cut(raw, []byte("\n"))
		pw = append([]byte(nil), bytes.TrimSuffix(line, []byte("\r"))...)
		clear(raw)
	case haveEnv && env != "":
		pw = []byte(env)
	case setupIsTerminal():
		fmt.Fprintf(os.Stderr, "Wi-Fi password for the clock (not shown): ")
		b, err := readSecretLine(read)
		if err != nil {
			return installer.Secret{}, errors.New("could not read the Wi-Fi password")
		}
		pw = b
	default:
		return installer.Secret{}, errors.New("--wifi-ssid needs a password: use --wifi-password-file, TC002_WIFI_PASSWORD, a terminal prompt, or --wifi-open")
	}
	if len(pw) == 0 {
		return installer.Secret{}, errors.New("the Wi-Fi password is empty; pass --wifi-open for an open network")
	}
	return installer.NewSecret(pw), nil
}

// cliPrompter renders installer.Question on a terminal. A GUI renders the
// same Question as a radio-button page.
type cliPrompter struct {
	in  func() (string, error)
	out io.Writer
}

// AskText asks for free text; a secret answer is read without echo.
func (c *cliPrompter) AskText(_ context.Context, q installer.TextQuestion) (installer.Secret, error) {
	fmt.Fprintf(c.out, "\n%s\n", q.Title)
	if q.Help != "" {
		fmt.Fprintf(c.out, "  %s\n", q.Help)
	}
	if q.Error != "" {
		fmt.Fprintf(c.out, "  %s\n", q.Error)
	}
	if q.Secret {
		fmt.Fprint(c.out, "Password (b = back): ")
		b, err := readSecretLine(c.in)
		if err != nil {
			return installer.Secret{}, installer.ErrGuidedCancelled
		}
		if string(b) == "b" {
			return installer.Secret{}, installer.ErrGuidedBack
		}
		return installer.NewSecret(b), nil
	}
	prompt := q.Prompt
	if prompt == "" {
		prompt = "Answer"
	}
	if q.Default != "" {
		prompt += " [" + q.Default + "]"
	}
	fmt.Fprintf(c.out, "%s (b = back, q = quit): ", prompt)
	line, err := c.in()
	if err != nil && line == "" {
		return installer.Secret{}, installer.ErrGuidedCancelled
	}
	line = strings.TrimRight(line, "\r\n")
	switch strings.ToLower(line) {
	case "q", "quit":
		return installer.Secret{}, installer.ErrGuidedCancelled
	case "b", "back":
		return installer.Secret{}, installer.ErrGuidedBack
	}
	return installer.NewSecret([]byte(line)), nil
}

func (c *cliPrompter) Ask(_ context.Context, q installer.Question) (string, error) {
	if q.Preview != nil {
		fmt.Fprintln(c.out)
		printPreview(c.out, q.Preview)
	}
	for {
		fmt.Fprintf(c.out, "\n%s\n", q.Title)
		if q.Help != "" {
			fmt.Fprintf(c.out, "  %s\n", q.Help)
		}
		def := 0
		for i, o := range q.Options {
			mark := " "
			if o.Value == q.Default {
				mark, def = "*", i+1
			}
			line := fmt.Sprintf(" %s %d) %s", mark, i+1, o.Label)
			if o.Disabled {
				line += " [unavailable: " + o.Reason + "]"
			} else if o.Description != "" {
				line += " — " + o.Description
			}
			fmt.Fprintln(c.out, line)
		}
		fmt.Fprintf(c.out, "Choose 1-%d [%d], b = back, q = quit: ", len(q.Options), def)
		line, err := c.in()
		if err != nil {
			if errors.Is(err, io.EOF) && line == "" {
				return "", installer.ErrGuidedCancelled
			}
			if line == "" {
				return "", err
			}
		}
		switch s := strings.ToLower(strings.TrimSpace(line)); s {
		case "q", "quit":
			return "", installer.ErrGuidedCancelled
		case "b", "back":
			return "", installer.ErrGuidedBack
		case "":
			if def > 0 {
				return q.Options[def-1].Value, nil
			}
		default:
			if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(q.Options) {
				if o := q.Options[n-1]; !o.Disabled {
					return o.Value, nil
				}
				fmt.Fprintln(c.out, "That option is unavailable.")
				continue
			}
		}
		fmt.Fprintln(c.out, "Please enter one of the listed numbers.")
	}
}

// lineReader returns a line reader; os.Stdin shares the package reader so
// piped answers are not swallowed by a discarded buffer (code review L1).
func lineReader(r io.Reader) func() (string, error) {
	if r == os.Stdin {
		return func() (string, error) { return stdinReader.ReadString('\n') }
	}
	br := bufio.NewReader(r)
	return func() (string, error) { return br.ReadString('\n') }
}

// offerSaveDebugLog backs the guided "Save debug log" choice at the end of a
// run (completion, failure or cancellation). It needs no device connection.
func offerSaveDebugLog(rec *runlog.Recorder, read func() (string, error), stderr io.Writer) {
	fmt.Fprint(stderr, "\nSave debug log? It contains step names, choices, package versions and checksums only\n"+
		"(no addresses, device IDs, Wi-Fi names, paths or passwords). Enter a new file path, or press Enter to skip: ")
	line, _ := read()
	path := strings.TrimSpace(line)
	if path == "" {
		return
	}
	if err := rec.SaveAs(path); err != nil {
		fmt.Fprintf(stderr, "warning: debug log not saved: %v\n", err)
		return
	}
	fmt.Fprintf(stderr, "Debug log saved to %s\n", path)
}
