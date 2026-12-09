package installer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tc002-tool/internal/adb"
	"tc002-tool/internal/installer/installertest"
)

const (
	oldClockAddr   = "192.168.1.146"
	newClockAddr   = "192.168.1.151:5555"
	otherClockAddr = "192.168.1.99:5555"
)

// movingClock routes dials like a LAN where the clock answers at the old
// address until it restarts and at newClockAddr afterwards, while another
// TC002 answers at otherClockAddr.
type movingClock struct {
	mu    sync.Mutex
	clock *installertest.MockTransport
	other *installertest.MockTransport
	// back reports whether the clock is reachable after its restart.
	back  func() bool
	dials []string
}

func newMovingClock() *movingClock {
	other := installertest.NewMockTransport()
	other.StatusBefore.DeviceID = "tc002-unit-99"
	other.StatusAfter.DeviceID = "tc002-unit-99"
	other.WlanAddress = "tc002-unit-99"
	m := &movingClock{clock: installertest.NewMockTransport(), other: other}
	m.back = func() bool { return m.clock.Rebooted }
	return m
}

func (m *movingClock) dial(_ context.Context, addr string) (Transport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	addr = adb.NormalizeAddr(addr)
	m.dials = append(m.dials, addr)
	unreachable := errors.New("dial tcp: connect: no route to host")
	switch addr {
	case adb.NormalizeAddr(oldClockAddr):
		if m.clock.Rebooted || m.clock.ResLaunched {
			return nil, unreachable
		}
		return m.clock, nil
	case newClockAddr:
		if !m.back() {
			return nil, unreachable
		}
		if err := m.clock.Dial(); err != nil {
			return nil, err
		}
		return m.clock, nil
	case otherClockAddr:
		return m.other, nil
	}
	return nil, unreachable
}

func (m *movingClock) config(rediscover func(context.Context) ([]string, error), events *[]ProgressEvent) Config {
	return Config{
		Addr: oldClockAddr, Dial: m.dial, LoadAssets: installertest.FakeAssets,
		RebootWait: time.Millisecond, ReconnectPoll: time.Millisecond,
		ReconnectTimeout: 300 * time.Millisecond, ResWriteTimeout: 2 * time.Second,
		RediscoverAfter: time.Millisecond, Rediscover: rediscover,
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
		OnProgress: func(e ProgressEvent) { *events = append(*events, e) },
	}
}

func candidates(addrs ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return addrs, nil }
}

func movedEvent(events []ProgressEvent) *ProgressEvent {
	for i := range events {
		if events[i].Step == "reconnect" && events[i].Addr != "" {
			return &events[i]
		}
	}
	return nil
}

func TestInstallFollowsClockToNewAddress(t *testing.T) {
	lan := newMovingClock()
	var events []ProgressEvent
	inst := New(lan.config(candidates(otherClockAddr, newClockAddr), &events))
	res, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if res.NewAddr != newClockAddr || inst.Addr() != newClockAddr || res.FinalStatus.State != "installed" {
		t.Fatalf("NewAddr=%q Addr=%q final=%+v", res.NewAddr, inst.Addr(), res.FinalStatus)
	}
	if ev := movedEvent(events); ev == nil || ev.Addr != newClockAddr || ev.Level != LevelSuccess {
		t.Fatalf("no reconnect event with the new address: %+v", events)
	}
	// The other clock was only identified, never changed.
	if lan.other.Wrote() || slices.ContainsFunc(lan.other.Commands, func(c string) bool { return strings.Contains(c, " install ") }) {
		t.Fatalf("the other clock was changed: %v", lan.other.Commands)
	}
	assertIdentityOnly(t, lan.other)
}

func TestInstallIgnoresDifferentDeviceAtCandidate(t *testing.T) {
	lan := newMovingClock()
	var events []ProgressEvent
	inst := New(lan.config(candidates(otherClockAddr), &events))
	res, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "timed out waiting") {
		t.Fatalf("install error %v", err)
	}
	if res == nil || res.NewAddr != "" || inst.Addr() != oldClockAddr || movedEvent(events) != nil {
		t.Fatalf("moved to a different device: res=%+v addr=%q", res, inst.Addr())
	}
	if lan.other.Wrote() {
		t.Fatalf("the other clock was changed: %v", lan.other.Commands)
	}
	// A rejected candidate is identified once, not on every poll, and
	// nothing is pushed to or run on it.
	assertIdentityOnly(t, lan.other)
	reads := 0
	for _, c := range lan.other.Commands {
		if c == "cat /sys/class/net/wlan0/address" {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("other clock identified %d times", reads)
	}
}

func TestInstallWithoutRediscoverKeepsOldBehaviour(t *testing.T) {
	lan := newMovingClock()
	var events []ProgressEvent
	inst := New(lan.config(nil, &events))
	_, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "timed out waiting for 192.168.1.146") {
		t.Fatalf("install error %v", err)
	}
	for _, d := range lan.dials {
		if d != adb.NormalizeAddr(oldClockAddr) {
			t.Fatalf("dialled %s without Rediscover", d)
		}
	}
	for _, e := range events {
		if e.Step == "reconnect" {
			t.Fatalf("reconnect event without Rediscover: %+v", e)
		}
	}
	// Coming back at the same address needs no identity commands.
	mock := installertest.NewMockTransport()
	inst = New(Config{Addr: oldClockAddr, LoadAssets: installertest.FakeAssets,
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		RebootWait: time.Millisecond, ReconnectPoll: time.Millisecond, ReconnectTimeout: time.Second,
		Confirm: func(ConfirmRequest) (bool, error) { return true, nil }})
	res, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err != nil || res.NewAddr != "" {
		t.Fatalf("install %v %+v", err, res)
	}
	for _, c := range mock.Commands {
		if strings.HasPrefix(c, "cat /sys/") {
			t.Fatalf("identity command without Rediscover: %q", c)
		}
	}
}

func TestRediscoverWaitsForGracePeriod(t *testing.T) {
	lan := newMovingClock()
	var events []ProgressEvent
	asked := 0
	cfg := lan.config(func(context.Context) ([]string, error) { asked++; return nil, nil }, &events)
	cfg.RediscoverAfter = time.Hour
	_, err := New(cfg).Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err == nil || asked != 0 {
		t.Fatalf("error %v, Rediscover asked %d times before the grace period", err, asked)
	}
}

func TestRediscoverErrorIsReportedOnceAndWaitGoesOn(t *testing.T) {
	lan := newMovingClock()
	var events []ProgressEvent
	calls := 0
	inst := New(lan.config(func(context.Context) ([]string, error) {
		calls++
		if calls < 3 {
			return nil, errors.New("no private IPv4 network")
		}
		return []string{newClockAddr}, nil
	}, &events))
	res, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err != nil || res.NewAddr != newClockAddr {
		t.Fatalf("install %v %+v", err, res)
	}
	warnings := 0
	for _, e := range events {
		if e.Step == "reconnect" && e.Level == LevelWarning {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("%d scan warnings", warnings)
	}
}

func TestDifferentDeviceAtOldAddressIsRefused(t *testing.T) {
	// After the restart another TC002 took the old address; the clock is at
	// newClockAddr.
	clock := installertest.NewMockTransport()
	other := installertest.NewMockTransport()
	other.WlanAddress = "AA:BB:CC:00:11:22"
	clock.WlanAddress = "CC:C4:B2:77:A6:E3"
	clock.StatusBefore.DeviceID, clock.StatusAfter.DeviceID = "ccc4b277a6e3", "ccc4b277a6e3"
	var events []ProgressEvent
	inst := New(Config{Addr: oldClockAddr, LoadAssets: installertest.FakeAssets,
		Dial: func(_ context.Context, addr string) (Transport, error) {
			switch adb.NormalizeAddr(addr) {
			case adb.NormalizeAddr(oldClockAddr):
				if clock.Rebooted {
					return other, nil
				}
				return clock, nil
			case newClockAddr:
				return clock, nil
			}
			return nil, errors.New("unreachable")
		},
		RebootWait: time.Millisecond, ReconnectPoll: time.Millisecond, ReconnectTimeout: time.Second,
		RediscoverAfter: time.Millisecond, Rediscover: candidates(newClockAddr),
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
		OnProgress: func(e ProgressEvent) { events = append(events, e) }})
	res, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if err != nil || res.NewAddr != newClockAddr {
		t.Fatalf("install %v %+v", err, res)
	}
	// A readable, different id is a definite mismatch: nothing is pushed to
	// or run on the other device.
	assertIdentityOnly(t, other)
	// The clock matched on its Wi-Fi address without being staged for it.
	if !slices.Contains(clock.Commands, "cat /sys/class/net/wlan0/address") {
		t.Fatalf("clock identity not read from sysfs: %v", clock.Commands)
	}
}

// assertIdentityOnly fails when anything was pushed to the device or any
// command other than an identity read ran on it.
func assertIdentityOnly(t *testing.T, m *installertest.MockTransport) {
	t.Helper()
	if len(m.PushedPaths) != 0 || m.Wrote() {
		t.Fatalf("device was changed: pushed %v, commands %v", m.PushedPaths, m.Commands)
	}
	for _, c := range m.Commands {
		if !strings.HasPrefix(c, "cat /sys/class/net/") && c != "cat /etc/machine-id" && c != "cat /proc/mtd" {
			t.Fatalf("command beyond an identity read on the device: %q (all: %v)", c, m.Commands)
		}
	}
}

func newIdentityInstaller() *Installer {
	return New(Config{Addr: oldClockAddr, LoadAssets: installertest.FakeAssets})
}

func TestIsClockForeignReadableIDIsRejectedWithoutPush(t *testing.T) {
	foreign := installertest.NewMockTransport()
	foreign.WlanAddress = "AA:BB:CC:00:11:22"
	foreign.ProcMTD = installertest.TC002ProcMTD
	same, id, err := newIdentityInstaller().isClock(context.Background(), foreign, "ccc4b277a6e3")
	if err != nil || same || id != "aabbcc001122" {
		t.Fatalf("same=%v id=%q err=%v", same, id, err)
	}
	assertIdentityOnly(t, foreign)
	if slices.Contains(foreign.Commands, "cat /proc/mtd") {
		t.Fatalf("layout read although the id was readable: %v", foreign.Commands)
	}
}

func TestIsClockUnreadableIDOnNonTC002IsRejectedWithoutPush(t *testing.T) {
	for name, mtd := range map[string]string{
		"small-layout": installertest.NewMockTransport().ProcMTD,
		"no-boot0":     "dev:    size   erasesize  name\nmtd3: 00800000 00010000 \"res\"\n",
		"no-res":       "dev:    size   erasesize  name\nmtd0: 00050000 00010000 \"BOOT0\"\n",
		"empty":        "",
		"res-not-mtd3": "dev:    size   erasesize  name\nmtd0: 00050000 00010000 \"BOOT0\"\nmtd4: 00800000 00010000 \"res\"\n",
		"other-boot0":  "dev:    size   erasesize  name\nmtd0: 00050000 00010000 \"BOOT0\"\nmtd3: 00400000 00010000 \"res\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			dev := installertest.NewMockTransport()
			dev.WlanAddress = ""
			dev.ProcMTD = mtd
			same, _, err := newIdentityInstaller().isClock(context.Background(), dev, "tc002-unit-42")
			if same || !errors.Is(err, errIdentityUnknown) {
				t.Fatalf("same=%v err=%v", same, err)
			}
			assertIdentityOnly(t, dev)
		})
	}
}

func TestIsClockUnreadableIDOnTC002IsDecidedByStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		deviceID string
		want     bool
	}{"match": {"tc002-unit-42", true}, "mismatch": {"tc002-unit-77", false}} {
		t.Run(name, func(t *testing.T) {
			dev := installertest.NewMockTransport()
			dev.WlanAddress = ""
			dev.ProcMTD = installertest.TC002ProcMTD
			dev.StatusBefore.DeviceID = tc.deviceID
			same, id, err := newIdentityInstaller().isClock(context.Background(), dev, "tc002-unit-42")
			if err != nil || same != tc.want || id != tc.deviceID {
				t.Fatalf("same=%v id=%q err=%v", same, id, err)
			}
			if !slices.Contains(dev.PushedPaths, installertest.DualbootPath) ||
				!slices.Contains(dev.Commands, installertest.DualbootPath+" status --json") {
				t.Fatalf("tc002-dualboot not staged and run: pushed %v, commands %v", dev.PushedPaths, dev.Commands)
			}
		})
	}
}

func TestWriteResFollowsClockToNewAddress(t *testing.T) {
	lan := newMovingClock()
	lan.clock.ProcMTD = installertest.TC002ProcMTD
	lan.back = func() bool { return lan.clock.ResLaunched }
	var events []ProgressEvent
	inst := New(lan.config(candidates(otherClockAddr, newClockAddr), &events))
	img := padded(resFixture(t, "atomic"))
	res, err := inst.WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
	if err != nil {
		t.Fatalf("write res: %v", err)
	}
	if res.NewAddr != newClockAddr || res.ResSHA256 != ResDigest(img) || !lan.clock.Rebooted {
		t.Fatalf("result %+v rebooted=%v", res, lan.clock.Rebooted)
	}
	if ev := movedEvent(events); ev == nil || ev.Addr != newClockAddr {
		t.Fatalf("no reconnect event: %+v", events)
	}
	if lan.other.Wrote() {
		t.Fatalf("the other clock was changed: %v", lan.other.Commands)
	}
}

func TestWriteResIgnoresDifferentDevice(t *testing.T) {
	lan := newMovingClock()
	lan.clock.ProcMTD = installertest.TC002ProcMTD
	lan.back = func() bool { return lan.clock.ResLaunched }
	var events []ProgressEvent
	cfg := lan.config(candidates(otherClockAddr), &events)
	cfg.ResWriteTimeout = 200 * time.Millisecond
	_, err := New(cfg).WriteRes(context.Background(), WriteResOptions{Image: padded(resFixture(t, "stock")), Accept: true})
	if !errors.Is(err, ErrResOutcomeUnknown) || !strings.Contains(err.Error(), "did not come back") {
		t.Fatalf("error %v", err)
	}
	if movedEvent(events) != nil || lan.other.Wrote() {
		t.Fatalf("moved to the other clock: %+v", events)
	}
}

func TestSanitizeDeviceIDMatchesDualboot(t *testing.T) {
	for raw, want := range map[string]string{
		"cc:c4:b2:77:a6:e3\n": "ccc4b277a6e3",
		"CC:C4:B2:77:A6:E3":   "ccc4b277a6e3",
		"00:00:00:00:00:00\n": "",
		"ab:\n":               "",
		"tc002-Unit_42 ":      "tc002-unit_42",
		"a.b/c+d":             "abcd",
	} {
		if got := sanitizeDeviceID(raw); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := sanitizeDeviceID(strings.Repeat("a", 100)); len(got) != 63 {
		t.Errorf("long id kept %d characters, want 63", len(got))
	}
}
