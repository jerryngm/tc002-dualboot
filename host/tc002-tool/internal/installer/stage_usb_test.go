package installer

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// newcEntry encodes one 070701 cpio entry with 4-byte alignment.
func newcEntry(name string, mode uint32, data []byte) []byte {
	var b bytes.Buffer
	nameBytes := append([]byte(name), 0)
	fmt.Fprintf(&b, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		1, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(nameBytes), 0)
	b.Write(nameBytes)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	b.Write(data)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func cpioArchive(entries ...[]byte) []byte {
	var b bytes.Buffer
	for _, e := range entries {
		b.Write(e)
	}
	b.Write(newcEntry("TRAILER!!!", 0, nil))
	return b.Bytes()
}

func gz(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// makeMedia builds a FAT-like volume whose initrd carries the given archive.
// It returns the volume root; digestOverride replaces the manifest digest.
func makeMedia(t *testing.T, archive []byte, digestOverride string) string {
	t.Helper()
	root := t.TempDir()
	boot := filepath.Join(root, "tc002boot")
	if err := os.MkdirAll(filepath.Join(boot, "payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	initrd := gz(t, archive)
	digest := shaHex(initrd)
	if digestOverride != "" {
		digest = digestOverride
	}
	if err := os.WriteFile(filepath.Join(boot, "payload", "initrd.gz"), initrd, 0o644); err != nil {
		t.Fatal(err)
	}
	mf := fmt.Sprintf("format=1\ninitrd=payload/initrd.gz\ninitrd_sha256=%s\n", digest)
	if err := os.WriteFile(filepath.Join(boot, "manifest.txt"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// markerBody is what current media carry: every accepted schema, one per line.
const markerBody = "tc002-provision/2\ntc002-provision/3\ntc002-provision/4\ntc002-provision/5\ntc002-provision/6\n"

func goodArchive() []byte {
	return cpioArchive(
		newcEntry("etc", 0o040755, nil),
		newcEntry("etc/tc002-provision", 0o100644, []byte(markerBody)),
	)
}

func TestDetectProvisioningSupport(t *testing.T) {
	good := goodArchive()
	dotted := cpioArchive(newcEntry("./etc/tc002-provision", 0o100644, []byte(markerBody)))
	marker := func(body string) []byte { return cpioArchive(newcEntry("etc/tc002-provision", 0o100644, []byte(body))) }
	cases := []struct {
		name string
		arch []byte
		ok   bool
	}{
		{"marker", good, true},
		{"dot-prefixed", dotted, true},
		{"odd-length-data-alignment", cpioArchive(
			newcEntry("etc/other", 0o100644, []byte("abc")),
			newcEntry("etc/tc002-provision", 0o100644, []byte(markerBody))), true},
		{"only /6", marker("tc002-provision/6\n"), true},
		{"/6 then a later schema", marker("tc002-provision/6\ntc002-provision/7\n"), true},
		{"/2../5 only", marker("tc002-provision/2\ntc002-provision/3\ntc002-provision/4\ntc002-provision/5\n"), false},
		{"/5 only", marker("tc002-provision/5\n"), false},
		{"/4 only", marker("tc002-provision/4\n"), false},
		{"/3 only", marker("tc002-provision/3\n"), false},
		{"missing", cpioArchive(newcEntry("etc/other", 0o100644, []byte("x"))), false},
		{"/1 only", marker("tc002-provision/1\n"), false},
		{"/2 only", marker("tc002-provision/2\n"), false},
		{"no newline", marker("tc002-provision/3\ntc002-provision/4"), false},
		{"crlf", marker("tc002-provision/3\r\ntc002-provision/4\r\n"), false},
		{"blank line", marker("tc002-provision/3\n\ntc002-provision/4\n"), false},
		{"other text", marker("tc002-provision/6\nhello\n"), false},
		{"prefix only", marker("tc002-provision/40\n"), false},
		{"later entry wins", cpioArchive(
			newcEntry("etc/tc002-provision", 0o100644, []byte(markerBody)),
			newcEntry("etc/tc002-provision", 0o100644, []byte("tc002-provision/2\n"))), false},
		{"symlink", cpioArchive(newcEntry("etc/tc002-provision", 0o120777, []byte(markerBody))), false},
		{"after trailer only", append(cpioArchive(), newcEntry("etc/tc002-provision", 0o100644, []byte(markerBody))...), false},
		{"not cpio", []byte("garbage garbage garbage garbage garbage garbage garbage garbage garbage garbage garbage garbage"), false},
		{"truncated", good[:len(good)/2], false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := DetectProvisioningSupport(makeMedia(t, c.arch, ""))
			if c.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !c.ok && !errors.Is(err, ErrUnsupportedMedia) {
				t.Fatalf("error = %v, want ErrUnsupportedMedia", err)
			}
		})
	}
}

func TestDetectProvisioningSupportRejectsBadManifest(t *testing.T) {
	// Digest mismatch.
	if err := DetectProvisioningSupport(makeMedia(t, goodArchive(), strings.Repeat("0", 64))); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("bad digest: %v", err)
	}
	// Unsafe initrd paths.
	for _, p := range []string{"../initrd.gz", "/etc/passwd", "a/../../b", "a\\b", ""} {
		root := makeMedia(t, goodArchive(), "")
		initrd := gz(t, goodArchive())
		mf := fmt.Sprintf("initrd=%s\ninitrd_sha256=%s\n", p, shaHex(initrd))
		if err := os.WriteFile(filepath.Join(root, "tc002boot", "manifest.txt"), []byte(mf), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := DetectProvisioningSupport(root); !errors.Is(err, ErrUnsupportedMedia) {
			t.Fatalf("path %q: %v", p, err)
		}
	}
	// No manifest at all.
	if err := DetectProvisioningSupport(t.TempDir()); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("no manifest: %v", err)
	}
}

func TestDetectProvisioningSupportBoundsDecompression(t *testing.T) {
	// A gzip bomb: highly compressible data larger than the expansion cap.
	big := bytes.Repeat([]byte{0}, maxInitrdExpanded+1024)
	if err := DetectProvisioningSupport(makeMedia(t, big, "")); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("bomb: %v", err)
	}
}

// supportedMedia returns a volume whose initrd carries the marker.
func supportedMedia(t *testing.T) string { return makeMedia(t, goodArchive(), "") }

// snapshot lists every path and size under root for untouched-volume checks.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		lines = append(lines, fmt.Sprintf("%s %d", rel, info.Size()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

type fakeHTTP struct {
	bodies map[string][]byte
	failOn string
	calls  []string
}

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	f.calls = append(f.calls, u)
	if f.failOn != "" && u == f.failOn {
		return nil, errors.New("simulated network failure")
	}
	b, ok := f.bodies[u]
	if !ok {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, nil
}

const (
	fixtureCommit = "8137cee22bc1"
	fixtureTag    = "v9.9.9"
	awtrixURL     = "https://github.com/Blueforcer/awtrix-ng/releases/download/v9.9.9/usb-awtrix-ng-tc002.zip"
	nshboxURL     = "https://github.com/Daniel-Nashed/tc002-tools/releases/download/v0.9.1/nshbox-0.9.1-arm32"
)

type fixture struct {
	zip      []byte
	image    []byte
	nshbox   []byte
	awtrix   packages.Artifact
	nshboxA  packages.Artifact
	files    []packages.FileRef
	doer     *fakeHTTP
	manifest packages.AwtrixManifest
	atomic   []byte            // synthetic Atomicstack release tarball
	atomicA  packages.Artifact // its identity (also the pinned identity during the test)
}

// newFixture builds a synthetic AWTRIX ZIP that passes VerifyAwtrixZip and a
// synthetic nshbox binary.
func newFixture(t *testing.T) *fixture { return newFixtureWithImage(t, "release.sqsh") }

// newFixtureWithImage is newFixture with another SquashFS fixture as release.img.
func newFixtureWithImage(t *testing.T, imageName string) *fixture {
	t.Helper()
	img, err := os.ReadFile(filepath.Join("..", "squashfs", "testdata", imageName))
	if err != nil {
		t.Fatal(err)
	}
	loader := []byte("loader")
	runtime := []byte("daemon-binary")
	cfg := []byte("config")
	ref := func(path string, data []byte, mode string) packages.FileRef {
		return packages.FileRef{Path: path, Size: int64(len(data)), SHA256: shaHex(data), Mode: mode}
	}
	files := []packages.FileRef{ref("bin/awtrix-tc002d", runtime, "0755"), ref("share/app.cfg", cfg, "0644")}
	m := packages.AwtrixManifest{
		SchemaVersion: 3, Version: "9.9.9-g" + fixtureCommit, Commit: fixtureCommit,
		Release:  "9.9.9-g" + fixtureCommit + "-abc",
		Image:    packages.ImageRef{Size: int64(len(img)), SHA256: shaHex(img)},
		Files:    files,
		HostOnly: []packages.FileRef{ref("lib/libawtrix-loader.so", loader, "0755")},
	}
	rawM, _ := json.Marshal(m)
	bm := map[string]any{
		"schemaVersion": 2, "target": packages.AwtrixTarget,
		"version": m.Version, "release": m.Release, "commit": m.Commit,
		"image": ref("bundle/release.img", img, ""),
		"files": []packages.FileRef{
			ref("bundle/lib/libawtrix-loader.so", loader, "0755"),
			ref("bundle/manifest.json", rawM, "0644"),
			ref("bundle/release.img", img, "0644"),
		},
	}
	rawB, _ := json.Marshal(bm)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range []struct {
		n    string
		d    []byte
		mode os.FileMode
	}{
		{"browser-manifest.json", rawB, 0o644}, {"bundle/manifest.json", rawM, 0o644},
		{"bundle/release.img", img, 0o644}, {"bundle/lib/libawtrix-loader.so", loader, 0o755},
	} {
		h := &zip.FileHeader{Name: e.n, Method: zip.Store}
		h.SetMode(e.mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(e.d)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	z := buf.Bytes()
	nsh := []byte("nshbox-arm32-binary")
	f := &fixture{zip: z, image: img, nshbox: nsh, files: files, manifest: m}
	f.awtrix = packages.Artifact{Repo: packages.AwtrixRepo, Tag: fixtureTag, AssetName: "usb-awtrix-ng-tc002.zip",
		Size: int64(len(z)), SHA256: shaHex(z), URL: awtrixURL}
	f.nshboxA = packages.Artifact{Repo: packages.NshboxPinned.Repo, Tag: packages.NshboxPinned.Tag, AssetName: packages.NshboxPinned.AssetName,
		Size: int64(len(nsh)), SHA256: shaHex(nsh), URL: nshboxURL}
	f.atomic = atomicTarball(t, atomicFixtureFiles(), nil)
	f.atomicA = f.useAtomic(t, f.atomic)
	f.doer = &fakeHTTP{bodies: map[string][]byte{awtrixURL: z, nshboxURL: nsh, atomicURL: f.atomic}}
	return f
}

func (f *fixture) preview(sel Selection) *SetupPreview {
	p := &SetupPreview{Selection: sel}
	if sel.HasUSBApp(USBAppAwtrix) {
		p.Packages = append(p.Packages, f.awtrix)
	}
	if sel.HasUSBApp(USBAppAtomic) {
		p.Packages = append(p.Packages, f.atomicA)
	}
	if sel.Toolbox != ToolboxNeither {
		p.Packages = append(p.Packages, f.nshboxA)
	}
	return p
}

func okVolume(string) error { return nil }

func (f *fixture) stager(root string, sel Selection) *USBStager {
	return &USBStager{VolumeRoot: root, Preview: f.preview(sel), Client: f.doer, VerifyVolume: okVolume}
}

func TestStageRefusesOutOfScopeBeforeAnyWrite(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	before := snapshot(t, root)
	for _, sel := range []Selection{
		{InternalApp: InternalAppStock, Toolbox: ToolboxStock},
		{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxBoth},
		{USBApps: atomicOnly, InternalApp: InternalAppAtomic, Toolbox: ToolboxNeither, Experimental: true},
		{InternalApp: InternalAppAtomic, Toolbox: ToolboxNeither, Experimental: true},
	} {
		err := f.stager(root, sel).Stage(context.Background())
		if !errors.Is(err, ErrNotImplemented) {
			t.Errorf("%+v: error = %v, want ErrNotImplemented", sel, err)
		}
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used: %v", f.doer.calls)
	}
	if after := snapshot(t, root); after != before {
		t.Fatalf("volume changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestStageRefusesUnsupportedMediaWithoutWriting(t *testing.T) {
	f := newFixture(t)
	badMedia := map[string]string{
		"no marker":  makeMedia(t, cpioArchive(newcEntry("etc/other", 0o100644, []byte("x"))), ""),
		"/1 marker":  makeMedia(t, cpioArchive(newcEntry("etc/tc002-provision", 0o100644, []byte("tc002-provision/1\n"))), ""),
		"/2 marker":  makeMedia(t, cpioArchive(newcEntry("etc/tc002-provision", 0o100644, []byte("tc002-provision/2\n"))), ""),
		"bad digest": makeMedia(t, goodArchive(), strings.Repeat("1", 64)),
	}
	for name, root := range badMedia {
		before := snapshot(t, root)
		err := f.stager(root, DefaultGuidedSelection()).Stage(context.Background())
		if !errors.Is(err, ErrUnsupportedMedia) {
			t.Errorf("%s: error = %v, want ErrUnsupportedMedia", name, err)
		}
		if !strings.Contains(ErrUnsupportedMedia.Error(), "tc002-usb-boot.img.xz") {
			t.Error("remedy text missing")
		}
		if after := snapshot(t, root); after != before {
			t.Errorf("%s: volume changed", name)
		}
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used: %v", f.doer.calls)
	}
}

func TestStageRefusesImageThatDiffersFromManifest(t *testing.T) {
	for _, image := range []string{"tree.sqsh", "symlink.sqsh"} {
		f := newFixtureWithImage(t, image)
		root := supportedMedia(t)
		err := f.stager(root, Selection{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxNeither}).Stage(context.Background())
		if err == nil {
			t.Fatalf("%s: image that differs from the manifest was staged", image)
		}
		if _, err := os.Lstat(filepath.Join(root, "tc002boot", "provision", "request.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: request written", image)
		}
		entries, _ := os.ReadDir(filepath.Join(root, "tc002boot", "provision", "pkg"))
		if len(entries) != 0 {
			t.Fatalf("%s: packages left behind: %v", image, entries)
		}
	}
}

func TestStageRefusesBadVolume(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	s := f.stager(root, DefaultGuidedSelection())
	s.VerifyVolume = func(string) error { return errors.New("not TC002BOOT") }
	if err := s.Stage(context.Background()); !errors.Is(err, ErrBadVolume) {
		t.Fatalf("error = %v", err)
	}
}

func TestStageRefusesPendingRequest(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	prov := filepath.Join(root, "tc002boot", "provision")
	if err := os.MkdirAll(prov, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prov, "request.txt"), []byte("schema=tc002-provision/1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, root)
	err := f.stager(root, DefaultGuidedSelection()).Stage(context.Background())
	if !errors.Is(err, ErrRequestPending) || !strings.Contains(err.Error(), "boot the clock from the USB") {
		t.Fatalf("error = %v", err)
	}
	if snapshot(t, root) != before {
		t.Fatal("volume changed")
	}
}

var (
	reqID    = regexp.MustCompile(`^[0-9a-f]{16}$`)
	pkgValue = regexp.MustCompile(`^pkg/[a-f0-9]{16,64}\.(tar|bin|files)$`)

	awtrixOnly = []USBAppChoice{USBAppAwtrix}
	atomicOnly = []USBAppChoice{USBAppAtomic}
	bothApps   = []USBAppChoice{USBAppAwtrix, USBAppAtomic}
)

// readRequest parses request.txt, failing on bad lines or duplicate keys.
func readRequest(t *testing.T, root string) ([]string, map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "tc002boot", "provision", "request.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	kv := map[string]string{}
	for _, l := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			t.Fatalf("bad line %q", l)
		}
		if _, dup := kv[k]; dup {
			t.Fatalf("duplicate key %s", k)
		}
		keys = append(keys, k)
		kv[k] = v
	}
	return keys, kv
}

func TestStageHappyPath(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	var steps []string
	s := f.stager(root, Selection{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxUSB})
	s.Progress = func(step, _ string, _, _ int64) { steps = append(steps, step) }
	if err := s.Stage(context.Background()); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if len(steps) == 0 || steps[len(steps)-1] != "complete" {
		t.Fatalf("progress steps %v", steps)
	}
	prov := filepath.Join(root, "tc002boot", "provision")
	keys, kv := readRequest(t, root)
	wantKeys := "schema id apps default_app awtrix_tag awtrix_archive awtrix_archive_sha256 awtrix_archive_size awtrix_files toolbox toolbox_tag toolbox_file toolbox_sha256 toolbox_size"
	if strings.Join(keys, " ") != wantKeys {
		t.Fatalf("keys = %v", keys)
	}
	if kv["schema"] != "tc002-provision/6" || !reqID.MatchString(kv["id"]) || kv["apps"] != "awtrix" ||
		kv["default_app"] != "awtrix" || kv["toolbox"] != "install" {
		t.Fatalf("request = %v", kv)
	}
	archiveRaw, err := os.ReadFile(filepath.Join(prov, filepath.FromSlash(kv["awtrix_archive"])))
	if err != nil {
		t.Fatal(err)
	}
	archSum := shaHex(archiveRaw)
	listRaw, err := os.ReadFile(filepath.Join(prov, filepath.FromSlash(kv["awtrix_files"])))
	if err != nil {
		t.Fatal(err)
	}
	if kv["awtrix_tag"] != fixtureTag || kv["awtrix_archive"] != "pkg/"+archSum+".tar" || kv["awtrix_archive_sha256"] != archSum ||
		kv["awtrix_archive_size"] != fmt.Sprint(len(archiveRaw)) || kv["awtrix_files"] != "pkg/"+shaHex(listRaw)+".files" {
		t.Fatalf("app fields = %v", kv)
	}
	// The archive is plain ustar: directories first, then the listed files.
	var got []string
	tr := tar.NewReader(bytes.NewReader(archiveRaw))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Format != tar.FormatUSTAR || h.Uid != 0 || h.Gid != 0 || len(h.PAXRecords) != 0 {
			t.Fatalf("%s: format %v uid %d gid %d pax %v", h.Name, h.Format, h.Uid, h.Gid, h.PAXRecords)
		}
		body, _ := io.ReadAll(tr)
		got = append(got, fmt.Sprintf("%c %s %o %s", h.Typeflag, h.Name, h.Mode, shaHex(body)))
	}
	wantEntries := []string{
		fmt.Sprintf("5 bin/ 755 %s", shaHex(nil)),
		fmt.Sprintf("5 share/ 755 %s", shaHex(nil)),
		fmt.Sprintf("0 bin/awtrix-tc002d 755 %s", f.files[0].SHA256),
		fmt.Sprintf("0 manifest.json 644 %s", shaHex([]byte("{}\n"))),
		fmt.Sprintf("0 share/app.cfg 644 %s", f.files[1].SHA256),
	}
	if strings.Join(got, "\n") != strings.Join(wantEntries, "\n") {
		t.Fatalf("archive entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantEntries, "\n"))
	}
	nshSum := shaHex(f.nshbox)
	if kv["toolbox_file"] != "pkg/"+nshSum+".bin" || kv["toolbox_sha256"] != nshSum ||
		kv["toolbox_size"] != fmt.Sprint(len(f.nshbox)) || kv["toolbox_tag"] != packages.NshboxPinned.Tag {
		t.Fatalf("toolbox fields = %v", kv)
	}
	for _, k := range []string{"awtrix_archive", "awtrix_files", "toolbox_file"} {
		if !pkgValue.MatchString(kv[k]) {
			t.Errorf("%s=%q violates the pkg path rule", k, kv[k])
		}
	}
	nshGot, err := os.ReadFile(filepath.Join(prov, filepath.FromSlash(kv["toolbox_file"])))
	if err != nil || !bytes.Equal(nshGot, f.nshbox) {
		t.Fatalf("toolbox package: %v", err)
	}
	// File list format.
	list := listRaw
	var want strings.Builder
	fmt.Fprintf(&want, "%s %d %s %s\n", f.files[0].SHA256, f.files[0].Size, f.files[0].Mode, f.files[0].Path)
	fmt.Fprintf(&want, "%s 3 0644 manifest.json\n", shaHex([]byte("{}\n")))
	fmt.Fprintf(&want, "%s %d %s %s\n", f.files[1].SHA256, f.files[1].Size, f.files[1].Mode, f.files[1].Path)
	if string(list) != want.String() {
		t.Fatalf("files list:\n%s\nwant:\n%s", list, want.String())
	}
	// No temp files or stray entries remain.
	entries, _ := os.ReadDir(filepath.Join(prov, "pkg"))
	if len(entries) != 3 {
		t.Fatalf("pkg has %d entries", len(entries))
	}
	top, _ := os.ReadDir(prov)
	if len(top) != 2 {
		t.Fatalf("provision has %d entries", len(top))
	}
}

func TestStageKeepsStockAppAndToolboxOnly(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	if err := f.stager(root, DefaultGuidedSelection()).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "tc002boot", "provision", "request.txt"))
	if !strings.Contains(string(raw), "\napps=\ndefault_app=keep\ntoolbox=install\n") || strings.Contains(string(raw), "_archive") {
		t.Fatalf("request:\n%s", raw)
	}
	for _, c := range f.doer.calls {
		if c == awtrixURL {
			t.Fatal("AWTRIX downloaded without being selected")
		}
	}
}

func TestStageDefaultAppAlreadyOnDrive(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBDefault: USBDefaultAtomic, InternalApp: InternalAppStock, Toolbox: ToolboxNeither}
	// Without the clock's app list, the drive is not known to have Atomicstack.
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("error = %v", err)
	}
	state := "schema=1\ncurrent=awtrix\navailable=awtrix,atomicstack,stock\n"
	if err := os.WriteFile(filepath.Join(root, "tc002boot", "usb.apps"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "tc002boot", "provision", "request.txt"))
	if !strings.Contains(string(raw), "\napps=\ndefault_app=atomicstack\n") || strings.Contains(string(raw), "_archive") {
		t.Fatalf("request:\n%s", raw)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("downloaded %v for an app already on the drive", f.doer.calls)
	}
}

func TestParseUSBAppsState(t *testing.T) {
	got, err := parseUSBAppsState("schema=1\r\ncurrent=awtrix\r\navailable=stock,atomicstack,bogus,awtrix\r\nreverted=atomicstack\r\n")
	if err != nil || fmt.Sprint(got) != "[awtrix atomicstack]" {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := parseUSBAppsState("schema=2\navailable=awtrix\n"); err == nil {
		t.Fatal("unknown schema accepted")
	}
	if got, err := ReadInstalledUSBApps(t.TempDir()); err != nil || len(got) != 0 {
		t.Fatalf("missing file: %v, %v", got, err)
	}
}

func TestStageRefusesNothingToStage(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	before := snapshot(t, root)
	sel := Selection{USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: ToolboxNeither}
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("error = %v", err)
	}
	if snapshot(t, root) != before {
		t.Fatal("volume changed")
	}
}

func TestStageFailureRemovesCreatedFilesAndWritesNoRequest(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	prov := filepath.Join(root, "tc002boot", "provision")
	// A pre-existing unrelated package must survive the cleanup.
	if err := os.MkdirAll(filepath.Join(prov, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(prov, "pkg", strings.Repeat("e", 64)+".bin")
	if err := os.WriteFile(other, []byte("someone else"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.doer.failOn = nshboxURL // AWTRIX files are written first, then nshbox fails
	err := f.stager(root, Selection{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxUSB}).Stage(context.Background())
	if err == nil {
		t.Fatal("want failure")
	}
	if _, err := os.Lstat(filepath.Join(prov, "request.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request written (err=%v)", err)
	}
	entries, _ := os.ReadDir(filepath.Join(prov, "pkg"))
	if len(entries) != 1 || entries[0].Name() != filepath.Base(other) {
		t.Fatalf("pkg entries after failure: %v", entries)
	}
}

func TestStageRejectsTamperedDownload(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	f.doer.bodies[nshboxURL] = bytes.Repeat([]byte("x"), len(f.nshbox))
	err := f.stager(root, DefaultGuidedSelection()).Stage(context.Background())
	if !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "tc002boot", "provision", "request.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("request written")
	}
}

func TestStageInsufficientSpace(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	f.nshboxA.Size = 1 << 62 // preview claims an impossible size
	s := f.stager(root, DefaultGuidedSelection())
	s.Preview.Packages = []packages.Artifact{f.nshboxA}
	if err := s.Stage(context.Background()); err == nil || !strings.Contains(err.Error(), "insufficient space") {
		t.Fatalf("error = %v", err)
	}
}

func TestAvailableUSBBytes(t *testing.T) {
	n, err := availableUSBBytes(t.TempDir())
	if err != nil || n <= 0 {
		t.Fatalf("availableUSBBytes = %d, %v", n, err)
	}
}

func TestStageWritesAwtrixWebUpdate(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name, choice, want string
		experimental       bool
		apps               []USBAppChoice
	}{
		{"on with app", "on", "on", true, awtrixOnly},
		{"off alone", "off", "off", false, nil},
		{"keep omits the key", "", "", false, awtrixOnly},
	} {
		root := supportedMedia(t)
		sel := Selection{USBApps: tc.apps, InternalApp: InternalAppStock, Toolbox: ToolboxNeither,
			AwtrixWebUpdate: tc.choice, Experimental: tc.experimental}
		if err := f.stager(root, sel).Stage(context.Background()); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		_, kv := readRequest(t, root)
		if kv["schema"] != "tc002-provision/6" {
			t.Fatalf("%s: schema = %q", tc.name, kv["schema"])
		}
		got, present := kv["awtrix_web_update"]
		if present != (tc.want != "") || got != tc.want {
			t.Errorf("%s: awtrix_web_update = %q (present %v), want %q", tc.name, got, present, tc.want)
		}
	}
}

func TestStageRefusesWebUpdateOnWithoutExperimental(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxNeither, AwtrixWebUpdate: "on"}
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("error = %v, want ErrInvalidSelection", err)
	}
}

func TestStageRootfsRequestLine(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct{ rootfs, want string }{
		{RootfsPersistent, "persistent"},
		{RootfsClean, "clean"},
		{RootfsKeep, ""},
		{"", ""},
	} {
		root := supportedMedia(t)
		sel := Selection{USBApps: awtrixOnly, InternalApp: InternalAppStock, Toolbox: ToolboxNeither, Rootfs: tc.rootfs}
		if err := f.stager(root, sel).Stage(context.Background()); err != nil {
			t.Fatalf("%q: %v", tc.rootfs, err)
		}
		lines, kv := readRequest(t, root)
		got, present := kv["rootfs"]
		if present != (tc.want != "") || got != tc.want {
			t.Errorf("%q: rootfs = %q (present %v), want %q", tc.rootfs, got, present, tc.want)
		}
		for _, l := range lines {
			if l == "rootfs=keep" {
				t.Errorf("%q: request carries rootfs=keep", tc.rootfs)
			}
		}
	}
}

func TestStageRootfsOnlyIsValidAndInvalidValueRefused(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: ToolboxNeither, Rootfs: RootfsPersistent}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatalf("rootfs-only stage: %v", err)
	}
	_, kv := readRequest(t, root)
	if kv["rootfs"] != "persistent" || kv["schema"] != "tc002-provision/6" || kv["apps"] != "" {
		t.Fatalf("request = %v", kv)
	}
	bad := supportedMedia(t)
	before := snapshot(t, bad)
	sel.Rootfs = "overlay"
	if err := f.stager(bad, sel).Stage(context.Background()); err == nil || !strings.Contains(err.Error(), "root filesystem mode") {
		t.Fatalf("error = %v", err)
	}
	if snapshot(t, bad) != before {
		t.Fatal("volume changed")
	}
}

func TestStageRefusesMediaWithoutCurrentSchema(t *testing.T) {
	f := newFixture(t)
	old := makeMedia(t, cpioArchive(newcEntry("etc/tc002-provision", 0o100644,
		[]byte("tc002-provision/2\ntc002-provision/3\ntc002-provision/4\ntc002-provision/5\n"))), "")
	before := snapshot(t, old)
	sel := Selection{USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: ToolboxNeither, Rootfs: RootfsPersistent}
	if err := f.stager(old, sel).Stage(context.Background()); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("error = %v, want ErrUnsupportedMedia", err)
	}
	if snapshot(t, old) != before {
		t.Fatal("volume changed")
	}
}

func TestPreviewRootfsModes(t *testing.T) {
	prev := func(mode string) *SetupPreview {
		p, err := PreviewSetup(context.Background(), Selection{InternalApp: InternalAppStock, Toolbox: ToolboxNeither, Rootfs: mode}, newFake(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	has := func(p *SetupPreview) (dest bool, warns string) {
		for _, d := range p.Destinations {
			if strings.HasPrefix(d.What, "Root filesystem mode") {
				dest = true
			}
		}
		return dest, strings.Join(p.Warnings, "\n")
	}
	if d, _ := has(prev("")); d {
		t.Error("keep shows a rootfs destination")
	}
	p := prev(RootfsPersistent)
	d, w := has(p)
	if !d || p.Destinations[len(p.Destinations)-1].Path != "TC002DATA:/tc002/rootfs/" {
		t.Fatalf("persistent destinations = %+v", p.Destinations)
	}
	for _, want := range []string{"/data/tc002/rootfs/shadowed/", "/data/tc002/rootfs/upper", "/data/etc/rc.local.d/", "tc002-tool rootfs reset", "tc002boot/rootfs.safe"} {
		if !strings.Contains(w, want) {
			t.Errorf("persistent warnings lack %q:\n%s", want, w)
		}
	}
	p = prev(RootfsClean)
	if d, _ := has(p); !d || !strings.Contains(p.Destinations[len(p.Destinations)-1].Note, "stays on TC002DATA") {
		t.Fatalf("clean destinations = %+v", p.Destinations)
	}
}
