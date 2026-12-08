//go:build darwin || linux

package diskwriter

import (
	"errors"
	"os"
	"testing"
)

func TestSameDeviceNode(t *testing.T) {
	f, err := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no /dev/null:", err)
	}
	defer f.Close()
	if err := sameDeviceNode(f, "/dev/null"); err != nil {
		t.Fatalf("same node refused: %v", err)
	}
	if err := sameDeviceNode(f, "/dev/zero"); !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("another device accepted: %v", err)
	}
	if err := sameDeviceNode(f, "/dev/does-not-exist"); !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("missing node accepted: %v", err)
	}
	if err := sameDeviceNode(&fakeDevice{}, "/dev/null"); !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("a device that is not a file accepted: %v", err)
	}
}
