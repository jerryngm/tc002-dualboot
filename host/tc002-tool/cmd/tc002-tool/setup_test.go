package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

type offlineResolver struct{}

func (offlineResolver) Awtrix(context.Context) (packages.Artifact, error) {
	return packages.Artifact{Repo: packages.AwtrixRepo, Tag: "v1.3.0", AssetName: "usb-awtrix-ng-tc002.zip", Size: 4276279, SHA256: strings.Repeat("a", 64)}, nil
}

func (offlineResolver) Pinned(_ context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.PinnedArtifact(p), nil
}

func withOfflineResolver(t *testing.T) {
	old := setupResolver
	setupResolver = offlineResolver{}
	t.Cleanup(func() { setupResolver = old })
}

func TestSetupRequiresDryRun(t *testing.T) {
	withOfflineResolver(t)
	var out, errb bytes.Buffer
	if rc := setupCmd(context.Background(), []string{"--usb-app", "awtrix"}, &out, &errb); rc != 2 {
		t.Fatalf("rc=%d, want 2", rc)
	}
	if !strings.Contains(errb.String(), "not implemented") {
		t.Fatalf("stderr=%q", errb.String())
	}
}

func TestSetupDryRunJSON(t *testing.T) {
	withOfflineResolver(t)
	var out, errb bytes.Buffer
	rc := setupCmd(context.Background(), []string{"--dry-run", "--json", "--usb-app", "awtrix", "--toolbox", "both"}, &out, &errb)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errb.String())
	}
	var p installer.SetupPreview
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Packages) != 2 || p.Selection.MCUUpdate {
		t.Fatalf("unexpected preview %+v", p)
	}
}

func TestSetupRejectsBadInput(t *testing.T) {
	withOfflineResolver(t)
	for _, args := range [][]string{
		{"--dry-run", "--usb-app", "bogus"},
		{"--dry-run", "--internal-app", "atomicstack"},
		{"--dry-run", "--mcu-update"},
		{"--dry-run", "10.0.0.2"},
	} {
		var out, errb bytes.Buffer
		if rc := setupCmd(context.Background(), args, &out, &errb); rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", args, rc)
		}
	}
}
