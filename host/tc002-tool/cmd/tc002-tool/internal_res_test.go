package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
	"tc002-tool/internal/resimage/resimagetest"
)

type internalFixture struct {
	mock    *installertest.MockTransport
	dials   *int
	base    string
	stock   []byte
	tgzPath string
	dir     string // newest backup of the mock clock
	scan    []bool // whether each engine may look for a moved clock
}

// withInternalMock routes `internal` to mock with a synthetic stock backup in
// a temporary backup directory and a synthetic reviewed runtime.
func withInternalMock(t *testing.T) *internalFixture {
	t.Helper()
	f := &internalFixture{mock: installertest.NewMockTransport(), dials: new(int), base: t.TempDir()}
	f.mock.ProcMTD = "dev:    size   erasesize  name\nmtd3: 00800000 00010000 \"res\"\n"
	var err error
	if f.stock, err = resimagetest.Stock(nil); err != nil {
		t.Fatal(err)
	}
	tgz, err := resimagetest.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	f.tgzPath = filepath.Join(t.TempDir(), resimagetest.RuntimeTop+".tar.gz")
	if err := os.WriteFile(f.tgzPath, tgz, 0o600); err != nil {
		t.Fatal(err)
	}
	if f.dir, err = resimagetest.WriteBackup(f.base, f.mock.StatusBefore.DeviceID, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), f.stock); err != nil {
		t.Fatal(err)
	}
	oldI, oldO, oldB := internalInstaller, resBuildOptions, resBackupBase
	internalInstaller = func(addr string, yes, scan bool) *installer.Installer {
		f.scan = append(f.scan, scan)
		return installer.New(installer.Config{Addr: addr, LoadAssets: installertest.FakeAssets,
			RebootWait: time.Millisecond, ReconnectPoll: time.Millisecond, ResWriteTimeout: 2 * time.Second,
			Dial: func(context.Context, string) (installer.Transport, error) {
				*f.dials++
				if err := f.mock.Dial(); err != nil {
					return nil, err
				}
				return f.mock, nil
			}})
	}
	resBuildOptions = func() installer.ResBuildOptions {
		return installer.ResBuildOptions{Pin: resimagetest.Pin(tgz), Resolver: offlineResolver{}, Client: staticDoer{tgz}}
	}
	resBackupBase = func() (string, error) { return f.base, nil }
	t.Cleanup(func() { internalInstaller, resBuildOptions, resBackupBase = oldI, oldO, oldB })
	return f
}

func runInternalTest(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := runInternalRes(context.Background(), args, &out, &errb)
	return rc, out.String(), errb.String()
}

func checkBuiltFile(t *testing.T, path string) {
	t.Helper()
	img, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if kind, err := installer.CheckResImage(img); err != nil || kind != installer.ResAtomicstack || len(img) != installer.ResSize {
		t.Fatalf("built image: %s %v (%d bytes)", kind, err, len(img))
	}
}

func TestInternalBuildOffline(t *testing.T) {
	f := withInternalMock(t)
	stockFile := filepath.Join(t.TempDir(), "mtd3-res.bin")
	if err := os.WriteFile(stockFile, f.stock, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		note string
	}{
		"backup dir":  {[]string{"--backup", f.dir}, "verified against SHA256SUMS.txt"},
		"backup file": {[]string{"--stock-backup", stockFile}, "not verifiable"},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "res-atomicstack.bin")
			args := append([]string{"build", "--out", out, "--runtime", f.tgzPath}, tc.args...)
			rc, stdout, stderr := runInternalTest(args...)
			if rc != 0 || !strings.Contains(stdout, "Do not share it") || !strings.Contains(stderr, tc.note) {
				t.Fatalf("rc=%d stdout=%s stderr=%s", rc, stdout, stderr)
			}
			checkBuiltFile(t, out)
			if *f.dials != 0 {
				t.Fatal("an offline build connected to the clock")
			}
		})
	}
}

func TestInternalBuildPicksTheClocksNewestBackup(t *testing.T) {
	f := withInternalMock(t)
	out := filepath.Join(t.TempDir(), "res.bin")
	rc, _, stderr := runInternalTest("build", "--host", "192.168.1.50", "--out", out)
	if rc != 0 || !strings.Contains(stderr, filepath.Base(f.dir)) || !strings.Contains(stderr, "verified against SHA256SUMS.txt") {
		t.Fatalf("rc=%d stderr=%s", rc, stderr)
	}
	checkBuiltFile(t, out)
}

func TestInternalInstallBuildChecksThenWrites(t *testing.T) {
	f := withInternalMock(t)
	rc, stdout, stderr := runInternalTest("install", "--host", "192.168.1.50", "--build", "--backup", f.dir, "--experimental", "--yes")
	if rc != 0 || !strings.Contains(stdout, "starts atomicstack") || !strings.Contains(stdout, filepath.Join(f.dir, "mtd3-res.bin")) {
		t.Fatalf("rc=%d stdout=%s stderr=%s", rc, stdout, stderr)
	}
	check, write := -1, -1
	for i, c := range f.mock.Commands {
		if strings.Contains(c, "mount -t squashfs") {
			check = i
		}
		if strings.Contains(c, "write-res") {
			write = i
		}
	}
	if f.mock.Mounted != 1 || check < 0 || write < check {
		t.Fatalf("mount check %d, write %d", check, write)
	}
}

func TestInternalInstallBuildStopsOnKernelRefusal(t *testing.T) {
	f := withInternalMock(t)
	f.mock.MountKernelError = true
	rc, _, stderr := runInternalTest("install", "--host", "192.168.1.50", "--build", "--experimental", "--yes")
	if rc != 1 || !strings.Contains(stderr, "Nothing was written") {
		t.Fatalf("rc=%d stderr=%s", rc, stderr)
	}
	for _, c := range f.mock.Commands {
		if strings.Contains(c, "write-res") || strings.Contains(c, "ctl.stop") {
			t.Fatalf("wrote after a failed check: %s", c)
		}
	}
	// Without the check the write goes ahead.
	f.mock.MountKernelError = false
	f.mock.MemAvailableKB = 100 // skipped, not failed
	rc, _, stderr = runInternalTest("install", "--host", "192.168.1.50", "--build", "--experimental", "--yes")
	if rc != 0 || !strings.Contains(stderr, "Kernel mount check skipped") {
		t.Fatalf("rc=%d stderr=%s", rc, stderr)
	}
}

func TestInternalRestoreWritesTheStockFile(t *testing.T) {
	f := withInternalMock(t)
	rc, stdout, stderr := runInternalTest("restore", "--host", "192.168.1.50", "--stock-backup", filepath.Join(f.dir, "mtd3-res.bin"), "--yes")
	if rc != 0 || !strings.Contains(stdout, "starts stock") {
		t.Fatalf("rc=%d stdout=%s stderr=%s", rc, stdout, stderr)
	}
}

func TestInternalNoScanKeepsTheGivenAddress(t *testing.T) {
	f := withInternalMock(t)
	stock := filepath.Join(f.dir, "mtd3-res.bin")
	if rc, _, stderr := runInternalTest("restore", "--host", "192.168.1.50", "--stock-backup", stock, "--yes"); rc != 0 {
		t.Fatalf("restore: %s", stderr)
	}
	if rc, _, stderr := runInternalTest("restore", "--no-scan", "--host", "192.168.1.50", "--stock-backup", stock, "--yes"); rc != 0 {
		t.Fatalf("restore --no-scan: %s", stderr)
	}
	if len(f.scan) != 2 || !f.scan[0] || f.scan[1] {
		t.Fatalf("scan per run %v, want [true false]", f.scan)
	}
}

func TestCLIRediscoverAndMovedAddress(t *testing.T) {
	if cliRediscover(false) != nil || cliRediscover(true) == nil {
		t.Fatal("--no-scan must disable rediscovery and only it")
	}
	var out bytes.Buffer
	inst := installer.New(installer.Config{Addr: "192.168.1.146"})
	printMoved(&out, "192.168.1.146", inst)
	printMoved(&out, "192.168.1.146:5555", inst)
	if out.Len() != 0 {
		t.Fatalf("printed an unchanged address: %q", out.String())
	}
	printMoved(&out, "192.168.1.120", inst)
	if !strings.Contains(out.String(), "now at 192.168.1.146:5555 (was 192.168.1.120:5555)") {
		t.Fatalf("moved message %q", out.String())
	}
}

func TestInternalRestorePartWayPointsAtRestore(t *testing.T) {
	f := withInternalMock(t)
	f.mock.ResResult = "failed_unrestored"
	backupFile := filepath.Join(f.dir, "mtd3-res.bin")
	rc, _, stderr := runInternalTest("restore", "--host", "192.168.1.50", "--stock-backup", backupFile, "--yes")
	if rc != 1 || !strings.Contains(stderr, "internal restore --host <ip> --stock-backup "+backupFile) {
		t.Fatalf("rc=%d stderr=%s", rc, stderr)
	}
}

func TestInternalUsage(t *testing.T) {
	withInternalMock(t)
	for _, args := range [][]string{
		nil,
		{"frobnicate"},
		{"build"},
		{"build", "--out", "x"},
		{"build", "--out", "x", "--backup", "a", "--stock-backup", "b"},
		{"build", "--out", "x", "--backup", "a", "--image", "i"},
		{"install", "--host", "h", "--build"},
		{"install", "--host", "h", "--experimental"},
		{"install", "--host", "h", "--experimental", "--build", "--image", "i"},
		{"install", "--host", "h", "--experimental", "--image", "i"},
		{"install", "--experimental", "--build"},
		{"install", "--host", "h", "--experimental", "--build", "--out", "x"},
		{"restore", "--host", "h"},
		{"restore", "--host", "h", "--stock-backup", "s", "--build"},
		{"restore", "--host", "h", "--stock-backup", "s", "--runtime", "r"},
		{"restore", "--host", "h", "--stock-backup", "s", "--no-reboot"},
	} {
		if rc, _, _ := runInternalTest(args...); rc != 2 {
			t.Errorf("%v: rc=%d, want 2", args, rc)
		}
	}
}
