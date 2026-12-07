package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixturePath(name string) string {
	return filepath.Join("..", "..", "internal", "squashfs", "testdata", name)
}

func runIn(t *testing.T, img string, extra ...string) (int, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	out, files := filepath.Join(dir, "o.tar"), filepath.Join(dir, "o.files")
	var stderr bytes.Buffer
	code := run(append([]string{img, out, files}, extra...), &stderr)
	return code, stderr.String(), out, files
}

func TestUnpackWritesArchiveAndList(t *testing.T) {
	code, stderr, out, files := runIn(t, fixturePath("awup.sqsh"), "--release", "9.9.9-test", "--counter", "42")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	list, err := os.ReadFile(files)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(list), "\n"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], " 13 0755 bin/awtrix-tc002d") || !strings.HasSuffix(lines[1], " 0644 manifest.json") {
		t.Fatalf("list = %q", list)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		t.Fatalf("archive: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(out))
	if len(entries) != 2 {
		t.Fatalf("stray files left in the output directory: %v", entries)
	}
}

func TestUnpackInvalidImagesExit3(t *testing.T) {
	cases := []struct {
		name, img string
		args      []string
	}{
		{"release mismatch", "awup.sqsh", []string{"--release", "other", "--counter", "42"}},
		{"counter mismatch", "awup.sqsh", []string{"--release", "9.9.9-test", "--counter", "41"}},
		{"empty manifest", "release.sqsh", []string{"--release", "9.9.9-test", "--counter", "42"}},
		{"no manifest", "tree.sqsh", []string{"--release", "x", "--counter", "1"}},
		{"symlink", "symlink.sqsh", []string{"--release", "x", "--counter", "1"}},
	}
	for _, c := range cases {
		code, stderr, out, files := runIn(t, fixturePath(c.img), c.args...)
		if code != 3 {
			t.Errorf("%s: exit %d (%s), want 3", c.name, code, stderr)
		}
		for _, p := range []string{out, files} {
			if _, err := os.Stat(p); err == nil {
				t.Errorf("%s: %s written", c.name, p)
			}
		}
	}
}

func TestUnpackNotAnImageExit3(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "x.img")
	if err := os.WriteFile(bad, []byte("not squashfs at all, padding padding padding padding padding padding padding"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _, _ := runIn(t, bad, "--release", "x", "--counter", "1"); code != 3 {
		t.Fatalf("exit %d, want 3", code)
	}
}

func TestUnpackArgumentAndIOErrorsExit1(t *testing.T) {
	if code, _, _, _ := runIn(t, fixturePath("awup.sqsh")); code != 1 {
		t.Errorf("missing options: exit %d, want 1", code)
	}
	if code, _, _, _ := runIn(t, fixturePath("awup.sqsh"), "--release", "x", "--counter", "-1"); code != 1 {
		t.Errorf("bad counter: exit %d, want 1", code)
	}
	if code, _, _, _ := runIn(t, filepath.Join(t.TempDir(), "missing"), "--release", "x", "--counter", "1"); code != 1 {
		t.Errorf("missing image: exit %d, want 1", code)
	}
}
