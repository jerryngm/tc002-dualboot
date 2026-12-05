package packages

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// realZipPath points at a locally cached copy of the published asset. The
// test is skipped when it is absent so CI stays offline.
func realZipPath() string {
	if p := os.Getenv("TC002_AWTRIX_ZIP"); p != "" {
		return p
	}
	return "/tmp/awtrix-v130/usb-awtrix-ng-tc002.zip"
}

func TestVerifyAwtrixZipReal(t *testing.T) {
	data, err := os.ReadFile(realZipPath())
	if err != nil {
		t.Skipf("cached release ZIP not available: %v", err)
	}
	pkg, err := VerifyAwtrixZip(data)
	if err != nil {
		t.Fatalf("VerifyAwtrixZip: %v", err)
	}
	if pkg.Manifest.Commit != AwtrixCommit || len(pkg.Manifest.Files) != 23 {
		t.Fatalf("unexpected manifest: commit=%s files=%d", pkg.Manifest.Commit, len(pkg.Manifest.Files))
	}
}

func TestVerifyAwtrixZipRejectsPinMismatch(t *testing.T) {
	data := buildZip(t, validEntries(), nil)
	if _, err := VerifyAwtrixZip(data); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}

type entry struct {
	name string
	data []byte
	mode os.FileMode
}

func validEntries() []entry {
	img := []byte("squashfs-image")
	host := []byte("loader")
	m := AwtrixManifest{
		SchemaVersion: 3,
		Version:       "1.3.0-g" + AwtrixCommit,
		Commit:        AwtrixCommit,
		Image:         ImageRef{Size: int64(len(img)), SHA256: sha256Hex(img)},
		Files:         []FileRef{{Path: "bin/awtrix-linux", Size: 1, SHA256: strings.Repeat("0", 64), Mode: "0755"}},
		HostOnly:      []FileRef{{Path: "lib/libawtrix-loader.so", Size: int64(len(host)), SHA256: sha256Hex(host), Mode: "0755"}},
	}
	raw, _ := json.Marshal(m)
	return []entry{
		{"bundle/manifest.json", raw, 0o644},
		{"bundle/release.img", img, 0o644},
		{"bundle/lib/libawtrix-loader.so", host, 0o755},
	}
}

func buildZip(t *testing.T, entries []entry, mutate func(*zip.FileHeader)) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Store}
		h.SetMode(e.mode)
		if mutate != nil {
			mutate(h)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVerifyContentsValid(t *testing.T) {
	if _, err := verifyAwtrixContents(buildZip(t, validEntries(), nil)); err != nil {
		t.Fatalf("valid synthetic package rejected: %v", err)
	}
}

func TestVerifyContentsRejects(t *testing.T) {
	cases := map[string]struct {
		entries func() []entry
		mutate  func(*zip.FileHeader)
		want    error
	}{
		"path escape": {func() []entry {
			return append(validEntries(), entry{"../evil", []byte("x"), 0o644})
		}, nil, ErrPathEscape},
		"absolute path": {func() []entry {
			return append(validEntries(), entry{"/etc/passwd", []byte("x"), 0o644})
		}, nil, ErrPathEscape},
		"symlink": {func() []entry {
			return append(validEntries(), entry{"bundle/link", []byte("target"), os.ModeSymlink | 0o777})
		}, nil, ErrSpecialFile},
		"image tampered": {func() []entry {
			e := validEntries()
			e[1].data = []byte("squashfs-imagE")
			return e
		}, nil, ErrManifestMismatch},
		"host member mode": {func() []entry {
			e := validEntries()
			e[2].mode = 0o644
			return e
		}, nil, ErrManifestMismatch},
		"host member missing": {func() []entry {
			return validEntries()[:2]
		}, nil, ErrManifestMismatch},
		"too many members": {func() []entry {
			e := validEntries()
			for i := 0; i < MaxMembers; i++ {
				e = append(e, entry{"notices/n" + strings.Repeat("x", i+1), []byte("n"), 0o644})
			}
			return e
		}, nil, ErrBoundExceeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := verifyAwtrixContents(buildZip(t, tc.entries(), tc.mutate))
			if !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestVerifyContentsRejectsWrongCommit(t *testing.T) {
	e := validEntries()
	var m AwtrixManifest
	_ = json.Unmarshal(e[0].data, &m)
	m.Commit = "deadbeef0000"
	e[0].data, _ = json.Marshal(m)
	if _, err := verifyAwtrixContents(buildZip(t, e, nil)); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("want identity error, got %v", err)
	}
}

type fakeDoer struct {
	responses map[string]string
	status    int
}

func (f fakeDoer) Do(req *http.Request) (*http.Response, error) {
	body, ok := f.responses[req.URL.String()]
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func releaseJSON(t *testing.T, rel githubRelease) string {
	t.Helper()
	b, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveAwtrixRejectsPrerelease(t *testing.T) {
	d := fakeDoer{responses: map[string]string{awtrixReleaseAPI: releaseJSON(t, githubRelease{TagName: AwtrixTag, Prerelease: true})}}
	if _, err := ResolveAwtrix(context.Background(), d); !errors.Is(err, ErrDraftOrPrerelease) {
		t.Fatalf("want ErrDraftOrPrerelease, got %v", err)
	}
}

func TestResolveAwtrixRejectsAmbiguousAssets(t *testing.T) {
	rel := githubRelease{TagName: AwtrixTag, Assets: []githubAsset{
		{Name: AwtrixAssetName, Size: AwtrixAssetSize},
		{Name: "usb-awtrix-ng-tc002-debug.zip", Size: 1},
	}}
	d := fakeDoer{responses: map[string]string{awtrixReleaseAPI: releaseJSON(t, rel)}}
	if _, err := ResolveAwtrix(context.Background(), d); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("want ErrUnsupportedFormat, got %v", err)
	}
}

func TestResolveAwtrixRejectsNetworkFailure(t *testing.T) {
	d := fakeDoer{responses: map[string]string{}}
	if _, err := ResolveAwtrix(context.Background(), d); err == nil {
		t.Fatal("want error on HTTP 404")
	}
}

func TestResolveAwtrixRejectsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResolveAwtrix(ctx, http.DefaultClient); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestResolveAwtrixReal(t *testing.T) {
	data, err := os.ReadFile(realZipPath())
	if err != nil {
		t.Skipf("cached release ZIP not available: %v", err)
	}
	url := "https://github.com/Blueforcer/awtrix-ng/releases/download/v1.3.0/" + AwtrixAssetName
	rel := githubRelease{TagName: "V1.3.0", Assets: []githubAsset{{ID: 7, Name: AwtrixAssetName, Size: AwtrixAssetSize, DownloadURL: url}}}
	d := fakeDoer{responses: map[string]string{awtrixReleaseAPI: releaseJSON(t, rel), url: string(data)}}
	pkg, err := ResolveAwtrix(context.Background(), d)
	if err != nil {
		t.Fatalf("ResolveAwtrix: %v", err)
	}
	if pkg.AssetID != 7 || pkg.SHA256 != AwtrixAssetSHA256 {
		t.Fatalf("unexpected package %+v", pkg)
	}
}
