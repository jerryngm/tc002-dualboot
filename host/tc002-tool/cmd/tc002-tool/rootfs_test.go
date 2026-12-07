package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runRootfsTest(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	old := rootfsVerifyVolume
	rootfsVerifyVolume = func(string) error { return nil }
	t.Cleanup(func() { rootfsVerifyVolume = old })
	var out, errb bytes.Buffer
	rc := runRootfs(args, &out, &errb)
	return rc, out.String(), errb.String()
}

func TestRootfsCmdRejectsBadArgs(t *testing.T) {
	vol := t.TempDir()
	for _, args := range [][]string{
		nil,
		{"reset"},
		{"wipe", "--usb-volume", vol},
		{"reset", "extra", "--usb-volume", vol},
		{"reset", "--usb-volume", vol, "extra"},
		{"--usb-volume", vol, "reset"},
		{"resume"},
		{"resume", "extra", "--usb-volume", vol},
	} {
		if rc, _, _ := runRootfsTest(t, args...); rc != 2 {
			t.Errorf("%v: rc=%d, want 2", args, rc)
		}
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("volume modified: %v", entries)
	}
}

func TestRootfsCmdRefusesOldMedia(t *testing.T) {
	vol := t.TempDir() // no manifest: the media cannot apply the request
	rc, _, errs := runRootfsTest(t, "reset", "--usb-volume", vol)
	if rc != 1 || !strings.Contains(errs, "tc002-usb-boot.img.xz") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if _, err := os.Lstat(filepath.Join(vol, "tc002boot")); err == nil {
		t.Fatal("tc002boot created")
	}
}

func TestRootfsCmdResumeRefusesOldMedia(t *testing.T) {
	vol := t.TempDir()
	rc, _, errs := runRootfsTest(t, "resume", "--usb-volume", vol)
	if rc != 1 || !strings.Contains(errs, "tc002-usb-boot.img.xz") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if _, err := os.Lstat(filepath.Join(vol, "tc002boot")); err == nil {
		t.Fatal("tc002boot created")
	}
}
