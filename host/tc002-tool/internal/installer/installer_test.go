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
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/assets"
	"github.com/awtrix-weather/tc002-tool/internal/backup"
)

type mockTransport struct {
	pushed              map[string][]byte
	pushedPaths         []string
	commands            []string
	mtdData             map[string][]byte
	procMTD             string
	statusBefore        StatusResult
	statusAfter         StatusResult
	planRes             PlanResult
	rebooted            bool
	corruptRemoteSHA    string // if non-empty, return wrong sha256sum for this path
	missingSha256sum    bool   // simulate stock busybox without sha256sum
	corruptPullData     bool   // corrupt bytes returned by Pull()
	installExitCode     int
	restoreCalled       bool
	restoreCmd          string
	ramlogOut           string
	resWriteFails       bool
	servicesKeepRunning bool
}

func newMockTransport() *mockTransport {
	mtd0 := bytes.Repeat([]byte{0xA5, 0x0A, 0x0D, 0x5A}, 1024) // 4096 bytes for fast tests
	mtd1 := bytes.Repeat([]byte{0x11}, 2048)
	mtd2 := bytes.Repeat([]byte{0x22}, 2048)
	mtd3 := bytes.Repeat([]byte{0x33}, 2048)
	mtd4 := bytes.Repeat([]byte{0x44}, 1024)
	mtd5 := bytes.Repeat([]byte{0x55}, 1024)
	return &mockTransport{
		pushed: make(map[string][]byte),
		mtdData: map[string][]byte{
			"/dev/mtd/mtd0": mtd0,
			"/dev/mtd/mtd1": mtd1,
			"/dev/mtd/mtd2": mtd2,
			"/dev/mtd/mtd3": mtd3,
			"/dev/mtd/mtd4": mtd4,
			"/dev/mtd/mtd5": mtd5,
		},
		procMTD: `dev:    size   erasesize  name
mtd0: 00001000 00001000 "BOOT0"
mtd1: 00000800 00000800 "KERNEL"
mtd2: 00000800 00000800 "rootfs"
mtd3: 00000800 00000800 "res"
mtd4: 00000400 00000400 "config"
mtd5: 00000400 00000400 "MISC"
`,
		statusBefore: StatusResult{
			State:       "factory",
			HookVersion: 0,
			Softboot:    false,
			RamUnlocked: false,
			DeviceID:    "tc002-unit-42",
			UnameV:      "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026",
		},
		statusAfter: StatusResult{
			State:       "installed",
			HookVersion: 1,
			Softboot:    false,
			RamUnlocked: false,
			DeviceID:    "tc002-unit-42",
			UnameV:      "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026",
		},
		planRes: PlanResult{
			State:              "factory",
			Action:             "install",
			RamUnlockedCurrent: false,
			RamUnlockedTarget:  false,
			BootargsBefore:     "init=/sbin/init mtdparts=...",
			BootargsAfter:      "init=/bin/sh mtdparts=... -- -c ...",
			CurrentMTD0SHA256:  "aaaa",
			ExpectedMTD0SHA256: "bbbb",
			UbootTailInvariant: true,
		},
		ramlogOut: "RAMLOG: boot ok\n",
	}
}

func (m *mockTransport) Push(_ context.Context, src io.Reader, remotePath string, _ os.FileMode) (int64, error) {
	b, err := io.ReadAll(src)
	if err != nil {
		return 0, err
	}
	m.pushed[remotePath] = b
	m.pushedPaths = append(m.pushedPaths, remotePath)
	return int64(len(b)), nil
}

func (m *mockTransport) Pull(_ context.Context, remotePath string, dst io.Writer) (int64, error) {
	b, ok := m.pushed[remotePath]
	if !ok {
		return 0, fmt.Errorf("missing mock pushed file %s", remotePath)
	}
	out := append([]byte(nil), b...)
	if m.corruptPullData && len(out) > 0 {
		out[0] ^= 0xFF
	}
	n, err := dst.Write(out)
	return int64(n), err
}

func (m *mockTransport) ExecOrChunkedPull(_ context.Context, devicePath string, _ int64, dst io.Writer, _ func(done, total int64)) (bool, error) {
	data, ok := m.mtdData[devicePath]
	if !ok {
		return false, fmt.Errorf("missing mock device %s", devicePath)
	}
	_, err := dst.Write(data)
	return false, err
}

func (m *mockTransport) Shell(_ context.Context, cmd string) (string, int, error) {
	m.commands = append(m.commands, cmd)
	switch {
	case strings.HasPrefix(cmd, "chmod "):
		return "", 0, nil

	case strings.HasPrefix(cmd, "sha256sum "):
		if m.missingSha256sum {
			return "/bin/sh: sha256sum: not found", 127, nil
		}
		path := strings.TrimSpace(strings.TrimPrefix(cmd, "sha256sum "))
		if m.corruptRemoteSHA == path {
			return "0000000000000000000000000000000000000000000000000000000000000000  " + path, 0, nil
		}
		b, ok := m.pushed[path]
		if !ok {
			return "no such file", 1, nil
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:]) + "  " + path, 0, nil

	case cmd == "[ -e /dev/mtd/mtd0 ] && echo SUBDIR || echo ROOT":
		return "SUBDIR", 0, nil

	case cmd == "cat /proc/mtd":
		return m.procMTD, 0, nil

	case cmd == "cat /proc/cmdline":
		return "console=ttyS0,115200 init=/sbin/init mtdparts=NOR_FLASH:320K(BOOT0)", 0, nil

	case cmd == remoteDualbootPath+" status --json":
		st := m.statusBefore
		if m.rebooted {
			st = m.statusAfter
		}
		b, _ := json.Marshal(st)
		return string(b), 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" plan --json "):
		b, _ := json.Marshal(m.planRes)
		return string(b), 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" upgrade-stage1 "):
		return "STAGE1_OK", 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" install "):
		if m.installExitCode != 0 {
			return "FLASH_VERIFY_FAIL", m.installExitCode, nil
		}
		return "INSTALL_OK", 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" restore-block4 "):
		m.restoreCalled = true
		m.restoreCmd = cmd
		return "RESTORE_OK", 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" ram-unlock "):
		return "RAM_UNLOCK_OK", 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" uninstall "):
		return "UNINSTALL_OK", 0, nil

	case strings.HasPrefix(cmd, "setprop ctl.stop zkdaemon"):
		if m.servicesKeepRunning {
			return "zkdaemon=running zkswe=running", 0, nil
		}
		return "zkdaemon=stopped zkswe=stopped", 0, nil

	case strings.HasPrefix(cmd, remoteDualbootPath+" write-res "):
		img, ok := m.pushed[remoteResPath]
		if !ok || m.resWriteFails {
			return "ERROR: write failed; res is unchanged\nrc=1", 0, nil
		}
		return "RES_WRITE_OK image_sha256=x res_sha256=" + ResDigest(img) + "\nrc=0", 0, nil

	case cmd == "rm -f "+remoteResPath:
		delete(m.pushed, remoteResPath)
		return "", 0, nil

	case cmd == remoteDualbootPath+" ramlog-dump":
		return m.ramlogOut, 0, nil

	case cmd == "sync; reboot":
		m.rebooted = true
		// /tmp is tmpfs and cleared across reboot.
		m.pushed = make(map[string][]byte)
		return "", 0, nil
	}
	return "unexpected command: " + cmd, 1, nil
}

func (m *mockTransport) Close() error { return nil }

func fakeAssetLoader() (*assets.Bundle, error) {
	db := []byte("\x7fELF-fake-dualboot-binary")
	s1 := []byte("\x7fELF-fake-stage1-binary")
	hDB := sha256.Sum256(db)
	hS1 := sha256.Sum256(s1)
	return &assets.Bundle{
		Dualboot:       db,
		DualbootSHA256: hex.EncodeToString(hDB[:]),
		Stage1:         s1,
		Stage1SHA256:   hex.EncodeToString(hS1[:]),
	}, nil
}

func TestInstallHappyPath(t *testing.T) {
	mock := newMockTransport()
	backupDir := filepath.Join(t.TempDir(), "unit-backup")

	var confirmedKinds []ConfirmKind
	inst := New(Config{
		Addr:             "192.168.1.50",
		Dial:             func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets:       fakeAssetLoader,
		RebootWait:       time.Millisecond,
		ReconnectTimeout: time.Second,
		ReconnectPoll:    time.Millisecond,
		Confirm: func(req ConfirmRequest) (bool, error) {
			confirmedKinds = append(confirmedKinds, req.Kind)
			return true, nil
		},
	})

	res, err := inst.Install(context.Background(), InstallOptions{
		BackupDir: backupDir,
	})
	if err != nil {
		t.Fatalf("Install happy path failed: %v", err)
	}
	if !res.Rebooted || res.FinalStatus == nil || res.FinalStatus.State != "installed" {
		t.Fatalf("unexpected final result: %+v", res)
	}
	if len(confirmedKinds) != 2 || confirmedKinds[0] != ConfirmPower || confirmedKinds[1] != ConfirmUBootEraseWindow {
		t.Fatalf("expected power + C3 confirmations, got %v", confirmedKinds)
	}
	// Verify every push went strictly under /tmp/ (never /data).
	for _, p := range mock.pushedPaths {
		if !strings.HasPrefix(p, "/tmp/") {
			t.Fatalf("pushed to non-/tmp path %q", p)
		}
	}
	// Verify backup directory & SHA256SUMS.txt are intact.
	if err := backup.VerifyDirectory(backupDir); err != nil {
		t.Fatalf("backup VerifyDirectory: %v", err)
	}
	// Verify upgrade-stage1 used exact Frozen Contract #1 flags.
	bundle, _ := fakeAssetLoader()
	wantUpgrade := fmt.Sprintf("/tmp/tc002-dualboot upgrade-stage1 --src /tmp/stage1 --sha256 %s", bundle.Stage1SHA256)
	foundUpgrade := false
	for _, c := range mock.commands {
		if c == wantUpgrade {
			foundUpgrade = true
		}
	}
	if !foundUpgrade {
		t.Fatalf("missing expected command %q in %v", wantUpgrade, mock.commands)
	}
}

func TestInstallRefusesSoftbootTrue(t *testing.T) {
	mock := newMockTransport()
	mock.statusBefore.Softboot = true

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: fakeAssetLoader,
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
	})

	_, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if !errors.Is(err, ErrSoftbootActive) {
		t.Fatalf("expected ErrSoftbootActive, got %v", err)
	}
	for _, c := range mock.commands {
		if strings.Contains(c, " install ") || strings.Contains(c, "upgrade-stage1") {
			t.Fatalf("flash/stage1 command ran despite softboot=true: %s", c)
		}
	}
}

func TestStagingSHAMismatchAbortsBeforeExecution(t *testing.T) {
	mock := newMockTransport()
	mock.corruptRemoteSHA = "/tmp/tc002-dualboot"

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: fakeAssetLoader,
	})

	_, err := inst.Status(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected on-device sha256 mismatch error, got %v", err)
	}
	for _, c := range mock.commands {
		if strings.Contains(c, "status --json") {
			t.Fatalf("executed /tmp/tc002-dualboot despite SHA-256 mismatch")
		}
	}
}

func TestInstallExit2TriggersHostRestoreBlock4Fallback(t *testing.T) {
	mock := newMockTransport()
	mock.installExitCode = 2
	backupDir := filepath.Join(t.TempDir(), "unit-backup")

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: fakeAssetLoader,
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
	})

	_, err := inst.Install(context.Background(), InstallOptions{BackupDir: backupDir})
	if err == nil {
		t.Fatalf("expected error when install exits 2")
	}
	if !mock.restoreCalled {
		t.Fatalf("expected host restore-block4 fallback to be invoked on exit 2")
	}
	wantRestore := "/tmp/tc002-dualboot restore-block4 --backup /tmp/mtd0.bak --i-accept-uboot-erase-window"
	if mock.restoreCmd != wantRestore {
		t.Fatalf("restore cmd = %q, want %q", mock.restoreCmd, wantRestore)
	}
	if !strings.Contains(err.Error(), "host restore-block4 succeeded") {
		t.Fatalf("expected error message reporting restore-block4 success, got: %v", err)
	}
}

func TestPlaceholderAssetsFailClosedBeforeDial(t *testing.T) {
	dialCalled := false
	inst := New(Config{
		Addr: "192.168.1.50",
		Dial: func(context.Context, string) (Transport, error) {
			dialCalled = true
			return newMockTransport(), nil
		},
		// Default LoadAssets uses assets.Load() with dev placeholders.
	})

	_, err := inst.Status(context.Background())
	if !errors.Is(err, assets.ErrPlaceholderAssets) {
		t.Fatalf("expected assets.ErrPlaceholderAssets, got %v", err)
	}
	if dialCalled {
		t.Fatalf("Dial should not be called when embedded assets are placeholders")
	}
}

func TestOtherOperationsFollowFrozenContractFlags(t *testing.T) {
	mock := newMockTransport()
	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: fakeAssetLoader,
	})

	if err := inst.RamUnlock(context.Background(), RamUnlockOptions{Enable: true, AcceptUBootEraseWindow: true}); err != nil {
		t.Fatalf("RamUnlock: %v", err)
	}

	mtd0File := filepath.Join(t.TempDir(), "mtd0.bin")
	if err := os.WriteFile(mtd0File, mock.mtdData["/dev/mtd/mtd0"], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := inst.Uninstall(context.Background(), UninstallOptions{BackupMTD0Path: mtd0File, AcceptUBootEraseWindow: true}); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}

	dump, err := inst.RamlogDump(context.Background())
	if err != nil || !strings.Contains(dump, "RAMLOG: boot ok") {
		t.Fatalf("RamlogDump: dump=%q err=%v", dump, err)
	}

	wantCmds := []string{
		"/tmp/tc002-dualboot ram-unlock --enable --i-accept-uboot-erase-window",
		"/tmp/tc002-dualboot uninstall --backup /tmp/mtd0.bak --i-accept-uboot-erase-window",
		"/tmp/tc002-dualboot ramlog-dump",
	}
	for _, want := range wantCmds {
		found := false
		for _, got := range mock.commands {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing contract command %q in %v", want, mock.commands)
		}
	}
}

func TestStagingFallsBackToSyncRecvWhenSha256sumMissing(t *testing.T) {
	mock := newMockTransport()
	mock.missingSha256sum = true

	inst := New(Config{
		Addr:       "192.0.2.10:5555",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: fakeAssetLoader,
	})
	st, err := inst.Status(context.Background())
	if err != nil {
		t.Fatalf("expected Status to succeed via sync:RECV readback fallback, got: %v", err)
	}
	if st.State != "factory" {
		t.Fatalf("unexpected state %q", st.State)
	}

	mockBad := newMockTransport()
	mockBad.missingSha256sum = true
	mockBad.corruptPullData = true
	instBad := New(Config{
		Addr:       "192.0.2.10:5555",
		Dial:       func(context.Context, string) (Transport, error) { return mockBad, nil },
		LoadAssets: fakeAssetLoader,
	})
	if _, err := instBad.Status(context.Background()); err == nil || !strings.Contains(err.Error(), "readback sha256 mismatch") {
		t.Fatalf("expected readback sha256 mismatch error, got: %v", err)
	}
}

func TestInstallSwitcherPreflightFailsBeforeDialOrMutation(t *testing.T) {
	cases := []struct {
		name string
		opts InstallOptions
	}{
		{
			name: "password without volume",
			opts: InstallOptions{
				SwitcherPassword:       []byte("secret-pw"),
				AcceptPowerConfirm:     true,
				AcceptUBootEraseWindow: true,
			},
		},
		{
			name: "invalid empty password with volume",
			opts: InstallOptions{
				SwitcherVolume:         t.TempDir(),
				SwitcherPassword:       []byte(""),
				AcceptPowerConfirm:     true,
				AcceptUBootEraseWindow: true,
			},
		},
		{
			name: "non-existent volume",
			opts: InstallOptions{
				SwitcherVolume:         filepath.Join(t.TempDir(), "missing"),
				SwitcherPassword:       []byte("secret-pw"),
				AcceptPowerConfirm:     true,
				AcceptUBootEraseWindow: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMockTransport()
			dialCalled := false
			inst := New(Config{
				Addr: "192.168.1.50",
				Dial: func(context.Context, string) (Transport, error) {
					dialCalled = true
					return mock, nil
				},
				LoadAssets: fakeAssetLoader,
			})
			if _, err := inst.Install(context.Background(), tc.opts); err == nil {
				t.Fatalf("expected preflight error for %s", tc.name)
			}
			if dialCalled || len(mock.commands) != 0 {
				t.Fatalf("expected zero dial/device commands on preflight failure, dial=%v cmds=%v", dialCalled, mock.commands)
			}
		})
	}
}
