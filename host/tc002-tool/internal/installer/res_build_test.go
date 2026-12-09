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

	"tc002-tool/internal/installer/installertest"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/resimage/resimagetest"
)

func synthInputs(t *testing.T) (stock, tgz []byte) {
	t.Helper()
	stock, err := resimagetest.Stock(nil)
	if err != nil {
		t.Fatal(err)
	}
	tgz, err = resimagetest.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	return stock, tgz
}

func writeBackup(t *testing.T, base, device string, ts time.Time, img []byte) string {
	t.Helper()
	dir, err := resimagetest.WriteBackup(base, device, ts, img)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFindStockResBackupPicksNewestVerifiedStock(t *testing.T) {
	stock, tgz := synthInputs(t)
	built, err := New(Config{}).BuildRes(context.Background(), stock, ResBuildOptions{Runtime: tgz, Pin: resimagetest.Pin(tgz)})
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.UTC) }
	const dev = "tc002-unit-42"
	want := writeBackup(t, base, dev, day(3), stock)
	writeBackup(t, base, dev, day(1), stock)                   // older
	writeBackup(t, base, "other-clock", day(9), stock)         // another clock
	writeBackup(t, base, dev, day(4), built.Image)             // Atomicstack, not stock
	writeBackup(t, base, dev, day(5), stock[:len(stock)-4096]) // not a full dump
	tampered := writeBackup(t, base, dev, day(6), stock)       // modified after the backup
	if err := os.WriteFile(filepath.Join(tampered, ResBackupFile), append(bytes.Clone(stock[:len(stock)-1]), 0), 0o600); err != nil {
		t.Fatal(err)
	}
	unlisted := writeBackup(t, base, dev, day(7), stock)
	if err := os.WriteFile(filepath.Join(unlisted, "SHA256SUMS.txt"), []byte(strings.Repeat("0", 64)+"  mtd0-BOOT0.bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "stray-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got, skipped, err := FindStockResBackup(context.Background(), base, dev)
	if err != nil {
		t.Fatalf("FindStockResBackup: %v", err)
	}
	if got.Dir != want || !got.Verified || !got.Time.Equal(day(3)) || got.SHA256 != ResDigest(stock) || !bytes.Equal(got.Image, stock) {
		t.Fatalf("picked %s (%v, verified %v)", got.Dir, got.Time, got.Verified)
	}
	if len(skipped) != 4 {
		t.Fatalf("skipped %+v, want the 4 newer unusable backups", skipped)
	}
	for _, s := range skipped {
		if s.Reason == "" {
			t.Fatalf("skipped %s without a reason", s.Name)
		}
	}
	if !strings.Contains(skipped[1].Reason, "mismatch") {
		t.Fatalf("tampered backup reason %q", skipped[1].Reason)
	}

	if _, _, err := FindStockResBackup(context.Background(), base, "unknown-clock"); !errors.Is(err, ErrNoStockResBackup) {
		t.Fatalf("unknown clock: %v", err)
	}
	if _, _, err := FindStockResBackup(context.Background(), base, ""); !errors.Is(err, ErrNoStockResBackup) {
		t.Fatalf("empty device id: %v", err)
	}
	if _, _, err := FindStockResBackup(context.Background(), filepath.Join(base, "missing"), dev); !errors.Is(err, ErrNoStockResBackup) {
		t.Fatalf("missing base: %v", err)
	}
	if _, err := LoadStockResBackup(tampered); !errors.Is(err, ErrResImage) {
		t.Fatalf("LoadStockResBackup(tampered) = %v", err)
	}
}

func TestBuildResUsesOnlyTheReviewedRuntime(t *testing.T) {
	stock, tgz := synthInputs(t)
	pin := resimagetest.Pin(tgz)
	var events []ProgressEvent
	in := New(Config{OnProgress: func(e ProgressEvent) { events = append(events, e) }})
	built, err := in.BuildRes(context.Background(), stock, ResBuildOptions{Runtime: tgz, Pin: pin})
	if err != nil {
		t.Fatalf("BuildRes: %v", err)
	}
	if kind, err := CheckResImage(built.Image); err != nil || kind != ResAtomicstack || len(built.Image) != ResSize {
		t.Fatalf("built %s, %v", kind, err)
	}
	if built.Report.SHA256 != ResDigest(built.Image) || built.StockSHA256 != ResDigest(stock) || built.RuntimeTag != pin.Tag {
		t.Fatalf("result %+v", built)
	}
	if len(events) == 0 || events[len(events)-1].Level != LevelSuccess {
		t.Fatalf("events %+v", events)
	}

	// A local file must be the pinned one.
	if _, err := in.BuildRes(context.Background(), stock, ResBuildOptions{Runtime: append(bytes.Clone(tgz), 0), Pin: pin}); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("unpinned runtime: %v", err)
	}
	if _, err := in.BuildRes(context.Background(), stock, ResBuildOptions{Runtime: tgz}); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("synthetic runtime against the real pin: %v", err)
	}
	if _, err := in.BuildRes(context.Background(), built.Image, ResBuildOptions{Runtime: tgz, Pin: pin}); !errors.Is(err, ErrResImage) {
		t.Fatalf("Atomicstack image as stock: %v", err)
	}

	// Download: the bytes are checked against the pin.
	url := packages.PinnedArtifact(pin).URL
	doer := &fakeHTTP{bodies: map[string][]byte{url: tgz}}
	got, err := in.BuildRes(context.Background(), stock, ResBuildOptions{Resolver: pinnedAs{pin}, Client: doer, Pin: pin})
	if err != nil || !bytes.Equal(got.Image, built.Image) {
		t.Fatalf("downloaded build: %v", err)
	}
	bad := bytes.Clone(tgz)
	bad[len(bad)/2] ^= 0xFF
	doer.bodies[url] = bad
	if _, err := in.BuildRes(context.Background(), stock, ResBuildOptions{Resolver: pinnedAs{pin}, Client: doer, Pin: pin}); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("tampered download: %v", err)
	}
}

func builtImage(t *testing.T) []byte {
	t.Helper()
	stock, tgz := synthInputs(t)
	built, err := New(Config{}).BuildRes(context.Background(), stock, ResBuildOptions{Runtime: tgz, Pin: resimagetest.Pin(tgz)})
	if err != nil {
		t.Fatal(err)
	}
	return built.Image
}

func TestResMountCheck(t *testing.T) {
	img := builtImage(t)
	run := func(mock *installertest.MockTransport) (*ResMountCheckResult, error) {
		return resInstaller(mock, nil).ResMountCheck(context.Background(), img)
	}

	mock := installertest.NewMockTransport()
	res, err := run(mock)
	if err != nil || res.Skipped || mock.Mounted != 1 {
		t.Fatalf("check: %+v %v (mounted %d)", res, err, mock.Mounted)
	}
	if _, left := mock.Pushed[installertest.ResCheckImage]; left {
		t.Fatal("the staged image was not deleted")
	}
	if mock.Wrote() {
		t.Fatal("the check wrote to the clock")
	}

	for name, tc := range map[string]struct {
		setup  func(*installertest.MockTransport)
		reason string
	}{
		"low memory":         {func(m *installertest.MockTransport) { m.MemAvailableKB = 3000 }, "not enough free memory"},
		"no loop":            {func(m *installertest.MockTransport) { m.NoLoop = true }, "no loop devices"},
		"mount without loop": {func(m *installertest.MockTransport) { m.MountUnsupported = true }, "mount -o loop is not available"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := installertest.NewMockTransport()
			tc.setup(mock)
			res, err := run(mock)
			if err != nil || !res.Skipped || !strings.Contains(res.Reason, tc.reason) {
				t.Fatalf("got %+v, %v; want skipped: %s", res, err, tc.reason)
			}
			if _, left := mock.Pushed[installertest.ResCheckImage]; left {
				t.Fatal("the staged image was not deleted")
			}
		})
	}

	mock = installertest.NewMockTransport()
	mock.MountKernelError = true
	if _, err := run(mock); !errors.Is(err, ErrResMountFailed) {
		t.Fatalf("kernel refusal: %v", err)
	}
	if _, left := mock.Pushed[installertest.ResCheckImage]; left {
		t.Fatal("the staged image was not deleted after a failure")
	}

	mock = installertest.NewMockTransport()
	mock.StatusBefore.Softboot = true
	if _, err := run(mock); !errors.Is(err, ErrSoftbootActive) {
		t.Fatalf("USB system: %v", err)
	}
	stock, _ := synthInputs(t)
	if _, err := resInstaller(installertest.NewMockTransport(), nil).ResMountCheck(context.Background(), stock); !errors.Is(err, ErrResImage) {
		t.Fatalf("stock image: %v", err)
	}
}

func TestResCheckPrecondition(t *testing.T) {
	probe := func(mem, fs, loop string) string {
		return mem + "\n==fs==\n" + fs + "\n==loop==\n" + loop + "\n==end==\n"
	}
	ok := probe("MemAvailable:   20000 kB", "nodev\ttmpfs\n\tsquashfs", "loop=/dev/loop0")
	if r := resCheckPrecondition(ok, 6<<20); r != "" {
		t.Fatalf("ok probe: %s", r)
	}
	for name, tc := range map[string]struct{ probe, want string }{
		"no MemAvailable": {probe("MemFree: 20000 kB", "\tsquashfs", "loop=/dev/loop0"), "MemAvailable"},
		"tight":           {probe("MemAvailable:   9000 kB", "\tsquashfs", "loop=/dev/loop0"), "not enough"},
		"no squashfs":     {probe("MemAvailable:   20000 kB", "nodev\ttmpfs\n\tsquashfs2", "loop=/dev/loop0"), "squashfs"},
		"no loop":         {probe("MemAvailable:   20000 kB", "\tsquashfs", ""), "loop"},
	} {
		if r := resCheckPrecondition(tc.probe, 6<<20); !strings.Contains(r, tc.want) {
			t.Errorf("%s: %q", name, r)
		}
	}
}
