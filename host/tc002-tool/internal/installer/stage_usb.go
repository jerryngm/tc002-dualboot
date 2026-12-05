package installer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

// USBStager writes verified packages and a provisioning request onto the
// TC002BOOT FAT32 partition. The USB image applies the request on the next
// boot; see the tc002-provision/1 contract. Everything it writes lives under
// <volume>/tc002boot/provision/.
type USBStager struct {
	VolumeRoot  string // e.g. "/Volumes/TC002BOOT"
	ToolVersion string
	Preview     *SetupPreview
	Progress    func(step, msg string, current, total int64)
	// Client downloads artifacts; nil selects packages.DefaultDoer.
	Client packages.Doer
	// VerifyVolume checks the volume identity; nil selects switcher.PreflightVolume.
	VerifyVolume func(root string) error
}

const (
	provisionDirName = "provision"
	pkgDirName       = "pkg"
	requestFileName  = "request.txt"
	provisionSchema  = "tc002-provision/1"
	stageHeadroom    = 8 << 20
	releaseImgMember = "bundle/release.img"
)

var tagPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

// stageSpec is the validated set of things to stage.
type stageSpec struct {
	awtrix  *packages.Artifact // nil: app=keep
	nshbox  *packages.Artifact // nil: toolbox=keep
	maxSize int64              // upper bound of bytes written to FAT
}

// Stage downloads, verifies and writes packages to the USB drive, then writes
// request.txt last and atomically. Nothing is written when the selection is
// out of scope, the volume is not eligible, or the media cannot apply it.
func (s *USBStager) Stage(ctx context.Context) (err error) {
	if s.VolumeRoot == "" {
		return errors.New("volume root not set")
	}
	if s.Preview == nil {
		return errors.New("preview not set")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sel := s.Preview.Selection.Normalize()
	if err := sel.Validate(); err != nil {
		return err
	}
	spec, err := s.specFor(sel)
	if err != nil {
		return err
	}

	s.progress("check", "Checking the USB drive", 1, 4)
	verify := s.VerifyVolume
	if verify == nil {
		verify = func(root string) error { return switcher.PreflightVolume(root, false) }
	}
	if err := verify(s.VolumeRoot); err != nil {
		return fmt.Errorf("%w: %v", ErrBadVolume, err)
	}
	if err := DetectProvisioningSupport(s.VolumeRoot); err != nil {
		return err
	}
	provDir := filepath.Join(s.VolumeRoot, "tc002boot", provisionDirName)
	if _, err := os.Lstat(filepath.Join(provDir, requestFileName)); err == nil {
		return ErrRequestPending
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect provisioning request: %w", err)
	}
	free, err := freeSpace(s.VolumeRoot)
	if err != nil {
		return fmt.Errorf("free space check: %w", err)
	}
	if need := spec.maxSize + stageHeadroom; free < need {
		return fmt.Errorf("insufficient space on TC002BOOT: need %d bytes, have %d", need, free)
	}

	id, err := newRequestID()
	if err != nil {
		return err
	}
	pkgDir := filepath.Join(provDir, pkgDirName)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return fmt.Errorf("create provisioning directory: %w", err)
	}

	var created []string
	defer func() {
		if err != nil {
			for _, p := range created {
				_ = os.Remove(p)
			}
		}
	}()
	put := func(name string, data []byte) (string, error) {
		path := filepath.Join(pkgDir, name)
		if existing, rerr := os.ReadFile(path); rerr == nil && string(existing) == string(data) {
			return name, nil // identical file from an earlier run; not ours to remove
		}
		if err := writeAtomic(path, data); err != nil {
			return "", fmt.Errorf("write %s: %w", name, err)
		}
		created = append(created, path)
		return name, nil
	}

	var req strings.Builder
	line := func(k, v string) { req.WriteString(k + "=" + v + "\n") }
	line("schema", provisionSchema)
	line("id", id)

	if spec.awtrix == nil {
		line("app", "keep")
	} else {
		art := *spec.awtrix
		s.progress("download", "Downloading AWTRIX NG "+art.Tag, 2, 4)
		pkg, err := packages.FetchAwtrix(ctx, s.Client, art)
		if err != nil {
			return fmt.Errorf("download %s: %w", art.AssetName, err)
		}
		img, err := extractReleaseImage(pkg)
		if err != nil {
			return err
		}
		files, err := fileList(pkg.Manifest.Files)
		if err != nil {
			return err
		}
		s.progress("write", "Writing AWTRIX NG to the USB drive", 3, 4)
		imgSum := strings.ToLower(pkg.Manifest.Image.SHA256)
		imgName, err := put(imgSum+".img", img)
		if err != nil {
			return err
		}
		filesName, err := put(id+".files", files)
		if err != nil {
			return err
		}
		line("app", "awtrix")
		line("app_tag", art.Tag)
		line("app_image", pkgDirName+"/"+imgName)
		line("app_image_sha256", imgSum)
		line("app_image_size", fmt.Sprint(len(img)))
		line("app_files", pkgDirName+"/"+filesName)
	}

	if spec.nshbox == nil {
		line("toolbox", "keep")
	} else {
		art := *spec.nshbox
		s.progress("download", "Downloading nshbox "+art.Tag, 2, 4)
		data, err := packages.Fetch(ctx, s.Client, art)
		if err != nil {
			return fmt.Errorf("download %s: %w", art.AssetName, err)
		}
		s.progress("write", "Writing nshbox to the USB drive", 3, 4)
		name, err := put(art.SHA256+".bin", data)
		if err != nil {
			return err
		}
		line("toolbox", "install")
		line("toolbox_tag", art.Tag)
		line("toolbox_file", pkgDirName+"/"+name)
		line("toolbox_sha256", art.SHA256)
		line("toolbox_size", fmt.Sprint(len(data)))
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	// The request goes last: its presence is what makes the USB OS act.
	if err := writeAtomic(filepath.Join(provDir, requestFileName), []byte(req.String())); err != nil {
		return fmt.Errorf("write request: %w", err)
	}
	removeAppleDouble(provDir)
	removeAppleDouble(pkgDir)
	s.progress("complete", "Staging complete; request written", 4, 4)
	return nil
}

// removeAppleDouble deletes the "._name" metadata files macOS creates on FAT
// volumes in dir. They are harmless to the device, which only reads files a
// request names, but they clutter the drive. Best effort.
func removeAppleDouble(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "._") && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// specFor refuses out-of-scope selections and picks the artifacts to stage.
func (s *USBStager) specFor(sel Selection) (*stageSpec, error) {
	switch {
	case sel.USBApp == USBAppAtomic || sel.InternalApp == InternalAppAtomic:
		return nil, fmt.Errorf("%w: Atomicstack staging is not available", ErrNotImplemented)
	case sel.Toolbox == ToolboxStock || sel.Toolbox == ToolboxBoth:
		return nil, fmt.Errorf("%w: placing nshbox on the stock system is not available", ErrNotImplemented)
	case sel.MCUUpdate:
		return nil, fmt.Errorf("%w: the microphone MCU update is not available", ErrNotImplemented)
	}
	spec := &stageSpec{}
	find := func(repo string) *packages.Artifact {
		for i := range s.Preview.Packages {
			if s.Preview.Packages[i].Repo == repo {
				a := s.Preview.Packages[i]
				return &a
			}
		}
		return nil
	}
	if sel.USBApp == USBAppAwtrix {
		if spec.awtrix = find(packages.AwtrixRepo); spec.awtrix == nil {
			return nil, fmt.Errorf("%w: preview has no AWTRIX package", ErrInvalidSelection)
		}
	}
	if sel.Toolbox == ToolboxUSB {
		if spec.nshbox = find(packages.NshboxPinned.Repo); spec.nshbox == nil {
			return nil, fmt.Errorf("%w: preview has no nshbox package", ErrInvalidSelection)
		}
	}
	if spec.awtrix == nil && spec.nshbox == nil {
		return nil, fmt.Errorf("%w: nothing to stage (the USB app and toolbox are both unchanged)", ErrInvalidSelection)
	}
	for _, a := range []*packages.Artifact{spec.awtrix, spec.nshbox} {
		if a == nil {
			continue
		}
		if !tagPattern.MatchString(a.Tag) {
			return nil, fmt.Errorf("%w: release tag %q is not a safe token", packages.ErrManifestMismatch, a.Tag)
		}
		spec.maxSize += a.Size
	}
	spec.maxSize += 1 << 20 // file list and request
	return spec, nil
}

// extractReleaseImage returns bundle/release.img from the verified ZIP.
func extractReleaseImage(pkg *packages.AwtrixPackage) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(pkg.Data), int64(len(pkg.Data)))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", packages.ErrUnsupportedFormat, err)
	}
	for _, f := range zr.File {
		if f.Name != releaseImgMember {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		limit := pkg.Manifest.Image.Size
		img, err := io.ReadAll(io.LimitReader(rc, limit+1))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(img)
		if int64(len(img)) != limit || hex.EncodeToString(sum[:]) != strings.ToLower(pkg.Manifest.Image.SHA256) {
			return nil, fmt.Errorf("%w: release image differs from its manifest", packages.ErrManifestMismatch)
		}
		return img, nil
	}
	return nil, fmt.Errorf("%w: %s missing", packages.ErrUnsupportedFormat, releaseImgMember)
}

var octalMode = regexp.MustCompile(`^[0-7]{3,4}$`)

// fileList renders "<sha256> <size> <mode> <path>" lines for the device to
// verify after unpacking.
func fileList(refs []packages.FileRef) ([]byte, error) {
	var b strings.Builder
	for _, r := range refs {
		if !isSafeRelPath(r.Path) || !octalMode.MatchString(r.Mode) || r.Size <= 0 || len(r.SHA256) != 64 {
			return nil, fmt.Errorf("%w: runtime entry is not representable in the file list", packages.ErrManifestMismatch)
		}
		fmt.Fprintf(&b, "%s %d %s %s\n", strings.ToLower(r.SHA256), r.Size, r.Mode, r.Path)
	}
	return []byte(b.String()), nil
}

func newRequestID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate request id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *USBStager) progress(step, msg string, current, total int64) {
	if s.Progress != nil {
		s.Progress(step, msg, current, total)
	}
}

func freeSpace(path string) (int64, error) {
	return availableUSBBytes(path)
}

// writeAtomic writes data to path through a temp file in the same directory.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op after a successful rename

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
