package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
)

func init() {
	Register("res.inspect", inspectRes)
	Register("res.write", writeRes)
}

// stagedRes keeps the last checked image of each kind in memory, so the
// write uses exactly the bytes the user inspected. The stock backup stays
// staged after a failed write for an immediate restore.
var stagedRes = struct {
	sync.Mutex
	images map[installer.ResKind][]byte
}{images: map[installer.ResKind][]byte{}}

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
	stagedRes.Lock()
	stagedRes.images[kind] = req.Image
	stagedRes.Unlock()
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

// writeRes installs Atomicstack on the internal res partition or restores
// the stock backup, mirroring `tc002-tool internal install|restore`.
func writeRes(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
	var req struct {
		Addr         string
		Mode         string
		Experimental bool
		ImageSHA256  string
		StockSHA256  string
		NoReboot     bool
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
	if req.Mode == "install" {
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
	// The write itself is critical from the engine's warning on, the same
	// point where the internal-res screen hides Cancel.
	progress := func(e installer.ProgressEvent) {
		if e.Step == "res" && e.Level == installer.LevelWarning {
			s.setCritical(true, "")
		}
		s.Progress(e)
	}
	res, err := newInstallerProgress(s, addr, progress).WriteRes(ctx, installer.WriteResOptions{Image: img, Reboot: !req.NoReboot})
	if err != nil {
		return nil, explain(err)
	}
	return struct {
		resView
		Rebooted bool `json:"rebooted"`
	}{resView{res.Kind, res.ResSHA256, len(img), len(img) == installer.ResSize}, !req.NoReboot}, nil
}
