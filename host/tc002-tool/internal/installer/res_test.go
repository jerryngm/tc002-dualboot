package installer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/installer/installertest"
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
		RebootWait: time.Millisecond, ReconnectPoll: time.Millisecond, ResWriteTimeout: 2 * time.Second,
		Dial: func(context.Context, string) (Transport, error) {
			if err := mock.Dial(); err != nil {
				return nil, err
			}
			return mock, nil
		}})
}

// launchCmd returns the detached write-res command the engine sent.
func launchCmd(t *testing.T, mock *installertest.MockTransport) string {
	t.Helper()
	for _, c := range mock.Commands {
		if strings.Contains(c, " write-res ") {
			return c
		}
	}
	t.Fatalf("no write-res command in %v", mock.Commands)
	return ""
}

func TestWriteResDetachedSuccess(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.ResEarlyDials = 1 // Wi-Fi survives for a moment: same boot, writer busy
	mock.ResDropDials = 3  // then the clock is unreachable while it restarts
	img := padded(resFixture(t, "atomic"))
	var steps []string
	inst := resInstaller(mock, nil)
	inst.cfg.OnProgress = func(e ProgressEvent) { steps = append(steps, e.Step+":"+string(e.Level)) }
	res, err := inst.WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != ResAtomicstack || res.ResSHA256 != ResDigest(img) {
		t.Fatalf("result %+v", res)
	}
	cmd := launchCmd(t, mock)
	for _, flag := range []string{" --detach ", " --log " + remoteResLogPath, " --stop-stock-ui ", " --reboot", " --sha256 "} {
		if !strings.Contains(cmd, flag) {
			t.Fatalf("launch %q lacks %q", cmd, flag)
		}
	}
	for _, c := range mock.Commands {
		for _, tool := range []string{"sleep", "setprop", "grep", "head", "tail"} {
			if strings.Contains(c, tool+" ") {
				t.Fatalf("stock shell lacks %s: %q", tool, c)
			}
		}
	}
	if !mock.Rebooted || mock.Dials < 6 {
		t.Fatalf("rebooted=%v dials=%d", mock.Rebooted, mock.Dials)
	}
	// The digest comes from a fresh tc002-dualboot after the restart, and the log is removed.
	digest, restaged := -1, -1
	for i, c := range mock.Commands {
		if c == installertest.DualbootPath+" res-digest" {
			digest = i
		}
	}
	for i := range mock.PushedPaths {
		if mock.PushedPaths[i] == installertest.DualbootPath {
			restaged = i
		}
	}
	if digest < 0 || restaged < 1 || mock.Pushed[installertest.ResLogPath] != nil {
		t.Fatalf("digest=%d restaged=%d log=%q", digest, restaged, mock.Pushed[installertest.ResLogPath])
	}
	if !slices.Contains(steps, "res:warning") || !slices.Contains(steps, "res-wait:warning") || !slices.Contains(steps, "res-verify:info") {
		t.Fatalf("phases %v", steps)
	}
}

func TestWriteResDetachedFailures(t *testing.T) {
	img := padded(resFixture(t, "stock"))
	for name, tc := range map[string]struct {
		setup func(*installertest.MockTransport)
		check func(error) bool
	}{
		"rolled back": {func(m *installertest.MockTransport) { m.ResResult = "rolled_back" }, func(err error) bool {
			return strings.Contains(err.Error(), "res unchanged") && !errors.Is(err, ErrResRestoreNeeded)
		}},
		"failed unrestored": {func(m *installertest.MockTransport) { m.ResResult = "failed_unrestored" }, func(err error) bool {
			return errors.Is(err, ErrResRestoreNeeded) && strings.Contains(err.Error(), "run restore now")
		}},
		"ui stop timeout": {func(m *installertest.MockTransport) { m.ResResult = "not_written" }, func(err error) bool {
			return strings.Contains(err.Error(), "ui_stop_timeout") && strings.Contains(err.Error(), "res unchanged")
		}},
		"restart without result": {func(m *installertest.MockTransport) { m.ResResult = "none" }, func(err error) bool {
			return errors.Is(err, ErrResOutcomeUnknown)
		}},
		"reconnect timeout": {func(m *installertest.MockTransport) { m.ResNeverBack = true }, func(err error) bool {
			return errors.Is(err, ErrResOutcomeUnknown) && strings.Contains(err.Error(), "did not come back")
		}},
		"digest mismatch": {func(m *installertest.MockTransport) { m.ResDigestOut = strings.Repeat("ab", 32) }, func(err error) bool {
			return errors.Is(err, ErrResRestoreNeeded)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			mock := installertest.NewMockTransport()
			mock.ResDropDials = 2
			tc.setup(mock)
			_, err := resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
			if err == nil || !tc.check(err) {
				t.Fatalf("error %v", err)
			}
			if !mock.ResLaunched {
				t.Fatal("writer not launched")
			}
		})
	}
}

func TestWriteResCancelWhileWaiting(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.ResNeverBack = true
	ctx, cancel := context.WithCancel(context.Background())
	inst := resInstaller(mock, nil)
	inst.cfg.OnProgress = func(e ProgressEvent) {
		if e.Step == "res-wait" {
			cancel()
		}
	}
	_, err := inst.WriteRes(ctx, WriteResOptions{Image: padded(resFixture(t, "stock")), Accept: true})
	if !errors.Is(err, ErrResOutcomeUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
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

	// The writer refuses synchronously: nothing ran, no restart, image removed.
	mock = installertest.NewMockTransport()
	mock.ResRefuse = true
	_, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: img, Accept: true})
	if err == nil || !strings.Contains(err.Error(), "nothing was written") || mock.Rebooted || mock.Pushed[remoteResPath] != nil {
		t.Fatalf("refused: %v rebooted=%v", err, mock.Rebooted)
	}

	// A foreign image never reaches the device.
	mock = installertest.NewMockTransport()
	if _, err = resInstaller(mock, nil).WriteRes(context.Background(), WriteResOptions{Image: resFixture(t, "other"), Accept: true}); !errors.Is(err, ErrResImage) || len(mock.Commands) != 0 {
		t.Fatalf("foreign: %v", err)
	}
}

func TestParseResLog(t *testing.T) {
	log := "[+0.0s] detached\n[+1.0s] ERROR: boom\n[+1.1s] RES_WRITE_RESULT rolled_back reason=write_failed image_sha256=a res_sha256=unknown\n[+1.2s] RES_WRITE_REBOOT\n"
	st, f, errs := parseResLog(log)
	if st != "rolled_back" || f["reason"] != "write_failed" || f["res_sha256"] != "unknown" || len(errs) != 1 || errs[0] != "boom" {
		t.Fatalf("%q %v %v", st, f, errs)
	}
	if st, _, _ := parseResLog("[+0.0s] detached\n"); st != "" {
		t.Fatalf("no result line parsed as %q", st)
	}
}
