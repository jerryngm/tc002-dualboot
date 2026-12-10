package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tc002-tool/internal/adb"
	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
)

// isolateHome points the backup and log directories at a temporary folder.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("APPDATA", filepath.Join(home, "appdata"))
	return home
}

// useMock routes every engine connection to mock and counts dials.
func useMock(t *testing.T, mock *installertest.MockTransport) *int {
	t.Helper()
	dials := new(int)
	previous := configureInstaller
	configureInstaller = func(cfg *installer.Config) {
		cfg.Dial = func(context.Context, string) (installer.Transport, error) {
			*dials++
			if err := mock.Dial(); err != nil {
				return nil, err
			}
			return mock, nil
		}
		cfg.LoadAssets = installertest.FakeAssets
		cfg.RebootWait = time.Millisecond
		cfg.ReconnectTimeout = time.Second
		cfg.ReconnectPoll = time.Millisecond
	}
	t.Cleanup(func() { configureInstaller = previous })
	return dials
}

// outcome is the end of one operation run through a Session.
type outcome struct {
	result   any
	err      *event
	confirms []confirmPrompt
}

// runOperation starts action on a fresh session and answers each confirm
// prompt with answer(kind). It returns when the operation ends.
func runOperation(t *testing.T, action string, args any, answer func(installer.ConfirmKind) string, onEvent func(*Session, event)) outcome {
	t.Helper()
	return runOperationOn(t, newSession(), action, args, answer, onEvent)
}

// runOperationOn is runOperation on a session the caller created.
func runOperationOn(t *testing.T, s *Session, action string, args any, answer func(installer.ConfirmKind) string, onEvent func(*Session, event)) outcome {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.start(action, raw); err != nil {
		t.Fatal(err)
	}
	var out outcome
	var seen uint64
	deadline := time.After(10 * time.Second)
	for {
		s.mu.Lock()
		events := append([]event(nil), s.events...)
		changed := s.changed
		s.mu.Unlock()
		for _, e := range events {
			if e.ID <= seen {
				continue
			}
			seen = e.ID
			if onEvent != nil {
				onEvent(s, e)
			}
			switch e.Type {
			case "question":
				p := e.Data.(*prompt)
				q, ok := p.Question.(confirmPrompt)
				if !ok {
					t.Fatalf("unexpected question %#v", p.Question)
				}
				out.confirms = append(out.confirms, q)
				if !s.answer(p.ID, answer(q.Kind), false) {
					t.Fatalf("answer to %s rejected", q.Kind)
				}
			case "result":
				out.result = e.Data
				return out
			case "error":
				out.err = &e
				return out
			}
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("operation did not finish")
		}
	}
}

func approve(installer.ConfirmKind) string { return "YES" }

func TestInstallHappyPathThroughSession(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	useMock(t, mock)
	out := runOperation(t, "device.install", map[string]any{"addr": "192.168.1.50", "unlockRAM": true}, approve, nil)
	if out.err != nil {
		t.Fatalf("install failed: %v (%s)", out.err.Data, out.err.Detail)
	}
	view := out.result.(installView)
	if !view.Rebooted || view.Final == nil || view.Final.State != "installed" || view.Backup == nil {
		t.Fatalf("unexpected result %+v", view)
	}
	if err := backup.VerifyDirectory(view.Backup.Dir); err != nil {
		t.Fatalf("backup does not verify: %v", err)
	}
	if len(out.confirms) != 2 || out.confirms[0].Kind != installer.ConfirmPower || out.confirms[1].Kind != installer.ConfirmUBootEraseWindow {
		t.Fatalf("confirmations %+v", out.confirms)
	}
	for _, c := range out.confirms {
		if c.Copy == nil {
			t.Fatalf("confirm %s sent without modal copy", c.Kind)
		}
	}
	if out.confirms[1].Plan == nil {
		t.Fatal("the boot-settings confirmation must carry the plan")
	}
	found := false
	for _, c := range mock.Commands {
		found = found || c == installertest.DualbootPath+" install --unlock-ram --i-accept-uboot-erase-window"
	}
	if !found {
		t.Fatalf("RAM unlock option not passed to the engine: %v", mock.Commands)
	}
}

func TestDeclinedConfirmLeavesNoWrites(t *testing.T) {
	for _, declined := range []installer.ConfirmKind{installer.ConfirmPower, installer.ConfirmUBootEraseWindow} {
		t.Run(string(declined), func(t *testing.T) {
			isolateHome(t)
			mock := installertest.NewMockTransport()
			useMock(t, mock)
			out := runOperation(t, "device.install", map[string]any{"addr": "192.168.1.50"}, func(k installer.ConfirmKind) string {
				if k == declined {
					return ""
				}
				return "YES"
			}, nil)
			if out.err == nil || out.err.Code != "declined" || !strings.Contains(out.err.Detail, "declined") {
				t.Fatalf("expected a declined error, got %+v", out.err)
			}
			for _, c := range mock.Commands {
				if strings.HasPrefix(c, installertest.DualbootPath+" install ") || strings.Contains(c, "ram-unlock") || strings.Contains(c, "restore-block4") {
					t.Fatalf("boot settings written after a declined confirmation: %s", c)
				}
			}
			if declined == installer.ConfirmPower && (mock.Wrote() || len(mock.PushedPaths) != 1) {
				t.Fatalf("writes after declining power: %v %v", mock.Commands, mock.PushedPaths)
			}
		})
	}
}

func TestCancelMidBackupStopsBeforeWriting(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	reading := make(chan struct{})
	mock.BeforeDevicePull = func(ctx context.Context, _ string) error {
		select {
		case <-reading:
		default:
			close(reading)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	useMock(t, mock)
	cancelled := make(chan bool, 1)
	out := runOperation(t, "device.install", map[string]any{"addr": "192.168.1.50"}, approve, func(s *Session, e event) {
		if e.Type == "start" {
			go func() {
				select {
				case <-reading:
					s.stop(false)
					cancelled <- true
				case <-time.After(5 * time.Second):
					cancelled <- false
				}
			}()
		}
	})
	if !<-cancelled {
		t.Fatal("backup never started")
	}
	if out.err == nil || out.err.Code != "cancelled" {
		t.Fatalf("expected cancellation, got %+v", out.err)
	}
	if mock.Wrote() {
		t.Fatalf("clock written after cancelling the backup: %v", mock.Commands)
	}
}

func TestDeviceStatusRejectsBadAddressBeforeDialling(t *testing.T) {
	mock := installertest.NewMockTransport()
	dials := useMock(t, mock)
	out := runOperation(t, "device.status", map[string]any{"addr": "192.168.1"}, approve, nil)
	if out.err == nil || out.err.Code != "bad_address" || *dials != 0 {
		t.Fatalf("bad address accepted: %+v dials=%d", out.err, *dials)
	}
	out = runOperation(t, "device.status", map[string]any{"addr": " 192.168.1.50 "}, approve, nil)
	if out.err != nil || out.result.(*installer.StatusResult).State != "factory" {
		t.Fatalf("status: %+v", out.err)
	}
}

func TestSoftbootIsExplained(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	mock.StatusBefore.Softboot = true
	useMock(t, mock)
	out := runOperation(t, "device.install", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err == nil || out.err.Code != "softboot" || !strings.Contains(out.err.Data.(string), "Unplug the USB drive") || mock.Wrote() {
		t.Fatalf("softboot: %+v", out.err)
	}
}

func TestParseClockAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"192.168.1.50":      "192.168.1.50:5555",
		"192.168.1.50:5556": "192.168.1.50:5556",
		"tc002.local":       "tc002.local:5555",
		"fe80::1":           "[fe80::1]:5555",
		"[fe80::1]:5555":    "[fe80::1]:5555",
	} {
		if got, err := parseClockAddr(raw); err != nil || got != want {
			t.Errorf("%q: got %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "192.168.1", "192.168.1.50:0", "192.168.1.50:99999", "0.0.0.0", "255.255.255.255", "host name", "a/b", "http://192.168.1.50", "-bad.local"} {
		if got, err := parseClockAddr(raw); err == nil {
			t.Errorf("%q accepted as %q", raw, got)
		}
	}
}

func TestRestoreBlock4FromSavedOrUploadedBackup(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	useMock(t, mock)
	saved := runOperation(t, "device.backup", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if saved.err != nil {
		t.Fatalf("backup: %v", saved.err.Detail)
	}
	name := filepath.Base(saved.result.(*backupView).Dir)

	out := runOperation(t, "device.restoreBlock4", map[string]any{"addr": "192.168.1.50", "backup": name}, approve, nil)
	if out.err != nil || !mock.RestoreCalled || out.confirms[0].Kind != installer.ConfirmUBootEraseWindow {
		t.Fatalf("restore: %+v", out.err)
	}
	if !bytes.Equal(mock.Pushed["/tmp/mtd0.bak"], mock.MTDData["/dev/mtd/mtd0"]) {
		t.Fatal("restore did not stage the saved mtd0")
	}

	for _, bad := range []string{"../" + name, name + "/..", "missing"} {
		if out := runOperation(t, "device.restoreBlock4", map[string]any{"addr": "192.168.1.50", "backup": bad}, approve, nil); out.err == nil || out.err.Code != "backup_choice" {
			t.Fatalf("backup %q accepted", bad)
		}
	}

	mock = installertest.NewMockTransport()
	dials := useMock(t, mock)
	out = runOperation(t, "device.uninstall", map[string]any{"addr": "192.168.1.50", "upload": map[string]any{"name": "x.bin", "data": make([]byte, 4096)}}, approve, nil)
	if out.err == nil || out.err.Code != "backup_choice" || *dials != 0 {
		t.Fatalf("short upload accepted: %+v", out.err)
	}
	upload := bytes.Repeat([]byte{0x5A}, mtd0Size)
	out = runOperation(t, "device.uninstall", map[string]any{"addr": "192.168.1.50", "upload": map[string]any{"name": "mtd0-BOOT0.bin", "data": upload}}, approve, nil)
	if out.err != nil || !bytes.Equal(mock.Pushed["/tmp/mtd0.bak"], upload) {
		t.Fatalf("uploaded uninstall: %+v", out.err)
	}
}

func TestMaintenanceOperationsReachTheEngine(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	useMock(t, mock)
	if out := runOperation(t, "device.ramUnlock", map[string]any{"addr": "192.168.1.50", "enable": true}, approve, nil); out.err != nil {
		t.Fatal(out.err.Detail)
	}
	if out := runOperation(t, "device.upgradeStage1", map[string]any{"addr": "192.168.1.50"}, approve, nil); out.err != nil {
		t.Fatal(out.err.Detail)
	}
	out := runOperation(t, "device.ramlog", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	raw, _ := json.Marshal(out.result)
	if out.err != nil || !strings.Contains(string(raw), "RAMLOG: boot ok") {
		t.Fatalf("ramlog: %s %+v", raw, out.err)
	}
	out = runOperation(t, "device.saveText", map[string]any{"kind": "ramlog", "text": "RAMLOG: boot ok\n"}, approve, nil)
	if out.err != nil {
		t.Fatal(out.err.Data)
	}
	if b, err := os.ReadFile(out.result.(string)); err != nil || string(b) != "RAMLOG: boot ok\n" {
		t.Fatalf("saved log: %q %v", b, err)
	}
	if out := runOperation(t, "device.saveText", map[string]any{"kind": "../x", "text": "x"}, approve, nil); out.err == nil {
		t.Fatal("unknown log kind accepted")
	}
}

func TestOpenFolderStaysInsideBackups(t *testing.T) {
	isolateHome(t)
	base, err := backup.BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(base, "unit-1")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	var opened []string
	previous := openPath
	openPath = func(p string) error { opened = append(opened, p); return nil }
	t.Cleanup(func() { openPath = previous })
	for _, path := range []string{inside, base, ""} {
		if out := runOperation(t, "device.openFolder", map[string]any{"path": path}, approve, nil); out.err != nil {
			t.Fatalf("%q: %v", path, out.err.Data)
		}
	}
	for _, path := range []string{filepath.Dir(base), filepath.Join(base, ".."), "relative"} {
		if out := runOperation(t, "device.openFolder", map[string]any{"path": path}, approve, nil); out.err == nil {
			t.Fatalf("%q opened", path)
		}
	}
	if len(opened) != 3 {
		t.Fatalf("opened %v", opened)
	}
}

func TestSecretBytesDecodesJSONStrings(t *testing.T) {
	for raw, want := range map[string]string{
		`"plain"`:          "plain",
		`"a\"b\\c\/d\n"`:   "a\"b\\c/d\n",
		`"caf\u00e9"`:      "café",
		`"\ud83d\ude00 x"`: "😀 x",
	} {
		var got secretBytes
		if err := json.Unmarshal([]byte(raw), &got); err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", raw, got, err)
		}
	}
	var got secretBytes
	if err := json.Unmarshal([]byte(`12`), &got); err == nil {
		t.Error("number accepted as a password")
	}
}

func TestSwitcherRejectsPasswordMismatch(t *testing.T) {
	_, err := setSwitcherPassword(context.Background(), nil, json.RawMessage(`{"password":"a","repeat":"b"}`))
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatal(err)
	}
}

func TestInstallRefusesSwitcherOptionsBeforeDialling(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	dials := useMock(t, mock)
	for _, args := range []map[string]any{
		{"addr": "192.168.1.50", "password": "secret-pw", "repeat": "secret-pw"},
		{"addr": "192.168.1.50", "switcherVolume": "/nowhere", "password": "secret-pw", "repeat": "other-pw"},
		{"addr": "192.168.1.50", "switcherVolume": "/nowhere", "password": "secret-pw", "repeat": "secret-pw"},
	} {
		if out := runOperation(t, "device.install", args, approve, nil); out.err == nil || out.err.Code != "switcher" {
			t.Fatalf("%v accepted: %+v", args, out.err)
		}
	}
	if *dials != 0 {
		t.Fatal("dialled the clock with an invalid switcher password request")
	}
}

func TestLocalBackupInspection(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"valid", "damaged"} {
		d := filepath.Join(dir, name)
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "part.bin"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		sum := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
		if name == "damaged" {
			sum = strings.Repeat("0", 64)
		}
		if err := os.WriteFile(filepath.Join(d, "SHA256SUMS.txt"), []byte(sum+"  part.bin\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := verifiedBackups(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	var got struct{ Items []backupInfo }
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].Error == "" || got.Items[1].Error != "" || got.Items[1].MTD0 {
		t.Fatalf("unexpected entries %s", raw)
	}
}

func TestExplainKeepsTechnicalDetail(t *testing.T) {
	err := explain(fmt.Errorf("%w: write-res failed (write_failed): CRITICAL: write failed at 0x020000", installer.ErrResRestoreNeeded))
	var f *friendlyError
	if !errors.As(err, &f) || f.Code() != codeResRestoreNeeded || !strings.Contains(err.Error(), "0x020000") {
		t.Fatalf("explain: %v", err)
	}
	err = explain(&adb.ConnectError{Addr: "192.0.2.1:5555", Err: errors.New("connection refused")})
	if !errors.As(err, &f) || f.Code() != "unreachable" || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("explain connect error: %v", err)
	}
}

// criticalRecorder records, for each engine progress step, whether the
// session was in a critical step and whether a plain cancel was refused.
type criticalRecorder struct {
	mu       sync.Mutex
	critical map[string]bool
	plain    map[string]bool
}

func recordCritical(t *testing.T, s *Session) *criticalRecorder {
	t.Helper()
	r := &criticalRecorder{critical: map[string]bool{}, plain: map[string]bool{}}
	previous := configureInstaller
	configureInstaller = func(cfg *installer.Config) {
		previous(cfg)
		next := cfg.OnProgress
		cfg.OnProgress = func(e installer.ProgressEvent) {
			next(e)
			active, _, _ := s.criticalState()
			refused := false
			if active {
				refused = errors.Is(s.requestCancel(""), errCancelRefused)
			}
			r.mu.Lock()
			r.critical[e.Step], r.plain[e.Step] = active, refused
			r.mu.Unlock()
		}
	}
	t.Cleanup(func() { configureInstaller = previous })
	return r
}

func (r *criticalRecorder) want(t *testing.T, steps map[string]bool) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for step, want := range steps {
		got, seen := r.critical[step]
		if !seen || got != want || r.plain[step] != want {
			t.Errorf("step %s: seen %v critical %v cancel refused %v, want %v", step, seen, got, r.plain[step], want)
		}
	}
}

func TestFlashWritesAreCritical(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	useMock(t, mock)

	s := newSession()
	rec := recordCritical(t, s)
	if out := runOperationOn(t, s, "device.install", map[string]any{"addr": "192.168.1.50"}, approve, nil); out.err != nil {
		t.Fatalf("install: %s", out.err.Detail)
	}
	// The install screen hides Cancel for exactly these steps (STEP_OF 3).
	rec.want(t, map[string]bool{"backup": false, "stage1": true, "install": true, "verify": false})
	if active, _, _ := s.criticalState(); active {
		t.Fatal("critical state outlived the operation")
	}

	for _, action := range []string{"device.ramUnlock", "device.upgradeStage1"} {
		s := newSession()
		rec := recordCritical(t, s)
		if out := runOperationOn(t, s, action, map[string]any{"addr": "192.168.1.50"}, approve, nil); out.err != nil {
			t.Fatalf("%s: %s", action, out.err.Detail)
		}
		rec.mu.Lock()
		steps := len(rec.critical)
		for step, critical := range rec.critical {
			if !critical || !rec.plain[step] {
				t.Errorf("%s: step %s ran outside the critical section", action, step)
			}
		}
		rec.mu.Unlock()
		if steps == 0 {
			t.Fatalf("%s reported no progress", action)
		}
		if active, _, _ := s.criticalState(); active {
			t.Fatalf("%s: critical state outlived the operation", action)
		}
	}
}

func TestStage1UpgradeNeedsConfirmation(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	dials := useMock(t, mock)
	out := runOperation(t, "device.upgradeStage1", map[string]any{"addr": "192.168.1.50"}, func(installer.ConfirmKind) string { return "" }, nil)
	if out.err == nil || out.err.Code != "declined" || *dials != 0 {
		t.Fatalf("declined update: %+v dials=%d", out.err, *dials)
	}
	if len(out.confirms) != 1 || out.confirms[0].Kind != ConfirmStage1Upgrade || out.confirms[0].Copy == nil {
		t.Fatalf("confirmations %+v", out.confirms)
	}
	out = runOperation(t, "device.upgradeStage1", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err != nil || *dials == 0 || len(out.confirms) != 1 {
		t.Fatalf("approved update: %+v dials=%d", out.err, *dials)
	}
}

func TestSwitcherPasswordNeedsAMountedBootVolume(t *testing.T) {
	notMounted := t.TempDir()
	out := runOperation(t, "device.password", map[string]any{"volume": notMounted, "password": "secret-pw", "repeat": "secret-pw"}, approve, nil)
	if out.err == nil || len(out.confirms) != 0 {
		t.Fatalf("a folder that is not a mounted TC002BOOT drive was accepted: %+v", out.err)
	}
}

func TestOpenCommandRevealsOnMacOS(t *testing.T) {
	name, args := openCommand("darwin", "/Users/me/.tc002/backups/Evil.app")
	if name != "open" || strings.Join(args, " ") != "-R /Users/me/.tc002/backups/Evil.app" {
		t.Fatalf("darwin: %s %v", name, args)
	}
	if name, args := openCommand("linux", "/x"); name != "xdg-open" || strings.Join(args, " ") != "/x" {
		t.Fatalf("linux: %s %v", name, args)
	}
}

func TestOpenMacPrivacySettings(t *testing.T) {
	prev := openMacPrivacyPane
	t.Cleanup(func() { openMacPrivacyPane = prev })

	var got []string
	openMacPrivacyPane = func(pane string) error { got = append(got, pane); return nil }
	if _, err := openLocalNetworkSettings(context.Background(), nil, nil); err != nil {
		t.Fatalf("openLocalNetworkSettings: %v", err)
	}
	if _, err := openAppManagementSettings(context.Background(), nil, nil); err != nil {
		t.Fatalf("openAppManagementSettings: %v", err)
	}
	if strings.Join(got, ",") != "Privacy_LocalNetwork,Privacy_AppBundles" {
		t.Fatalf("opened panes = %v", got)
	}

	openMacPrivacyPane = func(string) error { return errors.New("unsupported") }
	if _, err := openLocalNetworkSettings(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error from openLocalNetworkSettings")
	}
	if _, err := openAppManagementSettings(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error from openAppManagementSettings")
	}
}
