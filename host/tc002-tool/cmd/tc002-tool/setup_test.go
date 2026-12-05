package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
)

type offlineResolver struct{}

func (offlineResolver) Awtrix(context.Context) (packages.Artifact, error) {
	return packages.Artifact{Repo: packages.AwtrixRepo, Tag: "v1.3.0", AssetName: "usb-awtrix-ng-tc002.zip", Size: 4276279, SHA256: strings.Repeat("a", 64)}, nil
}

func (offlineResolver) Pinned(_ context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.PinnedArtifact(p), nil
}

func withOffline(t *testing.T, terminal bool) {
	oldR, oldT, oldH := setupResolver, setupIsTerminal, setupHomeDir
	setupResolver = offlineResolver{}
	setupIsTerminal = func() bool { return terminal }
	// An empty home keeps guided runs independent of the developer's ~/.ssh.
	home := t.TempDir()
	setupHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { setupResolver, setupIsTerminal, setupHomeDir = oldR, oldT, oldH })
}

func runSetupTest(args []string, stdin string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := setupCmd(context.Background(), args, strings.NewReader(stdin), &out, &errb)
	return rc, out.String(), errb.String()
}

func TestSetupUnattendedRequiresUSBVolume(t *testing.T) {
	withOffline(t, false)
	rc, _, errs := runSetupTest([]string{"--usb-app", "awtrix"}, "")
	if rc != 2 || !strings.Contains(errs, "--usb-volume") {
		t.Fatalf("rc=%d stderr=%q", rc, errs)
	}
}

func TestSetupDryRunJSON(t *testing.T) {
	withOffline(t, false)
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--usb-app", "awtrix", "--toolbox", "both"}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	var p installer.SetupPreview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Packages) != 2 || p.Selection.MCUUpdate {
		t.Fatalf("unexpected preview %+v", p)
	}
}

func TestSetupRejectsBadInput(t *testing.T) {
	withOffline(t, false)
	for _, args := range [][]string{
		{"--dry-run", "--usb-app", "bogus"},
		{"--dry-run", "--internal-app", "atomicstack"},
		{"--dry-run", "--mcu-update"},
		{"--dry-run", "10.0.0.2"},
	} {
		if rc, _, _ := runSetupTest(args, ""); rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", args, rc)
		}
	}
}

func TestSetupGuidedDryRunThenSaveLog(t *testing.T) {
	withOffline(t, true)
	logPath := filepath.Join(t.TempDir(), "guided.jsonl")
	// USB app 2 (AWTRIX), Wi-Fi default (no), MCU default (no), internal default, toolbox default (usb),
	// SSH key default (none found), confirm default, save log path.
	rc, out, errs := runSetupTest([]string{"--dry-run"}, "2\n\n\n\n\n\n\n"+logPath+"\n")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if !strings.Contains(errs, "microphone chip") || !strings.Contains(out, "AWTRIX NG v1.3.0") {
		t.Fatalf("stdout=%s\nstderr=%s", out, errs)
	}
	recs := readJSONL(t, logPath)
	var sawSelection, sawAwtrix bool
	for _, r := range recs {
		if r.Step == "selection" && r.Values["usbApp"] == "awtrix" && r.Values["mcuUpdate"] == "false" {
			sawSelection = true
		}
		if r.Component == "awtrix" && r.Outcome == runlog.OutcomeOK && len(r.Artifacts) == 1 {
			sawAwtrix = true
		}
	}
	if !sawSelection || !sawAwtrix {
		t.Fatalf("log missing selection/artifact: %+v", recs)
	}
}

func TestSetupGuidedCancelStillOffersLog(t *testing.T) {
	withOffline(t, true)
	logPath := filepath.Join(t.TempDir(), "cancel.jsonl")
	rc, _, errs := runSetupTest(nil, "q\n"+logPath+"\n")
	if rc != 1 || !strings.Contains(errs, "Nothing was changed") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	recs := readJSONL(t, logPath)
	last := recs[len(recs)-1]
	if last.Outcome != runlog.OutcomeCancelled || last.Reason != runlog.ReasonCancelled {
		t.Fatalf("last record %+v", last)
	}
}

func TestSetupGuidedWithoutVolumeChangesNothing(t *testing.T) {
	withOffline(t, true)
	rc, _, errs := runSetupTest(nil, "\n\n\n\n\n")
	if rc != 2 || !strings.Contains(errs, "--usb-volume") || !strings.Contains(errs, "Nothing was changed") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
}

func withVolumeCheck(t *testing.T, fn func(string) error) {
	old := setupVerifyVolume
	setupVerifyVolume = fn
	t.Cleanup(func() { setupVerifyVolume = old })
}

// A drive whose image lacks the provisioning marker is refused with the remedy
// and left untouched.
func TestSetupUnattendedStageRefusesUnsupportedMedia(t *testing.T) {
	withOffline(t, false)
	withVolumeCheck(t, func(string) error { return nil })
	vol := t.TempDir()
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol, "--toolbox", "usb"}, "")
	if rc != 1 || !strings.Contains(errs, "tc002-usb-boot.img.xz") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("volume modified: %v", entries)
	}
}

func TestSetupStageOutOfScopeSelection(t *testing.T) {
	withOffline(t, false)
	withVolumeCheck(t, func(string) error { return nil })
	vol := t.TempDir()
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol, "--toolbox", "stock"}, "")
	if rc != 1 || !strings.Contains(errs, "not implemented") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("volume modified: %v", entries)
	}
}

func TestSetupGuidedDeclineWritesNothing(t *testing.T) {
	withOffline(t, true)
	vol := t.TempDir()
	// Defaults through the questions, decline the write prompt (empty = No),
	// then skip "Save debug log" so nothing is written into the working dir.
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol}, "\n\n\n\n\n\n")
	if rc != 1 || !strings.Contains(errs, "Write these packages to") || !strings.Contains(errs, "Nothing was written") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("volume modified: %v", entries)
	}
}

func TestSetupDryRunIgnoresUSBVolume(t *testing.T) {
	withOffline(t, false)
	vol := t.TempDir()
	rc, _, errs := runSetupTest([]string{"--dry-run", "--usb-volume", vol, "--toolbox", "usb"}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("dry run modified the volume: %v", entries)
	}
}

func TestSetupDebugLogFlag(t *testing.T) {
	withOffline(t, false)
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	rc, _, errs := runSetupTest([]string{"--dry-run", "--usb-app", "awtrix", "--debug-log", path}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	recs := readJSONL(t, path)
	if recs[0].Step != "start" || recs[0].Values["mode"] != "unattended" {
		t.Fatalf("first record %+v", recs[0])
	}
	// Occupied path is refused up front without touching the file.
	rc, _, errs = runSetupTest([]string{"--dry-run", "--debug-log", path}, "")
	if rc != 2 || !strings.Contains(errs, "already exists") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if n := len(readJSONL(t, path)); n != len(recs) {
		t.Fatal("existing debug log modified")
	}
	// The missing-volume stage path is logged with a typed reason.
	path2 := filepath.Join(dir, "apply.jsonl")
	if rc, _, _ := runSetupTest([]string{"--usb-app", "awtrix", "--debug-log", path2}, ""); rc != 2 {
		t.Fatal("want rc 2")
	}
	recs = readJSONL(t, path2)
	if last := recs[len(recs)-1]; last.Step != "stage" || last.Reason != runlog.ReasonInvalidSelection {
		t.Fatalf("last %+v", last)
	}
}

func TestSetupWifiPasswordNeverAppearsInOutput(t *testing.T) {
	withOffline(t, false)
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwFile, []byte("correct horse battery\nignored second line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "run.jsonl")
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--usb-app", "awtrix", "--wifi-ssid", "HomeNet",
		"--wifi-replace", "--wifi-password-file", pwFile, "--debug-log", logPath}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"stdout": out, "stderr": errs, "debug log": string(logRaw)} {
		if strings.Contains(s, "correct horse") || strings.Contains(s, "ignored second") {
			t.Fatalf("%s leaks the password", name)
		}
	}
	if !strings.Contains(out, "password not shown") || strings.Contains(string(logRaw), "HomeNet") ||
		!strings.Contains(string(logRaw), `"wifi":"set"`) {
		t.Fatalf("stdout=%s\nlog=%s", out, logRaw)
	}
}

func TestSetupWifiNeedsExplicitPasswordSource(t *testing.T) {
	withOffline(t, false)
	t.Setenv("TC002_WIFI_PASSWORD", "")
	for _, args := range [][]string{
		{"--dry-run", "--usb-app", "awtrix", "--wifi-ssid", "HomeNet"},               // no source, not a terminal
		{"--dry-run", "--usb-app", "stock", "--wifi-ssid", "HomeNet", "--wifi-open"}, // not AWTRIX
		{"--dry-run", "--usb-app", "awtrix", "--wifi-open"},                          // no SSID
	} {
		if rc, _, _ := runSetupTest(args, ""); rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", args, rc)
		}
	}
}

func readJSONL(t *testing.T, path string) []runlog.Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []runlog.Record
	s := bufio.NewScanner(f)
	for s.Scan() {
		var r runlog.Record
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			t.Fatalf("bad line %q: %v", s.Text(), err)
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		t.Fatal("empty log")
	}
	return out
}
