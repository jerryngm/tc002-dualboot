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

const (
	testCommit  = "8137cee22bc1"
	testTag     = "v9.9.9" // unreviewed synthetic release
	latestURL   = githubAPI + AwtrixRepo + "/releases/latest"
	realSHA256  = "8c61d839fc88135aceff51ef13b8f47bbfa068173598524dca4dc2d965a0c420"
	realSize    = 4276279
	realAssetID = 802473374
	realURL     = "https://github.com/Blueforcer/awtrix-ng/releases/download/v1.3.0/usb-awtrix-ng-tc002.zip"
)

// realZipPath points at a locally cached copy of the published asset. Tests
// using it are skipped when it is absent so CI stays offline.
func realZipPath() string {
	if p := os.Getenv("TC002_AWTRIX_ZIP"); p != "" {
		return p
	}
	return "/tmp/awtrix-v130/usb-awtrix-ng-tc002.zip"
}

func realArtifact() Artifact {
	return Artifact{Repo: AwtrixRepo, Tag: "v1.3.0", AssetID: realAssetID, AssetName: "usb-awtrix-ng-tc002.zip",
		Size: realSize, SHA256: realSHA256, URL: realURL}
}

func TestVerifyAwtrixZipReal(t *testing.T) {
	data, err := os.ReadFile(realZipPath())
	if err != nil {
		t.Skipf("cached release ZIP not available: %v", err)
	}
	pkg, err := VerifyAwtrixZip(realArtifact(), data)
	if err != nil {
		t.Fatalf("VerifyAwtrixZip: %v", err)
	}
	if pkg.Commit != testCommit || pkg.Version != "1.3.0-g"+testCommit || !pkg.Reviewed || len(pkg.Manifest.Files) != 23 {
		t.Fatalf("unexpected package: %+v files=%d", pkg, len(pkg.Manifest.Files))
	}
}

func TestVerifyAwtrixZipRejectsDigestMismatch(t *testing.T) {
	data := buildZip(t, validEntries(), nil)
	art := Artifact{Tag: testTag, AssetName: "x.zip", Size: int64(len(data)), SHA256: strings.Repeat("0", 64)}
	if _, err := VerifyAwtrixZip(art, data); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}

func TestVerifyAwtrixZipRejectsReviewedTagWithOtherContent(t *testing.T) {
	data := buildZip(t, validEntries(), nil)
	art := Artifact{Tag: "v1.3.0", AssetName: "x.zip", Size: int64(len(data)), SHA256: sha256Hex(data)}
	if _, err := VerifyAwtrixZip(art, data); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}

func TestVerifyAwtrixZipUnreviewedSynthetic(t *testing.T) {
	data := buildZip(t, validEntries(), nil)
	art := Artifact{Tag: testTag, AssetName: "x.zip", Size: int64(len(data)), SHA256: sha256Hex(data)}
	pkg, err := VerifyAwtrixZip(art, data)
	if err != nil {
		t.Fatalf("VerifyAwtrixZip: %v", err)
	}
	if pkg.Reviewed {
		t.Fatal("synthetic release must not be reported reviewed")
	}
}

type entry struct {
	name string
	data []byte
	mode os.FileMode
}

func ref(path string, data []byte, mode string) FileRef {
	return FileRef{Path: path, Size: int64(len(data)), SHA256: sha256Hex(data), Mode: mode}
}

// buildEntries assembles a consistent synthetic package. mutateBundle and
// mutateBrowser adjust the manifests before they are serialized.
func buildEntries(mutateBundle func(*AwtrixManifest), mutateBrowser func(*browserManifest)) []entry {
	img := []byte("squashfs-image")
	host := []byte("loader")
	notice := []byte("license")
	m := AwtrixManifest{
		SchemaVersion: 3,
		Version:       "9.9.9-g" + testCommit,
		Commit:        testCommit,
		Release:       "9.9.9-g" + testCommit + "-abc",
		Image:         ImageRef{Size: int64(len(img)), SHA256: sha256Hex(img)},
		Files:         []FileRef{{Path: "bin/awtrix-linux", Size: 1, SHA256: strings.Repeat("0", 64), Mode: "0755"}},
		HostOnly:      []FileRef{ref("lib/libawtrix-loader.so", host, "0755")},
	}
	if mutateBundle != nil {
		mutateBundle(&m)
	}
	raw, _ := json.Marshal(m)
	bm := browserManifest{
		SchemaVersion: 2, Target: AwtrixTarget,
		Version: m.Version, Release: m.Release, Commit: m.Commit,
		Image: FileRef{Path: imageMemberName, Size: m.Image.Size, SHA256: m.Image.SHA256},
		Files: []FileRef{
			ref("bundle/lib/libawtrix-loader.so", host, "0755"),
			ref(manifestMemberName, raw, "0644"),
			ref(imageMemberName, img, "0644"),
			ref("notices/LICENSE.md", notice, "0644"),
		},
	}
	if mutateBrowser != nil {
		mutateBrowser(&bm)
	}
	braw, _ := json.Marshal(bm)
	return []entry{
		{browserManifestName, braw, 0o644},
		{manifestMemberName, raw, 0o644},
		{imageMemberName, img, 0o644},
		{"bundle/lib/libawtrix-loader.so", host, 0o755},
		{"notices/LICENSE.md", notice, 0o644},
	}
}

func validEntries() []entry { return buildEntries(nil, nil) }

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
	if _, err := verifyAwtrixContents(testTag, buildZip(t, validEntries(), nil)); err != nil {
		t.Fatalf("valid synthetic package rejected: %v", err)
	}
}

func TestVerifyContentsRejects(t *testing.T) {
	cases := map[string]struct {
		entries func() []entry
		want    error
	}{
		"path escape": {func() []entry {
			return append(validEntries(), entry{"../evil", []byte("x"), 0o644})
		}, ErrPathEscape},
		"absolute path": {func() []entry {
			return append(validEntries(), entry{"/etc/passwd", []byte("x"), 0o644})
		}, ErrPathEscape},
		"windows path": {func() []entry {
			return append(validEntries(), entry{"bundle\\..\\evil", []byte("x"), 0o644})
		}, ErrPathEscape},
		"symlink": {func() []entry {
			return append(validEntries(), entry{"bundle/link", []byte("target"), os.ModeSymlink | 0o777})
		}, ErrSpecialFile},
		"unlisted member": {func() []entry {
			return append(validEntries(), entry{"bundle/extra", []byte("x"), 0o644})
		}, ErrManifestMismatch},
		"image tampered": {func() []entry {
			e := validEntries()
			e[2].data = []byte("squashfs-imagE")
			return e
		}, ErrManifestMismatch},
		"host member mode": {func() []entry {
			e := validEntries()
			e[3].mode = 0o644
			return e
		}, ErrManifestMismatch},
		"notice tampered": {func() []entry {
			e := validEntries()
			e[4].data = []byte("LICENSE")
			return e
		}, ErrManifestMismatch},
		"listed member missing": {func() []entry {
			return validEntries()[:4]
		}, ErrManifestMismatch},
		"browser manifest missing": {func() []entry {
			return validEntries()[1:]
		}, ErrUnsupportedFormat},
		"wrong target": {func() []entry {
			return buildEntries(nil, func(b *browserManifest) { b.Target = "awtrix-ng:esp32" })
		}, ErrUnsupportedFormat},
		"wrong schema": {func() []entry {
			return buildEntries(func(m *AwtrixManifest) { m.SchemaVersion = 4 }, nil)
		}, ErrUnsupportedFormat},
		"version not bound to tag": {func() []entry {
			return buildEntries(func(m *AwtrixManifest) { m.Version = "9.9.8-g" + testCommit }, nil)
		}, ErrManifestMismatch},
		"commit suffix mismatch": {func() []entry {
			return buildEntries(func(m *AwtrixManifest) { m.Commit = "deadbeef0000" }, nil)
		}, ErrManifestMismatch},
		"dirty build": {func() []entry {
			return buildEntries(func(m *AwtrixManifest) { m.Dirty = true }, nil)
		}, ErrManifestMismatch},
		"manifests disagree": {func() []entry {
			return buildEntries(nil, func(b *browserManifest) { b.Release = "other" })
		}, ErrManifestMismatch},
		"runtime path escape": {func() []entry {
			return buildEntries(func(m *AwtrixManifest) { m.Files[0].Path = "../bin/sh" }, nil)
		}, ErrPathEscape},
		"too many members": {func() []entry {
			e := validEntries()
			for i := 0; i < MaxMembers; i++ {
				e = append(e, entry{"notices/n" + strings.Repeat("x", i+1), []byte("n"), 0o644})
			}
			return e
		}, ErrBoundExceeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := verifyAwtrixContents(testTag, buildZip(t, tc.entries(), nil))
			if !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

type fakeDoer struct {
	responses map[string]string
	requested *[]string
}

func (f fakeDoer) Do(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if f.requested != nil {
		*f.requested = append(*f.requested, req.URL.String())
	}
	body, ok := f.responses[req.URL.String()]
	status := http.StatusOK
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

func realAsset() githubAsset {
	return githubAsset{ID: realAssetID, Name: "usb-awtrix-ng-tc002.zip", Size: realSize, Digest: "sha256:" + realSHA256, DownloadURL: realURL}
}

func TestResolveAwtrixLatest(t *testing.T) {
	rel := githubRelease{TagName: "v1.3.0", Assets: []githubAsset{
		realAsset(),
		{ID: 1, Name: "usb-awtrix-ng.zip", Size: 10, Digest: "sha256:" + strings.Repeat("1", 64)},
		{ID: 2, Name: "awtrix-ng-tc002.awup", Size: 10, Digest: "sha256:" + strings.Repeat("2", 64)},
	}}
	var urls []string
	d := fakeDoer{responses: map[string]string{latestURL: releaseJSON(t, rel)}, requested: &urls}
	art, err := ResolveAwtrixRelease(context.Background(), d, "")
	if err != nil {
		t.Fatalf("ResolveAwtrixRelease: %v", err)
	}
	if art != realArtifact() {
		t.Fatalf("unexpected artifact %+v", art)
	}
	if len(urls) != 1 || urls[0] != latestURL {
		t.Fatalf("resolution must only read metadata, requested %v", urls)
	}
}

func TestResolveAwtrixPinnedTag(t *testing.T) {
	url := githubAPI + AwtrixRepo + "/releases/tags/v1.3.0"
	rel := githubRelease{TagName: "v1.3.0", Assets: []githubAsset{realAsset()}}
	d := fakeDoer{responses: map[string]string{url: releaseJSON(t, rel)}}
	if _, err := ResolveAwtrixRelease(context.Background(), d, "v1.3.0"); err != nil {
		t.Fatalf("ResolveAwtrixRelease: %v", err)
	}
}

func TestResolveAwtrixRejects(t *testing.T) {
	good := realAsset()
	cases := map[string]struct {
		rel  githubRelease
		want error
	}{
		"prerelease": {githubRelease{TagName: "v1.4.0-rc1", Prerelease: true, Assets: []githubAsset{good}}, ErrDraftOrPrerelease},
		"draft":      {githubRelease{TagName: "v1.4.0", Draft: true, Assets: []githubAsset{good}}, ErrDraftOrPrerelease},
		"ambiguous": {githubRelease{TagName: "v1.3.0", Assets: []githubAsset{good,
			{Name: "usb-awtrix-ng-tc002-debug.zip", Size: 1, Digest: good.Digest, DownloadURL: realURL}}}, ErrUnsupportedFormat},
		"no asset":       {githubRelease{TagName: "v1.3.0"}, ErrUnsupportedFormat},
		"missing digest": {githubRelease{TagName: "v1.4.0", Assets: []githubAsset{{ID: 1, Name: good.Name, Size: 10, DownloadURL: realURL}}}, ErrMissingDigest},
		"oversize": {githubRelease{TagName: "v1.4.0", Assets: []githubAsset{{ID: 1, Name: good.Name, Size: MaxZipSize + 1,
			Digest: good.Digest, DownloadURL: realURL}}}, ErrBoundExceeded},
		"reviewed tag republished": {githubRelease{TagName: "v1.3.0", Assets: []githubAsset{{ID: 1, Name: good.Name, Size: 10,
			Digest: "sha256:" + strings.Repeat("a", 64), DownloadURL: realURL}}}, ErrDigestMismatch},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := fakeDoer{responses: map[string]string{latestURL: releaseJSON(t, tc.rel)}}
			if _, err := ResolveAwtrixRelease(context.Background(), d, ""); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestResolveAwtrixRejectsForeignDownloadURL(t *testing.T) {
	a := realAsset()
	a.DownloadURL = "https://example.com/usb-awtrix-ng-tc002.zip"
	d := fakeDoer{responses: map[string]string{latestURL: releaseJSON(t, githubRelease{TagName: "v1.3.0", Assets: []githubAsset{a}})}}
	if _, err := ResolveAwtrixRelease(context.Background(), d, ""); err == nil || !strings.Contains(err.Error(), "download URL") {
		t.Fatalf("want download URL error, got %v", err)
	}
}

func TestResolveAwtrixRejectsNetworkFailure(t *testing.T) {
	d := fakeDoer{responses: map[string]string{}}
	if _, err := ResolveAwtrixRelease(context.Background(), d, ""); err == nil {
		t.Fatal("want error on HTTP 404")
	}
}

func TestResolveAwtrixRejectsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResolveAwtrixRelease(ctx, fakeDoer{}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestFetchAwtrixReal(t *testing.T) {
	data, err := os.ReadFile(realZipPath())
	if err != nil {
		t.Skipf("cached release ZIP not available: %v", err)
	}
	d := fakeDoer{responses: map[string]string{realURL: string(data)}}
	pkg, err := FetchAwtrix(context.Background(), d, realArtifact())
	if err != nil {
		t.Fatalf("FetchAwtrix: %v", err)
	}
	if pkg.Artifact.AssetID != realAssetID || !pkg.Reviewed {
		t.Fatalf("unexpected package %+v", pkg.Artifact)
	}
}

func TestFetchAwtrixRejectsTruncatedDownload(t *testing.T) {
	art := realArtifact()
	d := fakeDoer{responses: map[string]string{realURL: "short"}}
	if _, err := FetchAwtrix(context.Background(), d, art); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}
