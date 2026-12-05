package squashfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func load(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTreeFixture(t *testing.T) {
	img, err := Open(load(t, "tree.sqsh"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]fs.FileMode{}
	sizes := map[string]int64{}
	if err := img.Walk(func(p string, m fs.FileMode, size int64) error {
		got[p], sizes[p] = m, size
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]fs.FileMode{
		"a": fs.ModeDir | 0o755, "a/b": fs.ModeDir | 0o755, "a/b/big.txt": 0o644,
		"a/small.txt": 0o644, "bin": fs.ModeDir | 0o755, "bin/run": 0o755, "empty": 0o644,
	} {
		if m, ok := got[p]; !ok || m != want {
			t.Errorf("%s: mode %v present=%v, want %v", p, m, ok, want)
		}
	}
	var big bytes.Buffer
	for i := 1; i <= 60000; i++ {
		fmt.Fprintf(&big, "%d\n", i)
	}
	if big.Len() <= 131072 {
		t.Fatal("fixture file must span several blocks")
	}
	for p, want := range map[string]string{
		"a/b/big.txt": big.String(), "a/small.txt": "hello fragment\n",
		"bin/run": "#!/bin/sh\necho hi\n", "empty": "",
	} {
		data, err := img.ReadFile(p)
		if err != nil || string(data) != want {
			t.Errorf("%s: err=%v len=%d want %d", p, err, len(data), len(want))
		}
		if sizes[p] != int64(len(want)) {
			t.Errorf("%s: walk size %d", p, sizes[p])
		}
	}
	for _, p := range []string{"missing", "a", "a/small.txt/x", "../a", "", "a//b"} {
		if _, err := img.ReadFile(p); !errors.Is(err, ErrNotFound) {
			t.Errorf("ReadFile(%q) = %v, want ErrNotFound", p, err)
		}
	}
}

func TestRejectsSymlink(t *testing.T) {
	img, err := Open(load(t, "symlink.sqsh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := img.Walk(func(string, fs.FileMode, int64) error { return nil }); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Walk = %v, want ErrUnsupported", err)
	}
}

func TestRejectsOtherCompressionAndVersion(t *testing.T) {
	for _, c := range []struct {
		name string
		off  int
		val  byte
		want error
	}{
		{"gzip", 20, 1, ErrUnsupported},
		{"version 3", 28, 3, ErrUnsupported},
		{"bad magic", 0, 0, ErrCorrupt},
		{"block size not power of two", 12, 0x01, ErrCorrupt},
	} {
		b := load(t, "tree.sqsh")
		b[c.off] = c.val
		if _, err := Open(b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

// Truncated and bit-flipped images must return errors, never panic.
func TestCorruptInputNeverPanics(t *testing.T) {
	orig := load(t, "tree.sqsh")
	exercise := func(b []byte) {
		img, err := Open(b)
		if err != nil {
			return
		}
		_ = img.Walk(func(p string, m fs.FileMode, _ int64) error {
			if !m.IsDir() {
				_, _ = img.ReadFile(p)
			}
			return nil
		})
	}
	for n := 0; n < len(orig); n += 97 {
		exercise(orig[:n])
	}
	for i := 0; i < len(orig); i += 31 {
		b := append([]byte(nil), orig...)
		b[i] ^= 0xff
		exercise(b)
	}
	if _, err := Open(orig[:len(orig)/2]); err == nil {
		t.Error("truncated image opened")
	}
}

// TC002_LIVE=1 TC002_AWTRIX_IMG=<release.img> checks the real AWTRIX image
// against the bundle/manifest.json beside it.
func TestLiveAwtrixImage(t *testing.T) {
	path := os.Getenv("TC002_AWTRIX_IMG")
	if os.Getenv("TC002_LIVE") != "1" || path == "" {
		t.Skip("set TC002_LIVE=1 and TC002_AWTRIX_IMG to run")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mraw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Files []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.Unmarshal(mraw, &m); err != nil {
		t.Fatal(err)
	}
	img, err := Open(raw)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]int64{}
	if err := img.Walk(func(p string, mode fs.FileMode, size int64) error {
		if !mode.IsDir() {
			files[p] = size
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := files["manifest.json"]; !ok || len(files) != len(m.Files)+1 {
		t.Fatalf("image has %d files, manifest lists %d (+ manifest.json)", len(files), len(m.Files))
	}
	for _, f := range m.Files {
		data, err := img.ReadFile(f.Path)
		if err != nil {
			t.Fatalf("%s: %v", f.Path, err)
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
			t.Errorf("%s: size/digest differs from manifest", f.Path)
		}
	}
	t.Logf("%d manifest files plus manifest.json verified", len(m.Files))
}
