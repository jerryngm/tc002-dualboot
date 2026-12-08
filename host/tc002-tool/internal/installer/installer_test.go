package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/assets"
	"github.com/awtrix-weather/tc002-tool/internal/backup"
	"github.com/awtrix-weather/tc002-tool/internal/installer/installertest"
)

// The shared mock must keep the installer's status and plan shapes.
var (
	_ = StatusResult(installertest.Status{})
	_ = PlanResult(installertest.Plan{})
)

func TestMockResDigestMatchesEngine(t *testing.T) {
	img := []byte("res image bytes")
	if installertest.ResDigest(img) != ResDigest(img) {
		t.Fatal("installertest.ResDigest drifted from installer.ResDigest")
	}
}

func TestInstallHappyPath(t *testing.T) {
	mock := installertest.NewMockTransport()
	backupDir := filepath.Join(t.TempDir(), "unit-backup")

	var confirmedKinds []ConfirmKind
	inst := New(Config{
		Addr:             "192.168.1.50",
		Dial:             func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets:       installertest.FakeAssets,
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
	for _, p := range mock.PushedPaths {
		if !strings.HasPrefix(p, "/tmp/") {
			t.Fatalf("pushed to non-/tmp path %q", p)
		}
	}
	// Verify backup directory & SHA256SUMS.txt are intact.
	if err := backup.VerifyDirectory(backupDir); err != nil {
		t.Fatalf("backup VerifyDirectory: %v", err)
	}
	// Verify upgrade-stage1 used exact Frozen Contract #1 flags.
	bundle, _ := installertest.FakeAssets()
	wantUpgrade := fmt.Sprintf("/tmp/tc002-dualboot upgrade-stage1 --src /tmp/stage1 --sha256 %s", bundle.Stage1SHA256)
	foundUpgrade := false
	for _, c := range mock.Commands {
		if c == wantUpgrade {
			foundUpgrade = true
		}
	}
	if !foundUpgrade {
		t.Fatalf("missing expected command %q in %v", wantUpgrade, mock.Commands)
	}
}

func TestInstallRefusesSoftbootTrue(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.StatusBefore.Softboot = true

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
	})

	_, err := inst.Install(context.Background(), InstallOptions{BackupDir: t.TempDir()})
	if !errors.Is(err, ErrSoftbootActive) {
		t.Fatalf("expected ErrSoftbootActive, got %v", err)
	}
	for _, c := range mock.Commands {
		if strings.Contains(c, " install ") || strings.Contains(c, "upgrade-stage1") {
			t.Fatalf("flash/stage1 command ran despite softboot=true: %s", c)
		}
	}
}

func TestStagingSHAMismatchAbortsBeforeExecution(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.CorruptRemoteSHA = "/tmp/tc002-dualboot"

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
	})

	_, err := inst.Status(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected on-device sha256 mismatch error, got %v", err)
	}
	for _, c := range mock.Commands {
		if strings.Contains(c, "status --json") {
			t.Fatalf("executed /tmp/tc002-dualboot despite SHA-256 mismatch")
		}
	}
}

func TestInstallExit2TriggersHostRestoreBlock4Fallback(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.InstallExitCode = 2
	backupDir := filepath.Join(t.TempDir(), "unit-backup")

	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
		Confirm:    func(ConfirmRequest) (bool, error) { return true, nil },
	})

	_, err := inst.Install(context.Background(), InstallOptions{BackupDir: backupDir})
	if err == nil {
		t.Fatalf("expected error when install exits 2")
	}
	if !mock.RestoreCalled {
		t.Fatalf("expected host restore-block4 fallback to be invoked on exit 2")
	}
	wantRestore := "/tmp/tc002-dualboot restore-block4 --backup /tmp/mtd0.bak --i-accept-uboot-erase-window"
	if mock.RestoreCmd != wantRestore {
		t.Fatalf("restore cmd = %q, want %q", mock.RestoreCmd, wantRestore)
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
			return installertest.NewMockTransport(), nil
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
	mock := installertest.NewMockTransport()
	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
	})

	if err := inst.RamUnlock(context.Background(), RamUnlockOptions{Enable: true, AcceptUBootEraseWindow: true}); err != nil {
		t.Fatalf("RamUnlock: %v", err)
	}

	mtd0File := filepath.Join(t.TempDir(), "mtd0.bin")
	if err := os.WriteFile(mtd0File, mock.MTDData["/dev/mtd/mtd0"], 0o600); err != nil {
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
		for _, got := range mock.Commands {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing contract command %q in %v", want, mock.Commands)
		}
	}
}

func TestStagingFallsBackToSyncRecvWhenSha256sumMissing(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.MissingSha256sum = true

	inst := New(Config{
		Addr:       "192.0.2.10:5555",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
	})
	st, err := inst.Status(context.Background())
	if err != nil {
		t.Fatalf("expected Status to succeed via sync:RECV readback fallback, got: %v", err)
	}
	if st.State != "factory" {
		t.Fatalf("unexpected state %q", st.State)
	}

	mockBad := installertest.NewMockTransport()
	mockBad.MissingSha256sum = true
	mockBad.CorruptPullData = true
	instBad := New(Config{
		Addr:       "192.0.2.10:5555",
		Dial:       func(context.Context, string) (Transport, error) { return mockBad, nil },
		LoadAssets: installertest.FakeAssets,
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
			mock := installertest.NewMockTransport()
			dialCalled := false
			inst := New(Config{
				Addr: "192.168.1.50",
				Dial: func(context.Context, string) (Transport, error) {
					dialCalled = true
					return mock, nil
				},
				LoadAssets: installertest.FakeAssets,
			})
			if _, err := inst.Install(context.Background(), tc.opts); err == nil {
				t.Fatalf("expected preflight error for %s", tc.name)
			}
			if dialCalled || len(mock.Commands) != 0 {
				t.Fatalf("expected zero dial/device commands on preflight failure, dial=%v cmds=%v", dialCalled, mock.Commands)
			}
		})
	}
}
