package installer

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/squashfs"
	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

// USBStager writes verified packages and a provisioning request onto the
// TC002BOOT FAT32 partition. The USB image applies the request on the next
// boot; see the tc002-provision/3 contract. Everything it writes lives under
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
	provisionSchema  = "tc002-provision/3"
	stageHeadroom    = 8 << 20
	releaseImgMember = "bundle/release.img"
	// imageManifestName is the image's own root manifest: allowed inside
	// release.img, never part of the staged archive.
	imageManifestName = "manifest.json"
	maxArchiveSize    = 64 << 20
)

var tagPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

// stageSpec is the validated set of things to stage.
type stageSpec struct {
	awtrix  *packages.Artifact // nil: AWTRIX not installed by this request
	atomic  *packages.Artifact // nil: Atomicstack not installed by this request
	nshbox  *packages.Artifact // nil: toolbox=keep
	sshKey  []byte             // nil: no key; else the authorized_keys file
	maxSize int64              // upper bound of bytes written to FAT
}

// appPayload is one app's verified archive and file list, ready to write.
type appPayload struct {
	app     USBAppChoice
	tag     string
	archive []byte
	files   []byte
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
	// The drive itself decides which apps are already installed.
	// An unreadable list only matters when the default relies on it: Validate
	// then refuses that default. The device also refuses a default it lacks.
	installed, _ := ReadInstalledUSBApps(s.VolumeRoot)
	sel.InstalledUSBApps = installed
	if err := sel.Validate(); err != nil {
		return err
	}
	spec, err := s.specFor(sel)
	if err != nil {
		return err
	}
	// The record is built up front so bad input is refused before any write.
	var wifiRec []byte
	if sel.WifiSSID != "" {
		if wifiRec, err = EncodeAwtrixWifi(sel.WifiSSID, sel.WifiPassword.Bytes()); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSelection, err)
		}
		defer clear(wifiRec)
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

	// Download and build every app before writing anything, so a bad package
	// leaves the drive untouched.
	var apps []appPayload
	if spec.awtrix != nil {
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
		archive, err := buildArchive(img, pkg.Manifest.Files)
		if err != nil {
			return err
		}
		files, err := fileList(pkg.Manifest.Files)
		if err != nil {
			return err
		}
		apps = append(apps, appPayload{app: USBAppAwtrix, tag: art.Tag, archive: archive, files: files})
	}
	if spec.atomic != nil {
		art := *spec.atomic
		s.progress("download", "Downloading Atomicstack "+art.Tag, 2, 4)
		tgz, err := packages.Fetch(ctx, s.Client, art)
		if err != nil {
			return fmt.Errorf("download %s: %w", art.AssetName, err)
		}
		archive, files, err := buildAtomicstackArchive(art, tgz)
		if err != nil {
			return err
		}
		apps = append(apps, appPayload{app: USBAppAtomic, tag: art.Tag, archive: archive, files: files})
	}
	if len(apps) > 0 {
		// The archive sizes are only known now; re-check the space they need.
		need := spec.nshboxSize() + int64(len(spec.sshKey)) + stageHeadroom
		for _, a := range apps {
			need += int64(len(a.archive) + len(a.files))
		}
		if free, ferr := freeSpace(s.VolumeRoot); ferr != nil {
			return fmt.Errorf("free space check: %w", ferr)
		} else if free < need {
			return fmt.Errorf("insufficient space on TC002BOOT: need %d bytes, have %d", need, free)
		}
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
	var appNames []string
	for _, a := range apps {
		appNames = append(appNames, string(a.app))
	}
	line("apps", strings.Join(appNames, ","))
	line("default_app", string(sel.USBDefault))

	for _, a := range apps {
		s.progress("write", "Writing "+USBAppName(a.app)+" to the USB drive", 3, 4)
		archiveSum := sha256Hex(a.archive)
		archiveName, err := put(archiveSum+".tar", a.archive)
		if err != nil {
			return err
		}
		// The list is named by its digest: the contract requires a hex name,
		// and each app's list differs, so two apps never collide.
		filesName, err := put(sha256Hex(a.files)+".files", a.files)
		if err != nil {
			return err
		}
		k := string(a.app) + "_"
		line(k+"tag", a.tag)
		line(k+"archive", pkgDirName+"/"+archiveName)
		line(k+"archive_sha256", archiveSum)
		line(k+"archive_size", fmt.Sprint(len(a.archive)))
		line(k+"files", pkgDirName+"/"+filesName)
		if a.app == USBAppAtomic {
			if sel.AtomicstackTimezone != "" {
				line("atomicstack_timezone", sel.AtomicstackTimezone)
			}
			if sel.AtomicstackNTP != "" {
				line("atomicstack_ntp", sel.AtomicstackNTP)
			}
		}
	}

	if wifiRec != nil {
		// writeAtomic creates the temp file 0600, which the rename keeps where
		// the filesystem honours modes.
		wifiName, err := put(id+".wifi", wifiRec)
		if err != nil {
			return err
		}
		line("wifi", "set")
		line("wifi_replace", map[bool]string{false: "0", true: "1"}[sel.WifiReplace])
		line("wifi_file", pkgDirName+"/"+wifiName)
		line("wifi_sha256", sha256Hex(wifiRec))
		line("wifi_size", fmt.Sprint(len(wifiRec)))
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

	if spec.sshKey != nil {
		keySum := sha256Hex(spec.sshKey)
		keyName, err := put(keySum+".pub", spec.sshKey)
		if err != nil {
			return err
		}
		line("ssh_key", "add")
		line("ssh_key_file", pkgDirName+"/"+keyName)
		line("ssh_key_sha256", keySum)
		line("ssh_key_size", fmt.Sprint(len(spec.sshKey)))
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
	case sel.InternalApp == InternalAppAtomic:
		return nil, fmt.Errorf("%w: internal Atomicstack staging is not available", ErrNotImplemented)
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
	if sel.HasUSBApp(USBAppAwtrix) {
		if spec.awtrix = find(packages.AwtrixRepo); spec.awtrix == nil {
			return nil, fmt.Errorf("%w: preview has no AWTRIX package", ErrInvalidSelection)
		}
		if sel.WifiSSID != "" && spec.awtrix.Tag != wifiReviewedTag {
			return nil, fmt.Errorf("%w: Wi-Fi credentials can only be staged for the reviewed AWTRIX release %s, not %s",
				ErrInvalidSelection, wifiReviewedTag, spec.awtrix.Tag)
		}
	}
	if sel.HasUSBApp(USBAppAtomic) {
		pin := atomicstackPinned
		if spec.atomic = find(pin.Repo); spec.atomic == nil {
			return nil, fmt.Errorf("%w: preview has no Atomicstack package", ErrInvalidSelection)
		}
		if a := spec.atomic; a.Tag != pin.Tag || a.AssetName != pin.AssetName || a.Size != pin.Size || a.SHA256 != pin.SHA256 {
			return nil, fmt.Errorf("%w: Atomicstack package %s %s is not the reviewed %s %s",
				packages.ErrDigestMismatch, a.Tag, a.AssetName, pin.Tag, pin.AssetName)
		}
	}
	if sel.Toolbox == ToolboxUSB {
		if spec.nshbox = find(packages.NshboxPinned.Repo); spec.nshbox == nil {
			return nil, fmt.Errorf("%w: preview has no nshbox package", ErrInvalidSelection)
		}
	}
	if sel.SSHKey != "" {
		k, err := ParseSSHPublicKey([]byte(sel.SSHKey))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidSelection, err)
		}
		spec.sshKey = []byte(k.Line + "\n")
		spec.maxSize += int64(len(spec.sshKey))
	}
	if len(sel.USBApps) == 0 && sel.USBDefault == USBDefaultKeep && spec.nshbox == nil && spec.sshKey == nil {
		return nil, fmt.Errorf("%w: nothing to stage (no USB app, default app, toolbox or SSH key change)", ErrInvalidSelection)
	}
	for _, a := range []*packages.Artifact{spec.awtrix, spec.atomic, spec.nshbox} {
		if a == nil {
			continue
		}
		if !tagPattern.MatchString(a.Tag) {
			return nil, fmt.Errorf("%w: release tag %q is not a safe token", packages.ErrManifestMismatch, a.Tag)
		}
		if a == spec.nshbox || a == spec.atomic {
			spec.maxSize += a.Size
		}
	}
	spec.maxSize += 1 << 20 // file lists and request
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

func (s *stageSpec) nshboxSize() int64 {
	if s.nshbox == nil {
		return 0
	}
	return s.nshbox.Size
}

// buildArchive unpacks release.img and returns a deterministic ustar archive of
// the runtime files. The image's regular files must equal the manifest's file
// set (plus its root manifest.json) and match each entry's size, SHA-256 and
// mode; any other entry type is refused.
func buildArchive(img []byte, refs []packages.FileRef) ([]byte, error) {
	mismatch := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{packages.ErrManifestMismatch}, args...)...)
	}
	sq, err := squashfs.Open(img)
	if err != nil {
		return nil, fmt.Errorf("read release image: %w", err)
	}
	want := make(map[string]packages.FileRef, len(refs))
	for _, r := range refs {
		if _, dup := want[r.Path]; dup || !isSafeRelPath(r.Path) {
			return nil, mismatch("runtime entry %q is duplicated or unsafe", r.Path)
		}
		want[r.Path] = r
	}
	dirs := map[string]bool{}
	have := map[string]bool{}
	modes := map[string]fs.FileMode{}
	err = sq.Walk(func(p string, mode fs.FileMode, _ int64) error {
		switch {
		case mode.IsDir():
			if !isSafeRelPath(p) {
				return mismatch("image directory %q is unsafe", p)
			}
			dirs[p] = true
		case mode.IsRegular():
			have[p], modes[p] = true, mode.Perm()
		default:
			return fmt.Errorf("%w: image entry %q is not a regular file or directory", packages.ErrSpecialFile, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read release image: %w", err)
	}
	if !have[imageManifestName] {
		return nil, mismatch("image has no root %s", imageManifestName)
	}
	delete(have, imageManifestName)
	for p := range have {
		if _, ok := want[p]; !ok {
			return nil, mismatch("image holds %q, which the manifest does not list", p)
		}
	}
	paths := make([]string, 0, len(want))
	for p := range want {
		if !have[p] {
			return nil, mismatch("image lacks %q", p)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)

	// Directories first (parents before children), then files, both sorted.
	need := map[string]bool{}
	for _, p := range paths {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			need[d] = true
		}
	}
	dirList := make([]string, 0, len(need))
	for d := range need {
		dirList = append(dirList, d)
	}
	sort.Strings(dirList)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	epoch := time.Unix(0, 0).UTC()
	for _, d := range dirList {
		if !dirs[d] {
			return nil, mismatch("image lacks directory %q", d)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755,
			ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
			return nil, err
		}
	}
	var total int64
	for _, p := range paths {
		r := want[p]
		mode, err := strconv.ParseUint(r.Mode, 8, 32)
		if err != nil || !octalMode.MatchString(r.Mode) {
			return nil, mismatch("%s has an invalid mode %q", p, r.Mode)
		}
		data, err := sq.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s from release image: %w", p, err)
		}
		if int64(len(data)) != r.Size || sha256Hex(data) != strings.ToLower(r.SHA256) {
			return nil, mismatch("%s differs from the manifest in size or sha256", p)
		}
		if got := modes[p]; got != fs.FileMode(mode) {
			return nil, mismatch("%s mode %04o, manifest says %04o", p, got, mode)
		}
		if total += r.Size; total > maxArchiveSize {
			return nil, fmt.Errorf("%w: runtime files exceed %d bytes", packages.ErrBoundExceeded, maxArchiveSize)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Mode: int64(mode), Size: r.Size,
			ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > maxArchiveSize {
		return nil, fmt.Errorf("%w: archive exceeds %d bytes", packages.ErrBoundExceeded, maxArchiveSize)
	}
	return buf.Bytes(), nil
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

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
