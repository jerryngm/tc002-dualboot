// Package packages resolves and verifies optional runtime packages that the
// guided installer can stage onto the USB drive.
//
// awtrix.go handles the AWTRIX NG TC002 USB ZIP. The ZIP is treated as data:
// member count and expansion are bounded, escaping paths and special files are
// rejected, the nested SquashFS image is verified against bundle/manifest.json,
// and the host-side ZIP members are verified against their manifest entries.
// Runtime files listed in manifest "files" live inside release.img; their
// hashes are verified by the image digest, not extracted here.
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
	"net/http"
	"path"
	"strings"
	"time"
)

var (
	// ErrUnsupportedFormat: the release has no unique TC002 USB ZIP asset.
	ErrUnsupportedFormat = errors.New("awtrix: release does not contain a unique TC002 USB ZIP")
	// ErrDraftOrPrerelease: the resolved release is a draft or prerelease.
	ErrDraftOrPrerelease = errors.New("awtrix: release is a draft or prerelease")
	// ErrDigestMismatch: downloaded asset size or SHA-256 differs from the pin.
	ErrDigestMismatch = errors.New("awtrix: asset digest mismatch")
	// ErrPathEscape: a ZIP member path is absolute or contains "..".
	ErrPathEscape = errors.New("awtrix: ZIP member path escapes target directory")
	// ErrSpecialFile: a ZIP member is neither a regular file nor a directory.
	ErrSpecialFile = errors.New("awtrix: ZIP member is not a regular file or directory")
	// ErrManifestMismatch: a member's size, hash or mode differs from the manifest.
	ErrManifestMismatch = errors.New("awtrix: member does not match manifest")
	// ErrBoundExceeded: the ZIP exceeds size, member-count or expansion bounds.
	ErrBoundExceeded = errors.New("awtrix: expansion bound exceeded")
)

// Pinned v1.3.0 identity, verified offline against the published asset.
const (
	AwtrixTag          = "v1.3.0"
	AwtrixCommit       = "8137cee22bc1"
	AwtrixAssetName    = "usb-awtrix-ng-tc002.zip"
	AwtrixAssetSize    = 4276279
	AwtrixAssetSHA256  = "8c61d839fc88135aceff51ef13b8f47bbfa068173598524dca4dc2d965a0c420"
	awtrixReleaseAPI   = "https://api.github.com/repos/Blueforcer/awtrix-ng/releases/tags/" + AwtrixTag
	maxReleaseJSON     = 1 << 20
	MaxZipSize         = 8 << 20
	MaxMembers         = 64
	MaxTotalExpansion  = 64 << 20
	manifestMemberName = "bundle/manifest.json"
	imageMemberName    = "bundle/release.img"
)

type githubRelease struct {
	TagName    string        `json:"tag_name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
}

type githubAsset struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"browser_download_url"`
}

// AwtrixPackage is a resolved, verified AWTRIX NG USB release.
type AwtrixPackage struct {
	Tag          string
	AssetID      int64
	AssetName    string
	Size         int64
	SHA256       string
	Manifest     AwtrixManifest
	Data         []byte `json:"-"`
	DownloadedAt time.Time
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

// Doer is the HTTP client surface used for resolution; tests inject fakes.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// DefaultDoer is used when ResolveAwtrix is given a nil client.
var DefaultDoer Doer = &http.Client{Timeout: 2 * time.Minute}

// ResolveAwtrix fetches the pinned release metadata, requires a non-draft,
// non-prerelease release with exactly one TC002 USB ZIP, downloads it with a
// size bound, checks size and SHA-256 against the pin, then verifies contents.
// It performs no device writes.
func ResolveAwtrix(ctx context.Context, client Doer) (*AwtrixPackage, error) {
	if client == nil {
		client = DefaultDoer
	}
	body, err := httpGet(ctx, client, awtrixReleaseAPI, maxReleaseJSON)
	if err != nil {
		return nil, fmt.Errorf("fetch release metadata: %w", err)
	}
	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("parse release metadata: %w", err)
	}
	if rel.Draft || rel.Prerelease {
		return nil, ErrDraftOrPrerelease
	}
	if normalizeTag(rel.TagName) != normalizeTag(AwtrixTag) {
		return nil, fmt.Errorf("awtrix: release tag %q does not match %q", rel.TagName, AwtrixTag)
	}
	var matches []githubAsset
	for _, a := range rel.Assets {
		lower := strings.ToLower(a.Name)
		if strings.HasSuffix(lower, ".zip") && strings.Contains(lower, "tc002") {
			matches = append(matches, a)
		}
	}
	if len(matches) != 1 || matches[0].Name != AwtrixAssetName {
		return nil, ErrUnsupportedFormat
	}
	asset := matches[0]
	if asset.Size != AwtrixAssetSize {
		return nil, fmt.Errorf("%w: listed size %d, pinned %d", ErrDigestMismatch, asset.Size, AwtrixAssetSize)
	}
	if !strings.HasPrefix(asset.DownloadURL, "https://github.com/Blueforcer/awtrix-ng/releases/download/") {
		return nil, fmt.Errorf("awtrix: unexpected download URL %q", asset.DownloadURL)
	}
	data, err := httpGet(ctx, client, asset.DownloadURL, MaxZipSize)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", asset.Name, err)
	}
	pkg, err := VerifyAwtrixZip(data)
	if err != nil {
		return nil, err
	}
	pkg.AssetID = asset.ID
	pkg.DownloadedAt = time.Now().UTC()
	return pkg, nil
}

// VerifyAwtrixZip checks a downloaded ZIP against the pinned size and SHA-256,
// then verifies its structure and manifest. Use it for offline/cached ZIPs.
func VerifyAwtrixZip(data []byte) (*AwtrixPackage, error) {
	if int64(len(data)) != AwtrixAssetSize {
		return nil, fmt.Errorf("%w: size %d, pinned %d", ErrDigestMismatch, len(data), AwtrixAssetSize)
	}
	digest := sha256Hex(data)
	if digest != AwtrixAssetSHA256 {
		return nil, fmt.Errorf("%w: sha256 %s, pinned %s", ErrDigestMismatch, digest, AwtrixAssetSHA256)
	}
	m, err := verifyAwtrixContents(data)
	if err != nil {
		return nil, err
	}
	return &AwtrixPackage{
		Tag:       AwtrixTag,
		AssetName: AwtrixAssetName,
		Size:      int64(len(data)),
		SHA256:    digest,
		Manifest:  *m,
		Data:      data,
	}, nil
}

// verifyAwtrixContents validates ZIP structure and manifest without the pin,
// so tampering tests can exercise each rule independently.
func verifyAwtrixContents(data []byte) (*AwtrixManifest, error) {
	if len(data) > MaxZipSize {
		return nil, ErrBoundExceeded
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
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
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") ||
			path.Clean(name) != strings.TrimSuffix(name, "/") || strings.HasPrefix(path.Clean(name), "..") {
			return nil, fmt.Errorf("%w: %q", ErrPathEscape, name)
		}
		mode := f.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return nil, fmt.Errorf("%w: %q (%v)", ErrSpecialFile, name, mode)
		}
		if _, dup := members[name]; dup {
			return nil, fmt.Errorf("%w: duplicate member %q", ErrManifestMismatch, name)
		}
		members[name] = f
	}

	mf, ok := members[manifestMemberName]
	if !ok {
		return nil, fmt.Errorf("%w: %s missing", ErrManifestMismatch, manifestMemberName)
	}
	raw, err := readMember(mf, 64<<10)
	if err != nil {
		return nil, err
	}
	var m AwtrixManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", manifestMemberName, err)
	}
	if m.SchemaVersion != 3 {
		return nil, fmt.Errorf("awtrix: unsupported manifest schema_version %d", m.SchemaVersion)
	}
	if m.Commit != AwtrixCommit || m.Dirty ||
		!strings.HasPrefix(m.Version, "1.3.0-g"+AwtrixCommit) {
		return nil, fmt.Errorf("awtrix: manifest identity %q/%q does not match 1.3.0 commit %s", m.Version, m.Commit, AwtrixCommit)
	}

	img, ok := members[imageMemberName]
	if !ok {
		return nil, fmt.Errorf("%w: %s missing", ErrManifestMismatch, imageMemberName)
	}
	if err := checkMember(img, FileRef{Path: imageMemberName, Size: m.Image.Size, SHA256: m.Image.SHA256}); err != nil {
		return nil, err
	}

	// Host-side members shipped beside the image under bundle/: every hostOnly
	// entry, plus any "files" entry that is also present outside the image.
	for _, ref := range m.HostOnly {
		f, ok := members["bundle/"+ref.Path]
		if !ok {
			return nil, fmt.Errorf("%w: host member %s missing", ErrManifestMismatch, ref.Path)
		}
		if err := checkMember(f, ref); err != nil {
			return nil, err
		}
	}
	for _, ref := range m.Files {
		if f, ok := members["bundle/"+ref.Path]; ok {
			if err := checkMember(f, ref); err != nil {
				return nil, err
			}
		}
	}
	return &m, nil
}

func checkMember(f *zip.File, ref FileRef) error {
	if ref.Size <= 0 || len(ref.SHA256) != 64 {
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

func httpGet(ctx context.Context, client Doer, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrBoundExceeded, limit)
	}
	return data, nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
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

func normalizeTag(tag string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "v")
}
