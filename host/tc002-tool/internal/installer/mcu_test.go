package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const benchUID = "ccc4b277a6e3"

// stockChip is a clock with the stock V1.0.17 microphone chip.
func stockChip() *MCUStatus {
	return &MCUStatus{Read: true, UID: benchUID, Version: "V1.0.17", Firmware: "unbundled"}
}

func TestParseMCUStatus(t *testing.T) {
	stock := "schema=1\nread=ok\nuid=ccc4b277a6e3\nversion=V1.0.17\ninstalled=\nbuild_tag=\nfeatures=\npcm=0\nstream=0\nfirmware=unbundled\nawaiting=0\nattempts=\nconsent=none\n"
	st, err := parseMCUStatus(stock)
	if err != nil || !st.Read || st.UID != benchUID || st.Version != "V1.0.17" || st.Installed != 0 || st.PCM || st.Stream || st.Consent != "none" {
		t.Fatalf("stock: %+v %v", st, err)
	}
	if e, _ := st.Eligibility(); e != MCUEligible {
		t.Fatalf("stock chip must be eligible, got %s", e)
	}
	// The bench unit, read from hardware.
	bench := "schema=1\nread=ok\nuid=ccc4b277a6e3\nversion=V1.0.17\ninstalled=13\nbuild_tag=3690530934\nfeatures=11\npcm=1\nstream=1\nfirmware=unbundled\nawaiting=0\nattempts=0\nconsent=none\n"
	st, err = parseMCUStatus(bench)
	if err != nil {
		t.Fatal(err)
	}
	if e, why := st.Eligibility(); e != MCUCapable || !strings.Contains(why, "already supports") {
		t.Fatalf("extended chip: %s %q", e, why)
	}
	for name, c := range map[string]struct {
		body string
		want MCUEligibility
	}{
		"other vendor":      {strings.Replace(stock, "V1.0.17", "V1.0.16", 1), MCUBlocked},
		"old AWTRIX build":  {strings.Replace(stock, "installed=\n", "installed=12\n", 1), MCUBlocked},
		"read failed":       {strings.Replace(stock, "read=ok", "read=failed", 1), MCUUnknown},
		"no uid":            {strings.Replace(stock, "uid=ccc4b277a6e3", "uid=", 1), MCUUnknown},
		"stream only flags": {strings.NewReplacer("pcm=0", "pcm=1", "stream=0", "stream=1").Replace(stock), MCUCapable},
	} {
		st, err := parseMCUStatus(c.body)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if e, _ := st.Eligibility(); e != c.want {
			t.Errorf("%s: %s, want %s", name, e, c.want)
		}
	}
	for _, bad := range []string{"schema=2\n", "", "schema=1\nuid=CCC4B277A6E3\n", "schema=1\nversion=V1 0\n", "schema=1\ninstalled=-1\n", "schema=1\nfirmware=a b\n"} {
		if _, err := parseMCUStatus(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	if e, _ := (*MCUStatus)(nil).Eligibility(); e != MCUUnknown {
		t.Fatal("no report must be unknown")
	}
}

func TestReadMCUStatusMissingIsNil(t *testing.T) {
	st, err := ReadMCUStatus(t.TempDir())
	if st != nil || err != nil {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestMCUConsentRecordNamesTheApprovedClock(t *testing.T) {
	rec, err := MCUConsentRecord(stockChip(), "CC:C4:B2:77:A6:E3")
	if err != nil {
		t.Fatal(err)
	}
	want := "schema=1\nuid=ccc4b277a6e3\nvendor=V1.0.17\ntarget=13\nmanifest_sha256=" + mcuManifestSHA256 + "\nextension_sha256=" + mcuExtensionSHA256 + "\n"
	if string(rec) != want {
		t.Fatalf("record:\n%s", rec)
	}
	if _, err := MCUConsentRecord(stockChip(), ""); !errors.Is(err, ErrInvalidSelection) || !strings.Contains(err.Error(), "--mcu-clock "+benchUID) {
		t.Fatalf("missing approval: %v", err)
	}
	if _, err := MCUConsentRecord(stockChip(), "001122334455"); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("other clock: %v", err)
	}
	ext := stockChip()
	ext.Installed = 13
	if _, err := MCUConsentRecord(ext, benchUID); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("capable chip: %v", err)
	}
}

func writeMCUStatus(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "tc002boot", "mcu.status"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const stockStatus = "schema=1\nread=ok\nuid=ccc4b277a6e3\nversion=V1.0.17\ninstalled=\npcm=0\nstream=0\nfirmware=unbundled\nconsent=none\n"

func TestStageMCUConsent(t *testing.T) {
	f := newFixture(t)
	installed := "schema=1\ncurrent=awtrix\navailable=awtrix,stock\n"
	sel := Selection{InternalApp: InternalAppStock, Toolbox: ToolboxNeither, MCUUpdate: true, MCUClock: benchUID}

	// No report yet: refused before any write.
	root := supportedMedia(t)
	if err := os.WriteFile(filepath.Join(root, "tc002boot", "usb.apps"), []byte(installed), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, root)
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("no report: %v", err)
	}
	if snapshot(t, root) != before {
		t.Fatal("volume changed without a report")
	}

	// Another clock's drive: refused before any write.
	writeMCUStatus(t, root, strings.Replace(stockStatus, benchUID, "001122334455", 1))
	before = snapshot(t, root)
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("other clock: %v", err)
	}
	if snapshot(t, root) != before {
		t.Fatal("volume changed for another clock")
	}

	// Stock chip, approved clock, AWTRIX already on the drive: consent only.
	writeMCUStatus(t, root, stockStatus)
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	keys, kv := readRequest(t, root)
	if kv["schema"] != "tc002-provision/6" || kv["apps"] != "" || kv["awtrix_mcu"] != "approve" ||
		kv["awtrix_mcu_file"] != "pkg/"+kv["id"]+".mcu" || kv["awtrix_mcu_size"] == "" {
		t.Fatalf("request %v %v", keys, kv)
	}
	rec, err := os.ReadFile(filepath.Join(root, "tc002boot", "provision", kv["awtrix_mcu_file"]))
	if err != nil || shaHex(rec) != kv["awtrix_mcu_sha256"] || fmt.Sprint(len(rec)) != kv["awtrix_mcu_size"] ||
		!strings.Contains(string(rec), "uid="+benchUID+"\n") {
		t.Fatalf("record %q %v", rec, err)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("consent alone must not download: %v", f.doer.calls)
	}

	// A capable chip stages nothing for the MCU and alone is nothing to stage.
	root = supportedMedia(t)
	_ = os.WriteFile(filepath.Join(root, "tc002boot", "usb.apps"), []byte(installed), 0o644)
	writeMCUStatus(t, root, "schema=1\nread=ok\nuid=ccc4b277a6e3\nversion=V1.0.17\ninstalled=13\npcm=1\nstream=1\n")
	before = snapshot(t, root)
	if err := f.stager(root, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) || !strings.Contains(err.Error(), "already has full support") {
		t.Fatalf("capable alone: %v", err)
	}
	if snapshot(t, root) != before {
		t.Fatal("volume changed for a capable chip")
	}
	sel.USBApps = awtrixOnly
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, kv := readRequest(t, root); kv["awtrix_mcu"] != "" || kv["apps"] != "awtrix" {
		t.Fatalf("capable chip with an app must not stage consent: %v", kv)
	}
}

func TestPreviewMCUStates(t *testing.T) {
	prev := func(sel Selection) *SetupPreview {
		t.Helper()
		p, err := PreviewSetup(context.Background(), sel, newFake(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	has := func(p *SetupPreview, target, sub string) bool {
		for _, d := range p.Destinations {
			if d.Target == target && strings.Contains(d.What+d.Path, sub) {
				return true
			}
		}
		return false
	}
	warn := func(p *SetupPreview, sub string) bool {
		for _, w := range p.Warnings {
			if strings.Contains(w, sub) {
				return true
			}
		}
		return false
	}
	base := Selection{USBApps: awtrixOnly, MCUUpdate: true}

	s := base
	s.MCUStatus = stockChip()
	p := prev(s)
	if !has(p, "usb", "awtrix-mcu-consent") || !has(p, "mcu", "flashes") || !warn(p, "permanent") || !warn(p, "--mcu-clock "+benchUID) {
		t.Fatalf("eligible: %+v", p)
	}
	s.MCUClock = benchUID
	if warn(prev(s), "add --mcu-clock") {
		t.Fatal("approved clock must not ask for --mcu-clock again")
	}

	s = base
	s.MCUStatus = &MCUStatus{Read: true, UID: benchUID, Version: "V1.0.17", Installed: 13, PCM: true, Stream: true}
	p = prev(s)
	if has(p, "mcu", "") || has(p, "usb", "awtrix-mcu-consent") || !warn(p, "not needed") {
		t.Fatalf("capable: %+v", p)
	}

	p = prev(base)
	if has(p, "mcu", "") || !warn(p, "not possible") {
		t.Fatalf("unknown: %+v", p)
	}

	s = Selection{USBApps: awtrixOnly, MCUStatus: stockChip()}
	if p = prev(s); has(p, "mcu", "") || !warn(p, "can get full AWTRIX microphone support") {
		t.Fatalf("not chosen: %+v", p)
	}

	s = Selection{MCUUpdate: true, InstalledUSBApps: []USBAppChoice{USBAppAwtrix}, MCUStatus: stockChip(), MCUClock: benchUID}
	if p = prev(s); !has(p, "usb", "awtrix-mcu-consent") {
		t.Fatalf("installed AWTRIX: %+v", p)
	}
	if err := (Selection{MCUClock: benchUID}).Normalize().Validate(); err == nil {
		t.Fatal("--mcu-clock without --mcu-update must be refused")
	}
}

func TestGuidedMCUAsksOnlyForEligibleChipAndConfirmsClock(t *testing.T) {
	// Eligible: MCU yes, then the clock confirmation.
	p := &scripted{answers: []any{"awtrix", "no", "yes", "yes", "stock", "neither", "keep", "yes"}}
	base := DefaultGuidedSelection()
	base.MCUStatus = stockChip()
	sel, prev, err := RunGuided(context.Background(), p, base, newFake(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := []QuestionID{QuestionUSBApps, QuestionWifi, QuestionMCUUpdate, QuestionMCUConfirm, QuestionInternalApp, QuestionToolbox, QuestionRootfs, QuestionConfirm}
	if got := ids(p.asked); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("asked %v", got)
	}
	if !sel.MCUUpdate || sel.MCUClock != benchUID || !strings.Contains(p.asked[3].Title, benchUID) || p.asked[3].Default != "no" {
		t.Fatalf("sel %+v confirm %+v", sel, p.asked[3])
	}
	if prev == nil {
		t.Fatal("no preview")
	}

	// Declining the confirmation drops the update.
	p = &scripted{answers: []any{"awtrix", "no", "yes", "no", "stock", "neither", "keep", "yes"}}
	if sel, _, err = RunGuided(context.Background(), p, base, newFake(), time.Now); err != nil || sel.MCUUpdate || sel.MCUClock != "" {
		t.Fatalf("declined: %+v %v", sel, err)
	}

	// A capable or unknown chip is never asked about.
	for _, st := range []*MCUStatus{nil, {Read: true, UID: benchUID, Version: "V1.0.17", Installed: 13, PCM: true, Stream: true}} {
		p = &scripted{answers: []any{"awtrix", "no", "stock", "neither", "keep", "yes"}}
		base.MCUStatus = st
		if sel, _, err = RunGuided(context.Background(), p, base, newFake(), time.Now); err != nil || sel.MCUUpdate {
			t.Fatalf("%+v: %+v %v", st, sel, err)
		}
		for _, q := range p.asked {
			if q.ID == QuestionMCUUpdate || q.ID == QuestionMCUConfirm {
				t.Fatalf("%+v: asked %s", st, q.ID)
			}
		}
	}
}
