package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sampleProcMTD = `dev:    size   erasesize  name
mtd0: 00050000 00010000 "BOOT0"
mtd1: 00200000 00010000 "KERNEL"
mtd2: 00500000 00010000 "rootfs"
mtd3: 007e0000 00010000 "res"
mtd4: 00060000 00010000 "config"
mtd5: 00040000 00010000 "MISC"
mtd6: 00030000 00010000 "data"
`

func TestParseProcMTDAndSelectRequired(t *testing.T) {
	parts, err := ParseProcMTD(sampleProcMTD)
	if err != nil {
		t.Fatalf("ParseProcMTD: %v", err)
	}
	if len(parts) != 7 {
		t.Fatalf("got %d partitions, want 7", len(parts))
	}
	if parts[0].Dev != "mtd0" || parts[0].Size != 0x50000 || parts[0].EraseSize != 0x10000 || parts[0].Name != "BOOT0" {
		t.Fatalf("unexpected mtd0: %+v", parts[0])
	}
	if parts[0].Filename() != "mtd0-BOOT0.bin" {
		t.Fatalf("filename = %q, want mtd0-BOOT0.bin", parts[0].Filename())
	}

	req, err := SelectRequiredPartitions(parts)
	if err != nil {
		t.Fatalf("SelectRequiredPartitions: %v", err)
	}
	if len(req) != 6 || req[0].Index != 0 || req[5].Index != 5 {
		t.Fatalf("unexpected required partitions: %+v", req)
	}
}

func TestSelectRequiredPartitionsMissingFails(t *testing.T) {
	parts, err := ParseProcMTD(`dev:    size   erasesize  name
mtd0: 00050000 00010000 "BOOT0"
`)
	if err != nil {
		t.Fatalf("ParseProcMTD: %v", err)
	}
	if _, err := SelectRequiredPartitions(parts); err == nil {
		t.Fatalf("expected error when mtd1..mtd5 are missing")
	}
}

func TestBaseDirForOS(t *testing.T) {
	fakeHome := func() (string, error) { return "/home/tester", nil }

	winDir, err := baseDirForOS("windows", func(k string) string {
		if k == "APPDATA" {
			return `C:\Users\tester\AppData\Roaming`
		}
		return ""
	}, fakeHome)
	if err != nil || !strings.Contains(winDir, "tc002-tool") || !strings.Contains(winDir, "backups") {
		t.Fatalf("windows dir = %q, err = %v", winDir, err)
	}

	macDir, err := baseDirForOS("darwin", func(string) string { return "" }, fakeHome)
	if err != nil || macDir != filepath.Join("/home/tester", "Library", "Application Support", "tc002-tool", "backups") {
		t.Fatalf("darwin dir = %q, err = %v", macDir, err)
	}

	linuxDir, err := baseDirForOS("linux", func(string) string { return "" }, fakeHome)
	if err != nil || linuxDir != filepath.Join("/home/tester", ".local", "share", "tc002-tool", "backups") {
		t.Fatalf("linux dir = %q, err = %v", linuxDir, err)
	}
}

func TestWriteAndVerifySHA256Sums(t *testing.T) {
	dir := t.TempDir()
	p0 := filepath.Join(dir, "mtd0-BOOT0.bin")
	data := []byte("tc002-mtd0-sample-bytes")
	if err := os.WriteFile(p0, data, 0o600); err != nil {
		t.Fatal(err)
	}

	sum, sz, err := VerifyFileSizeAndSHA256(p0, int64(len(data)))
	if err != nil || sz != int64(len(data)) {
		t.Fatalf("VerifyFileSizeAndSHA256: sum=%s sz=%d err=%v", sum, sz, err)
	}

	// Wrong size must fail.
	if _, _, err := VerifyFileSizeAndSHA256(p0, int64(len(data)+1)); err == nil {
		t.Fatalf("expected size mismatch error")
	}

	if err := WriteSHA256Sums(dir, map[string]string{"mtd0-BOOT0.bin": sum}); err != nil {
		t.Fatal(err)
	}
	if err := VerifyDirectory(dir); err != nil {
		t.Fatalf("VerifyDirectory failed: %v", err)
	}

	// Tamper file and verify failure.
	if err := os.WriteFile(p0, []byte("corrupted-bytes-here!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyDirectory(dir); err == nil {
		t.Fatalf("expected VerifyDirectory to detect tampering")
	}
}

func TestVerifyDirectoryRequiresLocalManifestEntries(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "backup")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.bin")
	if err := os.WriteFile(outside, nil, 0600); err != nil {
		t.Fatal(err)
	}
	sum, _, err := VerifyFileSizeAndSHA256(outside, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSHA256Sums(dir, map[string]string{"../outside.bin": sum}); err != nil {
		t.Fatal(err)
	}
	if err := VerifyDirectory(dir); err == nil {
		t.Fatal("accepted a manifest path outside the backup")
	}
}

func TestParseDirName(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 39, 54, 0, time.UTC)
	name := filepath.Base(TargetDirIn("/x", "ccc4b277a6e3", now))
	dev, ts, ok := ParseDirName(name)
	if !ok || dev != "ccc4b277a6e3" || !ts.Equal(now) {
		t.Fatalf("ParseDirName(%q) = %q %v %v", name, dev, ts, ok)
	}
	if dev, _, ok := ParseDirName("tc002-unit-42-20261203-003954"); !ok || dev != "tc002-unit-42" || DeviceToken("tc002-unit-42") != dev {
		t.Fatalf("hyphenated device id: %q %v", dev, ok)
	}
	for _, bad := range []string{"", "20261203-003954", "-20261203-003954", "x-2026120-003954", "x-20261340-003954", "x_20261203-003954", "a b-20261203-003954"} {
		if _, _, ok := ParseDirName(bad); ok {
			t.Errorf("ParseDirName(%q) accepted", bad)
		}
	}
	if DeviceToken("") != "tc002" || DeviceToken("../a/b") != "ab" {
		t.Fatalf("DeviceToken: %q %q", DeviceToken(""), DeviceToken("../a/b"))
	}
}

func TestReadVerifiedFile(t *testing.T) {
	dir := t.TempDir()
	data := []byte("res image")
	if err := os.WriteFile(filepath.Join(dir, "mtd3-res.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := WriteSHA256Sums(dir, map[string]string{"mtd3-res.bin": hex.EncodeToString(sum[:])}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadVerifiedFile(dir, "mtd3-res.bin", 64)
	if err != nil || string(got) != string(data) {
		t.Fatalf("ReadVerifiedFile = %q, %v", got, err)
	}
	for name, tc := range map[string]struct {
		file string
		max  int64
	}{
		"unlisted": {"other.bin", 64}, "too big": {"mtd3-res.bin", 4}, "escape": {"../mtd3-res.bin", 64}, "missing": {"nope.bin", 64},
	} {
		if _, err := ReadVerifiedFile(dir, tc.file, tc.max); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "mtd3-res.bin"), []byte("tampered!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadVerifiedFile(dir, "mtd3-res.bin", 64); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered file: %v", err)
	}
}
