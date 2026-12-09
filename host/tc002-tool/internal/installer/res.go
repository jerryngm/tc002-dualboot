package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"tc002-tool/internal/squashfs"
)

// The res partition (mtd3) holds the panel app as an 8 MiB SquashFS. These
// operations replace it from stock mode over ADB: install Atomicstack built
// from this clock's own res backup, or restore that backup.
const (
	ResSize         = 8 << 20
	remoteResPath   = "/tmp/res.img"
	resStockMarker  = "lib/libzkgui.so"
	resAtomicMarker = "lib/libtc002-bootstrap.so"
	resEasyUIConfig = "etc/EasyUI.cfg"
)

// ErrResImage reports a res image or backup that fails its checks.
var ErrResImage = errors.New("res image rejected")

// ResKind is what a res image starts.
type ResKind string

const (
	ResStock       ResKind = "stock"       // Ulanzi UI (libzkgui.so)
	ResAtomicstack ResKind = "atomicstack" // Atomicstack bootstrap, stock UI kept as fallback
)

// CheckResImage validates a res backup or a built image: at most 8 MiB, a
// readable SquashFS holding the stock UI library, and an EasyUI.cfg that
// starts either the stock UI or the Atomicstack bootstrap. It cannot prove the backup came from this clock or is unmodified.
func CheckResImage(img []byte) (ResKind, error) {
	if len(img) == 0 || len(img) > ResSize {
		return "", fmt.Errorf("%w: size %d (res holds %d bytes)", ErrResImage, len(img), ResSize)
	}
	fsys, err := squashfs.Open(img)
	if err != nil {
		return "", fmt.Errorf("%w: not a readable SquashFS: %v", ErrResImage, err)
	}
	if _, err := fsys.ReadFile(resStockMarker); err != nil {
		return "", fmt.Errorf("%w: %s missing (not a TC002 res image)", ErrResImage, resStockMarker)
	}
	cfg, err := fsys.ReadFile(resEasyUIConfig)
	if err != nil {
		return "", fmt.Errorf("%w: %s missing", ErrResImage, resEasyUIConfig)
	}
	switch {
	case bytes.Contains(cfg, []byte("/res/"+resAtomicMarker)):
		if _, err := fsys.ReadFile(resAtomicMarker); err != nil {
			return "", fmt.Errorf("%w: EasyUI.cfg starts %s but it is missing", ErrResImage, resAtomicMarker)
		}
		return ResAtomicstack, nil
	case bytes.Contains(cfg, []byte("/res/"+resStockMarker)):
		return ResStock, nil
	}
	return "", fmt.Errorf("%w: EasyUI.cfg starts neither the stock UI nor Atomicstack", ErrResImage)
}

// trimErased drops trailing erased flash (0xFF) so a full partition image can
// be staged in the clock's small /tmp; write-res pads it back.
func trimErased(img []byte) []byte {
	n := len(img)
	for n > 0 && img[n-1] == 0xFF {
		n--
	}
	return img[:n]
}

// ResDigest is the SHA-256 of img padded with 0xFF to the full partition, as
// read back from mtd3 after a write.
func ResDigest(img []byte) string {
	h := sha256.New()
	h.Write(img)
	pad := bytes.Repeat([]byte{0xFF}, 64<<10)
	for left := ResSize - len(img); left > 0; {
		n := min(left, len(pad))
		h.Write(pad[:n])
		left -= n
	}
	return hex.EncodeToString(h.Sum(nil))
}

// WriteResOptions describes one res replacement.
type WriteResOptions struct {
	Image []byte // validated with CheckResImage first
	// Accept skips the interactive consent (the caller showed it already).
	Accept bool
}

// WriteResResult reports a verified write.
type WriteResResult struct {
	Kind      ResKind
	ResSHA256 string // digest of the whole partition after the write
	// NewAddr is where the clock came back after its restart when its
	// address changed (host:port), else "".
	NewAddr string
}

// Errors of a res write whose result needs the user's attention.
var (
	// ErrResRestoreNeeded: res may be partly written; write the stock backup now.
	ErrResRestoreNeeded = errors.New("res write failed part-way; run restore now")
	// ErrResOutcomeUnknown: the clock did not report a result (yet).
	ErrResOutcomeUnknown = errors.New("res write outcome unknown")
)

// The on-clock writer keeps its log on /data, which survives the restart that
// ends every write (/tmp does not). A successful run removes it.
const (
	remoteResLogPath  = "/data/tc002-res-write.log"
	resAcceptedMarker = "RES_WRITE_ACCEPTED"
	resResultPrefix   = "RES_WRITE_RESULT "
	resDigestPrefix   = "RES_SHA256 "
	resUIStopTimeout  = 15 // seconds the writer waits for the stock UI to stop
	bootIDCmd         = "cat /proc/sys/kernel/random/boot_id"
)

// WriteRes replaces the clock's res partition from stock mode.
//
// Stopping the stock UI drops the clock's Wi-Fi, so the whole critical
// sequence runs on the clock in one detached tc002-dualboot process: it stops
// zkdaemon before zkswe (zkdaemon's recovery would wipe /data once the UI is
// gone), writes and reads back res, restores the previous contents of a
// failed block, logs a result line to /data and restarts the clock. The host
// only launches it, then waits for the clock to come back and checks the log
// and a fresh digest of the partition.
func (in *Installer) WriteRes(ctx context.Context, opts WriteResOptions) (*WriteResResult, error) {
	kind, err := CheckResImage(opts.Image)
	if err != nil {
		return nil, err
	}
	data := trimErased(opts.Image)
	want := ResDigest(data)
	if err := in.requireConfirm(ConfirmRequest{
		Kind:  ConfirmResWrite,
		Title: "Replace the clock's internal app (res partition)",
		Message: fmt.Sprintf("Writes %s to internal flash (mtd3). The clock stops its interface (its Wi-Fi drops), writes, "+
			"and restarts by itself. Keep it on stable power until it is back. "+
			"The backup used for restore is the only way back to this clock's own Ulanzi UI.", kind),
	}, opts.Accept); err != nil {
		return nil, err
	}

	tr, bundle, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	closeTr := func() {
		if tr != nil {
			_ = tr.Close()
			tr = nil
		}
	}
	defer closeTr()
	st, err := runStatus(ctx, tr)
	if err != nil {
		return nil, err
	}
	if st.Softboot {
		return nil, ErrSoftbootActive
	}
	// The stock shell has no grep: read /proc/mtd and check it here.
	if out, rc, err := tr.Shell(ctx, "cat /proc/mtd"); err != nil || rc != 0 || !strings.Contains(out, "\nmtd3: 00800000 00010000 \"res\"") {
		return nil, fmt.Errorf("%w: mtd3 is not the 8 MiB res partition on this clock", ErrUnsupportedState)
	}

	in.emit("res", LevelInfo, fmt.Sprintf("Staging the %s image (%d bytes) to %s", kind, len(data), remoteResPath))
	if err := in.stageAndVerify(ctx, tr, data, "", remoteResPath, 0o644); err != nil {
		return nil, err
	}
	imgSHA := sha256.Sum256(data)
	bootID := readBootID(ctx, tr)

	// From here until the writer is detached the step must not be interrupted.
	in.emit("res", LevelWarning, "Starting the write on the clock. Do not unplug power.")
	cmd := fmt.Sprintf("%s write-res --src %s --sha256 %s --detach --log %s --stop-stock-ui --ui-stop-timeout %d --reboot",
		remoteDualbootPath, remoteResPath, hex.EncodeToString(imgSHA[:]), remoteResLogPath, resUIStopTimeout)
	out, rc, err := tr.Shell(context.WithoutCancel(ctx), cmd)
	if err != nil {
		return nil, fmt.Errorf("%w: the link dropped while starting the write (%v); the clock may be writing and restart by itself. "+
			"Wait two minutes, reconnect and check the clock before retrying", ErrResOutcomeUnknown, err)
	}
	if rc != 0 || !strings.Contains(out, resAcceptedMarker) {
		_, _, _ = tr.Shell(context.WithoutCancel(ctx), "rm -f "+remoteResPath)
		return nil, fmt.Errorf("write-res refused (rc=%d); nothing was written and the stock UI keeps running: %s", rc, strings.TrimSpace(out))
	}
	// The stock UI stops next and takes Wi-Fi with it: the link is gone.
	closeTr()
	in.emit("res-wait", LevelWarning, "The clock is writing res and will restart; do not unplug power. "+
		"Its Wi-Fi is off until it is back. Cancel only stops this app from waiting; it cannot stop the clock.")

	tr, logText, err := in.awaitResWrite(ctx, bootID, st.DeviceID)
	if err != nil {
		return nil, err
	}
	in.emit("res-verify", LevelInfo, "The clock is back: checking the write log and the res partition")
	status, fields, errLines := parseResLog(logText)
	detail := strings.Join(errLines, "; ")
	switch status {
	case "ok":
	case "rolled_back":
		return nil, fmt.Errorf("write-res failed; res unchanged and the clock restarted: %s", detail)
	case "not_written":
		return nil, fmt.Errorf("nothing was written (%s); res unchanged and the clock restarted: %s", fields["reason"], detail)
	case "failed_unrestored":
		return nil, fmt.Errorf("%w: write-res failed and the previous res could not be put back (%s): %s", ErrResRestoreNeeded, fields["reason"], detail)
	default:
		return nil, fmt.Errorf("%w: the clock restarted without a result from the writer (log: %q); reconnect and check the clock, then retry or restore",
			ErrResOutcomeUnknown, strings.TrimSpace(lastLines(logText, 6)))
	}
	if fields["res_sha256"] != want {
		return nil, fmt.Errorf("%w: the clock reports res SHA-256 %s, expected %s", ErrResRestoreNeeded, fields["res_sha256"], want)
	}
	// Independent check: a fresh read of the whole partition by a new process.
	if err := in.stageAndVerify(ctx, tr, bundle.Dualboot, bundle.DualbootSHA256, remoteDualbootPath, 0o755); err != nil {
		return nil, fmt.Errorf("%w: the log reports success but the readback could not run: %v", ErrResOutcomeUnknown, err)
	}
	dout, drc, derr := tr.Shell(ctx, remoteDualbootPath+" res-digest")
	got := ""
	if derr == nil && drc == 0 {
		if _, after, ok := strings.Cut(dout, resDigestPrefix); ok {
			got = strings.TrimSpace(strings.SplitN(after, "\n", 2)[0])
		}
	}
	if got == "" {
		return nil, fmt.Errorf("%w: the log reports success but res-digest failed (rc=%d, err=%v): %s", ErrResOutcomeUnknown, drc, derr, strings.TrimSpace(dout))
	}
	if got != want {
		return nil, fmt.Errorf("%w: res reads back as %s, expected %s", ErrResRestoreNeeded, got, want)
	}
	_, _, _ = tr.Shell(ctx, "rm -f "+remoteResLogPath)
	in.emit("res", LevelSuccess, "res written, read back after the restart (SHA-256 "+want[:16]+"…)")
	return &WriteResResult{Kind: kind, ResSHA256: want, NewAddr: in.newAddr()}, nil
}

// awaitResWrite waits for the clock to restart after a detached write and
// returns a connection to it with the writer's log. A connection to the same
// boot (Wi-Fi survived) means the writer is still busy.
func (in *Installer) awaitResWrite(ctx context.Context, bootID, deviceID string) (Transport, string, error) {
	unknown := func(why string, cause error) error {
		return fmt.Errorf("%w: %s; the clock finishes the write and restarts by itself. "+
			"Reconnect it, then check the internal interface (run Restore if it does not start): %w", ErrResOutcomeUnknown, why, cause)
	}
	finder := in.newClockFinder(deviceID)
	if err := sleepCtx(ctx, in.cfg.RebootWait); err != nil {
		return nil, "", unknown("stopped waiting", err)
	}
	in.emit("res-wait", LevelInfo, "Waiting for the clock to restart")
	deadline := in.cfg.Now().Add(in.cfg.ResWriteTimeout)
	var lastErr error = errors.New("no connection yet")
	saidBusy := false
	for {
		tr, err := finder.dial(ctx)
		if err == nil {
			now := readBootID(ctx, tr)
			logText, rc, lerr := tr.Shell(ctx, "cat "+remoteResLogPath)
			if lerr != nil || rc != 0 {
				logText = ""
			}
			rebooted := bootID == "" || now == "" || now != bootID
			_, hasResult := findResResult(logText)
			switch {
			case rebooted && (hasResult || (bootID != "" && now != "")):
				return tr, logText, nil
			case !rebooted && !saidBusy:
				saidBusy = true
				in.emit("res-wait", LevelInfo, "The clock is still writing (it has not restarted yet)")
			}
			_ = tr.Close()
			lastErr = errors.New("the clock has not restarted yet")
		} else {
			lastErr = err
		}
		if in.cfg.Now().After(deadline) {
			return nil, "", unknown(fmt.Sprintf("the clock did not come back within %s", in.cfg.ResWriteTimeout), lastErr)
		}
		if err := sleepCtx(ctx, in.cfg.ReconnectPoll); err != nil {
			return nil, "", unknown("stopped waiting", err)
		}
	}
}

// readBootID returns the kernel's per-boot UUID, or "" when unavailable.
func readBootID(ctx context.Context, tr Transport) string {
	out, rc, err := tr.Shell(ctx, bootIDCmd)
	if err != nil || rc != 0 {
		return ""
	}
	id := strings.TrimSpace(out)
	if len(id) < 8 || strings.ContainsAny(id, " :\n") {
		return ""
	}
	return id
}

// findResResult returns the last RES_WRITE_RESULT line of the writer's log.
func findResResult(logText string) (string, bool) {
	line, found := "", false
	for _, l := range strings.Split(logText, "\n") {
		if i := strings.Index(l, resResultPrefix); i >= 0 {
			line, found = strings.TrimSpace(l[i+len(resResultPrefix):]), true
		}
	}
	return line, found
}

// parseResLog returns the result status ("" without a result line), its
// key=value fields and the writer's ERROR lines.
func parseResLog(logText string) (string, map[string]string, []string) {
	fields := map[string]string{}
	var errLines []string
	for _, l := range strings.Split(logText, "\n") {
		if i := strings.Index(l, "ERROR: "); i >= 0 {
			errLines = append(errLines, strings.TrimSpace(l[i+len("ERROR: "):]))
		}
	}
	line, ok := findResResult(logText)
	if !ok {
		return "", fields, errLines
	}
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return "", fields, errLines
	}
	for _, f := range parts[1:] {
		if k, v, ok := strings.Cut(f, "="); ok {
			fields[k] = v
		}
	}
	return parts[0], fields, errLines
}

// ReadResImage loads a local res image or backup.
func ReadResImage(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > ResSize {
		return nil, fmt.Errorf("%w: %s is not a file of at most %d bytes", ErrResImage, path, ResSize)
	}
	return os.ReadFile(path)
}
