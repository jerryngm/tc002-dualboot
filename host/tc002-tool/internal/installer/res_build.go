package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/resimage"
)

// ResBackupFile is the res partition dump inside a backup directory.
const ResBackupFile = "mtd3-res.bin"

// ErrNoStockResBackup reports that no usable stock res backup was found.
var ErrNoStockResBackup = errors.New("no verified stock res backup for this clock")

// StockResBackup is a stock res image accepted as build input and restore
// source: exactly ResSize bytes and CheckResImage kind ResStock.
type StockResBackup struct {
	Dir  string    `json:"dir"`  // backup directory; "" for a bare file
	Name string    `json:"name"` // directory or file name
	Time time.Time `json:"time"` // from the directory name; zero for a bare file
	// Verified is true when the file matched its SHA256SUMS.txt line.
	Verified bool   `json:"verified"`
	SHA256   string `json:"sha256"` // ResDigest
	Image    []byte `json:"-"`
}

func checkStockImage(img []byte) error {
	if len(img) != ResSize {
		return fmt.Errorf("%w: a res backup is exactly %d bytes, got %d", ErrResImage, ResSize, len(img))
	}
	kind, err := CheckResImage(img)
	if err != nil {
		return err
	}
	if kind != ResStock {
		return fmt.Errorf("%w: it starts %s, not the stock UI", ErrResImage, kind)
	}
	return nil
}

// LoadStockResBackup reads dir/mtd3-res.bin, verified against the
// directory's SHA256SUMS.txt, and checks that it is a stock res image.
func LoadStockResBackup(dir string) (*StockResBackup, error) {
	img, err := backup.ReadVerifiedFile(dir, ResBackupFile, ResSize)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrResImage, ResBackupFile, err)
	}
	if err := checkStockImage(img); err != nil {
		return nil, err
	}
	name := filepath.Base(filepath.Clean(dir))
	b := &StockResBackup{Dir: dir, Name: name, Verified: true, SHA256: ResDigest(img), Image: img}
	if _, ts, ok := backup.ParseDirName(name); ok {
		b.Time = ts
	}
	return b, nil
}

// LoadStockResFile reads a bare res backup file. Nothing proves it is
// unmodified; Verified is false.
func LoadStockResFile(path string) (*StockResBackup, error) {
	img, err := ReadResImage(path)
	if err != nil {
		return nil, err
	}
	if err := checkStockImage(img); err != nil {
		return nil, err
	}
	return &StockResBackup{Name: filepath.Base(path), SHA256: ResDigest(img), Image: img}, nil
}

// SkippedBackup is a backup directory FindStockResBackup did not use.
type SkippedBackup struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// FindStockResBackup returns the newest backup directory in base made for
// deviceID whose mtd3-res.bin is verified and a stock res image. Newer
// directories that fail are reported as skipped.
func FindStockResBackup(ctx context.Context, base, deviceID string) (*StockResBackup, []SkippedBackup, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, nil, fmt.Errorf("%w: the clock reported no device ID", ErrNoStockResBackup)
	}
	want := backup.DeviceToken(deviceID)
	entries, err := os.ReadDir(base)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	type candidate struct {
		name string
		ts   time.Time
	}
	var found []candidate
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if dev, ts, ok := backup.ParseDirName(e.Name()); ok && dev == want {
			found = append(found, candidate{e.Name(), ts})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if !found[i].ts.Equal(found[j].ts) {
			return found[i].ts.After(found[j].ts)
		}
		return found[i].name > found[j].name
	})
	var skipped []SkippedBackup
	for _, c := range found {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		b, err := LoadStockResBackup(filepath.Join(base, c.name))
		if err != nil {
			skipped = append(skipped, SkippedBackup{c.name, err.Error()})
			continue
		}
		return b, skipped, nil
	}
	return nil, skipped, fmt.Errorf("%w: none of %d backups for %s in %s qualifies", ErrNoStockResBackup, len(found), want, base)
}

// ResBuildOptions selects the Atomicstack runtime for BuildRes.
type ResBuildOptions struct {
	// Runtime is a local copy of the pinned runtime tarball. It must match
	// the pin's size and SHA-256. Nil downloads the pinned release.
	Runtime []byte
	// Resolver and Client fetch the release; nil selects GitHubResolver{Client}
	// and packages.DefaultDoer.
	Resolver Resolver
	Client   packages.Doer
	// Pin is the reviewed release; zero selects packages.AtomicstackPinned.
	Pin packages.Pinned
}

func (o ResBuildOptions) pin() packages.Pinned {
	if o.Pin == (packages.Pinned{}) {
		return packages.AtomicstackPinned
	}
	return o.Pin
}

// BuiltRes is an Atomicstack res image built in-app.
type BuiltRes struct {
	Image      []byte          `json:"-"`
	Report     resimage.Report `json:"report"`
	RuntimeTag string          `json:"runtimeTag"`
	// StockSHA256 is the ResDigest of the stock backup it was built from.
	StockSHA256 string `json:"stockSha256"`
}

// BuildRes builds this clock's Atomicstack res image from its stock res
// backup and the reviewed Atomicstack runtime, entirely in memory. The result
// is checked with CheckResImage. Nothing touches the clock.
func (in *Installer) BuildRes(ctx context.Context, stock []byte, opts ResBuildOptions) (*BuiltRes, error) {
	if err := checkStockImage(stock); err != nil {
		return nil, fmt.Errorf("stock backup: %w", err)
	}
	pin := opts.pin()
	tgz := opts.Runtime
	if tgz == nil {
		var err error
		if tgz, err = in.fetchPinned(ctx, "res-build", opts.Resolver, opts.Client, pin); err != nil {
			return nil, err
		}
	} else {
		sum := sha256.Sum256(tgz)
		if int64(len(tgz)) != pin.Size || !strings.EqualFold(hex.EncodeToString(sum[:]), pin.SHA256) {
			return nil, fmt.Errorf("%w: the runtime file is not the reviewed %s (%d bytes, SHA-256 %s)",
				packages.ErrDigestMismatch, pin.AssetName, pin.Size, pin.SHA256)
		}
		in.emit("res-build", LevelInfo, "Using the local "+pin.AssetName+" (SHA-256 matches the reviewed release)")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in.emit("res-build", LevelInfo, "Building the Atomicstack res image from the stock backup")
	img, rep, err := resimage.Build(stock, tgz)
	if err != nil {
		return nil, err
	}
	kind, err := CheckResImage(img)
	if err != nil {
		return nil, fmt.Errorf("built image: %w", err)
	}
	if kind != ResAtomicstack {
		return nil, fmt.Errorf("%w: built image starts %s", ErrResImage, kind)
	}
	in.emit("res-build", LevelSuccess, fmt.Sprintf("Built %s: SquashFS %d bytes (%d%% of res), SHA-256 %s",
		rep.RuntimeDir, rep.SquashfsSize, 100*rep.SquashfsSize/ResSize, rep.SHA256))
	return &BuiltRes{Image: img, Report: rep, RuntimeTag: pin.Tag, StockSHA256: ResDigest(stock)}, nil
}

// fetchPinned resolves and downloads a reviewed release. The resolved
// identity must equal the pin, and the bytes its digest.
func (in *Installer) fetchPinned(ctx context.Context, step string, r Resolver, client packages.Doer, pin packages.Pinned) ([]byte, error) {
	if r == nil {
		r = GitHubResolver{Client: client}
	}
	in.emit(step, LevelInfo, "Downloading "+pin.Name+" "+pin.Tag+" and checking its SHA-256")
	art, err := r.Pinned(ctx, pin)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", pin.Name, err)
	}
	if art.Repo != pin.Repo || art.Tag != pin.Tag || art.AssetName != pin.AssetName || art.Size != pin.Size || !strings.EqualFold(art.SHA256, pin.SHA256) {
		return nil, fmt.Errorf("%w: %s package %s %s is not the reviewed %s %s",
			packages.ErrDigestMismatch, pin.Name, art.Tag, art.AssetName, pin.Tag, pin.AssetName)
	}
	data, err := packages.Fetch(ctx, client, art)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", art.AssetName, err)
	}
	if sum := sha256.Sum256(data); !strings.EqualFold(hex.EncodeToString(sum[:]), pin.SHA256) {
		return nil, fmt.Errorf("%w: downloaded %s differs from the reviewed digest", packages.ErrDigestMismatch, pin.Name)
	}
	return data, nil
}
