package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/packages"
)

func init() {
	Register("res.backups", resBackups)
	Register("res.build", buildRes)
	Register("res.stageBackup", stageBackup)
	Register("res.inspect", inspectRes)
	Register("res.write", writeRes)
}

// resBuildOptions selects the Atomicstack runtime source; tests replace it.
var resBuildOptions = func() installer.ResBuildOptions { return installer.ResBuildOptions{} }

// stagedRes keeps the last checked image of each kind in memory, so the
// write uses exactly the bytes the user inspected or built. The stock backup
// stays staged after a failed write for an immediate restore. built marks an
// Atomicstack image built in-app, which res.write mount-checks on the clock
// before writing.
var stagedRes = struct {
	sync.Mutex
	images map[installer.ResKind][]byte
	built  bool
}{images: map[installer.ResKind][]byte{}}

func stageImage(kind installer.ResKind, img []byte, built bool) {
	stagedRes.Lock()
	defer stagedRes.Unlock()
	stagedRes.images[kind] = img
	if kind == installer.ResAtomicstack {
		stagedRes.built = built
	}
}

// resBackupView is a stock res backup as the internal-res screen shows it.
type resBackupView struct {
	Name     string    `json:"name"`
	Time     time.Time `json:"time"`
	SHA256   string    `json:"sha256"`
	Verified bool      `json:"verified"`
}

type runtimeView struct {
	Tag       string `json:"tag"`
	AssetName string `json:"assetName"`
	Size      int64  `json:"size"`
}

func pinView(p packages.Pinned) runtimeView { return runtimeView{p.Tag, p.AssetName, p.Size} }

// resBackups picks the newest verified stock res backup of the clock with
// deviceId from this computer's backup folder. Nothing touches the clock.
func resBackups(ctx context.Context, _ *Session, args json.RawMessage) (any, error) {
	var req struct{ DeviceID string }
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.DeviceID) == "" {
		return nil, &friendlyError{message: "Connect to the clock first.", code: "no_device", err: errors.New("no device ID")}
	}
	base, err := backup.BaseDir()
	if err != nil {
		return nil, err
	}
	view := struct {
		Directory string                    `json:"directory"`
		Chosen    *resBackupView            `json:"chosen"`
		Skipped   []installer.SkippedBackup `json:"skipped"`
		Runtime   runtimeView               `json:"runtime"`
	}{Directory: base, Skipped: []installer.SkippedBackup{}, Runtime: pinView(resBuildPin())}
	b, skipped, err := installer.FindStockResBackup(ctx, base, req.DeviceID)
	if skipped != nil {
		view.Skipped = skipped
	}
	if err != nil && !errors.Is(err, installer.ErrNoStockResBackup) {
		return nil, explain(err)
	}
	if b != nil {
		view.Chosen = &resBackupView{b.Name, b.Time, b.SHA256, b.Verified}
	}
	return view, nil
}

// loadShownBackup loads the backup directory named in args from the backup
// folder; it must still have the digest the screen showed.
func loadShownBackup(args json.RawMessage) (*installer.StockResBackup, error) {
	var req struct {
		Backup string
		SHA256 string
	}
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	if !filepath.IsLocal(req.Backup) || filepath.Base(req.Backup) != req.Backup {
		return nil, errors.New("invalid backup name")
	}
	base, err := backup.BaseDir()
	if err != nil {
		return nil, err
	}
	sb, err := installer.LoadStockResBackup(filepath.Join(base, req.Backup))
	if err != nil {
		return nil, explain(err)
	}
	if sb.SHA256 != req.SHA256 {
		return nil, &friendlyError{message: "The backup changed since it was shown. Check it again.", code: "res_image",
			err: errors.New("stock backup digest mismatch")}
	}
	return sb, nil
}

// stageBackup stages the shown backup as the stock image, for a restore.
func stageBackup(_ context.Context, _ *Session, args json.RawMessage) (any, error) {
	sb, err := loadShownBackup(args)
	if err != nil {
		return nil, err
	}
	stageImage(installer.ResStock, sb.Image, false)
	return resView{installer.ResStock, sb.SHA256, len(sb.Image), true}, nil
}

func resBuildPin() packages.Pinned {
	if p := resBuildOptions().Pin; p != (packages.Pinned{}) {
		return p
	}
	return packages.AtomicstackPinned
}

// buildRes builds the Atomicstack image from the named backup directory,
// which must still have the digest the screen showed, and stages both the
// stock backup and the built image for res.write.
func buildRes(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	sb, err := loadShownBackup(args)
	if err != nil {
		return nil, err
	}
	built, err := newInstaller(s, "").BuildRes(ctx, sb.Image, resBuildOptions())
	if err != nil {
		return nil, explain(err)
	}
	stageImage(installer.ResStock, sb.Image, false)
	stageImage(installer.ResAtomicstack, built.Image, true)
	return struct {
		Backup       resBackupView `json:"backup"`
		Stock        resView       `json:"stock"`
		Image        resView       `json:"image"`
		SquashfsSize int           `json:"squashfsSize"`
		RuntimeTag   string        `json:"runtimeTag"`
	}{
		resBackupView{sb.Name, sb.Time, sb.SHA256, sb.Verified},
		resView{installer.ResStock, sb.SHA256, len(sb.Image), true},
		resView{installer.ResAtomicstack, built.Report.SHA256, len(built.Image), true},
		built.Report.SquashfsSize, built.RuntimeTag,
	}, nil
}

type resView struct {
	Kind   installer.ResKind `json:"kind"`
	SHA256 string            `json:"sha256"`
	Size   int               `json:"size"`
	// Full is true for a whole-partition dump, which a restore requires.
	Full bool `json:"full"`
}

// inspectRes checks a res image structurally, reports its kind and padded
// digest, and stages it for res.write.
func inspectRes(ctx context.Context, _ *Session, args json.RawMessage) (any, error) {
	var req struct {
		Image []byte
		Want  installer.ResKind
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, err
	}
	if req.Want != installer.ResStock && req.Want != installer.ResAtomicstack {
		return nil, errors.New("unknown image kind")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	kind, err := installer.CheckResImage(req.Image)
	if err != nil {
		return nil, explain(err)
	}
	if kind != req.Want {
		return nil, &friendlyError{
			message: fmt.Sprintf("This file starts %s, not %s. Choose the other file.", resLabel(kind), resLabel(req.Want)),
			code:    "res_image",
			err:     fmt.Errorf("%w: selected image contains %s, expected %s", installer.ErrResImage, kind, req.Want),
		}
	}
	stageImage(kind, req.Image, false)
	return resView{kind, installer.ResDigest(req.Image), len(req.Image), len(req.Image) == installer.ResSize}, nil
}

func resLabel(kind installer.ResKind) string {
	if kind == installer.ResStock {
		return "the stock interface"
	}
	return "Atomicstack"
}

func stagedImage(kind installer.ResKind) []byte {
	stagedRes.Lock()
	defer stagedRes.Unlock()
	return stagedRes.images[kind]
}

func stagedBuilt() bool {
	stagedRes.Lock()
	defer stagedRes.Unlock()
	return stagedRes.built
}

// writeRes installs Atomicstack on the internal res partition or restores
// the stock backup, mirroring `tc002-tool internal install|restore`.
func writeRes(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req struct {
		Addr         string
		Mode         string
		Experimental bool
		ImageSHA256  string
		StockSHA256  string
	}
	if err := decodeArgs(args, &req); err != nil {
		return nil, err
	}
	addr, err := parseClockAddr(req.Addr)
	if err != nil {
		return nil, err
	}
	refuse := func(message string, err error) error {
		return &friendlyError{message: message, code: "res_image", err: err}
	}
	if req.Mode != "install" && req.Mode != "restore" {
		return nil, errors.New("unknown res operation")
	}
	if req.Mode == "install" && !req.Experimental {
		return nil, refuse("Confirm that you understand this replaces the clock's internal interface.", errors.New("internal install needs the experimental acknowledgement"))
	}
	// The stock backup must be usable before anything is written: it is the way back.
	stock := stagedImage(installer.ResStock)
	switch {
	case stock == nil:
		return nil, refuse("Choose this clock's stock res backup first.", errors.New("no stock backup selected"))
	case len(stock) != installer.ResSize:
		return nil, refuse("The stock backup must be the full 8 MiB mtd3-res.bin from this clock.", fmt.Errorf("%w: a res backup is exactly %d bytes, got %d", installer.ErrResImage, installer.ResSize, len(stock)))
	case installer.ResDigest(stock) != req.StockSHA256:
		return nil, refuse("The stock backup changed since it was checked. Choose it again.", errors.New("stock backup digest mismatch"))
	}
	if kind, err := installer.CheckResImage(stock); err != nil || kind != installer.ResStock {
		return nil, refuse("The stock backup does not start the stock interface.", fmt.Errorf("%w: stock backup kind %s: %v", installer.ErrResImage, kind, err))
	}
	img := stock
	mountCheck := false
	if req.Mode == "install" {
		mountCheck = stagedBuilt()
		img = stagedImage(installer.ResAtomicstack)
		if img == nil {
			return nil, refuse("Choose the Atomicstack image first.", errors.New("no Atomicstack image selected"))
		}
		if installer.ResDigest(img) != req.ImageSHA256 {
			return nil, refuse("The Atomicstack image changed since it was checked. Choose it again.", errors.New("image digest mismatch"))
		}
		if kind, err := installer.CheckResImage(img); err != nil || kind != installer.ResAtomicstack {
			return nil, refuse("The selected image does not start Atomicstack.", fmt.Errorf("%w: image kind %s: %v", installer.ErrResImage, kind, err))
		}
	}
	// Launching the on-clock writer is critical from the engine's warning on,
	// the same point where the internal-res screen hides Cancel. Once the
	// writer runs detached ("res-wait"), Cancel only stops the app waiting:
	// the clock finishes and restarts on its own.
	progress := func(e installer.ProgressEvent) {
		switch {
		case e.Step == "res" && e.Level == installer.LevelWarning:
			s.setCritical(true, "")
		case e.Step == "res-wait":
			s.setCritical(false, "")
		}
		s.Progress(e)
	}
	inst := newInstallerProgress(s, addr, progress)
	// An image built here is first mounted by the clock's own kernel; the
	// engine reports a skipped check in the progress log.
	if mountCheck {
		if _, err := inst.ResMountCheck(ctx, img); err != nil {
			return nil, explain(err)
		}
	}
	// The clock always restarts: the write stops its interface and Wi-Fi.
	res, err := inst.WriteRes(ctx, installer.WriteResOptions{Image: img})
	if err != nil {
		return nil, explain(err)
	}
	return struct {
		resView
		Rebooted bool   `json:"rebooted"`
		NewAddr  string `json:"newAddr,omitempty"`
	}{resView{res.Kind, res.ResSHA256, len(img), len(img) == installer.ResSize}, true, res.NewAddr}, nil
}
