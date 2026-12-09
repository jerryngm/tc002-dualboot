package installer

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The optional pre-write kernel check mounts a built res image read-only
// through a loop device on the clock, on stock firmware, before anything is
// written. It proves that the clock's own squashfs driver and xz decoder
// accept the image, which host-side checks cannot. Stock RAM is tight and
// /tmp is RAM-backed, so the check is skipped (not failed) when memory, loop
// devices, squashfs support or a loop-capable mount are missing. The stock
// shell lacks grep, head, tail and sha256sum: replies are parsed here.
const (
	remoteResCheckImage = "/tmp/tc002-resck.img"
	remoteResCheckDir   = "/tmp/tc002-resck.d"
	resCheckMargin      = 4 << 20
	resCheckOKMarker    = "RESCK_MOUNT_OK"
)

// resCheckProbeCmd reports memory, filesystems and loop devices.
const resCheckProbeCmd = "cat /proc/meminfo; echo ==fs==; cat /proc/filesystems; echo ==loop==; " +
	"for l in /dev/loop0 /dev/block/loop0 /dev/loop-control; do [ -e $l ] && echo loop=$l; done; echo ==end=="

// resCheckMountCmd mounts the staged image, reads every runtime file through
// the kernel's decompressor and prints EasyUI.cfg, then always unmounts.
const resCheckMountCmd = "d=" + remoteResCheckDir + "; mkdir -p $d && mount -t squashfs -o ro,loop " + remoteResCheckImage + " $d 2>&1 && { " +
	"[ -f $d/lib/libtc002-bootstrap.so ] && echo bootstrap=ok; " +
	"for f in $d/bin/tc002-* $d/bin/busybox $d/lib/libtc002-bootstrap.so; do cat $f >/dev/null 2>&1 || echo readfail=$f; done; " +
	"echo ==cfg==; cat $d/etc/EasyUI.cfg; echo; echo ==cfgend==; echo " + resCheckOKMarker + "; }; " +
	"umount $d 2>/dev/null; rmdir $d 2>/dev/null; echo ==done=="

// ErrResMountFailed reports an image the clock's kernel refused or could not
// read: it must not be written.
var ErrResMountFailed = errors.New("the clock's kernel could not read the built res image")

// ResMountCheckResult is the outcome of ResMountCheck. Skipped means the
// check could not run here; it is not a failure.
type ResMountCheckResult struct {
	Skipped bool   `json:"skipped"`
	Reason  string `json:"reason,omitempty"`
}

// ResMountCheck pushes the unpadded image to /tmp on a clock running stock
// firmware, mounts it read-only through a loop device, reads the Atomicstack
// files from it, then unmounts and deletes it. Only Atomicstack images are
// checked.
func (in *Installer) ResMountCheck(ctx context.Context, img []byte) (*ResMountCheckResult, error) {
	kind, err := CheckResImage(img)
	if err != nil {
		return nil, err
	}
	if kind != ResAtomicstack {
		return nil, fmt.Errorf("%w: the mount check is for Atomicstack images", ErrResImage)
	}
	data := trimErased(img)
	tr, err := in.connectStock(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	skip := func(reason string) (*ResMountCheckResult, error) {
		in.emit("res-check", LevelInfo, "Kernel mount check skipped: "+reason)
		return &ResMountCheckResult{Skipped: true, Reason: reason}, nil
	}

	out, rc, err := tr.Shell(ctx, resCheckProbeCmd)
	if err != nil {
		return nil, fmt.Errorf("mount check probe: %w", err)
	}
	if rc != 0 || !strings.Contains(out, "==end==") {
		return skip("the clock did not answer the probe")
	}
	if reason := resCheckPrecondition(out, len(data)); reason != "" {
		return skip(reason)
	}

	in.emit("res-check", LevelInfo, fmt.Sprintf("Checking that the clock's kernel can mount the image (%d bytes in /tmp)", len(data)))
	defer func() { _, _, _ = tr.Shell(context.WithoutCancel(ctx), "rm -f "+remoteResCheckImage) }()
	if err := in.stageAndVerify(ctx, tr, data, "", remoteResCheckImage, 0o644); err != nil {
		return nil, fmt.Errorf("mount check: %w", err)
	}
	out, _, err = tr.Shell(ctx, resCheckMountCmd)
	if err != nil {
		return nil, fmt.Errorf("mount check: %w", err)
	}
	if !strings.Contains(out, resCheckOKMarker) {
		// Tell a kernel refusal from a mount without loop support.
		if dmesg, _, derr := tr.Shell(ctx, "dmesg"); derr == nil && strings.Contains(strings.ToUpper(lastLines(dmesg, 40)), "SQUASHFS ERROR") {
			return nil, fmt.Errorf("%w: %s", ErrResMountFailed, strings.TrimSpace(lastLines(dmesg, 5)))
		}
		return skip("mount -o loop is not available: " + strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(out), "==done==")))
	}
	if !strings.Contains(out, "bootstrap=ok") || strings.Contains(out, "readfail=") {
		return nil, fmt.Errorf("%w: files did not read back: %s", ErrResMountFailed, strings.TrimSpace(out))
	}
	_, cfg, _ := strings.Cut(out, "==cfg==")
	cfg, _, _ = strings.Cut(cfg, "==cfgend==")
	if !strings.Contains(cfg, "/res/"+resAtomicMarker) {
		return nil, fmt.Errorf("%w: EasyUI.cfg read through the mount does not start %s", ErrResMountFailed, resAtomicMarker)
	}
	in.emit("res-check", LevelSuccess, "The clock's kernel mounted the image and read every Atomicstack file")
	return &ResMountCheckResult{}, nil
}

// resCheckPrecondition returns why the check cannot run, or "".
func resCheckPrecondition(probe string, size int) string {
	meminfo, rest, _ := strings.Cut(probe, "==fs==")
	filesystems, loops, _ := strings.Cut(rest, "==loop==")
	avail := int64(-1)
	for _, line := range strings.Split(meminfo, "\n") {
		if v, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			f := strings.Fields(v)
			if len(f) == 2 && f[1] == "kB" {
				if kb, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					avail = kb * 1024
				}
			}
		}
	}
	if avail < 0 {
		return "the clock does not report MemAvailable"
	}
	if need := int64(size) + resCheckMargin; avail < need {
		return fmt.Sprintf("not enough free memory (%d KiB available, %d KiB needed)", avail>>10, need>>10)
	}
	squash := false
	for _, line := range strings.Split(filesystems, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[len(f)-1] == "squashfs" {
			squash = true
		}
	}
	if !squash {
		return "the kernel does not list squashfs"
	}
	if !strings.Contains(loops, "loop=") {
		return "the clock has no loop devices"
	}
	return ""
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
