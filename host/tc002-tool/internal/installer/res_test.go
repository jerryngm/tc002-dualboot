package installer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/awtrix-weather/tc002-tool/internal/installer/installertest"
)

func resFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "res-"+name+".sqsh"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// padded makes a partition-sized dump: the filesystem followed by erased flash.
func padded(b []byte) []byte {
	return append(append([]byte(nil), b...), bytes.Repeat([]byte{0xFF}, ResSize-len(b))...)
}

func TestCheckResImage(t *testing.T) {
	if k, err := CheckResImage(padded(resFixture(t, "stock"))); err != nil || k != ResStock {
		t.Fatalf("stock: %v %v", k, err)
	}
	if k, err := CheckResImage(resFixture(t, "atomic")); err != nil || k != ResAtomicstack {
		t.Fatalf("atomicstack: %v %v", k, err)
	}
	for name, img := range map[string][]byte{
		"foreign":   resFixture(t, "other"),
		"not fs":    bytes.Repeat([]byte{0x11}, 4096),
		"too large": make([]byte, ResSize+1),
		"empty":     nil,
	} {
		if _, err := CheckResImage(img); !errors.Is(err, ErrResImage) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestResDigestMatchesPaddedImage(t *testing.T) {
	img := resFixture(t, "stock")
	full := padded(img)
	if ResDigest(trimErased(full)) != ResDigest(full) || len(trimErased(full)) > len(img) {
		t.Fatal("digest of the trimmed image must equal the full partition's")
	}
}

func resInstaller(mock *installertest.MockTransport, confirm ConfirmCallback) *Installer {
	mock.ProcMTD = "dev:    size   erasesize  name\nmtd3: 00800000 00010000 \"res\"\n"
	return New(Config{Addr: "192.168.1.50", LoadAssets: installertest.FakeAssets, Confirm: confirm,
		Dial: func(context.Context, string) (Transport, error) { return mock, nil }})
}

func TestWriteResHappyPathStopsWatchdogFirst(t *testing.T) {
	mock := installertest.NewMockTransport()
	img := padded(resFixture(t, "atomic"))
	res, err := resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true, Reboot: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != ResAtomicstack || res.ResSHA256 != ResDigest(img) {
		t.Fatalf("result %+v", res)
	}
	stop, write := -1, -1
	for i, c := range mock.Commands {
		if strings.HasPrefix(c, "setprop ctl.stop zkdaemon; setprop ctl.stop zkswe") {
			stop = i
		}
		if strings.Contains(c, " write-res ") {
			write = i
		}
	}
	if stop < 0 || write < stop {
		t.Fatalf("the watchdog and UI must stop before the write: %v", mock.Commands)
	}
	if len(mock.Pushed[remoteResPath]) != 0 && !mock.Rebooted {
		t.Fatal("staged image not removed")
	}
	if !mock.Rebooted {
		t.Fatal("no reboot")
	}
}

func TestWriteResRefusals(t *testing.T) {
	img := padded(resFixture(t, "stock"))

	// Declined consent: no device access at all.
	mock := installertest.NewMockTransport()
	_, err := resInstaller(mock, func(ConfirmRequest) (bool, error) { return false, nil }).
		WriteRes(context.Background(), WriteResOptions{Image: img})
	if !errors.Is(err, ErrConfirmationDeclined) || len(mock.Commands) != 0 {
		t.Fatalf("declined: %v, commands %v", err, mock.Commands)
	}

	// Softboot (USB mode): refused before staging the image.
	mock = installertest.NewMockTransport()
	mock.StatusBefore.Softboot = true
	_, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
	if !errors.Is(err, ErrSoftbootActive) || mock.Pushed[remoteResPath] != nil {
		t.Fatalf("softboot: %v", err)
	}

	// Unexpected partition layout.
	mock = installertest.NewMockTransport()
	inst := resInstaller(mock, nil)
	mock.ProcMTD = "mtd3: 00400000 00010000 \"res\"\n"
	if _, err = inst.WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true}); !errors.Is(err, ErrUnsupportedState) {
		t.Fatalf("layout: %v", err)
	}

	// A failed write reports res unchanged and restarts the clock cleanly.
	mock = installertest.NewMockTransport()
	mock.ResWriteFails = true
	_, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true, Reboot: false})
	if err == nil || !strings.Contains(err.Error(), "unchanged") || !mock.Rebooted {
		t.Fatalf("failed write: %v rebooted=%v", err, mock.Rebooted)
	}

	// Services that do not stop: nothing is written, the clock restarts.
	mock = installertest.NewMockTransport()
	mock.ServicesKeepRunning = true
	_, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
	for _, c := range mock.Commands {
		if strings.Contains(c, " write-res ") {
			t.Fatal("wrote while the stock UI was still running")
		}
	}
	if err == nil || !mock.Rebooted {
		t.Fatalf("services running: %v rebooted=%v", err, mock.Rebooted)
	}

	// A foreign image never reaches the device.
	mock = installertest.NewMockTransport()
	if _, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: resFixture(t, "other"), Accept: true}); !errors.Is(err, ErrResImage) || len(mock.Commands) != 0 {
		t.Fatalf("foreign: %v", err)
	}
}
