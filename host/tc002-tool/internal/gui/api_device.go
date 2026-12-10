package gui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"tc002-tool/internal/adb"
	deviceassets "tc002-tool/internal/assets"
	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/lanscan"
	"tc002-tool/internal/resimage"
	"tc002-tool/internal/switcher"
)

func init() {
	Register("device.backups", listBackups)
	Register("device.password", setSwitcherPassword)
	Register("device.status", deviceStatus)
	Register("device.plan", devicePlan)
	Register("device.backup", deviceBackup)
	Register("device.install", deviceInstall)
	Register("device.upgradeStage1", deviceUpgradeStage1)
	Register("device.ramUnlock", deviceRamUnlock)
	Register("device.uninstall", deviceUninstall)
	Register("device.restoreBlock4", deviceRestoreBlock4)
	Register("device.ramlog", deviceRamlog)
	Register("device.saveText", saveText)
	Register("device.openFolder", openBackupFolder)
	Register("device.openLocalNetwork", openLocalNetworkSettings)
	Register("device.openAppManagement", openAppManagementSettings)
}

// mtd0Size is the TC002 BOOT0 partition size (platform/tc002-dualboot/env.h
// MTD0_SIZE). An uploaded mtd0 backup must be exactly this long.
const mtd0Size = 0x50000

// configureInstaller lets tests substitute the transport, assets and timings.
var configureInstaller = func(*installer.Config) {}

// openCommand returns the command that shows path in the file manager. On
// macOS a folder named *.app is an application bundle that `open` would
// launch, so the folder is revealed in Finder (`open -R`) instead.
func openCommand(goos, path string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{"-R", path}
	case "windows":
		return "explorer", []string{path}
	}
	return "xdg-open", []string{path}
}

// openMacPrivacyPane opens a macOS System Settings Privacy & Security pane.
var openMacPrivacyPane = func(pane string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("Privacy & Security settings are only available on macOS")
	}
	cmd := exec.Command("open", "x-apple.systempreferences:com.apple.PrivacySecurity.extension?"+pane)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

func openLocalNetworkSettings(_ context.Context, _ *Session, _ json.RawMessage) (any, error) {
	if err := openMacPrivacyPane("Privacy_LocalNetwork"); err != nil {
		return nil, err
	}
	return map[string]bool{"opened": true}, nil
}

func openAppManagementSettings(_ context.Context, _ *Session, _ json.RawMessage) (any, error) {
	if err := openMacPrivacyPane("Privacy_AppBundles"); err != nil {
		return nil, err
	}
	return map[string]bool{"opened": true}, nil
}

// openPath shows a folder in the system file manager.
var openPath = func(path string) error {
	name, args := openCommand(runtime.GOOS, path)
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// newInstaller builds an engine whose progress and confirmations go to the UI.
func newInstaller(s *Session, addr string) *installer.Installer {
	return newInstallerProgress(s, addr, s.Progress)
}

// newInstallerProgress is newInstaller with a progress callback that may also
// mark critical steps.
func newInstallerProgress(s *Session, addr string, progress installer.ProgressCallback) *installer.Installer {
	cfg := installer.Config{Addr: addr, OnProgress: progress, Confirm: s.Confirm, Rediscover: rediscover(s)}
	configureInstaller(&cfg)
	return installer.New(cfg)
}

// lanScan finds ADB on the local networks; tests replace it.
var lanScan = lanscan.Scan

// lanScanInterval spaces network scans while a restarted clock is awaited.
const lanScanInterval = 15 * time.Second

// rediscover lists where a restarted clock may be: the addresses the user
// entered while waiting, then the responders of a LAN scan. The engine
// accepts only an address where the same clock answers.
func rediscover(s *Session) func(context.Context) ([]string, error) {
	scan := lanscan.Every(lanScanInterval, func(ctx context.Context) ([]string, error) { return lanScan(ctx) })
	return func(ctx context.Context) ([]string, error) {
		found, err := scan(ctx)
		return append(s.candidateList(), found...), err
	}
}

// flashWrite runs an engine call that writes the clock's flash as a critical
// step: no cancel and no idle shutdown until it returns. The maintenance
// screen hides Cancel for these calls too.
func flashWrite(s *Session, write func() error) error {
	return s.Critical("", write)
}

// installStages maps Install's engine steps to the install screen's stepper
// (web/screens/install.js STEP_OF). Stage 3 writes the clock's flash: the
// screen hides Cancel there, and the server refuses cancel and idle shutdown.
var installStages = map[string]int{"backup": 2, "stage1": 3, "install": 3, "switcher": 3, "recovery": 3, "verify": 4}

const installWriteStage = 3

// installProgress forwards Install's progress and keeps the critical state
// in step with the stepper, which only moves forward.
func installProgress(s *Session) installer.ProgressCallback {
	var mu sync.Mutex
	stage := 0
	return func(e installer.ProgressEvent) {
		mu.Lock()
		if n, ok := installStages[e.Step]; ok && n > stage {
			stage = n
			// Mark the step before the UI hears of it.
			s.setCritical(n == installWriteStage, "")
		}
		mu.Unlock()
		s.Progress(e)
	}
}

// decodeArgs parses a request strictly: unknown fields are an error.
func decodeArgs(args json.RawMessage, dest any) error {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(dest); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}
	return nil
}

var hostLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// parseClockAddr validates an IP address or host name with an optional port
// and returns host:port (ADB's port 5555 by default).
func parseClockAddr(raw string) (string, error) {
	bad := &friendlyError{message: "Enter the clock's IP address, for example 192.168.1.50.", code: "bad_address", err: fmt.Errorf("invalid clock address %q", raw)}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 260 {
		return "", bad
	}
	host, port := raw, "5555"
	if h, p, err := net.SplitHostPort(raw); err == nil {
		host, port = h, p
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", bad
		}
	} else if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		host = raw[1 : len(raw)-1]
	} else if strings.HasPrefix(raw, "[") || strings.Count(raw, ":") == 1 {
		return "", bad
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
			return "", bad
		}
		return net.JoinHostPort(ip.String(), port), nil
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	numeric := true
	for _, label := range labels {
		if !hostLabel.MatchString(label) {
			return "", bad
		}
		if _, err := strconv.Atoi(label); err != nil {
			numeric = false
		}
	}
	if numeric || len(host) > 253 {
		return "", bad // a malformed IP address such as 192.168.1
	}
	return net.JoinHostPort(host, port), nil
}

// friendlyError carries a plain-language message for the UI; Error returns
// the technical detail.
type friendlyError struct {
	message, code string
	err           error
}

func (e *friendlyError) Error() string       { return e.err.Error() }
func (e *friendlyError) Unwrap() error       { return e.err }
func (e *friendlyError) UserMessage() string { return e.message }
func (e *friendlyError) Code() string        { return e.code }

// Error codes the frontend acts on.
const (
	codeResRestoreNeeded    = "res_restore_needed"
	codeBlock4RestoreNeeded = "block4_restore_needed"
)

// explain wraps an engine error with a plain-language message.
func explain(err error) error {
	if err == nil {
		return nil
	}
	var done *friendlyError
	if errors.As(err, &done) {
		return err
	}
	text := err.Error()
	wrap := func(code, message string) error { return &friendlyError{message: message, code: code, err: err} }
	var netErr net.Error
	var connErr *adb.ConnectError
	switch {
	case errors.Is(err, installer.ErrResRestoreNeeded):
		return wrap(codeResRestoreNeeded, "Writing the internal interface failed part-way and the clock restarted. When it is reachable again, run Restore now with this clock's backup.")
	case errors.Is(err, installer.ErrResOutcomeUnknown):
		return wrap("res_unknown", "The clock writes and restarts on its own, but it did not report back. Keep it powered, wait until it is back on the network, reconnect, and check its interface. If it does not start normally, run Restore with this clock's backup.")
	case errors.Is(err, context.Canceled):
		return wrap("cancelled", "Cancelled. Steps that already finished, such as a saved backup, are kept.")
	case errors.Is(err, installer.ErrConfirmationDeclined):
		return wrap("declined", "You cancelled the confirmation, so that step did not run.")
	case errors.Is(err, installer.ErrSoftbootActive):
		return wrap("softboot", "The clock is running the USB system. Unplug the USB drive, restart the clock so it starts its stock firmware, then try again. Nothing was changed.")
	case errors.Is(err, installer.ErrUnsupportedState):
		return wrap("unsupported_state", "The clock is in a state this app does not change, so nothing was written. Check its status on the Connect page. If an earlier install failed, see Maintenance › Recovery.")
	case errors.Is(err, installer.ErrUbootTailViolation):
		return wrap("uboot_tail", "The safety check failed: the planned change would touch U-Boot code. Nothing was written.")
	case errors.Is(err, deviceassets.ErrPlaceholderAssets):
		return wrap("no_assets", "This build of the app does not include the programs it copies to the clock. Download a release build.")
	case errors.Is(err, installer.ErrToolboxNotOurs):
		return wrap("toolbox_not_ours", "The clock has a link or a different file at "+installer.StockToolboxPath+", so this app left it alone. Remove or rename it on the clock if you want this app to manage the tools.")
	case errors.Is(err, packages.ErrDigestMismatch):
		return wrap("download_mismatch", "The download did not match the reviewed release, so nothing was sent to the clock. Try again later.")
	case errors.Is(err, installer.ErrResImage):
		return wrap("res_image", "The selected image failed its checks. Nothing was sent to the clock.")
	case errors.Is(err, installer.ErrNoStockResBackup):
		return wrap("no_res_backup", "No verified backup of this clock's internal interface was found. Make a backup on the Install page first; it saves mtd3-res.bin.")
	case errors.Is(err, resimage.ErrInput):
		return wrap("res_build", "The backup or the Atomicstack release could not be used to build the image. Nothing was sent to the clock.")
	case errors.Is(err, installer.ErrResMountFailed):
		return wrap("res_mount_failed", "The clock could not read the built image, so nothing was written. Its interface is unchanged.")
	case strings.Contains(text, "res unchanged"), strings.Contains(text, "nothing was written and the stock UI keeps running"):
		return wrap("res_unchanged", "The internal interface was not changed. The clock restarts into its previous interface if it had stopped it.")
	case strings.Contains(text, "host restore-block4 succeeded"):
		return wrap("block4_restored", "The boot settings failed their check after writing, so the original settings were written back from your backup. The clock keeps its stock firmware.")
	case strings.Contains(text, "host restore-block4 recovery failed"):
		return wrap(codeBlock4RestoreNeeded, "Writing the boot settings failed and they could not be put back automatically. Keep the clock powered and run Restore boot settings in Maintenance › Recovery now.")
	case errors.As(err, &connErr), errors.As(err, &netErr):
		return wrap("unreachable", "Could not reach the clock. Check the IP address, that the clock runs its stock firmware and that it is on the same network as this computer. AWTRIX NG closes port 5555.")
	}
	return wrap("failed", "The operation did not finish.")
}

type addrRequest struct{ Addr string }

func deviceStatus(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req addrRequest
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	st, err := newInstaller(s, addr).Status(ctx)
	return st, explain(err)
}

func devicePlan(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req struct {
		Addr      string
		UnlockRAM bool
	}
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	plan, err := newInstaller(s, addr).Plan(ctx, installer.PlanOptions{UnlockRAM: req.UnlockRAM})
	return plan, explain(err)
}

type backupView struct {
	Dir      string `json:"dir"`
	DeviceID string `json:"deviceId"`
	Files    int    `json:"files"`
}

func viewOf(m *backup.Manifest) *backupView {
	if m == nil {
		return nil
	}
	return &backupView{m.Dir, m.DeviceID, len(m.Files)}
}

func deviceBackup(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req addrRequest
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	m, err := newInstaller(s, addr).Backup(ctx, "")
	if err != nil {
		return nil, explain(err)
	}
	return viewOf(m), nil
}

type installView struct {
	Backup   *backupView             `json:"backup"`
	Plan     *installer.PlanResult   `json:"plan"`
	Final    *installer.StatusResult `json:"final"`
	Rebooted bool                    `json:"rebooted"`
	// NewAddr is the clock's address after the restart when it changed.
	NewAddr string `json:"newAddr,omitempty"`
}

func deviceInstall(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req struct {
		Addr           string
		UnlockRAM      bool
		SwitcherVolume string
		Password       secretBytes
		Repeat         secretBytes
	}
	err := decodeArgs(args, &req)
	clear(args)
	defer clear(req.Password)
	defer clear(req.Repeat)
	if err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	opts := installer.InstallOptions{UnlockRAM: req.UnlockRAM}
	if req.SwitcherVolume != "" || len(req.Password) > 0 || len(req.Repeat) > 0 {
		if err := checkSwitcherRequest(ctx, req.SwitcherVolume, req.Password, req.Repeat); err != nil {
			return nil, err
		}
		opts.SwitcherVolume, opts.SwitcherPassword = req.SwitcherVolume, req.Password
	}
	res, err := newInstallerProgress(s, addr, installProgress(s)).Install(ctx, opts)
	if err != nil {
		err = explain(err)
		if res != nil && res.Backup != nil {
			var f *friendlyError
			if errors.As(err, &f) {
				f.message += " Your backup is saved in " + res.Backup.Dir + "."
			}
		}
		return nil, err
	}
	return installView{viewOf(res.Backup), res.Plan, res.FinalStatus, res.Rebooted, res.NewAddr}, nil
}

// checkSwitcherRequest validates an optional switcher password before any
// device access: a mounted TC002BOOT volume and two matching valid passwords.
func checkSwitcherRequest(ctx context.Context, volume string, password, repeat []byte) error {
	if !bytes.Equal(password, repeat) {
		return &friendlyError{message: "The two passwords differ.", code: "switcher", err: errors.New("the two passwords differ")}
	}
	if volume == "" {
		return &friendlyError{message: "Select the mounted TC002BOOT drive for the switcher password.", code: "switcher", err: errors.New("switcher volume missing")}
	}
	if err := switcher.ValidatePassword(password); err != nil {
		return &friendlyError{message: "Choose a different switcher password: " + err.Error(), code: "switcher", err: err}
	}
	roots, err := volumeCandidates(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(roots, volume) {
		return &friendlyError{message: "Select a TC002BOOT drive that is currently mounted.", code: "switcher", err: fmt.Errorf("%s is not a mounted TC002BOOT volume", volume)}
	}
	return nil
}

func deviceUpgradeStage1(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req addrRequest
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	confirmed, err := s.Confirm(installer.ConfirmRequest{
		Kind: ConfirmStage1Upgrade, Title: "Update the boot helper",
		Message: "Replace the boot helper on the clock at " + addr + " with the version in this app?",
	})
	if err != nil {
		return nil, explain(err)
	}
	if !confirmed {
		return nil, explain(installer.ErrConfirmationDeclined)
	}
	if err := ctx.Err(); err != nil {
		return nil, explain(err)
	}
	if err := flashWrite(s, func() error { return newInstaller(s, addr).UpgradeStage1(ctx) }); err != nil {
		return nil, explain(err)
	}
	return "The boot helper was updated. The boot settings were not changed.", nil
}

func deviceRamUnlock(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req struct {
		Addr   string
		Enable bool
	}
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	if err := flashWrite(s, func() error {
		return newInstaller(s, addr).RamUnlock(ctx, installer.RamUnlockOptions{Enable: req.Enable})
	}); err != nil {
		return nil, explain(err)
	}
	if req.Enable {
		return "Extra RAM is turned on for stock mode. It takes effect after the clock restarts.", nil
	}
	return "Extra RAM is turned off for stock mode. It takes effect after the clock restarts.", nil
}

// mtd0Request chooses the mtd0 backup for recovery: a folder in the backup
// directory, or a file uploaded from this computer.
type mtd0Request struct {
	Addr   string
	Backup string
	Upload *struct {
		Name string
		Data []byte
	}
}

func deviceUninstall(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	return withMTD0(ctx, args, func(addr, path string) (any, error) {
		err := flashWrite(s, func() error {
			return newInstaller(s, addr).Uninstall(ctx, installer.UninstallOptions{BackupMTD0Path: path})
		})
		if err != nil {
			return nil, explain(err)
		}
		return "Dual-boot was removed and the original boot settings were restored.", nil
	})
}

func deviceRestoreBlock4(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	return withMTD0(ctx, args, func(addr, path string) (any, error) {
		err := flashWrite(s, func() error {
			return newInstaller(s, addr).RestoreBlock4(ctx, installer.RestoreBlock4Options{BackupMTD0Path: path})
		})
		if err != nil {
			return nil, explain(err)
		}
		return "The boot settings were restored from the backup and verified.", nil
	})
}

func withMTD0(ctx context.Context, args json.RawMessage, run func(addr, path string) (any, error)) (any, error) {
	var req mtd0Request
	err := decodeArgs(args, &req)
	clear(args)
	if err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	switch {
	case req.Backup != "" && req.Upload == nil:
		base, err := backup.BaseDir()
		if err != nil {
			return nil, err
		}
		path, err := backupMTD0(base, req.Backup)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, explain(err)
		}
		return run(addr, path)
	case req.Backup == "" && req.Upload != nil:
		defer clear(req.Upload.Data)
		path, cleanup, err := uploadedMTD0(req.Upload.Data)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		return run(addr, path)
	}
	return nil, &friendlyError{message: "Choose one backup: a saved backup folder or a file from this computer.", code: "backup_choice", err: errors.New("exactly one of backup or upload is required")}
}

// backupMTD0 returns the verified mtd0 file of a backup folder directly
// inside base.
func backupMTD0(base, name string) (string, error) {
	refuse := func(message string, err error) error {
		return &friendlyError{message: message, code: "backup_choice", err: err}
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", refuse("Choose a backup folder from the list.", fmt.Errorf("invalid backup folder %q", name))
	}
	dir := filepath.Join(base, name)
	if err := backup.VerifyDirectory(dir); err != nil {
		return "", refuse("This backup failed its manifest check. Choose a verified backup.", err)
	}
	file, err := listedMTD0(dir)
	if err != nil {
		return "", refuse("This backup has no verified mtd0 file. Choose another backup.", err)
	}
	return filepath.Join(dir, file), nil
}

// listedMTD0 finds the single mtd0-*.bin entry in SHA256SUMS.txt; the
// caller has already verified every listed file.
func listedMTD0(dir string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "SHA256SUMS.txt"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	var found []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.HasPrefix(fields[1], "mtd0-") && strings.HasSuffix(fields[1], ".bin") {
			found = append(found, fields[1])
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(found) != 1 {
		return "", fmt.Errorf("expected one mtd0 backup in SHA256SUMS.txt, found %d", len(found))
	}
	return found[0], nil
}

// uploadedMTD0 writes an uploaded mtd0 backup to a private temporary file.
func uploadedMTD0(data []byte) (string, func(), error) {
	if len(data) != mtd0Size {
		return "", nil, &friendlyError{
			message: fmt.Sprintf("This file is not an mtd0 backup: it holds %d bytes, an mtd0 backup holds %d. Choose mtd0-BOOT0.bin from this clock's backup.", len(data), mtd0Size),
			code:    "backup_choice",
			err:     fmt.Errorf("uploaded mtd0 size %d, want %d", len(data), mtd0Size),
		}
	}
	dir, err := os.MkdirTemp("", "tc002-mtd0-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	path := filepath.Join(dir, "mtd0-BOOT0.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func deviceRamlog(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req addrRequest
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	text, err := newInstaller(s, addr).RamlogDump(ctx)
	if err != nil {
		return nil, explain(err)
	}
	return struct {
		Text string `json:"text"`
	}{text}, nil
}

// saveText writes a crash log or an operation log to ~/.tc002/logs.
func saveText(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	var req struct{ Kind, Text string }
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"ramlog", "install", "maintenance", "res"}, req.Kind) {
		return nil, errors.New("unknown log kind")
	}
	if len(req.Text) == 0 || len(req.Text) > 4<<20 || !utf8.ValidString(req.Text) {
		return nil, errors.New("the log is empty or too large")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, ".tc002", "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, req.Kind+"-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".txt")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(f, req.Text); err != nil {
		f.Close()
		return nil, err
	}
	return path, f.Close()
}

// openBackupFolder opens a folder inside the backup directory.
func openBackupFolder(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	var req struct{ Path string }
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	base, err := backup.BaseDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Clean(req.Path)
	if req.Path == "" {
		path = base
	}
	rel, err := filepath.Rel(base, path)
	if err != nil || !filepath.IsAbs(path) || (rel != "." && !filepath.IsLocal(rel)) {
		return nil, errors.New("only folders in the backup directory can be opened")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return nil, errors.New("the backup folder does not exist")
	}
	if err := openPath(path); err != nil {
		return nil, fmt.Errorf("open folder: %w", err)
	}
	return path, nil
}

type backupInfo struct {
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
	MTD0  bool   `json:"mtd0"`
}

func listBackups(ctx context.Context, _ *Session, _ json.RawMessage) (any, error) {
	dir, err := backup.BaseDir()
	if err != nil {
		return nil, err
	}
	return verifiedBackups(ctx, dir)
}

func verifiedBackups(ctx context.Context, dir string) (any, error) {
	items := []backupInfo{}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}
		item := backupInfo{Name: entry.Name()}
		path := filepath.Join(dir, entry.Name())
		if err := backup.VerifyDirectory(path); err != nil {
			item.Error = err.Error()
		} else if _, err := listedMTD0(path); err == nil {
			item.MTD0 = true
		}
		items = append(items, item)
	}
	return struct {
		Directory string       `json:"directory"`
		Items     []backupInfo `json:"items"`
	}{dir, items}, nil
}

func setSwitcherPassword(ctx context.Context, session *Session, args json.RawMessage) (any, error) {
	var req struct {
		Volume           string
		Password, Repeat secretBytes
	}
	err := decodeArgs(args, &req)
	clear(args)
	defer clear(req.Password)
	defer clear(req.Repeat)
	if err != nil {
		return nil, err
	}
	// The same checks as device.install: the volume must be a TC002BOOT
	// drive that is mounted now, not any folder the request names.
	if err := checkSwitcherRequest(ctx, req.Volume, req.Password, req.Repeat); err != nil {
		return nil, err
	}
	if err := switcher.PreflightVolume(req.Volume, false); err != nil {
		return nil, err
	}
	confirmed, err := session.Confirm(installer.ConfirmRequest{
		Kind: ConfirmSwitcherPassword, Title: "Change switcher password",
		Message: "Replace the switcher password on " + req.Volume + "?",
	})
	if err != nil {
		return nil, err
	}
	if !confirmed {
		return nil, installer.ErrConfirmationDeclined
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := switcher.SetPassword(req.Volume, req.Password, false); err != nil {
		return nil, err
	}
	return "Switcher password saved.", nil
}

// secretBytes decodes a JSON string into a byte slice the caller can zero,
// without creating an immutable Go string copy of the secret.
type secretBytes []byte

func (s *secretBytes) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*s = nil
		return nil
	}
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return errors.New("expected a string")
	}
	out := make([]byte, 0, len(b))
	body := b[1 : len(b)-1]
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' {
			out = append(out, c)
			continue
		}
		if i++; i >= len(body) {
			clear(out)
			return errors.New("bad escape")
		}
		switch body[i] {
		case '"', '\\', '/':
			out = append(out, body[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := hex4(body[i+1:])
			if !ok {
				clear(out)
				return errors.New("bad escape")
			}
			i += 4
			if utf16.IsSurrogate(r) && i+2 < len(body) && body[i+1] == '\\' && body[i+2] == 'u' {
				if r2, ok := hex4(body[i+3:]); ok {
					if p := utf16.DecodeRune(r, r2); p != utf8.RuneError {
						r = p
						i += 6
					}
				}
			}
			out = utf8.AppendRune(out, r)
		default:
			clear(out)
			return errors.New("bad escape")
		}
	}
	*s = out
	return nil
}

func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range b[:4] {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			r |= rune(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return r, true
}
