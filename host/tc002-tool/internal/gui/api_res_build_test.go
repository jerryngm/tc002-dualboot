package gui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/resimage/resimagetest"
)

type resBuildFixture struct {
	stock    []byte
	good     string // newest usable backup
	tampered string // newer backup whose mtd3-res.bin no longer matches SHA256SUMS
}

// withResBuild puts backups of the mock clock in an isolated backup folder
// and serves a synthetic reviewed Atomicstack runtime.
func withResBuild(t *testing.T) *resBuildFixture {
	t.Helper()
	isolateHome(t)
	base, err := backup.BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	f := &resBuildFixture{}
	if f.stock, err = resimagetest.Stock(nil); err != nil {
		t.Fatal(err)
	}
	tgz, err := resimagetest.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	const dev = "tc002-unit-42" // installertest.NewMockTransport's device ID
	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	good, err := resimagetest.WriteBackup(base, dev, day(5), f.stock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resimagetest.WriteBackup(base, dev, day(2), f.stock); err != nil {
		t.Fatal(err)
	}
	if _, err := resimagetest.WriteBackup(base, "another-clock", day(9), f.stock); err != nil {
		t.Fatal(err)
	}
	tampered, err := resimagetest.WriteBackup(base, dev, day(7), f.stock)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), f.stock...)
	bad[100] ^= 0xFF
	if err := os.WriteFile(filepath.Join(tampered, "mtd3-res.bin"), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	f.good, f.tampered = filepath.Base(good), filepath.Base(tampered)
	previous := resBuildOptions
	resBuildOptions = func() installer.ResBuildOptions {
		return installer.ResBuildOptions{Pin: resimagetest.Pin(tgz), Resolver: offlineSetupResolver{}, Client: staticDoer{tgz}}
	}
	t.Cleanup(func() { resBuildOptions = previous })
	return f
}

type backupsResult struct {
	Chosen *struct {
		Name, SHA256 string
		Verified     bool
	}
	Skipped []installer.SkippedBackup
	Runtime struct{ Tag string }
}

func listResBackups(t *testing.T, device string) backupsResult {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"deviceId": device})
	res, err := resBackups(context.Background(), nil, args)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	var out backupsResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestResBuildFromNewestVerifiedBackupThenInstall(t *testing.T) {
	f := withResBuild(t)
	list := listResBackups(t, "tc002-unit-42")
	if list.Chosen == nil || list.Chosen.Name != f.good || !list.Chosen.Verified || list.Chosen.SHA256 != installer.ResDigest(f.stock) {
		t.Fatalf("chosen %+v", list.Chosen)
	}
	if len(list.Skipped) != 1 || list.Skipped[0].Name != f.tampered || !strings.Contains(list.Skipped[0].Reason, "mismatch") {
		t.Fatalf("skipped %+v", list.Skipped)
	}
	if list.Runtime.Tag != "v0.0.1" {
		t.Fatalf("runtime %+v", list.Runtime)
	}
	if none := listResBackups(t, "unknown-clock"); none.Chosen != nil {
		t.Fatalf("picked %+v for an unknown clock", none.Chosen)
	}

	var progress int
	out := runOperation(t, "res.build", map[string]any{"backup": f.good, "sha256": list.Chosen.SHA256}, approve,
		func(_ *Session, e event) {
			if e.Type == "progress" {
				progress++
			}
		})
	if out.err != nil {
		t.Fatalf("build: %v (%s)", out.err.Data, out.err.Detail)
	}
	raw, _ := json.Marshal(out.result)
	var built struct {
		Stock, Image struct {
			Kind, SHA256 string
			Full         bool
		}
		SquashfsSize int
		RuntimeTag   string
	}
	if err := json.Unmarshal(raw, &built); err != nil {
		t.Fatal(err)
	}
	img := stagedImage(installer.ResAtomicstack)
	if built.Image.Kind != "atomicstack" || built.Image.SHA256 != installer.ResDigest(img) || !built.Image.Full || built.SquashfsSize == 0 || progress == 0 {
		t.Fatalf("build result %s (progress events %d)", raw, progress)
	}
	if kind, err := installer.CheckResImage(img); err != nil || kind != installer.ResAtomicstack {
		t.Fatalf("staged image %s %v", kind, err)
	}

	// Install: the clock's kernel mounts the built image before the write.
	mock, _ := resMock(t)
	out = runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "install", "experimental": true,
		"imageSha256": built.Image.SHA256, "stockSha256": built.Stock.SHA256}, approve, nil)
	if out.err != nil {
		t.Fatalf("install: %v (%s)", out.err.Data, out.err.Detail)
	}
	if mock.Mounted != 1 || len(out.confirms) != 1 || out.confirms[0].Kind != installer.ConfirmResWrite {
		t.Fatalf("mounted %d, confirms %+v", mock.Mounted, out.confirms)
	}

	// A kernel refusal stops before anything is written.
	mock, _ = resMock(t)
	mock.MountKernelError = true
	out = runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "install", "experimental": true,
		"imageSha256": built.Image.SHA256, "stockSha256": built.Stock.SHA256}, approve, nil)
	if out.err == nil || out.err.Code != "res_mount_failed" || len(out.confirms) != 0 {
		t.Fatalf("kernel refusal: %+v", out.err)
	}
	for _, c := range mock.Commands {
		if strings.Contains(c, "write-res") || strings.Contains(c, "ctl.stop") {
			t.Fatalf("wrote after a failed check: %s", c)
		}
	}

	// An image chosen as a file is written without the mount check.
	stageRes(t, resFixture(t, "atomic", true), installer.ResAtomicstack)
	if stagedBuilt() {
		t.Fatal("an inspected file is marked as built in-app")
	}
}

func TestResBuildRefusesTamperedOrChangedBackups(t *testing.T) {
	f := withResBuild(t)
	digest := installer.ResDigest(f.stock)
	for name, args := range map[string]map[string]any{
		"tampered":       {"backup": f.tampered, "sha256": digest},
		"digest changed": {"backup": f.good, "sha256": strings.Repeat("0", 64)},
		"traversal":      {"backup": "../" + f.good, "sha256": digest},
		"missing":        {"backup": "tc002-unit-42-20200101-000000", "sha256": digest},
	} {
		t.Run(name, func(t *testing.T) {
			stageImage(installer.ResAtomicstack, nil, false)
			if out := runOperation(t, "res.build", args, approve, nil); out.err == nil {
				t.Fatal("accepted")
			}
			if stagedImage(installer.ResAtomicstack) != nil {
				t.Fatal("something was staged")
			}
		})
	}
}

func TestResRestoreFromChosenBackup(t *testing.T) {
	f := withResBuild(t)
	digest := installer.ResDigest(f.stock)
	out := runOperation(t, "res.stageBackup", map[string]any{"backup": f.good, "sha256": digest}, approve, nil)
	if out.err != nil {
		t.Fatalf("stage: %v", out.err.Data)
	}
	mock, _ := resMock(t)
	out = runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "restore", "stockSha256": digest}, approve, nil)
	if out.err != nil || mock.Mounted != 0 {
		t.Fatalf("restore: %+v (mounted %d)", out.err, mock.Mounted)
	}
	if out := runOperation(t, "res.stageBackup", map[string]any{"backup": f.tampered, "sha256": digest}, approve, nil); out.err == nil {
		t.Fatal("tampered backup staged")
	}
}
