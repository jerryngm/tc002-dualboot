package installer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A drive with a bootable layout must not receive packages or a request
// until a USB image that activates and rolls back generations exists.
func TestStageRefusesWithoutProvisioningConsumer(t *testing.T) {
	root := t.TempDir()
	boot := filepath.Join(root, "tc002boot")
	if err := os.MkdirAll(filepath.Join(boot, "payload", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boot, "manifest.txt"), []byte("format=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &USBStager{VolumeRoot: root, Preview: &SetupPreview{Selection: DefaultGuidedSelection()}}
	err := s.Stage(context.Background())
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("Stage error = %v, want ErrNotImplemented", err)
	}
	for _, name := range []string{stagingDirName, requestFileName} {
		if _, err := os.Lstat(filepath.Join(boot, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was created (err=%v)", name, err)
		}
	}
}

func TestAvailableUSBBytes(t *testing.T) {
	n, err := availableUSBBytes(t.TempDir())
	if err != nil || n <= 0 {
		t.Fatalf("availableUSBBytes = %d, %v", n, err)
	}
}
