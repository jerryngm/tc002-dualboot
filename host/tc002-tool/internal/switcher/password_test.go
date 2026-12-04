package switcher

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"golang.org/x/crypto/pbkdf2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProvisionAndRotate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, recordName)
	check := func() error { return nil }
	if err := update(dir, []byte("missing"), false, check); err == nil {
		t.Fatal("created missing store")
	}
	for _, bad := range []string{"", "unclaimed", "unclaimed\nextra"} {
		os.WriteFile(path, []byte(bad), 0600)
		if err := update(dir, []byte("bad"), false, check); err == nil {
			t.Fatal("accepted corrupt record")
		}
	}
	os.WriteFile(path, []byte("unclaimed\n"), 0600)
	for i, pw := range []string{"first", "second"} {
		if err := update(dir, []byte(pw), i == 0, check); err != nil {
			t.Fatal(err)
		}
		record, err := os.ReadFile(path)
		if err != nil || !claimed.Match(record) {
			t.Fatal("bad record", err)
		}
		parts := strings.Split(strings.TrimSpace(string(record)), ":")
		salt, _ := hex.DecodeString(parts[2])
		digest, _ := hex.DecodeString(parts[3])
		if !bytes.Equal(digest, pbkdf2.Key([]byte(pw), salt, 600000, 32, sha256.New)) {
			t.Fatal("wrong verifier")
		}
		if err := update(dir, []byte("duplicate"), true, check); err == nil {
			t.Fatal("overwrote claim")
		}
	}
}

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword([]byte("valid-ascii-123")); err != nil {
		t.Fatalf("unexpected error for valid password: %v", err)
	}
	if err := ValidatePassword(bytes.Repeat([]byte("a"), 128)); err != nil {
		t.Fatalf("unexpected error for 128-byte password: %v", err)
	}
	if err := ValidatePassword([]byte("héllo")); err != nil {
		t.Fatalf("unexpected error for UTF-8 password: %v", err)
	}
	for _, bad := range [][]byte{
		{},
		bytes.Repeat([]byte("a"), 129),
		[]byte("has\x00nul"),
		[]byte("has\nlf"),
		[]byte("has\x7fdel"),
	} {
		if err := ValidatePassword(bad); err == nil {
			t.Fatalf("expected error for invalid password %q", bad)
		}
	}
}
