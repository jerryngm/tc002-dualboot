package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tc002-tool/internal/adb"
	"tc002-tool/internal/assets"
	"tc002-tool/internal/backup"
	"tc002-tool/internal/switcher"
)

const (
	remoteDualbootPath = "/tmp/tc002-dualboot"
	remoteStage1Path   = "/tmp/stage1"
	remoteBackupPath   = "/tmp/mtd0.bak"
)

// Sentinel errors returned by Installer operations.
var (
	ErrSoftbootActive       = errors.New("installer: device is running under softboot=1; unplug USB and reboot into stock factory mode before modifying NOR")
	ErrUnsupportedState     = errors.New("installer: device state is not eligible for dual-boot modification")
	ErrConfirmationDeclined = errors.New("installer: required safety confirmation was declined or not provided")
	ErrUbootTailViolation   = errors.New("installer: plan reported uboot_tail_invariant=false; refusing to write mtd0")
)

// Transport is the device transport interface satisfied by *adb.Client.
type Transport interface {
	Shell(ctx context.Context, cmd string) (stdout string, exitCode int, err error)
	Push(ctx context.Context, src io.Reader, remotePath string, mode os.FileMode) (int64, error)
	Pull(ctx context.Context, remotePath string, dst io.Writer) (int64, error)
	ExecOrChunkedPull(ctx context.Context, devicePath string, totalSize int64, dst io.Writer, progress func(done, total int64)) (usedFallback bool, err error)
	Close() error
}

// DialFunc opens a Transport connection to addr.
type DialFunc func(ctx context.Context, addr string) (Transport, error)

// AssetLoader loads and validates embedded ARMv7 device binaries.
type AssetLoader func() (*assets.Bundle, error)

// Config configures a GUI-ready Installer instance.
type Config struct {
	Addr             string
	Dial             DialFunc
	LoadAssets       AssetLoader
	OnProgress       ProgressCallback
	Confirm          ConfirmCallback
	Now              func() time.Time
	RebootWait       time.Duration
	ReconnectTimeout time.Duration
	ReconnectPoll    time.Duration
	// ResWriteTimeout bounds the wait for a clock that writes res on its own
	// and restarts (stopping its UI, the write and the restart).
	ResWriteTimeout time.Duration
	// Rediscover, when set, lists candidate addresses (host:port) where the
	// clock may be after a restart gave it a new DHCP lease. While waiting
	// for the clock, the engine asks for them each poll once RediscoverAfter
	// (default 20 s) has passed, and accepts a candidate only when it
	// reports the device_id the clock had before the restart. The address
	// is then reported in a "reconnect" progress event (Addr) and the
	// result's NewAddr. Nil keeps polling the old address only.
	Rediscover      func(ctx context.Context) ([]string, error)
	RediscoverAfter time.Duration
}

// Installer orchestrates all TC002 dual-boot host operations with zero CLI I/O
// dependencies so both cmd/tc002-tool and a future cmd/tc002-gui share it.
type Installer struct {
	cfg      Config
	origAddr string
}

// New constructs an Installer with sensible defaults.
func New(cfg Config) *Installer {
	if cfg.Dial == nil {
		cfg.Dial = func(ctx context.Context, addr string) (Transport, error) {
			return adb.Connect(ctx, addr)
		}
	}
	if cfg.LoadAssets == nil {
		cfg.LoadAssets = assets.Load
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.RebootWait <= 0 {
		cfg.RebootWait = 12 * time.Second
	}
	if cfg.ReconnectTimeout <= 0 {
		cfg.ReconnectTimeout = 90 * time.Second
	}
	if cfg.ReconnectPoll <= 0 {
		cfg.ReconnectPoll = 3 * time.Second
	}
	if cfg.ResWriteTimeout <= 0 {
		cfg.ResWriteTimeout = 10 * time.Minute
	}
	if cfg.RediscoverAfter <= 0 {
		cfg.RediscoverAfter = defaultRediscoverAfter
	}
	return &Installer{cfg: cfg, origAddr: cfg.Addr}
}

// Addr is the clock's current address: the configured one, or where the
// clock was found after a restart.
func (in *Installer) Addr() string { return in.cfg.Addr }

// newAddr returns the clock's address when a restart moved it, else "".
func (in *Installer) newAddr() string {
	if adb.NormalizeAddr(in.cfg.Addr) == adb.NormalizeAddr(in.origAddr) {
		return ""
	}
	return adb.NormalizeAddr(in.cfg.Addr)
}

func (in *Installer) emit(step string, level EventLevel, msg string) {
	in.emitEvent(ProgressEvent{Step: step, Level: level, Message: msg})
}

func (in *Installer) emitEvent(ev ProgressEvent) {
	if in.cfg.OnProgress != nil {
		ev.Timestamp = in.cfg.Now()
		in.cfg.OnProgress(ev)
	}
}

func (in *Installer) emitProgress(step, msg string, current, total int64) {
	if in.cfg.OnProgress != nil {
		in.cfg.OnProgress(ProgressEvent{
			Timestamp: in.cfg.Now(),
			Step:      step,
			Level:     LevelInfo,
			Message:   msg,
			Current:   current,
			Total:     total,
		})
	}
}

func (in *Installer) requireConfirm(req ConfirmRequest, preAccepted bool) error {
	if in.cfg.Confirm != nil {
		ok, err := in.cfg.Confirm(req)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", ErrConfirmationDeclined, req.Kind)
		}
		return nil
	}
	if !preAccepted {
		return fmt.Errorf("%w: %s", ErrConfirmationDeclined, req.Kind)
	}
	return nil
}

// stageAndVerify pushes raw bytes strictly to /tmp/ (never /data) and verifies
// the remote file's SHA-256 on-device before returning.
func (in *Installer) stageAndVerify(ctx context.Context, tr Transport, data []byte, wantSHA string, remotePath string, mode os.FileMode) error {
	if !strings.HasPrefix(remotePath, "/tmp/") {
		return fmt.Errorf("installer: refusing non-/tmp staging path %q", remotePath)
	}
	return in.pushAndVerify(ctx, tr, data, wantSHA, remotePath, mode)
}

// pushAndVerify pushes data to remotePath, makes it executable when mode asks
// for it and verifies the remote file's SHA-256: with sha256sum on the clock
// where it exists, else by reading the file back. Callers restrict the path.
func (in *Installer) pushAndVerify(ctx context.Context, tr Transport, data []byte, wantSHA string, remotePath string, mode os.FileMode) error {
	if wantSHA == "" {
		sum := sha256.Sum256(data)
		wantSHA = hex.EncodeToString(sum[:])
	}
	wantSHA = strings.ToLower(strings.TrimSpace(wantSHA))

	n, err := tr.Push(ctx, bytes.NewReader(data), remotePath, mode)
	if err != nil {
		return fmt.Errorf("push %s: %w", remotePath, err)
	}
	if n != int64(len(data)) {
		return fmt.Errorf("push %s: wrote %d bytes, expected %d", remotePath, n, len(data))
	}

	if mode.Perm()&0o111 != 0 {
		if out, rc, err := tr.Shell(ctx, fmt.Sprintf("chmod 0755 %s", remotePath)); err != nil || rc != 0 {
			return fmt.Errorf("chmod %s failed (rc=%d, err=%v): %s", remotePath, rc, err, out)
		}
	}

	out, rc, err := tr.Shell(ctx, fmt.Sprintf("sha256sum %s", remotePath))
	if err == nil && rc == 0 {
		if gotSHA := parseFirstHexToken(out); gotSHA != "" {
			if gotSHA != wantSHA {
				return fmt.Errorf("on-device sha256 mismatch for %s: got %s, want %s", remotePath, gotSHA, wantSHA)
			}
			return nil
		}
	}

	// Stock TC002 busybox lacks sha256sum (or prints not found); verify via sync:RECV readback.
	in.emit("stage", LevelInfo, fmt.Sprintf("sha256sum unavailable on device for %s; verifying via sync:RECV readback", remotePath))
	var readback bytes.Buffer
	pulled, pullErr := tr.Pull(ctx, remotePath, &readback)
	if pullErr != nil {
		return fmt.Errorf("verify readback for %s failed (sha256sum rc=%d err=%v out=%q): %w", remotePath, rc, err, out, pullErr)
	}
	if pulled != int64(len(data)) {
		return fmt.Errorf("readback size mismatch for %s: got %d bytes, expected %d", remotePath, pulled, len(data))
	}
	gotSum := sha256.Sum256(readback.Bytes())
	gotSHA := hex.EncodeToString(gotSum[:])
	if gotSHA != wantSHA {
		return fmt.Errorf("readback sha256 mismatch for %s: got %s, want %s", remotePath, gotSHA, wantSHA)
	}
	return nil
}

func parseFirstHexToken(out string) string {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		tok := strings.ToLower(fields[0])
		if len(tok) == 64 {
			if _, err := hex.DecodeString(tok); err == nil {
				return tok
			}
		}
	}
	return ""
}

func (in *Installer) connectAndStageDualboot(ctx context.Context) (Transport, *assets.Bundle, error) {
	bundle, err := in.cfg.LoadAssets()
	if err != nil {
		return nil, nil, err
	}
	in.emit("connect", LevelInfo, fmt.Sprintf("Connecting to %s", adb.NormalizeAddr(in.cfg.Addr)))
	tr, err := in.cfg.Dial(ctx, in.cfg.Addr)
	if err != nil {
		return nil, nil, err
	}
	in.emit("stage", LevelInfo, "Staging tc002-dualboot to /tmp/ and verifying SHA-256")
	if err := in.stageAndVerify(ctx, tr, bundle.Dualboot, bundle.DualbootSHA256, remoteDualbootPath, 0o755); err != nil {
		_ = tr.Close()
		return nil, nil, err
	}
	return tr, bundle, nil
}

func runStatus(ctx context.Context, tr Transport) (*StatusResult, error) {
	out, rc, err := tr.Shell(ctx, remoteDualbootPath+" status --json")
	if err != nil {
		return nil, fmt.Errorf("tc002-dualboot status: %w", err)
	}
	if rc != 0 {
		return nil, fmt.Errorf("tc002-dualboot status exited %d: %s", rc, strings.TrimSpace(out))
	}
	var res StatusResult
	if err := json.Unmarshal([]byte(extractJSON(out)), &res); err != nil {
		return nil, fmt.Errorf("parse status --json: %w (raw: %q)", err, out)
	}
	return &res, nil
}

func runPlan(ctx context.Context, tr Transport, unlockRAM bool) (*PlanResult, error) {
	flag := "--keep-ram"
	if unlockRAM {
		flag = "--unlock-ram"
	}
	out, rc, err := tr.Shell(ctx, fmt.Sprintf("%s plan --json %s", remoteDualbootPath, flag))
	if err != nil {
		return nil, fmt.Errorf("tc002-dualboot plan: %w", err)
	}
	if rc != 0 {
		return nil, fmt.Errorf("tc002-dualboot plan exited %d: %s", rc, strings.TrimSpace(out))
	}
	var res PlanResult
	if err := json.Unmarshal([]byte(extractJSON(out)), &res); err != nil {
		return nil, fmt.Errorf("parse plan --json: %w (raw: %q)", err, out)
	}
	return &res, nil
}

func extractJSON(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		s = s[idx:]
	}
	if idx := strings.LastIndexByte(s, '}'); idx >= 0 {
		s = s[:idx+1]
	}
	return s
}

func detectMTDSubdir(ctx context.Context, tr Transport) bool {
	out, rc, err := tr.Shell(ctx, "[ -e /dev/mtd/mtd0 ] && echo SUBDIR || echo ROOT")
	if err != nil || rc != 0 {
		return true
	}
	return strings.Contains(out, "SUBDIR")
}

// resolveBackupDir returns a fresh, empty directory for a backup (code review
// H1). With no override it uses the per-device timestamped default. An
// override that is missing or empty is used directly; a non-empty override
// gets a new `<device>-<timestamp>` subdirectory so an earlier (possibly
// factory) backup is never overwritten.
func resolveBackupDir(override, deviceID string, now time.Time) (string, error) {
	var dir string
	if override == "" {
		d, err := backup.TargetDir(deviceID, now)
		if err != nil {
			return "", err
		}
		dir = d
	} else {
		dir = override
		entries, err := os.ReadDir(override)
		switch {
		case err == nil && len(entries) > 0:
			dir = backup.TargetDirIn(override, deviceID, now)
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return "", fmt.Errorf("inspect backup dir %s: %w", override, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", fmt.Errorf("create backup parent %s: %w", filepath.Dir(dir), err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("create backup dir %s: %w", dir, err)
		}
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			return "", fmt.Errorf("inspect backup dir %s: %w", dir, rerr)
		}
		if len(entries) > 0 {
			return "", fmt.Errorf("backup dir %s already contains files; refusing to overwrite an existing backup", dir)
		}
	}
	return dir, nil
}

// writeNewFile creates path with 0600 permissions and fails if it exists.
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (in *Installer) performBackup(ctx context.Context, tr Transport, deviceID, backupDir string) (*backup.Manifest, error) {
	procMTD, rc, err := tr.Shell(ctx, "cat /proc/mtd")
	if err != nil || rc != 0 {
		return nil, fmt.Errorf("read /proc/mtd failed (rc=%d, err=%v)", rc, err)
	}
	allParts, err := backup.ParseProcMTD(procMTD)
	if err != nil {
		return nil, fmt.Errorf("parse /proc/mtd: %w", err)
	}
	reqParts, err := backup.SelectRequiredPartitions(allParts)
	if err != nil {
		return nil, err
	}

	dir, err := resolveBackupDir(strings.TrimSpace(backupDir), deviceID, in.cfg.Now())
	if err != nil {
		return nil, err
	}

	in.emit("backup", LevelWarning, backup.PersonalBackupWarning)
	in.emit("backup", LevelInfo, fmt.Sprintf("Backing up mtd0..mtd5 to %s", dir))

	useSubdir := detectMTDSubdir(ctx, tr)

	manifest := &backup.Manifest{
		Dir:       dir,
		DeviceID:  deviceID,
		Timestamp: in.cfg.Now().UTC().Format(time.RFC3339),
		Files:     make(map[string]string),
		Sizes:     make(map[string]int64),
	}

	// Save /proc/mtd and /proc/cmdline alongside partition dumps.
	procMTDPath := filepath.Join(dir, "proc-mtd.txt")
	if err := writeNewFile(procMTDPath, []byte(procMTD+"\n")); err != nil {
		return nil, err
	}
	if sum, sz, err := backup.VerifyFileSizeAndSHA256(procMTDPath, 0); err == nil {
		manifest.Files["proc-mtd.txt"] = sum
		manifest.Sizes["proc-mtd.txt"] = sz
	}

	if cmdline, rc, err := tr.Shell(ctx, "cat /proc/cmdline"); err == nil && rc == 0 {
		cmdlinePath := filepath.Join(dir, "proc-cmdline.txt")
		if err := writeNewFile(cmdlinePath, []byte(cmdline+"\n")); err == nil {
			if sum, sz, err := backup.VerifyFileSizeAndSHA256(cmdlinePath, 0); err == nil {
				manifest.Files["proc-cmdline.txt"] = sum
				manifest.Sizes["proc-cmdline.txt"] = sz
			}
		}
	}

	for _, part := range reqParts {
		devPath := part.DevicePath(useSubdir)
		fname := part.Filename()
		outPath := filepath.Join(dir, fname)

		f, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create %s: %w", outPath, err)
		}

		usedFallback, pullErr := tr.ExecOrChunkedPull(ctx, devPath, part.Size, f, func(done, total int64) {
			in.emitProgress("backup", fmt.Sprintf("Reading %s (%s)", part.Dev, part.Name), done, total)
		})
		closeErr := f.Close()
		if pullErr != nil {
			return nil, fmt.Errorf("backup %s: %w", devPath, pullErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close %s: %w", outPath, closeErr)
		}
		if usedFallback {
			in.emit("backup", LevelInfo, fmt.Sprintf("%s backed up via 512 KiB dd + sync:RECV fallback", part.Dev))
		}

		sum, sz, err := backup.VerifyFileSizeAndSHA256(outPath, part.Size)
		if err != nil {
			return nil, fmt.Errorf("verify %s: %w", fname, err)
		}
		manifest.Files[fname] = sum
		manifest.Sizes[fname] = sz
		if part.Index == 0 {
			manifest.MTD0Path = outPath
			manifest.MTD0SHA256 = sum
		}
	}

	if err := backup.WriteSHA256Sums(dir, manifest.Files); err != nil {
		return nil, fmt.Errorf("write SHA256SUMS.txt: %w", err)
	}
	if err := backup.VerifyDirectory(dir); err != nil {
		return nil, fmt.Errorf("post-write backup verification failed: %w", err)
	}

	in.emit("backup", LevelSuccess, fmt.Sprintf("Verified mtd0..mtd5 backup + SHA256SUMS.txt in %s", dir))
	return manifest, nil
}

// Status connects, stages tc002-dualboot to /tmp/ with SHA-256 verification,
// and returns the parsed `status --json` output.
func (in *Installer) Status(ctx context.Context) (*StatusResult, error) {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	return runStatus(ctx, tr)
}

// PlanOptions controls `plan --json`.
type PlanOptions struct {
	UnlockRAM bool
}

// Plan connects, stages tc002-dualboot to /tmp/, and returns `plan --json`.
func (in *Installer) Plan(ctx context.Context, opts PlanOptions) (*PlanResult, error) {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	return runPlan(ctx, tr, opts.UnlockRAM)
}

// Backup performs a standalone verified backup of mtd0..mtd5.
func (in *Installer) Backup(ctx context.Context, backupDir string) (*backup.Manifest, error) {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()

	st, err := runStatus(ctx, tr)
	if err != nil {
		return nil, err
	}
	return in.performBackup(ctx, tr, st.DeviceID, backupDir)
}

// InstallOptions controls the 5-step dual-boot install flow.
type InstallOptions struct {
	SwitcherVolume         string
	SwitcherPassword       []byte
	UnlockRAM              bool
	BackupDir              string
	SkipReboot             bool
	AcceptPowerConfirm     bool
	AcceptUBootEraseWindow bool
}

// InstallResult summarizes a completed installation.
type InstallResult struct {
	InitialStatus *StatusResult
	Backup        *backup.Manifest
	Plan          *PlanResult
	FinalStatus   *StatusResult
	Rebooted      bool
	// NewAddr is where the clock came back after the restart when its
	// address changed (host:port), else "".
	NewAddr string
}

// Install executes the 5-step Safe Install Order:
//  1. status --json preflight (refuse softboot==true, foreign-env, unknown; confirm power)
//  2. Backup mtd0..mtd5 and verify sizes + SHA256SUMS.txt
//  3. Stage stage1 to /tmp/stage1, verify SHA-256 on-device, invoke upgrade-stage1
//  4. plan --json, explicit C3 confirmation, invoke install (with exit-2 host restore-block4 fallback)
//  5. Reboot and verify status --json reports state == "installed"
func (in *Installer) Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	defer clear(opts.SwitcherPassword)
	// H3: in non-interactive mode both consents must be supplied up front, so a
	// missing erase-window consent can never leave a stage1 write behind.
	if in.cfg.Confirm == nil {
		if !opts.AcceptPowerConfirm {
			return nil, fmt.Errorf("%w: %s", ErrConfirmationDeclined, ConfirmPower)
		}
		if !opts.AcceptUBootEraseWindow {
			return nil, fmt.Errorf("%w: %s", ErrConfirmationDeclined, ConfirmUBootEraseWindow)
		}
	}
	if opts.SwitcherVolume != "" || len(opts.SwitcherPassword) > 0 {
		if opts.SwitcherVolume == "" {
			return nil, fmt.Errorf("switcher volume required")
		}
		if err := switcher.ValidatePassword(opts.SwitcherPassword); err != nil {
			return nil, fmt.Errorf("initial switcher password: %w", err)
		}
		if err := switcher.PreflightVolume(opts.SwitcherVolume, true); err != nil {
			return nil, fmt.Errorf("initial switcher volume preflight: %w", err)
		}
	}

	tr, bundle, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = tr.Close()
		}
	}()

	// Step 1: Preflight status check.
	in.emit("preflight", LevelInfo, "Step 1/5: Running preflight status check")
	st, err := runStatus(ctx, tr)
	if err != nil {
		return nil, err
	}
	if st.Softboot {
		return nil, ErrSoftbootActive
	}
	if st.State == "foreign-env" || st.State == "unknown" || (st.State != "factory" && st.State != "installed") {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedState, st.State)
	}
	if err := in.requireConfirm(ConfirmRequest{
		Kind:    ConfirmPower,
		Title:   "Confirm Stable Power",
		Message: "Ensure the TC002 is connected to stable mains/dock power before flashing mtd0 block 4.",
	}, opts.AcceptPowerConfirm); err != nil {
		return nil, err
	}

	// Step 2: Verified per-unit backup of mtd0..mtd5.
	in.emit("backup", LevelInfo, "Step 2/5: Backing up mtd0..mtd5")
	manifest, err := in.performBackup(ctx, tr, st.DeviceID, opts.BackupDir)
	if err != nil {
		return nil, err
	}

	// Step 3: Stage stage1 via /tmp/ and install atomically via upgrade-stage1.
	in.emit("stage1", LevelInfo, "Step 3/5: Staging stage1 to /tmp/stage1 and invoking upgrade-stage1")
	if err := in.stageAndVerify(ctx, tr, bundle.Stage1, bundle.Stage1SHA256, remoteStage1Path, 0o755); err != nil {
		return nil, err
	}
	upgradeCmd := fmt.Sprintf("%s upgrade-stage1 --src %s --sha256 %s",
		remoteDualbootPath, remoteStage1Path, bundle.Stage1SHA256)
	if out, rc, err := tr.Shell(ctx, upgradeCmd); err != nil || rc != 0 {
		return nil, fmt.Errorf("upgrade-stage1 failed (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}

	// Step 4: Plan, C3 confirmation, install (with exit-2 host restore-block4 fallback).
	in.emit("install", LevelInfo, "Step 4/5: Computing mtd0 block-4 plan")
	plan, err := runPlan(ctx, tr, opts.UnlockRAM)
	if err != nil {
		return nil, err
	}
	if !plan.UbootTailInvariant {
		return nil, ErrUbootTailViolation
	}

	if err := in.requireConfirm(ConfirmRequest{
		Kind:    ConfirmUBootEraseWindow,
		Title:   "Accept U-Boot Block-4 Erase Window (C3)",
		Message: "Writing U-Boot ENV erases mtd0 block 4 (0x40000..0x4FFFF). Do not unplug power until complete.",
		Plan:    plan,
	}, opts.AcceptUBootEraseWindow); err != nil {
		return nil, err
	}

	if opts.SwitcherVolume != "" || len(opts.SwitcherPassword) > 0 {
		if opts.SwitcherVolume == "" {
			return nil, fmt.Errorf("switcher volume required")
		}
		err := switcher.SetPassword(opts.SwitcherVolume, opts.SwitcherPassword, true)
		clear(opts.SwitcherPassword)
		if err != nil {
			return nil, fmt.Errorf("initial switcher password: %w", err)
		}
		in.emit("switcher", LevelSuccess, "Initial switcher password saved on TC002BOOT")
	}

	installCmd := remoteDualbootPath + " install"
	if opts.UnlockRAM {
		installCmd += " --unlock-ram"
	}
	installCmd += " --i-accept-uboot-erase-window"

	in.emit("install", LevelInfo, "Writing mtd0 block 4")
	out, rc, err := tr.Shell(ctx, installCmd)
	if err != nil {
		return nil, fmt.Errorf("tc002-dualboot install transport error: %w", err)
	}
	switch rc {
	case 0:
		in.emit("install", LevelSuccess, "mtd0 block-4 write and readback SHA-256 verified")
	case 1:
		return nil, fmt.Errorf("tc002-dualboot install refused/preflight error (exit 1, flash untouched): %s", strings.TrimSpace(out))
	case 2:
		// H1 host fallback: in-process mlock() rollback failed while ADB is still live.
		in.emit("recovery", LevelError, "install exited 2 (flash verification/rollback failure); attempting live host restore-block4 recovery")
		recErr := in.runLiveRestoreBlock4(ctx, tr, manifest.MTD0Path, manifest.MTD0SHA256)
		if recErr != nil {
			return nil, fmt.Errorf("install exited 2 (%s) AND host restore-block4 recovery failed: %w", strings.TrimSpace(out), recErr)
		}
		return nil, fmt.Errorf("install exited 2 (%s); host restore-block4 succeeded and restored original mtd0 block 4 from %s", strings.TrimSpace(out), manifest.MTD0Path)
	default:
		return nil, fmt.Errorf("tc002-dualboot install exited %d: %s", rc, strings.TrimSpace(out))
	}

	res := &InstallResult{
		InitialStatus: st,
		Backup:        manifest,
		Plan:          plan,
	}

	// Step 5: Reboot and verify state == "installed".
	if opts.SkipReboot {
		in.emit("verify", LevelInfo, "Step 5/5: Reboot skipped by caller")
		return res, nil
	}

	in.emit("verify", LevelInfo, "Step 5/5: Rebooting TC002 and verifying state == installed")
	_, _, _ = tr.Shell(ctx, "sync; reboot")
	_ = tr.Close()
	closed = true

	finder := in.newClockFinder(st.DeviceID)
	if err := sleepCtx(ctx, in.cfg.RebootWait); err != nil {
		return res, err
	}

	tr2, err := in.waitForReconnect(ctx, finder)
	res.NewAddr = in.newAddr()
	if err != nil {
		return res, fmt.Errorf("post-reboot reconnect failed: %w", err)
	}
	defer tr2.Close()

	if err := in.stageAndVerify(ctx, tr2, bundle.Dualboot, bundle.DualbootSHA256, remoteDualbootPath, 0o755); err != nil {
		return res, fmt.Errorf("post-reboot stage tc002-dualboot: %w", err)
	}
	finalSt, err := runStatus(ctx, tr2)
	if err != nil {
		return res, fmt.Errorf("post-reboot status: %w", err)
	}
	res.FinalStatus = finalSt
	res.Rebooted = true

	if finalSt.State != "installed" {
		return res, fmt.Errorf("post-reboot verification failed: state=%q, want \"installed\"", finalSt.State)
	}
	in.emit("verify", LevelSuccess, "Post-reboot verification passed (state == installed)")
	return res, nil
}

func (in *Installer) runLiveRestoreBlock4(ctx context.Context, tr Transport, localMTD0Path, expectedSHA string) error {
	raw, err := os.ReadFile(localMTD0Path)
	if err != nil {
		return fmt.Errorf("read backup mtd0 %s: %w", localMTD0Path, err)
	}
	if err := in.stageAndVerify(ctx, tr, raw, expectedSHA, remoteBackupPath, 0o600); err != nil {
		return fmt.Errorf("stage backup mtd0 to %s: %w", remoteBackupPath, err)
	}
	cmd := fmt.Sprintf("%s restore-block4 --backup %s --i-accept-uboot-erase-window",
		remoteDualbootPath, remoteBackupPath)
	out, rc, err := tr.Shell(ctx, cmd)
	if err != nil || rc != 0 {
		return fmt.Errorf("restore-block4 failed (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	in.emit("recovery", LevelSuccess, "Host restore-block4 restored original mtd0 block 4")
	return nil
}

// waitForReconnect polls until finder reaches the clock or the reconnect
// timeout passes.
func (in *Installer) waitForReconnect(ctx context.Context, finder *clockFinder) (Transport, error) {
	deadline := in.cfg.Now().Add(in.cfg.ReconnectTimeout)
	var lastErr error
	for {
		tr, err := finder.dial(ctx)
		if err == nil {
			return tr, nil
		}
		lastErr = err
		if in.cfg.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for %s after reboot: %w", in.cfg.Addr, lastErr)
		}
		if err := sleepCtx(ctx, in.cfg.ReconnectPoll); err != nil {
			return nil, err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// UpgradeStage1 pushes stage1 via /tmp/stage1, verifies SHA-256 on-device, and
// invokes `/tmp/tc002-dualboot upgrade-stage1 --src /tmp/stage1 --sha256 <hex>`.
func (in *Installer) UpgradeStage1(ctx context.Context) error {
	tr, bundle, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return err
	}
	defer tr.Close()

	st, err := runStatus(ctx, tr)
	if err != nil {
		return err
	}
	if st.Softboot {
		return ErrSoftbootActive
	}

	in.emit("stage1", LevelInfo, "Staging stage1 to /tmp/stage1 and verifying SHA-256")
	if err := in.stageAndVerify(ctx, tr, bundle.Stage1, bundle.Stage1SHA256, remoteStage1Path, 0o755); err != nil {
		return err
	}
	cmd := fmt.Sprintf("%s upgrade-stage1 --src %s --sha256 %s",
		remoteDualbootPath, remoteStage1Path, bundle.Stage1SHA256)
	out, rc, err := tr.Shell(ctx, cmd)
	if err != nil || rc != 0 {
		return fmt.Errorf("upgrade-stage1 failed (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	in.emit("stage1", LevelSuccess, "stage1 upgraded atomically (zero mtd0 writes)")
	return nil
}

// RamUnlockOptions controls factory-mode RAM unlock toggling.
type RamUnlockOptions struct {
	Enable                 bool
	AcceptUBootEraseWindow bool
}

// RamUnlock toggles factory-mode mma_heap via `tc002-dualboot ram-unlock`.
func (in *Installer) RamUnlock(ctx context.Context, opts RamUnlockOptions) error {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return err
	}
	defer tr.Close()

	st, err := runStatus(ctx, tr)
	if err != nil {
		return err
	}
	if st.Softboot {
		return ErrSoftbootActive
	}
	if err := in.requireConfirm(ConfirmRequest{
		Kind:    ConfirmUBootEraseWindow,
		Title:   "Accept U-Boot Block-4 Erase Window (C3)",
		Message: "Toggling factory RAM unlock updates mtd0 block 4 (0x40000..0x4FFFF).",
	}, opts.AcceptUBootEraseWindow); err != nil {
		return err
	}

	modeFlag := "--disable"
	if opts.Enable {
		modeFlag = "--enable"
	}
	cmd := fmt.Sprintf("%s ram-unlock %s --i-accept-uboot-erase-window", remoteDualbootPath, modeFlag)
	out, rc, err := tr.Shell(ctx, cmd)
	if err != nil || rc != 0 {
		return fmt.Errorf("ram-unlock %s failed (rc=%d, err=%v): %s", modeFlag, rc, err, strings.TrimSpace(out))
	}
	in.emit("ram-unlock", LevelSuccess, fmt.Sprintf("Factory RAM unlock updated (%s)", modeFlag))
	return nil
}

// UninstallOptions controls dual-boot removal.
type UninstallOptions struct {
	BackupMTD0Path         string
	AcceptUBootEraseWindow bool
}

// Uninstall pushes the backup mtd0 to /tmp/mtd0.bak, verifies SHA-256 on-device,
// and invokes `tc002-dualboot uninstall --backup /tmp/mtd0.bak --i-accept-uboot-erase-window`.
func (in *Installer) Uninstall(ctx context.Context, opts UninstallOptions) error {
	if strings.TrimSpace(opts.BackupMTD0Path) == "" {
		return errors.New("installer: uninstall requires BackupMTD0Path")
	}
	raw, err := os.ReadFile(opts.BackupMTD0Path)
	if err != nil {
		return fmt.Errorf("read backup mtd0: %w", err)
	}

	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return err
	}
	defer tr.Close()

	st, err := runStatus(ctx, tr)
	if err != nil {
		return err
	}
	if st.Softboot {
		return ErrSoftbootActive
	}
	if err := in.requireConfirm(ConfirmRequest{
		Kind:    ConfirmUBootEraseWindow,
		Title:   "Accept U-Boot Block-4 Erase Window (C3)",
		Message: "Uninstalling restores factory mtd0 block 4 from backup and removes /data/tc002/.",
	}, opts.AcceptUBootEraseWindow); err != nil {
		return err
	}

	if err := in.stageAndVerify(ctx, tr, raw, "", remoteBackupPath, 0o600); err != nil {
		return err
	}
	cmd := fmt.Sprintf("%s uninstall --backup %s --i-accept-uboot-erase-window", remoteDualbootPath, remoteBackupPath)
	out, rc, err := tr.Shell(ctx, cmd)
	if err != nil || rc != 0 {
		return fmt.Errorf("uninstall failed (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	in.emit("uninstall", LevelSuccess, "Dual-boot uninstalled and factory block 4 restored")
	return nil
}

// RestoreBlock4Options controls H1 block-4 recovery.
type RestoreBlock4Options struct {
	BackupMTD0Path         string
	AcceptUBootEraseWindow bool
}

// RestoreBlock4 pushes the backup mtd0 to /tmp/mtd0.bak, verifies SHA-256, and
// invokes `tc002-dualboot restore-block4 --backup /tmp/mtd0.bak --i-accept-uboot-erase-window`.
func (in *Installer) RestoreBlock4(ctx context.Context, opts RestoreBlock4Options) error {
	if strings.TrimSpace(opts.BackupMTD0Path) == "" {
		return errors.New("installer: restore-block4 requires BackupMTD0Path")
	}
	raw, err := os.ReadFile(opts.BackupMTD0Path)
	if err != nil {
		return fmt.Errorf("read backup mtd0: %w", err)
	}

	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return err
	}
	defer tr.Close()

	st, err := runStatus(ctx, tr)
	if err != nil {
		return err
	}
	if st.Softboot {
		return ErrSoftbootActive
	}
	if err := in.requireConfirm(ConfirmRequest{
		Kind:    ConfirmUBootEraseWindow,
		Title:   "Accept U-Boot Block-4 Erase Window (C3)",
		Message: "Restoring mtd0 block 4 from backup while verifying blocks 0..3.",
	}, opts.AcceptUBootEraseWindow); err != nil {
		return err
	}

	if err := in.stageAndVerify(ctx, tr, raw, "", remoteBackupPath, 0o600); err != nil {
		return err
	}
	cmd := fmt.Sprintf("%s restore-block4 --backup %s --i-accept-uboot-erase-window", remoteDualbootPath, remoteBackupPath)
	out, rc, err := tr.Shell(ctx, cmd)
	if err != nil || rc != 0 {
		return fmt.Errorf("restore-block4 failed (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	in.emit("restore-block4", LevelSuccess, "mtd0 block 4 restored and verified")
	return nil
}

// RamlogDump stages tc002-dualboot and returns the device's persistent ramlog output.
func (in *Installer) RamlogDump(ctx context.Context) (string, error) {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return "", err
	}
	defer tr.Close()

	out, rc, err := tr.Shell(ctx, remoteDualbootPath+" ramlog-dump")
	if err != nil {
		return "", fmt.Errorf("ramlog-dump: %w", err)
	}
	if rc != 0 {
		return out, fmt.Errorf("ramlog-dump exited %d: %s", rc, strings.TrimSpace(out))
	}
	return out, nil
}
