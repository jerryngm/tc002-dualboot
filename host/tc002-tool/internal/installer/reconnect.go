package installer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"tc002-tool/internal/adb"
)

// The clock and the USB system run their own DHCP clients, so a restart can
// bring the clock back at a different address. While waiting for it, the
// engine polls the old address and, after a grace period, asks
// Config.Rediscover for candidate addresses. It accepts a candidate only
// when the clock there reports the device_id recorded before the restart.

const (
	defaultRediscoverAfter = 20 * time.Second
	// candidateProbeTimeout bounds connecting to and identifying one
	// candidate, so a host that accepts TCP but never answers ADB cannot
	// stall the wait.
	candidateProbeTimeout = 10 * time.Second
	// maxCandidateFailures stops probing a candidate whose identity could
	// not be read this many times.
	maxCandidateFailures = 3
)

// identityFiles are the files tc002-dualboot derives device_id from, in its
// order (platform/tc002-dualboot/main.c derive_device_id). The first one
// that yields a valid id wins; machine-id counts its first 16 characters.
var identityFiles = []string{"/sys/class/net/wlan0/address", "/sys/class/net/eth0/address", "/etc/machine-id"}

// errIdentityUnknown: the device did not report a device_id.
var errIdentityUnknown = errors.New("device identity unknown")

// sanitizeDeviceID mirrors tc002-dualboot's sanitize_device_id: drop
// separators and whitespace, keep lower-cased alphanumerics, '-' and '_'.
// It returns "" for fewer than 4 characters or an all-zero id.
func sanitizeDeviceID(raw string) string {
	var b strings.Builder
	allZero := true
	for i := 0; i < len(raw) && b.Len() < 63; i++ {
		c := raw[i]
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			continue
		}
		if c != '0' {
			allZero = false
		}
		b.WriteByte(c)
	}
	if b.Len() < 4 || allZero {
		return ""
	}
	return b.String()
}

// sysfsDeviceID derives device_id from the same files as tc002-dualboot
// with plain `cat`, or returns "" when none yields one.
func sysfsDeviceID(ctx context.Context, tr Transport) (string, error) {
	for _, path := range identityFiles {
		out, rc, err := tr.Shell(ctx, "cat "+path)
		if err != nil {
			return "", err
		}
		if rc != 0 || out == "" {
			continue
		}
		if len(out) > 127 { // tc002-dualboot reads at most 127 bytes
			out = out[:127]
		}
		if path == "/etc/machine-id" && len(out) > 16 {
			out = out[:16]
		}
		if id := sanitizeDeviceID(out); id != "" {
			return id, nil
		}
	}
	return "", nil
}

// isClock reports whether the device on tr has device_id want. A match of
// the id derived from sysfs is enough; otherwise `status --json` of a
// freshly staged tc002-dualboot decides, so an odd sysfs reading can never
// reject the clock. It returns the id the device reported.
func (in *Installer) isClock(ctx context.Context, tr Transport, want string) (bool, string, error) {
	id, err := sysfsDeviceID(ctx, tr)
	if err != nil {
		return false, "", err
	}
	if id == want {
		return true, id, nil
	}
	// tc002-dualboot derives device_id from the same files in the same
	// order, so a readable id that differs is a different device. Nothing is
	// pushed to or run on it.
	if id != "" {
		return false, id, nil
	}
	// Without a readable id, tc002-dualboot is staged only on a device whose
	// flash layout is a TC002's; any other ADB device on the network is left
	// untouched.
	if out, rc, err := tr.Shell(ctx, "cat /proc/mtd"); err != nil || rc != 0 ||
		!strings.Contains(out, "\""+"BOOT0"+"\"") || !strings.Contains(out, "\nmtd3: 00800000 00010000 \"res\"") {
		return false, "", errIdentityUnknown
	}
	bundle, err := in.cfg.LoadAssets()
	if err != nil {
		return false, "", err
	}
	if err := in.stageAndVerify(ctx, tr, bundle.Dualboot, bundle.DualbootSHA256, remoteDualbootPath, 0o755); err != nil {
		return false, "", fmt.Errorf("%w: %v", errIdentityUnknown, err)
	}
	st, err := runStatus(ctx, tr)
	if err != nil {
		return false, "", fmt.Errorf("%w: %v", errIdentityUnknown, err)
	}
	if st.DeviceID == "" {
		return false, "", errIdentityUnknown
	}
	return st.DeviceID == want, st.DeviceID, nil
}

// clockFinder reconnects to one clock across a restart.
type clockFinder struct {
	in       *Installer
	deviceID string
	since    time.Time
	searched bool
	warned   bool
	failures map[string]int
	rejected map[string]bool
}

// newClockFinder starts a wait for the clock with deviceID. Without
// Rediscover or a known deviceID it only polls the current address, as
// the engine always did.
func (in *Installer) newClockFinder(deviceID string) *clockFinder {
	f := &clockFinder{in: in, deviceID: deviceID, since: in.cfg.Now(),
		failures: map[string]int{}, rejected: map[string]bool{}}
	if f.enabled() {
		in.emit("reconnect", LevelInfo, fmt.Sprintf("Waiting for the clock at %s. If it comes back with a different address, it is looked for on this computer's local network.",
			adb.NormalizeAddr(in.cfg.Addr)))
	}
	return f
}

func (f *clockFinder) enabled() bool { return f.in.cfg.Rediscover != nil && f.deviceID != "" }

// dial connects to the clock: first at its current address, then, after the
// grace period, at a candidate address whose device_id matches.
func (f *clockFinder) dial(ctx context.Context) (Transport, error) {
	addr := f.in.cfg.Addr
	if f.rejected[adb.NormalizeAddr(addr)] {
		if found := f.search(ctx); found != nil {
			return found, nil
		}
		return nil, fmt.Errorf("a different device answers at %s", adb.NormalizeAddr(addr))
	}
	tr, err := f.in.cfg.Dial(ctx, addr)
	if err == nil {
		if !f.enabled() {
			return tr, nil
		}
		// Another device may have taken the old address. Refuse it only on
		// a definite mismatch; an unreadable identity keeps the old
		// behaviour, the caller's own checks follow.
		ictx, cancel := context.WithTimeout(ctx, candidateProbeTimeout)
		same, id, idErr := f.in.isClock(ictx, tr, f.deviceID)
		cancel()
		if idErr != nil || same {
			return tr, nil
		}
		_ = tr.Close()
		f.rejected[adb.NormalizeAddr(addr)] = true
		f.in.emit("reconnect", LevelWarning, fmt.Sprintf("A different device (%s) now answers at %s; looking for the clock elsewhere", id, adb.NormalizeAddr(addr)))
		err = fmt.Errorf("a different device (%s) answers at %s", id, adb.NormalizeAddr(addr))
	}
	if found := f.search(ctx); found != nil {
		return found, nil
	}
	return nil, err
}

// search asks Rediscover for candidates and returns a connection to the
// first one that is this clock, after moving the engine to its address.
func (f *clockFinder) search(ctx context.Context) Transport {
	if !f.enabled() || f.in.cfg.Now().Sub(f.since) < f.in.cfg.RediscoverAfter {
		return nil
	}
	if !f.searched {
		f.searched = true
		f.in.emit("reconnect", LevelInfo, fmt.Sprintf("The clock is not back at %s yet: looking for it on the local network", adb.NormalizeAddr(f.in.cfg.Addr)))
	}
	addrs, err := f.in.cfg.Rediscover(ctx)
	if err != nil && ctx.Err() == nil && !f.warned {
		f.warned = true
		f.in.emit("reconnect", LevelWarning, "Could not search the local network: "+err.Error())
	}
	current := adb.NormalizeAddr(f.in.cfg.Addr)
	seen := map[string]bool{}
	for _, raw := range addrs {
		if ctx.Err() != nil {
			return nil
		}
		addr := adb.NormalizeAddr(strings.TrimSpace(raw))
		if addr == "" || addr == current || seen[addr] || f.rejected[addr] {
			continue
		}
		seen[addr] = true
		if tr := f.probe(ctx, addr); tr != nil {
			old := f.in.cfg.Addr
			f.in.cfg.Addr = addr
			f.in.emitEvent(ProgressEvent{
				Step: "reconnect", Level: LevelSuccess, Addr: addr,
				Message: fmt.Sprintf("Found the clock at %s (it was at %s)", addr, adb.NormalizeAddr(old)),
			})
			return tr
		}
	}
	return nil
}

// probe connects to addr and returns the connection when the device there
// is this clock. Every probe has its own time limit.
func (f *clockFinder) probe(ctx context.Context, addr string) Transport {
	pctx, cancel := context.WithTimeout(ctx, candidateProbeTimeout)
	defer cancel()
	tr, err := f.in.cfg.Dial(pctx, addr)
	if err != nil {
		return nil
	}
	same, id, err := f.in.isClock(pctx, tr, f.deviceID)
	switch {
	case err == nil && same:
		return tr
	case err == nil:
		f.rejected[addr] = true
		f.in.emit("reconnect", LevelInfo, fmt.Sprintf("%s is a different device (%s); ignoring it", addr, id))
	default:
		if f.failures[addr]++; f.failures[addr] >= maxCandidateFailures {
			f.rejected[addr] = true
		}
	}
	_ = tr.Close()
	return nil
}
