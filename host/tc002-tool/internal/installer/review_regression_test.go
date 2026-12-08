package installer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/backup"
	"github.com/awtrix-weather/tc002-tool/internal/installer/installertest"
)

// H3: `install --yes` without erase-window consent must fail before any
// stage1 write (or any other device mutation).
func TestInstallNonInteractiveWithoutEraseConsentWritesNothing(t *testing.T) {
	mock := installertest.NewMockTransport()
	dialed := false
	inst := New(Config{
		Addr: "192.168.1.50",
		Dial: func(context.Context, string) (Transport, error) {
			dialed = true
			return mock, nil
		},
		LoadAssets: installertest.FakeAssets,
	})
	_, err := inst.Install(context.Background(), InstallOptions{
		BackupDir:          t.TempDir(),
		AcceptPowerConfirm: true,
	})
	if !errors.Is(err, ErrConfirmationDeclined) || !strings.Contains(err.Error(), string(ConfirmUBootEraseWindow)) {
		t.Fatalf("expected uboot_erase_window decline, got %v", err)
	}
	if dialed || len(mock.Commands) != 0 || len(mock.PushedPaths) != 0 {
		t.Fatalf("expected no device access, dial=%v cmds=%v pushes=%v", dialed, mock.Commands, mock.PushedPaths)
	}
}

func TestInstallNonInteractiveWithBothConsentsSucceeds(t *testing.T) {
	mock := installertest.NewMockTransport()
	inst := New(Config{
		Addr:             "192.168.1.50",
		Dial:             func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets:       installertest.FakeAssets,
		RebootWait:       time.Millisecond,
		ReconnectTimeout: time.Second,
		ReconnectPoll:    time.Millisecond,
	})
	if _, err := inst.Install(context.Background(), InstallOptions{
		BackupDir:              filepath.Join(t.TempDir(), "b"),
		AcceptPowerConfirm:     true,
		AcceptUBootEraseWindow: true,
	}); err != nil {
		t.Fatalf("legacy unattended install failed: %v", err)
	}
}

// H1: a reused --backup-dir must never overwrite an earlier mtd backup.
func TestBackupReusedDirNeverOverwritesEarlierBackup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unit-backup")
	clock := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	mock := installertest.NewMockTransport()
	inst := New(Config{
		Addr:       "192.168.1.50",
		Dial:       func(context.Context, string) (Transport, error) { return mock, nil },
		LoadAssets: installertest.FakeAssets,
		Now:        func() time.Time { return clock },
	})
	first, err := inst.Backup(context.Background(), dir)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}
	if first.Dir != dir {
		t.Fatalf("first backup dir = %q, want %q", first.Dir, dir)
	}
	factory, err := os.ReadFile(first.MTD0Path)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a now-hooked unit: mtd0 contents differ on the second run.
	mock.MTDData["/dev/mtd/mtd0"] = bytes.Repeat([]byte{0x77}, len(factory))
	second, err := inst.Backup(context.Background(), dir)
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}
	if second.Dir == first.Dir || filepath.Dir(second.Dir) != dir {
		t.Fatalf("second backup dir = %q, want a new subdirectory of %q", second.Dir, dir)
	}
	still, err := os.ReadFile(first.MTD0Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(still, factory) {
		t.Fatalf("earlier mtd0 backup was overwritten")
	}
	if err := backup.VerifyDirectory(first.Dir); err != nil {
		t.Fatalf("earlier backup no longer verifies: %v", err)
	}
	if err := backup.VerifyDirectory(second.Dir); err != nil {
		t.Fatalf("second backup does not verify: %v", err)
	}

	// The same second again would collide with the subdirectory: refuse.
	if _, err := inst.Backup(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("expected refusal on colliding backup dir, got %v", err)
	}
}
