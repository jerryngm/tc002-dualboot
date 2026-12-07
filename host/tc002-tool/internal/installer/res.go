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

	"github.com/awtrix-weather/tc002-tool/internal/squashfs"
)

// The res partition (mtd3) holds the panel app as an 8 MiB SquashFS. These
// operations replace it from stock mode over ADB: install Atomicstack built
// from this clock's own res backup, or restore that backup.
const (
	ResSize          = 8 << 20
	remoteResPath    = "/tmp/res.img"
	resStockMarker   = "lib/libzkgui.so"
	resAtomicMarker  = "lib/libtc002-bootstrap.so"
	resEasyUIConfig  = "etc/EasyUI.cfg"
	resWriteOKMarker = "RES_WRITE_OK"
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
	// Reboot restarts the clock after a verified write.
	Reboot bool
}

// WriteResResult reports a verified write.
type WriteResResult struct {
	Kind      ResKind
	ResSHA256 string // digest of the whole partition after the write
}

// WriteRes replaces the clock's res partition from stock mode. The stock UI
// and its watchdog are stopped first: zkdaemon's auto recovery would
// otherwise erase /data when the UI disappears. The write is verified by
// reading back the whole partition and, if it fails, the previous contents
// are written back by tc002-dualboot itself.
func (in *Installer) WriteRes(ctx context.Context, opts WriteResOptions) (*WriteResResult, error) {
	kind, err := CheckResImage(opts.Image)
	if err != nil {
		return nil, err
	}
	want := ResDigest(trimErased(opts.Image))
	if err := in.requireConfirm(ConfirmRequest{
		Kind:  ConfirmResWrite,
		Title: "Replace the clock's internal app (res partition)",
		Message: fmt.Sprintf("Writes %s to internal flash (mtd3). The clock restarts afterwards. "+
			"Keep it on stable power until it is back. The backup used for restore is the only way back to this clock's own Ulanzi UI.", kind),
	}, opts.Accept); err != nil {
		return nil, err
	}

	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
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

	data := trimErased(opts.Image)
	in.emit("res", LevelInfo, fmt.Sprintf("Staging the %s image (%d bytes) to %s", kind, len(data), remoteResPath))
	if err := in.stageAndVerify(ctx, tr, data, "", remoteResPath, 0o644); err != nil {
		return nil, err
	}
	imgSHA := sha256.Sum256(data)
	// Stop the watchdog daemon before the UI: with the UI gone it would wipe /data.
	in.emit("res", LevelInfo, "Stopping the stock UI and its watchdog")
	out, _, err := tr.Shell(ctx, "setprop ctl.stop zkdaemon; setprop ctl.stop zkswe; sleep 1; "+
		"echo zkdaemon=$(getprop init.svc.zkdaemon) zkswe=$(getprop init.svc.zkswe)")
	if err != nil || !strings.Contains(out, "zkdaemon=stopped") || !strings.Contains(out, "zkswe=stopped") {
		_, _, _ = tr.Shell(ctx, "sync; reboot")
		return nil, fmt.Errorf("the stock UI or its watchdog did not stop (%s); nothing was written, the clock is restarting", strings.TrimSpace(out))
	}

	in.emit("res", LevelWarning, "Writing internal flash (res). Do not unplug power.")
	cmd := fmt.Sprintf("%s write-res --src %s --sha256 %s; echo rc=$?", remoteDualbootPath, remoteResPath, hex.EncodeToString(imgSHA[:]))
	out, _, err = tr.Shell(ctx, cmd)
	_, _, _ = tr.Shell(ctx, "rm -f "+remoteResPath)
	if err != nil {
		return nil, fmt.Errorf("write-res: transport lost (%v); reconnect and check the clock before retrying", err)
	}
	if !strings.Contains(out, resWriteOKMarker) || !strings.Contains(out, "res_sha256="+want) {
		if strings.Contains(out, "rc=2") {
			return nil, fmt.Errorf("write-res failed and the previous res could not be restored; do not reboot, run restore now: %s", strings.TrimSpace(out))
		}
		// Restarting the UI by hand leaves Wi-Fi down and could let zkdaemon's
		// recovery run; a clean reboot brings the stock system back.
		_, _, _ = tr.Shell(ctx, "sync; reboot")
		return nil, fmt.Errorf("write-res refused or failed; res is unchanged and the clock is restarting: %s", strings.TrimSpace(out))
	}
	in.emit("res", LevelSuccess, "res written and read back (SHA-256 "+want[:16]+"…)")
	if opts.Reboot {
		in.emit("res", LevelInfo, "Restarting the clock")
		_, _, _ = tr.Shell(ctx, "sync; reboot")
	}
	return &WriteResResult{Kind: kind, ResSHA256: want}, nil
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
