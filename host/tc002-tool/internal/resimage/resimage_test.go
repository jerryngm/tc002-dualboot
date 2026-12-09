package resimage_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/resimage"
	"tc002-tool/internal/resimage/resimagetest"
	"tc002-tool/internal/squashfs"
)

func inputs(t *testing.T) (stock, runtime []byte) {
	t.Helper()
	stock, err := resimagetest.Stock(nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err = resimagetest.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	return stock, runtime
}

func TestBuildFollowsTheReferenceSteps(t *testing.T) {
	stock, runtime := inputs(t)
	img, rep, err := resimage.Build(stock, runtime)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(img) != resimage.ImageSize || rep.SquashfsSize > resimage.ImageSize || rep.SquashfsSize%4096 != 0 {
		t.Fatalf("image %d bytes, squashfs %d", len(img), rep.SquashfsSize)
	}
	if strings.Trim(string(img[rep.SquashfsSize:]), "\xff") != "" {
		t.Fatal("padding is not erased flash (0xFF)")
	}
	sum := sha256.Sum256(img)
	if rep.SHA256 != hex.EncodeToString(sum[:]) || rep.SHA256 != installer.ResDigest(img) {
		t.Fatalf("report digest %s", rep.SHA256)
	}
	if rep.RuntimeDir != resimagetest.RuntimeTop || rep.Applets != 4 {
		t.Fatalf("report %+v", rep)
	}
	if kind, err := installer.CheckResImage(img); err != nil || kind != installer.ResAtomicstack {
		t.Fatalf("CheckResImage = %s, %v", kind, err)
	}

	fsys, err := squashfs.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	src := map[string][]byte{}
	for _, e := range resimagetest.RuntimeEntries() {
		src[e.Name] = e.Data
	}
	r := resimagetest.RuntimeTop + "/runtime/"
	want := map[string]struct {
		mode   fs.FileMode
		data   []byte
		target string
	}{
		".":                         {mode: fs.ModeDir | 0o755},
		"bin":                       {mode: fs.ModeDir | 0o755},
		"etc":                       {mode: fs.ModeDir | 0o755},
		"lib":                       {mode: fs.ModeDir | 0o755},
		"ui":                        {mode: fs.ModeDir | 0o770}, // untouched
		"ui/icon.png":               {mode: 0o660, data: []byte("\x89PNG icon")},
		"bin/hciconfig":             {mode: 0o770, data: bytes.Repeat([]byte("hci"), 5000)},
		"lib/libzkgui.so":           {mode: 0o770, data: bytes.Repeat([]byte("zkgui"), 40000)},
		"lib/libtc002-bootstrap.so": {mode: 0o755, data: src[r+"zig-out/lib/libtc002-bootstrap.so"]},
		"bin/tc002-netup.sh":        {mode: 0o755, data: src[r+"boot/tc002-netup.sh"]},
		"bin/tc002-udhcpc.script":   {mode: 0o755, data: src[r+"boot/tc002-udhcpc.script"]},
		"etc/EasyUI.cfg": {mode: 0o660, data: []byte(strings.Replace(resimagetest.StockConfig,
			"/res/lib/libzkgui.so", "/res/lib/libtc002-bootstrap.so", 2))},
	}
	for _, b := range []string{"tc002-supervisor", "tc002d", "tc002-netd", "tc002-ntfy", "tc002-audiod", "tc002-berryd", "busybox"} {
		want["bin/"+b] = struct {
			mode   fs.FileMode
			data   []byte
			target string
		}{mode: 0o755, data: src[r+"zig-out/bin/"+b]}
	}
	for _, ap := range []string{"ash", "cat", "ls", "sh"} {
		want["bin/"+ap] = struct {
			mode   fs.FileMode
			data   []byte
			target string
		}{mode: fs.ModeSymlink | 0o777, target: "busybox"}
	}
	seen := 0
	err = fsys.WalkAll(func(e squashfs.Entry) error {
		w, ok := want[e.Path]
		if !ok {
			t.Errorf("unexpected entry %s", e.Path)
			return nil
		}
		seen++
		if e.Mode != w.mode || e.Target != w.target || e.UID != resimage.Owner || e.GID != resimage.Owner {
			t.Errorf("%s: mode %v target %q owner %d:%d", e.Path, e.Mode, e.Target, e.UID, e.GID)
		}
		if e.Mode.IsRegular() {
			got, err := fsys.ReadFile(e.Path)
			if err != nil || !bytes.Equal(got, w.data) {
				t.Errorf("%s: content differs (%v)", e.Path, err)
			}
		}
		return nil
	})
	if err != nil || seen != len(want) {
		t.Fatalf("walked %d of %d entries: %v", seen, len(want), err)
	}

	again, _, err := resimage.Build(stock, runtime)
	if err != nil || !bytes.Equal(again, img) {
		t.Fatalf("Build is not deterministic (%v)", err)
	}
}

func withEntries(t *testing.T, edit func([]resimagetest.Entry) []resimagetest.Entry) []byte {
	t.Helper()
	tgz, err := resimagetest.Tarball(edit(resimagetest.RuntimeEntries()))
	if err != nil {
		t.Fatal(err)
	}
	return tgz
}

func replaceData(name string, data []byte) func([]resimagetest.Entry) []resimagetest.Entry {
	return func(es []resimagetest.Entry) []resimagetest.Entry {
		for i := range es {
			if strings.HasSuffix(es[i].Name, name) {
				es[i].Data = data
			}
		}
		return es
	}
}

func TestBuildRejectsBadRuntime(t *testing.T) {
	stock, _ := inputs(t)
	r := resimagetest.RuntimeTop + "/runtime/"
	cases := map[string][]byte{
		"not gzip": []byte("plain"),
		"traversal": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			return append(es, resimagetest.Entry{Name: "../evil", Data: []byte("x")})
		}),
		"absolute": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			return append(es, resimagetest.Entry{Name: "/etc/passwd", Data: []byte("x")})
		}),
		"symlink": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			return append(es, resimagetest.Entry{Name: r + "zig-out/bin/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
		}),
		"duplicate": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			return append(es, resimagetest.Entry{Name: r + "zig-out/bin/busybox", Data: []byte("other")})
		}),
		"two runtimes": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			return append(es, resimagetest.Entry{Name: "other/runtime/"})
		}),
		"missing binary": withEntries(t, func(es []resimagetest.Entry) []resimagetest.Entry {
			out := es[:0]
			for _, e := range es {
				if !strings.HasSuffix(e.Name, "/tc002-ntfy") {
					out = append(out, e)
				}
			}
			return out
		}),
		"not built for /res/bin":  withEntries(t, replaceData("/zig-out/bin/tc002-supervisor", []byte("ELF /data/bin"))),
		"odd applet":              withEntries(t, replaceData("/busybox.applets", []byte("ls\n../sh\n"))),
		"dot applet":              withEntries(t, replaceData("/busybox.applets", []byte("..\n"))),
		"unterminated applets":    withEntries(t, replaceData("/busybox.applets", []byte("ls\nsh"))),
		"control char in applet":  withEntries(t, replaceData("/busybox.applets", []byte("ls\r\n"))),
		"applet over a directory": withEntries(t, replaceData("/busybox.applets", []byte("ls\nsub\n"))),
	}
	stockWithSubdir, err := resimagetest.Stock(func(tr *squashfs.Tree) error { return tr.Mkdir("bin/sub", 0o770, 0) })
	if err != nil {
		t.Fatal(err)
	}
	for name, tgz := range cases {
		t.Run(name, func(t *testing.T) {
			s := stock
			if name == "applet over a directory" {
				s = stockWithSubdir
			}
			if _, _, err := resimage.Build(s, tgz); !errors.Is(err, resimage.ErrInput) {
				t.Fatalf("got %v, want ErrInput", err)
			}
		})
	}
}

func TestBuildRejectsBadStock(t *testing.T) {
	_, runtime := inputs(t)
	mk := func(mutate func(*squashfs.Tree) error) []byte {
		img, err := resimagetest.Stock(mutate)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	good := mk(nil)
	atomic, _, err := resimage.Build(good, runtime)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"short":         good[:len(good)-1],
		"not squashfs":  bytes.Repeat([]byte{0xFF}, resimage.ImageSize),
		"no stock UI":   stockWithout(t, "lib"),
		"cfg elsewhere": mk(func(tr *squashfs.Tree) error { return tr.WriteFile("etc/EasyUI.cfg", []byte("x"), 0o644, 0) }),
		"already built": atomic,
	}
	for name, img := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := resimage.Build(img, runtime); !errors.Is(err, resimage.ErrInput) {
				t.Fatalf("got %v, want ErrInput", err)
			}
		})
	}
	// cp into a missing bin/ fails in the reference script too.
	if _, _, err := resimage.Build(stockWithout(t, "bin"), runtime); !errors.Is(err, resimage.ErrInput) {
		t.Fatalf("stock without bin/: got %v, want ErrInput", err)
	}
}

// stockWithout builds a stock-like image lacking the top-level directory dir.
func stockWithout(t *testing.T, dir string) []byte {
	t.Helper()
	tr := squashfs.NewTree(0o770, 0)
	add := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"bin", "etc", "lib"} {
		if d != dir {
			add(tr.Mkdir(d, 0o770, 0))
		}
	}
	add(tr.WriteFile("etc/EasyUI.cfg", []byte(resimagetest.StockConfig), 0o660, 0))
	if dir != "lib" {
		add(tr.WriteFile("lib/libzkgui.so", []byte("zkgui"), 0o770, 0))
	}
	img, err := tr.Write(squashfs.WriteOptions{UID: 1000, GID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return append(img, bytes.Repeat([]byte{0xFF}, resimage.ImageSize-len(img))...)
}

// TestBuildRealInputs builds from a real stock backup and the pinned runtime
// when both are provided; neither is ever committed.
//
//	TC002_STOCK_RES=/path/mtd3-res.bin TC002_RUNTIME_TGZ=/path/tc002-runtime-v0.3.8.tar.gz go test ./internal/resimage/
func TestBuildRealInputs(t *testing.T) {
	stockPath, rtPath := os.Getenv("TC002_STOCK_RES"), os.Getenv("TC002_RUNTIME_TGZ")
	if stockPath == "" || rtPath == "" {
		t.Skip("TC002_STOCK_RES and TC002_RUNTIME_TGZ not set")
	}
	stock, err := os.ReadFile(stockPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := os.ReadFile(rtPath)
	if err != nil {
		t.Fatal(err)
	}
	img, rep, err := resimage.Build(stock, runtime)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if kind, err := installer.CheckResImage(img); err != nil || kind != installer.ResAtomicstack {
		t.Fatalf("CheckResImage = %s, %v", kind, err)
	}
	t.Logf("squashfs %d bytes (%d%% of res), %d applets, sha256 %s", rep.SquashfsSize, 100*rep.SquashfsSize/resimage.ImageSize, rep.Applets, rep.SHA256)
}
