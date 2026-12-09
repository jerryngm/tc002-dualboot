package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/runlog"
)

type offlineResolver struct{}

func (offlineResolver) Awtrix(context.Context, string) (packages.Artifact, error) {
	return packages.Artifact{Repo: packages.AwtrixRepo, Tag: "v1.3.0", AssetName: "usb-awtrix-ng-tc002.zip", Size: 4276279, SHA256: strings.Repeat("a", 64)}, nil
}

func (offlineResolver) Pinned(_ context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.PinnedArtifact(p), nil
}

func withOffline(t *testing.T, terminal bool) {
	oldR, oldT, oldH, oldTZ := setupResolver, setupIsTerminal, setupHomeDir, setupHostTimezone
	setupResolver = offlineResolver{}
	setupIsTerminal = func() bool { return terminal }
	// An empty home keeps guided runs independent of the developer's ~/.ssh.
	home := t.TempDir()
	setupHomeDir = func() (string, error) { return home, nil }
	setupHostTimezone = func() string { return "Australia/Sydney" }
	t.Cleanup(func() { setupResolver, setupIsTerminal, setupHomeDir, setupHostTimezone = oldR, oldT, oldH, oldTZ })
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
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--usb-app", "awtrix", "--toolbox", "usb"}, "")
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
		{"--dry-run", "--internal-app", "bogus"},
		{"--dry-run", "--toolbox", "stock"},
		{"--dry-run", "--toolbox", "both"},
		{"--dry-run", "--mcu-update"},
		{"--dry-run", "10.0.0.2"},
		{"--dry-run", "--usb-app", "awtrix", "--usb-apps", "awtrix"},
		{"--dry-run", "--usb-apps", "awtrix,stock"},
		{"--dry-run", "--usb-apps", "awtrix,,atomicstack"},
		{"--dry-run", "--usb-apps", "awtrix,awtrix"},
		{"--dry-run", "--usb-apps", "awtrix,none"},
		{"--dry-run", "--usb-apps", "awtrix", "--usb-default", "atomicstack"},
		{"--dry-run", "--usb-default", "awtrix"},
		{"--dry-run", "--usb-default", "bogus"},
		{"--dry-run", "--usb-apps", "awtrix", "--atomicstack-timezone", "Europe/Berlin"},
		{"--dry-run", "--usb-apps", "atomicstack", "--atomicstack-timezone", "Europe/Berlin;reboot"},
		{"--dry-run", "--usb-apps", "atomicstack", "--atomicstack-ntp", "pool.ntp.org"},
		{"--dry-run", "--atomicstack-ntp", "192.0.2.1"},
	} {
		if rc, _, _ := runSetupTest(args, ""); rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", args, rc)
		}
	}
}

func TestSetupGuidedDryRunThenSaveLog(t *testing.T) {
	withOffline(t, true)
	logPath := filepath.Join(t.TempDir(), "guided.jsonl")
	// USB apps 1 (AWTRIX), Wi-Fi default (no), toolbox default (usb), root filesystem default,
	// SSH key default (none found), confirm default, save log path. Without a
	// drive the chip state is unknown: no MCU question, a note in the preview.
	rc, out, errs := runSetupTest([]string{"--dry-run"}, "1\n\n\n\n\n\n"+logPath+"\n")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if strings.Contains(errs, "microphone chip") || !strings.Contains(out, "existing MCU is reused") || !strings.Contains(out, "AWTRIX NG v1.3.0") {
		t.Fatalf("stdout=%s\nstderr=%s", out, errs)
	}
	recs := readJSONL(t, logPath)
	var sawSelection, sawAwtrix bool
	for _, r := range recs {
		if r.Step == "selection" && r.Values["usbApps"] == "awtrix" && r.Values["usbDefault"] == "awtrix" && r.Values["mcuUpdate"] == "false" {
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
	rc, _, errs := runSetupTest(nil, "\n\n\n\n\n\n")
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

// Internal-storage choices fail before anything runs and name the command
// that installs them over Wi-Fi.
func TestSetupRefusesInternalStorageEarly(t *testing.T) {
	withOffline(t, false)
	withVolumeCheck(t, func(string) error { t.Fatal("volume checked"); return nil })
	vol := t.TempDir()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--toolbox", "stock"}, "tc002-tool toolbox install"},
		{[]string{"--toolbox", "both"}, "--toolbox usb"},
		{[]string{"--internal-app", "atomicstack", "--experimental"}, "tc002-tool internal install"},
	} {
		rc, _, errs := runSetupTest(append([]string{"--usb-volume", vol}, tc.args...), "")
		if rc != 2 || !strings.Contains(errs, tc.want) || !strings.Contains(errs, "Software on the clock") {
			t.Fatalf("%v: rc=%d stderr=%s", tc.args, rc, errs)
		}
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
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol}, "\n\n\n\n\n\n\n")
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
		{"--dry-run", "--usb-app", "stock", "--wifi-ssid", "HomeNet", "--wifi-open"}, // no USB app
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

// dryRunPreview runs an unattended JSON dry run and returns the preview.
func dryRunPreview(t *testing.T, args ...string) installer.SetupPreview {
	t.Helper()
	rc, out, errs := runSetupTest(append([]string{"--dry-run", "--json", "--toolbox", "neither"}, args...), "")
	if rc != 0 {
		t.Fatalf("%v: rc=%d stderr=%s", args, rc, errs)
	}
	var p installer.SetupPreview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSetupUSBAppFlags(t *testing.T) {
	withOffline(t, false)
	cases := []struct {
		args          []string
		apps, def, tz string
	}{
		{[]string{"--usb-apps", "awtrix"}, "[awtrix]", "awtrix", ""},
		{[]string{"--usb-apps", "atomicstack"}, "[atomicstack]", "atomicstack", "Australia/Sydney"},
		{[]string{"--usb-apps", "atomicstack,awtrix"}, "[awtrix atomicstack]", "awtrix", "Australia/Sydney"},
		{[]string{"--usb-apps", "awtrix, atomicstack", "--usb-default", "atomicstack", "--atomicstack-timezone", "UTC"}, "[awtrix atomicstack]", "atomicstack", "UTC"},
		{[]string{"--usb-apps", "none", "--usb-default", "stock"}, "[]", "stock", ""},
		{[]string{"--usb-app", "awtrix"}, "[awtrix]", "awtrix", ""},
		{[]string{"--usb-app", "atomicstack"}, "[atomicstack]", "atomicstack", "Australia/Sydney"},
		{[]string{"--usb-app", "stock"}, "[]", "keep", ""},
		{[]string{"--usb-app", "awtrix", "--usb-default", "stock"}, "[awtrix]", "stock", ""},
	}
	for _, c := range cases {
		p := dryRunPreview(t, c.args...)
		if got := fmt.Sprint(p.Selection.USBApps); got != c.apps || string(p.Selection.USBDefault) != c.def ||
			p.Selection.AtomicstackTimezone != c.tz {
			t.Errorf("%v: apps=%s default=%s tz=%q", c.args, got, p.Selection.USBDefault, p.Selection.AtomicstackTimezone)
		}
		wantNTP := ""
		if strings.Contains(c.apps, "atomicstack") {
			wantNTP = installer.DefaultAtomicstackNTP
		}
		if p.Selection.AtomicstackNTP != wantNTP {
			t.Errorf("%v: ntp %q", c.args, p.Selection.AtomicstackNTP)
		}
	}
	// Atomicstack without --experimental, with an explicit NTP server.
	p := dryRunPreview(t, "--usb-apps", "atomicstack", "--atomicstack-ntp", "192.0.2.1")
	if p.Selection.AtomicstackNTP != "192.0.2.1" || len(p.Packages) != 1 || p.Packages[0].Tag != "v0.3.8" {
		t.Fatalf("preview %+v", p)
	}
}

func TestSetupDryRunTextBothApps(t *testing.T) {
	withOffline(t, false)
	rc, out, errs := runSetupTest([]string{"--dry-run", "--usb-apps", "awtrix,atomicstack", "--toolbox", "neither"}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	for _, want := range []string{
		"USB boot:       AWTRIX NG v1.3.0",
		"http://<clock-ip>:8088",
		"[usb] AWTRIX NG v1.3.0 -> TC002DATA:/tc002/apps/gens/<id>-awtrix/runtime",
		"[usb] Atomicstack v0.3.8 -> TC002DATA:/tc002/apps/gens/<id>-atomicstack/runtime",
		"time zone Australia/Sydney, NTP server 162.159.200.123",
		"package atomicstack/tc002-customisation v0.3.8: tc002-runtime-v0.3.8.tar.gz, 3097361 bytes",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not available yet") {
		t.Fatalf("USB apps must be stageable:\n%s", out)
	}
}

func TestSetupDryRunNoChangeWording(t *testing.T) {
	withOffline(t, false)
	rc, out, _ := runSetupTest([]string{"--dry-run", "--toolbox", "usb"}, "")
	if rc != 0 || !strings.Contains(out, "No change to the USB apps (the drive keeps its current app)") || strings.Contains(out, "(unchanged)\n  Unplugged") {
		t.Fatalf("rc=%d stdout=%s", rc, out)
	}
}

func TestSetupGuidedBothApps(t *testing.T) {
	withOffline(t, true)
	logPath := filepath.Join(t.TempDir(), "both.jsonl")
	// Apps 3 (Both), default (AWTRIX), time zone default, Wi-Fi default (no),
	// toolbox default, root filesystem default, SSH default (none found), confirm
	// default, save log. Without a drive the chip state is unknown, so the MCU
	// question is not asked.
	rc, out, errs := runSetupTest([]string{"--dry-run"}, "3\n\n\n\n\n\n\n\n"+logPath+"\n")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	for _, want := range []string{"Which apps should be installed on the USB drive?", "Which should start when the clock boots from USB?",
		"Time zone [Australia/Sydney]"} {
		if !strings.Contains(errs, want) {
			t.Fatalf("stderr lacks %q:\n%s", want, errs)
		}
	}
	if !strings.Contains(out, "AWTRIX NG v1.3.0") || !strings.Contains(out, "Atomicstack v0.3.8") {
		t.Fatalf("stdout=%s", out)
	}
	var saw bool
	for _, r := range readJSONL(t, logPath) {
		if r.Step == "selection" && r.Values["usbApps"] == "awtrix+atomicstack" && r.Values["usbDefault"] == "awtrix" {
			saw = true
		}
	}
	if !saw {
		t.Fatal("log lacks the app selection")
	}
}

func TestSetupStageNextSteps(t *testing.T) {
	both := installer.Selection{USBApps: []installer.USBAppChoice{installer.USBAppAwtrix, installer.USBAppAtomic}, USBDefault: installer.USBDefaultAwtrix}
	one := installer.Selection{USBApps: []installer.USBAppChoice{installer.USBAppAtomic}, USBDefault: installer.USBDefaultAtomic}
	def := installer.Selection{USBDefault: installer.USBDefaultStock, Toolbox: installer.ToolboxNeither}
	keyOnly := installer.Selection{USBDefault: installer.USBDefaultKeep, Toolbox: installer.ToolboxNeither}
	for _, c := range []struct {
		sel        installer.Selection
		want, hide string
	}{
		{both, "boot switcher at http://<clock-ip>:8088", ""},
		{one, "tried once and kept only if healthy", ":8088"},
		{def, "it starts Ulanzi UI", ":8088"},
		{keyOnly, "", "Eject"},
	} {
		var b strings.Builder
		printStageNextSteps(&b, c.sel)
		if !strings.Contains(b.String(), c.want) || (c.hide != "" && strings.Contains(b.String(), c.hide)) {
			t.Errorf("%+v: %q", c.sel, b.String())
		}
	}
}

func TestSetupStageBothAppsRefusesOldMedia(t *testing.T) {
	withOffline(t, false)
	withVolumeCheck(t, func(string) error { return nil })
	vol := t.TempDir()
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol, "--usb-apps", "awtrix,atomicstack", "--toolbox", "neither"}, "")
	if rc != 1 || !strings.Contains(errs, "tc002-usb-boot.img.xz") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if entries, _ := os.ReadDir(vol); len(entries) != 0 {
		t.Fatalf("volume modified: %v", entries)
	}
}

func TestSetupAwtrixWebUpdateFlags(t *testing.T) {
	withOffline(t, false)
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--usb-apps", "awtrix", "--awtrix-version", "1.2.3",
		"--awtrix-web-update", "on", "--experimental"}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if !strings.Contains(errs, "AWTRIX web update on the USB drive is experimental") || !strings.Contains(errs, "unsigned") {
		t.Fatalf("warning missing: %q", errs)
	}
	var p installer.SetupPreview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	if p.Selection.AwtrixWebUpdate != "on" || p.Selection.AwtrixVersion != "v1.2.3" {
		t.Fatalf("selection = %+v", p.Selection)
	}
	for _, args := range [][]string{
		{"--dry-run", "--usb-apps", "awtrix", "--awtrix-web-update", "on"},
		{"--dry-run", "--awtrix-web-update", "maybe"},
		{"--dry-run", "--awtrix-version", "v1.2.3"},
		{"--dry-run", "--usb-apps", "awtrix", "--awtrix-version", "latest"},
	} {
		if rc, _, _ := runSetupTest(args, ""); rc != 2 {
			t.Errorf("%v: rc=%d, want 2", args, rc)
		}
	}
	if rc, _, errs := runSetupTest([]string{"--dry-run", "--awtrix-web-update", "off"}, ""); rc != 0 || strings.Contains(errs, "Warning") {
		t.Errorf("off: rc=%d stderr=%q", rc, errs)
	}
}

func TestSetupRootfsFlag(t *testing.T) {
	withOffline(t, false)
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--toolbox", "neither", "--rootfs", "persistent"}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	var p installer.SetupPreview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	if p.Selection.Rootfs != "persistent" {
		t.Fatalf("selection = %+v", p.Selection)
	}
	if rc, _, _ := runSetupTest([]string{"--dry-run", "--rootfs", "overlay"}, ""); rc != 2 {
		t.Errorf("invalid value: rc=%d, want 2", rc)
	}
}

// --rootfs is a selection flag: with a terminal it still skips the guided flow.
func TestSetupRootfsFlagDisablesGuided(t *testing.T) {
	withOffline(t, true)
	rc, out, errs := runSetupTest([]string{"--dry-run", "--toolbox", "neither", "--rootfs", "clean"}, "")
	if rc != 0 || strings.Contains(errs, "Review the planned changes") || !strings.Contains(out+errs, "Root filesystem mode: clean") {
		t.Fatalf("rc=%d stdout=%s stderr=%s", rc, out, errs)
	}
}
