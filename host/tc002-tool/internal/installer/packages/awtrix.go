// Package packages resolves and verifies optional runtime packages that the
// guided installer can stage onto the USB drive or the stock data partition.
//
// awtrix.go handles the AWTRIX NG TC002 USB ZIP. The ZIP is treated as data:
// member count and expansion are bounded, escaping paths and special files are
// rejected, every ZIP member must be listed in browser-manifest.json with a
// matching size, SHA-256 and mode, and the nested SquashFS image is verified
// against bundle/manifest.json. Runtime files listed in bundle/manifest.json
// "files" live inside release.img and are covered by the image digest here;
// they are verified individually when the image is unpacked (phase 2).
package packages

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

var (
	// ErrUnsupportedFormat: the release has no unique TC002 USB ZIP asset or
	// its manifests use an unknown schema or target.
	ErrUnsupportedFormat = errors.New("release does not contain a supported TC002 USB package")
	// ErrDraftOrPrerelease: the resolved release is a draft or prerelease.
	ErrDraftOrPrerelease = errors.New("release is a draft or prerelease")
	// ErrDigestMismatch: downloaded data differs from the published or reviewed digest.
	ErrDigestMismatch = errors.New("asset digest mismatch")
	// ErrPathEscape: an archive member path is absolute or escapes its root.
	ErrPathEscape = errors.New("archive member path escapes target directory")
	// ErrSpecialFile: an archive member is neither a regular file nor a directory.
	ErrSpecialFile = errors.New("archive member is not a regular file or directory")
	// ErrManifestMismatch: a member's size, hash or mode differs from the manifest,
	// or the package identity does not match the release.
	ErrManifestMismatch = errors.New("package does not match its manifest")
	// ErrBoundExceeded: size, member-count or expansion bounds were exceeded.
	ErrBoundExceeded = errors.New("archive bound exceeded")
)

const (
	AwtrixRepo          = "Blueforcer/awtrix-ng"
	AwtrixTarget        = "awtrix-ng:tc002"
	MaxZipSize          = 32 << 20
	MaxMembers          = 64
	MaxTotalExpansion   = 64 << 20
	maxManifestSize     = 256 << 10
	browserManifestName = "browser-manifest.json"
	manifestMemberName  = "bundle/manifest.json"
	imageMemberName     = "bundle/release.img"
)

// reviewedAwtrix lists releases whose USB profile was qualified by this
// project. Other releases resolve and verify, but are reported unreviewed so
// the plan can require requalification (phase 2: OTG role access, MCU update).
var reviewedAwtrix = map[string]string{
	"1.3.0": "8c61d839fc88135aceff51ef13b8f47bbfa068173598524dca4dc2d965a0c420",
}

// AwtrixPackage is a resolved, verified AWTRIX NG USB release.
type AwtrixPackage struct {
	Artifact     Artifact       `json:"artifact"`
	Version      string         `json:"version"`
	Commit       string         `json:"commit"`
	Release      string         `json:"release"`
	Reviewed     bool           `json:"reviewed"`
	Manifest     AwtrixManifest `json:"-"`
	Data         []byte         `json:"-"`
	DownloadedAt time.Time      `json:"downloadedAt"`
}

// AwtrixManifest is bundle/manifest.json (schema 3).
type AwtrixManifest struct {
	SchemaVersion int       `json:"schema_version"`
	Version       string    `json:"version"`
	Commit        string    `json:"commit"`
	Dirty         bool      `json:"dirty"`
	Release       string    `json:"release"`
	Image         ImageRef  `json:"image"`
	Files         []FileRef `json:"files"`
	HostOnly      []FileRef `json:"hostOnly"`
}

// browserManifest is the top-level browser-manifest.json (schema 2). Its
// "files" list covers every ZIP member.
type browserManifest struct {
	SchemaVersion int       `json:"schemaVersion"`
	Target        string    `json:"target"`
	Version       string    `json:"version"`
	Release       string    `json:"release"`
	Commit        string    `json:"commit"`
	Dirty         bool      `json:"dirty"`
	Image         FileRef   `json:"image"`
	Files         []FileRef `json:"files"`
}

// ImageRef describes the nested SquashFS image.
type ImageRef struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// FileRef describes one manifest entry.
type FileRef struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   string `json:"mode"`
}

// ResolveAwtrixRelease reads release metadata and selects the unique TC002 USB
// ZIP without downloading it. tag "" selects the latest stable release.
func ResolveAwtrixRelease(ctx context.Context, client Doer, tag string) (Artifact, error) {
	rel, err := fetchRelease(ctx, client, AwtrixRepo, tag)
	if err != nil {
		return Artifact{}, err
	}
	var matches []githubAsset
	for _, a := range rel.Assets {
		n := strings.ToLower(a.Name)
		if strings.HasPrefix(n, "usb-") && strings.HasSuffix(n, ".zip") && strings.Contains(n, "tc002") {
			matches = append(matches, a)
		}
	}
	if len(matches) != 1 {
		return Artifact{}, fmt.Errorf("%w: %s has %d TC002 USB ZIP assets", ErrUnsupportedFormat, rel.TagName, len(matches))
	}
	art, err := assetArtifact(AwtrixRepo, rel, matches[0], MaxZipSize)
	if err != nil {
		return Artifact{}, err
	}
	if want, ok := reviewedAwtrix[normalizeTag(rel.TagName)]; ok && want != art.SHA256 {
		return Artifact{}, fmt.Errorf("%w: %s published digest %s differs from reviewed %s", ErrDigestMismatch, rel.TagName, art.SHA256, want)
	}
	return art, nil
}

// IsReviewedAwtrix reports whether this project qualified the release tag.
func IsReviewedAwtrix(tag string) bool {
	_, ok := reviewedAwtrix[normalizeTag(tag)]
	return ok
}

// FetchAwtrix downloads a resolved artifact and verifies it. It performs no
// device writes.
func FetchAwtrix(ctx context.Context, client Doer, art Artifact) (*AwtrixPackage, error) {
	data, err := download(ctx, client, art)
	if err != nil {
		return nil, err
	}
	return VerifyAwtrixZip(art, data)
}

// VerifyAwtrixZip checks data against the artifact and verifies structure,
// both manifests and release identity. Use it for cached ZIPs as well.
func VerifyAwtrixZip(art Artifact, data []byte) (*AwtrixPackage, error) {
	if err := art.Check(data); err != nil {
		return nil, err
	}
	if want, ok := reviewedAwtrix[normalizeTag(art.Tag)]; ok && want != art.SHA256 {
		return nil, fmt.Errorf("%w: %s differs from reviewed digest", ErrDigestMismatch, art.Tag)
	}
	m, err := verifyAwtrixContents(art.Tag, data)
	if err != nil {
		return nil, err
	}
	_, reviewed := reviewedAwtrix[normalizeTag(art.Tag)]
	return &AwtrixPackage{
		Artifact:     art,
		Version:      m.Version,
		Commit:       m.Commit,
		Release:      m.Release,
		Reviewed:     reviewed,
		Manifest:     *m,
		Data:         data,
		DownloadedAt: time.Now().UTC(),
	}, nil
}

// verifyAwtrixContents validates the ZIP independently of the asset digest so
// tamper tests can exercise each rule.
func verifyAwtrixContents(tag string, data []byte) (*AwtrixManifest, error) {
	members, err := openBoundedZip(data)
	if err != nil {
		return nil, err
	}

	// browser-manifest.json lists every member of the ZIP.
	bf, ok := members[browserManifestName]
	if !ok {
		return nil, fmt.Errorf("%w: %s missing", ErrUnsupportedFormat, browserManifestName)
	}
	raw, err := readMember(bf, maxManifestSize)
	if err != nil {
		return nil, err
	}
	var bm browserManifest
	if err := json.Unmarshal(raw, &bm); err != nil {
		return nil, fmt.Errorf("parse %s: %w", browserManifestName, err)
	}
	if bm.SchemaVersion != 2 || bm.Target != AwtrixTarget {
		return nil, fmt.Errorf("%w: browser manifest schema %d target %q", ErrUnsupportedFormat, bm.SchemaVersion, bm.Target)
	}
	listed := map[string]bool{browserManifestName: true}
	for _, ref := range bm.Files {
		f, ok := members[ref.Path]
		if !ok {
			return nil, fmt.Errorf("%w: listed member %s missing", ErrManifestMismatch, ref.Path)
		}
		if err := checkMember(f, ref); err != nil {
			return nil, err
		}
		listed[ref.Path] = true
	}
	for name, f := range members {
		if !f.Mode().IsDir() && !listed[name] {
			return nil, fmt.Errorf("%w: unlisted member %s", ErrManifestMismatch, name)
		}
	}

	// bundle/manifest.json describes the image and its runtime files.
	mf, ok := members[manifestMemberName]
	if !ok {
		return nil, fmt.Errorf("%w: %s missing", ErrUnsupportedFormat, manifestMemberName)
	}
	raw, err = readMember(mf, maxManifestSize)
	if err != nil {
		return nil, err
	}
	var m AwtrixManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", manifestMemberName, err)
	}
	if m.SchemaVersion != 3 {
		return nil, fmt.Errorf("%w: bundle manifest schema_version %d", ErrUnsupportedFormat, m.SchemaVersion)
	}
	if err := checkIdentity(tag, m, bm); err != nil {
		return nil, err
	}
	img, ok := members[imageMemberName]
	if !ok {
		return nil, fmt.Errorf("%w: %s missing", ErrUnsupportedFormat, imageMemberName)
	}
	if bm.Image.SHA256 != m.Image.SHA256 || bm.Image.Size != m.Image.Size {
		return nil, fmt.Errorf("%w: manifests disagree on the image", ErrManifestMismatch)
	}
	if err := checkMember(img, FileRef{Path: imageMemberName, Size: m.Image.Size, SHA256: m.Image.SHA256}); err != nil {
		return nil, err
	}
	for _, ref := range m.HostOnly {
		f, ok := members["bundle/"+ref.Path]
		if !ok {
			return nil, fmt.Errorf("%w: host member %s missing", ErrManifestMismatch, ref.Path)
		}
		if err := checkMember(f, ref); err != nil {
			return nil, err
		}
	}
	if len(m.Files) == 0 {
		return nil, fmt.Errorf("%w: bundle manifest lists no runtime files", ErrUnsupportedFormat)
	}
	for _, ref := range m.Files {
		if err := checkRelPath(ref.Path); err != nil {
			return nil, err
		}
		if ref.Size <= 0 || !isHexDigest(ref.SHA256) {
			return nil, fmt.Errorf("%w: runtime entry %s lacks size/digest", ErrManifestMismatch, ref.Path)
		}
		if _, err := parseOctal(ref.Mode); ref.Mode != "" && err != nil {
			return nil, fmt.Errorf("%w: runtime entry %s: %v", ErrManifestMismatch, ref.Path, err)
		}
	}
	return &m, nil
}

// checkIdentity binds the package to the release tag: version is
// "<tag without v>-g<commit>", the commit is hex, and the build is clean.
func checkIdentity(tag string, m AwtrixManifest, bm browserManifest) error {
	want := normalizeTag(tag) + "-g" + m.Commit
	switch {
	case len(m.Commit) < 7 || strings.Trim(strings.ToLower(m.Commit), "0123456789abcdef") != "":
		return fmt.Errorf("%w: commit %q is not a hex id", ErrManifestMismatch, m.Commit)
	case m.Dirty || bm.Dirty:
		return fmt.Errorf("%w: package was built from a dirty tree", ErrManifestMismatch)
	case m.Version != want:
		return fmt.Errorf("%w: package version %q does not match release %s (want %q)", ErrManifestMismatch, m.Version, tag, want)
	case bm.Version != m.Version || bm.Commit != m.Commit || bm.Release != m.Release:
		return fmt.Errorf("%w: manifests disagree on identity", ErrManifestMismatch)
	}
	return nil
}

func openBoundedZip(data []byte) (map[string]*zip.File, error) {
	if len(data) > MaxZipSize {
		return nil, ErrBoundExceeded
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: open zip: %v", ErrUnsupportedFormat, err)
	}
	if len(zr.File) > MaxMembers {
		return nil, fmt.Errorf("%w: %d members", ErrBoundExceeded, len(zr.File))
	}
	members := make(map[string]*zip.File, len(zr.File))
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
		if total > MaxTotalExpansion {
			return nil, fmt.Errorf("%w: expansion > %d", ErrBoundExceeded, MaxTotalExpansion)
		}
		if err := checkRelPath(strings.TrimSuffix(f.Name, "/")); err != nil {
			return nil, err
		}
		mode := f.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return nil, fmt.Errorf("%w: %q (%v)", ErrSpecialFile, f.Name, mode)
		}
		if _, dup := members[f.Name]; dup {
			return nil, fmt.Errorf("%w: duplicate member %q", ErrManifestMismatch, f.Name)
		}
		members[f.Name] = f
	}
	return members, nil
}

func checkRelPath(name string) error {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") ||
		strings.Contains(name, ":") || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("%w: %q", ErrPathEscape, name)
	}
	return nil
}

func checkMember(f *zip.File, ref FileRef) error {
	if ref.Size <= 0 || !isHexDigest(ref.SHA256) {
		return fmt.Errorf("%w: manifest entry %s lacks size/digest", ErrManifestMismatch, ref.Path)
	}
	if f.UncompressedSize64 != uint64(ref.Size) {
		return fmt.Errorf("%w: %s size %d, want %d", ErrManifestMismatch, ref.Path, f.UncompressedSize64, ref.Size)
	}
	data, err := readMember(f, ref.Size)
	if err != nil {
		return err
	}
	if got := sha256Hex(data); got != strings.ToLower(ref.SHA256) {
		return fmt.Errorf("%w: %s sha256 %s, want %s", ErrManifestMismatch, ref.Path, got, ref.SHA256)
	}
	if ref.Mode != "" {
		want, err := parseOctal(ref.Mode)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrManifestMismatch, ref.Path, err)
		}
		if got := uint32(f.Mode().Perm()); got != want {
			return fmt.Errorf("%w: %s mode %04o, want %04o", ErrManifestMismatch, ref.Path, got, want)
		}
	}
	return nil
}

func readMember(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", f.Name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrBoundExceeded, f.Name, limit)
	}
	return data, nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func isHexDigest(s string) bool {
	return len(s) == 64 && strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

func parseOctal(s string) (uint32, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 4 {
		return 0, fmt.Errorf("invalid mode %q", s)
	}
	var n uint32
	for _, c := range s {
		if c < '0' || c > '7' {
			return 0, fmt.Errorf("invalid mode %q", s)
		}
		n = n*8 + uint32(c-'0')
	}
	return n, nil
}
