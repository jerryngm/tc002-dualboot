package releaseimg

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "squashfs", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sum(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

func releaseWant() []File {
	return []File{
		{Path: "bin/awtrix-tc002d", Size: 13, SHA256: sum("daemon-binary"), Mode: 0o755},
		{Path: "share/app.cfg", Size: 6, SHA256: sum("config"), Mode: 0o644},
	}
}

func TestConvertHostModeKeepsManifest(t *testing.T) {
	var buf bytes.Buffer
	files, _, err := Convert(fixture(t, "release.sqsh"), releaseWant(), &buf, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if want := []string{"bin/awtrix-tc002d", "manifest.json", "share/app.cfg"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("files = %v, want %v", paths, want)
	}
	var m File
	for _, f := range files {
		if f.Path == "manifest.json" {
			m = f
		}
	}
	if m.Size != 3 || m.SHA256 != sum("{}\n") || m.Mode != 0o644 {
		t.Fatalf("manifest entry = %+v", m)
	}
	var names []string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if want := []string{"bin/", "share/", "bin/awtrix-tc002d", "manifest.json", "share/app.cfg"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("archive = %v, want %v", names, want)
	}
}

func TestConvertDerivedEqualsHostMode(t *testing.T) {
	img := fixture(t, "release.sqsh")
	var host, dev bytes.Buffer
	hf, _, err := Convert(img, releaseWant(), &host, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	df, _, err := Convert(img, nil, &dev, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hf, df) || !bytes.Equal(host.Bytes(), dev.Bytes()) {
		t.Fatalf("derived output differs:\nhost %v\ndev  %v", hf, df)
	}
}

func TestConvertParsesManifest(t *testing.T) {
	_, man, err := Convert(fixture(t, "awup.sqsh"), nil, io.Discard, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if man != (Manifest{Release: "9.9.9-test", Counter: 42}) {
		t.Fatalf("manifest = %+v", man)
	}
}

func TestConvertRefusals(t *testing.T) {
	wrongHash := releaseWant()
	wrongHash[1].SHA256 = sum("other")
	wrongMode := releaseWant()
	wrongMode[0].Mode = 0o644
	cases := []struct {
		name string
		img  string
		want []File
		max  int64
		is   error
	}{
		{"unlisted file", "release.sqsh", releaseWant()[:1], 1 << 20, ErrMismatch},
		{"missing file", "tree.sqsh", releaseWant(), 1 << 20, ErrMismatch},
		{"digest", "release.sqsh", wrongHash, 1 << 20, ErrMismatch},
		{"mode", "release.sqsh", wrongMode, 1 << 20, ErrMismatch},
		{"no manifest", "tree.sqsh", nil, 1 << 20, ErrMismatch},
		{"symlink", "symlink.sqsh", nil, 1 << 20, nil},
		{"bound", "release.sqsh", nil, 10, ErrBound},
	}
	for _, c := range cases {
		_, _, err := Convert(fixture(t, c.img), c.want, io.Discard, c.max)
		if err == nil || (c.is != nil && !errors.Is(err, c.is)) {
			t.Errorf("%s: error = %v, want %v", c.name, err, c.is)
		}
	}
}
