package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if err := os.Mkdir(dir, 0700); err != nil { t.Fatal(err) }
	outside := filepath.Join(base, "outside.bin")
	if err := os.WriteFile(outside, nil, 0600); err != nil { t.Fatal(err) }
	sum, _, err := VerifyFileSizeAndSHA256(outside, 0)
	if err != nil { t.Fatal(err) }
	if err := WriteSHA256Sums(dir, map[string]string{"../outside.bin": sum}); err != nil { t.Fatal(err) }
	if err := VerifyDirectory(dir); err == nil { t.Fatal("accepted a manifest path outside the backup") }
}
