package installer

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

var atomicURL = packages.PinnedArtifact(packages.AtomicstackPinned).URL

const atomicTop = "tc002-runtime-v0.3.8"

// tarEntry is one member of a synthetic release tarball.
type tarEntry struct {
	name     string
	typeflag byte
	data     []byte
	link     string
}

// atomicFixtureFiles is a small synthetic release: the nine runtime files,
// an extra file that is not staged, and docs.
func atomicFixtureFiles() map[string][]byte {
	files := map[string][]byte{
		"README-FIRST.md":                     []byte("read me"),
		"runtime/zig-out/bin/busybox.applets": []byte("ls\n"),
		"runtime/tools/tc002-run.sh":          []byte("#!/bin/sh\n"),
	}
	for name, src := range atomicstackRuntimeFiles {
		files[src] = []byte("binary " + name)
	}
	return files
}

// atomicTarball builds a gzip tarball under atomicTop with a MANIFEST.sha256
// covering files. manifestOverride, when set, replaces the manifest body;
// extra entries are appended verbatim.
func atomicTarball(t *testing.T, files map[string][]byte, manifestOverride []byte, extra ...tarEntry) []byte {
	t.Helper()
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	manifest := manifestOverride
	if manifest == nil {
		var b strings.Builder
		for _, p := range paths {
			fmt.Fprintf(&b, "%s  %s\n", shaHex(files[p]), p)
		}
		manifest = []byte(b.String())
	}
	entries := []tarEntry{{name: atomicTop + "/", typeflag: tar.TypeDir},
		{name: atomicTop + "/MANIFEST.sha256", typeflag: tar.TypeReg, data: manifest}}
	dirs := map[string]bool{}
	for _, p := range paths {
		for d := filepath.ToSlash(filepath.Dir(p)); d != "."; d = filepath.ToSlash(filepath.Dir(d)) {
			dirs[d] = true
		}
	}
	dl := make([]string, 0, len(dirs))
	for d := range dirs {
		dl = append(dl, d)
	}
	sort.Strings(dl)
	for _, d := range dl {
		entries = append(entries, tarEntry{name: atomicTop + "/" + d + "/", typeflag: tar.TypeDir})
	}
	for _, p := range paths {
		entries = append(entries, tarEntry{name: atomicTop + "/" + p, typeflag: tar.TypeReg, data: files[p]})
	}
	entries = append(entries, extra...)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: 0o755, Size: int64(len(e.data)), Linkname: e.link,
			ModTime: time.Unix(1733300000, 0), Uname: "matt", Gname: "staff"}
		if e.typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return gz(t, buf.Bytes())
}

// useAtomic makes tgz the reviewed Atomicstack release for this test and
// returns its identity.
func (f *fixture) useAtomic(t *testing.T, tgz []byte) packages.Artifact {
	t.Helper()
	old := atomicstackPinned
	t.Cleanup(func() { atomicstackPinned = old })
	pin := packages.AtomicstackPinned
	pin.Size, pin.SHA256 = int64(len(tgz)), shaHex(tgz)
	atomicstackPinned = pin
	art := packages.PinnedArtifact(pin)
	f.atomic, f.atomicA = tgz, art
	if f.doer != nil {
		f.doer.bodies[atomicURL] = tgz
	}
	return art
}

type archiveEntry struct {
	typeflag byte
	name     string
	mode     int64
	data     []byte
}

func readArchive(t *testing.T, raw []byte) []archiveEntry {
	t.Helper()
	var out []archiveEntry
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Format != tar.FormatUSTAR || h.Uid != 0 || h.Gid != 0 || !h.ModTime.Equal(time.Unix(0, 0)) || len(h.PAXRecords) != 0 {
			t.Fatalf("%s: format %v uid %d gid %d mtime %v", h.Name, h.Format, h.Uid, h.Gid, h.ModTime)
		}
		body, _ := io.ReadAll(tr)
		out = append(out, archiveEntry{h.Typeflag, h.Name, h.Mode, body})
	}
}

func TestBuildAtomicstackArchive(t *testing.T) {
	files := atomicFixtureFiles()
	// Like the real release (packed on macOS): AppleDouble companions, one of
	// them beside the top directory.
	apple := func(name string) tarEntry {
		return tarEntry{name: name, typeflag: tar.TypeReg, data: []byte("\x00\x05\x16\x07")}
	}
	tgz := atomicTarball(t, files, nil, apple("._"+atomicTop), apple(atomicTop+"/._MANIFEST.sha256"),
		apple(atomicTop+"/runtime/zig-out/bin/._tc002d"))
	art := packages.PinnedArtifact(packages.AtomicstackPinned)
	archive, list, err := buildAtomicstackArchive(art, tgz)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(atomicstackRuntimeFiles))
	for n := range atomicstackRuntimeFiles {
		names = append(names, n)
	}
	sort.Strings(names)
	entries := readArchive(t, archive)
	if len(entries) != 1+len(names) || entries[0].typeflag != tar.TypeDir || entries[0].name != "bin/" || entries[0].mode != 0o755 {
		t.Fatalf("entries %+v", entries)
	}
	var wantList strings.Builder
	for i, n := range names {
		e := entries[i+1]
		data := files[atomicstackRuntimeFiles[n]]
		if e.typeflag != tar.TypeReg || e.name != "bin/"+n || e.mode != 0o755 || !bytes.Equal(e.data, data) {
			t.Fatalf("entry %d: %+v", i+1, e)
		}
		fmt.Fprintf(&wantList, "%s %d 755 bin/%s\n", shaHex(data), len(data), n)
	}
	if string(list) != wantList.String() {
		t.Fatalf("list:\n%s\nwant:\n%s", list, wantList.String())
	}
	// Deterministic: the same input gives the same bytes.
	again, _, err := buildAtomicstackArchive(art, tgz)
	if err != nil || !bytes.Equal(again, archive) {
		t.Fatal("archive is not deterministic")
	}
}

func TestBuildAtomicstackArchiveRejects(t *testing.T) {
	art := packages.PinnedArtifact(packages.AtomicstackPinned)
	good := atomicFixtureFiles()
	without := func(p string) map[string][]byte {
		m := atomicFixtureFiles()
		delete(m, p)
		return m
	}
	tampered := atomicFixtureFiles()
	tampered["runtime/zig-out/bin/tc002d"] = []byte("tampered")
	// A manifest built from the good files, then a tampered body in the tarball.
	var goodManifest strings.Builder
	for p, d := range good {
		fmt.Fprintf(&goodManifest, "%s  %s\n", shaHex(d), p)
	}
	var unlisted strings.Builder
	for p, d := range good {
		if p != "runtime/zig-out/bin/tc002-supervisor" {
			fmt.Fprintf(&unlisted, "%s  %s\n", shaHex(d), p)
		}
	}
	reg := func(name string) tarEntry { return tarEntry{name: name, typeflag: tar.TypeReg, data: []byte("x")} }
	cases := map[string]struct {
		tgz  []byte
		want error
	}{
		"manifest mismatch":     {atomicTarball(t, tampered, []byte(goodManifest.String())), packages.ErrManifestMismatch},
		"missing file":          {atomicTarball(t, without("runtime/boot/tc002-netup.sh"), []byte(goodManifest.String())), packages.ErrManifestMismatch},
		"not in manifest":       {atomicTarball(t, good, []byte(unlisted.String())), packages.ErrManifestMismatch},
		"malformed manifest":    {atomicTarball(t, good, []byte("nonsense\n")), packages.ErrManifestMismatch},
		"no manifest":           {gz(t, mustTar(t, tarEntry{name: atomicTop + "/", typeflag: tar.TypeDir})), packages.ErrManifestMismatch},
		"appledouble symlink":   {atomicTarball(t, good, nil, tarEntry{name: atomicTop + "/._x", typeflag: tar.TypeSymlink, link: "/etc"}), packages.ErrSpecialFile},
		"appledouble escape":    {atomicTarball(t, good, nil, reg("../._x")), packages.ErrPathEscape},
		"symlink":               {atomicTarball(t, good, nil, tarEntry{name: atomicTop + "/runtime/link", typeflag: tar.TypeSymlink, link: "/etc/passwd"}), packages.ErrSpecialFile},
		"hard link":             {atomicTarball(t, good, nil, tarEntry{name: atomicTop + "/runtime/hl", typeflag: tar.TypeLink, link: atomicTop + "/README-FIRST.md"}), packages.ErrSpecialFile},
		"device":                {atomicTarball(t, good, nil, tarEntry{name: atomicTop + "/dev", typeflag: tar.TypeChar}), packages.ErrSpecialFile},
		"dot-dot":               {atomicTarball(t, good, nil, reg(atomicTop+"/../evil")), packages.ErrPathEscape},
		"absolute":              {atomicTarball(t, good, nil, reg("/"+atomicTop+"/evil")), packages.ErrPathEscape},
		"outside top dir":       {atomicTarball(t, good, nil, reg("other/evil")), packages.ErrPathEscape},
		"duplicate entry":       {atomicTarball(t, good, nil, reg(atomicTop+"/runtime/zig-out/bin/tc002d")), packages.ErrManifestMismatch},
		"not gzip":              {[]byte("plain"), packages.ErrUnsupportedFormat},
		"duplicate in manifest": {atomicTarball(t, good, []byte(goodManifest.String()+fmt.Sprintf("%s  runtime/zig-out/bin/tc002d\n", shaHex(good["runtime/zig-out/bin/tc002d"])))), packages.ErrManifestMismatch},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := buildAtomicstackArchive(art, c.tgz)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func mustTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: 0o755, Size: int64(len(e.data))}); err != nil {
			t.Fatal(err)
		}
		tw.Write(e.data)
	}
	tw.Close()
	return buf.Bytes()
}

func TestStageAtomicstackOnly(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBApps: atomicOnly, InternalApp: InternalAppStock, Toolbox: ToolboxNeither,
		AtomicstackTimezone: "Australia/Sydney"}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys, kv := readRequest(t, root)
	want := "schema id apps default_app atomicstack_tag atomicstack_archive atomicstack_archive_sha256 atomicstack_archive_size atomicstack_files atomicstack_timezone atomicstack_ntp toolbox"
	if strings.Join(keys, " ") != want {
		t.Fatalf("keys = %v", keys)
	}
	if kv["schema"] != "tc002-provision/6" || kv["apps"] != "atomicstack" || kv["default_app"] != "atomicstack" ||
		kv["atomicstack_tag"] != "v0.3.8" || kv["atomicstack_timezone"] != "Australia/Sydney" ||
		kv["atomicstack_ntp"] != DefaultAtomicstackNTP || kv["toolbox"] != "keep" {
		t.Fatalf("request = %v", kv)
	}
	prov := filepath.Join(root, "tc002boot", "provision")
	archive, err := os.ReadFile(filepath.Join(prov, filepath.FromSlash(kv["atomicstack_archive"])))
	if err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(filepath.Join(prov, filepath.FromSlash(kv["atomicstack_files"])))
	if err != nil {
		t.Fatal(err)
	}
	if kv["atomicstack_archive"] != "pkg/"+shaHex(archive)+".tar" || kv["atomicstack_archive_sha256"] != shaHex(archive) ||
		kv["atomicstack_archive_size"] != fmt.Sprint(len(archive)) || kv["atomicstack_files"] != "pkg/"+shaHex(list)+".files" {
		t.Fatalf("archive fields = %v", kv)
	}
	for _, k := range []string{"atomicstack_archive", "atomicstack_files"} {
		if !pkgValue.MatchString(kv[k]) {
			t.Errorf("%s=%q violates the pkg path rule", k, kv[k])
		}
	}
	if n := len(strings.Split(strings.TrimSpace(string(list)), "\n")); n != 9 {
		t.Fatalf("list has %d lines", n)
	}
	for _, c := range f.doer.calls {
		if c == awtrixURL || c == nshboxURL {
			t.Fatalf("downloaded %s for Atomicstack only", c)
		}
	}
}

func TestStageBothApps(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBApps: bothApps, USBDefault: USBDefaultAtomic, InternalApp: InternalAppStock, Toolbox: ToolboxNeither,
		AtomicstackNTP: "192.0.2.1"}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys, kv := readRequest(t, root)
	want := "schema id apps default_app " +
		"awtrix_tag awtrix_archive awtrix_archive_sha256 awtrix_archive_size awtrix_files " +
		"atomicstack_tag atomicstack_archive atomicstack_archive_sha256 atomicstack_archive_size atomicstack_files atomicstack_ntp toolbox"
	if strings.Join(keys, " ") != want {
		t.Fatalf("keys = %v", keys)
	}
	if kv["apps"] != "awtrix,atomicstack" || kv["default_app"] != "atomicstack" || kv["atomicstack_ntp"] != "192.0.2.1" ||
		kv["awtrix_files"] == kv["atomicstack_files"] || kv["awtrix_archive"] == kv["atomicstack_archive"] {
		t.Fatalf("request = %v", kv)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "tc002boot", "provision", "pkg"))
	if len(entries) != 4 {
		t.Fatalf("pkg has %d entries", len(entries))
	}
}

func TestStageDefaultOnly(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	sel := Selection{USBApps: []USBAppChoice{}, USBDefault: USBDefaultStock, InternalApp: InternalAppStock, Toolbox: ToolboxNeither}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys, kv := readRequest(t, root)
	if strings.Join(keys, " ") != "schema id apps default_app toolbox" || kv["apps"] != "" || kv["default_app"] != "stock" || kv["toolbox"] != "keep" {
		t.Fatalf("request keys %v = %v", keys, kv)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used: %v", f.doer.calls)
	}
}

func TestStageAtomicstackRejectsBadReleaseWithoutWriting(t *testing.T) {
	f := newFixture(t)
	files := atomicFixtureFiles()
	files["runtime/zig-out/bin/tc002-supervisor"] = []byte("tampered")
	var manifest strings.Builder
	for p, d := range atomicFixtureFiles() {
		fmt.Fprintf(&manifest, "%s  %s\n", shaHex(d), p)
	}
	f.useAtomic(t, atomicTarball(t, files, []byte(manifest.String())))
	root := supportedMedia(t)
	before := snapshot(t, root)
	sel := Selection{USBApps: bothApps, InternalApp: InternalAppStock, Toolbox: ToolboxUSB}
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, packages.ErrManifestMismatch) {
		t.Fatalf("err = %v", err)
	}
	if after := snapshot(t, root); after != before {
		t.Fatalf("volume changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestStageAtomicstackRefusesUnreviewedPackage(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	s := f.stager(root, Selection{USBApps: atomicOnly, InternalApp: InternalAppStock, Toolbox: ToolboxNeither})
	s.Preview.Packages[0].SHA256 = strings.Repeat("b", 64)
	if err := s.Stage(context.Background()); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("err = %v", err)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used: %v", f.doer.calls)
	}
}

func TestHostTimezone(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	link := func(target string, err error) func(string) (string, error) {
		return func(string) (string, error) { return target, err }
	}
	noLink := link("", errors.New("no link"))
	cases := []struct {
		goos, tz, target string
		linkErr          error
		want             string
	}{
		{"darwin", "", "/var/db/timezone/zoneinfo/Australia/Sydney", nil, "Australia/Sydney"},
		{"linux", "", "../usr/share/zoneinfo/Europe/Berlin", nil, "Europe/Berlin"},
		{"linux", "", "/usr/share/zoneinfo/posix/Europe/Berlin", nil, "Europe/Berlin"},
		{"linux", ":America/New_York", "", errors.New("x"), "America/New_York"},
		{"linux", "AEST-10AEDT,M10.1.0,M4.1.0/3", "", errors.New("x"), "AEST-10AEDT,M10.1.0,M4.1.0/3"},
		{"linux", "", "/etc/static/localtime", nil, ""},
		{"linux", "bad zone!", "", errors.New("x"), ""},
		{"windows", "Europe/Berlin", "", nil, ""},
	}
	for _, c := range cases {
		l := noLink
		if c.target != "" || c.linkErr == nil {
			l = link(c.target, c.linkErr)
		}
		if got := hostTimezone(c.goos, env(c.tz), l); got != c.want {
			t.Errorf("%s tz=%q link=%q: got %q, want %q", c.goos, c.tz, c.target, got, c.want)
		}
	}
}
