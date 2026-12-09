package installer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/installer/packages"
)

type fakeResolver struct {
	calls   map[string]int
	fail    error
	lastTag string
}

func (f *fakeResolver) Awtrix(_ context.Context, tag string) (packages.Artifact, error) {
	f.calls["awtrix"]++
	f.lastTag = tag
	if f.fail != nil {
		return packages.Artifact{}, f.fail
	}
	return packages.Artifact{Repo: packages.AwtrixRepo, Tag: "v1.3.0", AssetName: "usb-awtrix-ng-tc002.zip", Size: 4276279, SHA256: strings.Repeat("a", 64)}, nil
}

func (f *fakeResolver) Pinned(_ context.Context, p packages.Pinned) (packages.Artifact, error) {
	f.calls[p.Name]++
	if f.fail != nil {
		return packages.Artifact{}, f.fail
	}
	return packages.PinnedArtifact(p), nil
}

func newFake() *fakeResolver { return &fakeResolver{calls: map[string]int{}} }

func TestPreviewDefaultGuided(t *testing.T) {
	r := newFake()
	p, err := PreviewSetup(context.Background(), DefaultGuidedSelection(), r, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if r.calls["nshbox"] != 1 || r.calls["awtrix"] != 0 || len(p.Packages) != 1 {
		t.Fatalf("calls=%v packages=%v", r.calls, p.Packages)
	}
	if len(p.Destinations) != 1 || p.Destinations[0].Target != "usb" {
		t.Fatalf("destinations=%+v", p.Destinations)
	}
	if !strings.Contains(p.UnpluggedBoot, "Ulanzi") {
		t.Fatalf("unplugged=%q", p.UnpluggedBoot)
	}
}

func TestPreviewAwtrixUSBToolbox(t *testing.T) {
	r := newFake()
	sel := Selection{USBApps: []USBAppChoice{USBAppAwtrix}, Toolbox: ToolboxUSB}
	p, err := PreviewSetup(context.Background(), sel, r, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.calls["awtrix"] != 1 || r.calls["nshbox"] != 1 {
		t.Fatalf("each package must resolve once: %v", r.calls)
	}
	if p.DownloadBytes != 4276279+packages.NshboxPinned.Size {
		t.Fatalf("download bytes %d", p.DownloadBytes)
	}
	var internal, mcu int
	for _, d := range p.Destinations {
		if d.Target == "internal" {
			internal++
		}
		if d.Target == "mcu" {
			mcu++
		}
	}
	if internal != 0 || mcu != 0 {
		t.Fatalf("USB setup must not write internal storage or the MCU, got %+v", p.Destinations)
	}
}

// Internal storage is installed over Wi-Fi; USB setup refuses it before
// resolving anything and says where to go instead.
func TestPreviewRefusesInternalStorage(t *testing.T) {
	for _, sel := range []Selection{
		{Toolbox: ToolboxStock}, {Toolbox: ToolboxBoth},
		{InternalApp: InternalAppAtomic, Experimental: true},
	} {
		r := newFake()
		_, err := PreviewSetup(context.Background(), sel, r, time.Now())
		if !errors.Is(err, ErrInvalidSelection) || !strings.Contains(err.Error(), "Software on the clock") || !strings.Contains(err.Error(), "tc002-tool toolbox install") {
			t.Errorf("%+v: %v", sel, err)
		}
		if len(r.calls) != 0 {
			t.Errorf("%+v: resolved %v", sel, r.calls)
		}
	}
}

func TestPreviewMCUOnlyWhenExplicit(t *testing.T) {
	p, err := PreviewSetup(context.Background(), Selection{USBApps: []USBAppChoice{USBAppAwtrix}, MCUUpdate: true, MCUStatus: stockChip()}, newFake(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range p.Destinations {
		found = found || d.Target == "mcu"
	}
	if !found {
		t.Fatal("explicit MCU choice must appear in the preview")
	}
	if _, err := PreviewSetup(context.Background(), Selection{MCUUpdate: true}, newFake(), time.Now()); err == nil {
		t.Fatal("MCU update without USB AWTRIX must be rejected")
	}
}

func TestPreviewAtomicstackGating(t *testing.T) {
	if _, err := PreviewSetup(context.Background(), Selection{InternalApp: InternalAppAtomic}, newFake(), time.Now()); err == nil {
		t.Fatal("internal Atomicstack is not a USB setup choice")
	}
	// USB Atomicstack passed its hardware trial and is not gated.
	r := newFake()
	p, err := PreviewSetup(context.Background(), Selection{USBApps: []USBAppChoice{USBAppAtomic}}, r, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.calls["atomicstack"] != 1 || len(p.Packages) != 1 || p.Destinations[0].Path != "TC002DATA:/tc002/apps/gens/<id>-atomicstack/runtime (tried once, kept if healthy)" {
		t.Fatalf("calls=%v preview=%+v", r.calls, p)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "not available") {
			t.Fatalf("USB Atomicstack must be stageable: %q", w)
		}
	}
}

func TestPreviewBothApps(t *testing.T) {
	pw := NewSecret([]byte("correct horse"))
	sel := Selection{USBApps: []USBAppChoice{USBAppAtomic, USBAppAwtrix}, AtomicstackTimezone: "Europe/Berlin",
		WifiSSID: "HomeNet", WifiPassword: pw}
	p, err := PreviewSetup(context.Background(), sel, newFake(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(p.Selection.USBApps) != "[awtrix atomicstack]" || p.Selection.USBDefault != USBDefaultAwtrix {
		t.Fatalf("normalized selection %+v", p.Selection)
	}
	var lines []string
	for _, d := range p.Destinations {
		lines = append(lines, d.What+" -> "+d.Path+" ("+d.Note+")")
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"AWTRIX NG v1.3.0 -> TC002DATA:/tc002/apps/gens/<id>-awtrix/runtime",
		"Atomicstack v0.3.8 -> TC002DATA:/tc002/apps/gens/<id>-atomicstack/runtime",
		"Atomicstack settings: time zone Europe/Berlin, NTP server " + DefaultAtomicstackNTP,
		"written for AWTRIX NG and Atomicstack",
		"TC002DATA:/awtrix-ng/network/wifi.cred", "TC002DATA:/misc/wifi/wpa_supplicant.conf",
	} {
		if !strings.Contains(all, want) {
			t.Fatalf("destinations lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "correct horse") {
		t.Fatal("preview leaks the password")
	}
	if !strings.HasPrefix(p.USBBoot, "AWTRIX NG v1.3.0") || !strings.Contains(p.USBBoot, "http://<clock-ip>:8088") {
		t.Fatalf("usb boot %q", p.USBBoot)
	}
}

func TestPreviewDefaultOnly(t *testing.T) {
	p, err := PreviewSetup(context.Background(), Selection{USBDefault: USBDefaultStock}, newFake(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Packages) != 0 || !strings.HasPrefix(p.USBBoot, "Ulanzi UI from the USB root") {
		t.Fatalf("preview %+v", p)
	}
}

func TestSelectionValidationMatrix(t *testing.T) {
	aw, at := USBAppAwtrix, USBAppAtomic
	cases := []struct {
		name string
		sel  Selection
		ok   bool
	}{
		{"nothing", Selection{}, true},
		{"awtrix", Selection{USBApps: []USBAppChoice{aw}}, true},
		{"atomicstack", Selection{USBApps: []USBAppChoice{at}}, true},
		{"both", Selection{USBApps: []USBAppChoice{aw, at}}, true},
		{"both default atomicstack", Selection{USBApps: []USBAppChoice{aw, at}, USBDefault: USBDefaultAtomic}, true},
		{"both default keep", Selection{USBApps: []USBAppChoice{aw, at}, USBDefault: USBDefaultKeep}, true},
		{"awtrix default stock", Selection{USBApps: []USBAppChoice{aw}, USBDefault: USBDefaultStock}, true},
		{"default only stock", Selection{USBDefault: USBDefaultStock}, true},
		{"default app not installed", Selection{USBDefault: USBDefaultAtomic}, false},
		{"default other app", Selection{USBApps: []USBAppChoice{aw}, USBDefault: USBDefaultAtomic}, false},
		{"default already on the drive", Selection{USBDefault: USBDefaultAtomic, InstalledUSBApps: []USBAppChoice{aw, at}}, true},
		{"default installed elsewhere only", Selection{USBDefault: USBDefaultAtomic, InstalledUSBApps: []USBAppChoice{aw}}, false},
		{"unknown default", Selection{USBDefault: "nshbox"}, false},
		{"stock is not installable", Selection{USBApps: []USBAppChoice{USBAppStock}}, false},
		{"unknown app", Selection{USBApps: []USBAppChoice{"x"}}, false},
		{"duplicate app", Selection{USBApps: []USBAppChoice{aw, aw}}, false},
		{"timezone", Selection{USBApps: []USBAppChoice{at}, AtomicstackTimezone: "AEST-10AEDT,M10.1.0,M4.1.0/3"}, true},
		{"timezone with angle brackets", Selection{USBApps: []USBAppChoice{at}, AtomicstackTimezone: "<+10>-10"}, true},
		{"timezone without atomicstack", Selection{USBApps: []USBAppChoice{aw}, AtomicstackTimezone: "Europe/Berlin"}, false},
		{"bad timezone", Selection{USBApps: []USBAppChoice{at}, AtomicstackTimezone: "Europe/Berlin; rm"}, false},
		{"long timezone", Selection{USBApps: []USBAppChoice{at}, AtomicstackTimezone: strings.Repeat("a", 65)}, false},
		{"ntp", Selection{USBApps: []USBAppChoice{at}, AtomicstackNTP: "192.0.2.1"}, true},
		{"ntp without atomicstack", Selection{AtomicstackNTP: "192.0.2.1"}, false},
		{"ntp hostname", Selection{USBApps: []USBAppChoice{at}, AtomicstackNTP: "time.cloudflare.com"}, false},
		{"ntp octet", Selection{USBApps: []USBAppChoice{at}, AtomicstackNTP: "1.2.3.256"}, false},
		{"ntp ipv6", Selection{USBApps: []USBAppChoice{at}, AtomicstackNTP: "::1"}, false},
		{"mcu needs awtrix", Selection{USBApps: []USBAppChoice{at}, MCUUpdate: true}, false},
		{"mcu with both", Selection{USBApps: []USBAppChoice{aw, at}, MCUUpdate: true}, true},
		{"wifi with atomicstack", Selection{USBApps: []USBAppChoice{at}, WifiSSID: "HomeNet"}, true},
		{"wifi without apps", Selection{USBDefault: USBDefaultStock, WifiSSID: "HomeNet"}, false},
		{"internal atomicstack", Selection{InternalApp: InternalAppAtomic}, false},
		{"internal atomicstack experimental", Selection{InternalApp: InternalAppAtomic, Experimental: true}, false},
		{"toolbox usb", Selection{Toolbox: ToolboxUSB}, true},
		{"toolbox internal", Selection{Toolbox: ToolboxStock}, false},
		{"toolbox both", Selection{Toolbox: ToolboxBoth}, false},
	}
	for _, c := range cases {
		err := c.sel.Normalize().Validate()
		if c.ok != (err == nil) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s: err %v is not ErrInvalidSelection", c.name, err)
		}
	}
}

func TestSelectionNormalizeDefaults(t *testing.T) {
	cases := []struct {
		apps []USBAppChoice
		def  USBDefaultChoice
		want USBDefaultChoice
	}{
		{nil, "", USBDefaultKeep},
		{[]USBAppChoice{USBAppAwtrix}, "", USBDefaultAwtrix},
		{[]USBAppChoice{USBAppAtomic}, "", USBDefaultAtomic},
		{[]USBAppChoice{USBAppAtomic, USBAppAwtrix}, "", USBDefaultAwtrix},
		{[]USBAppChoice{USBAppAwtrix}, USBDefaultKeep, USBDefaultKeep},
	}
	for _, c := range cases {
		got := Selection{USBApps: c.apps, USBDefault: c.def}.Normalize()
		if got.USBDefault != c.want {
			t.Errorf("%v %q: default %q, want %q", c.apps, c.def, got.USBDefault, c.want)
		}
		wantNTP := ""
		if got.HasUSBApp(USBAppAtomic) {
			wantNTP = DefaultAtomicstackNTP
		}
		if got.AtomicstackNTP != wantNTP {
			t.Errorf("%v: ntp %q", c.apps, got.AtomicstackNTP)
		}
	}
}

func TestPreviewZeroSelectionKeepsCurrent(t *testing.T) {
	r := newFake()
	p, err := PreviewSetup(context.Background(), Selection{}, r, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Packages) != 0 || len(p.Destinations) != 0 || len(r.calls) != 0 {
		t.Fatalf("zero selection must change nothing: %+v", p)
	}
	if p.USBBoot != "No change to the USB apps (the drive keeps its current app)" {
		t.Fatalf("usb boot %q", p.USBBoot)
	}
}

func TestPreviewResolveFailure(t *testing.T) {
	r := newFake()
	r.fail = errors.New("network down")
	if _, err := PreviewSetup(context.Background(), Selection{USBApps: []USBAppChoice{USBAppAwtrix}}, r, time.Now()); err == nil {
		t.Fatal("want error")
	}
}

func TestSelectionValidateUnknown(t *testing.T) {
	for _, s := range []Selection{
		{USBApps: []USBAppChoice{"x"}, USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: ToolboxNeither},
		{USBDefault: USBDefaultKeep, InternalApp: "x", Toolbox: ToolboxNeither},
		{USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: "x"},
	} {
		if err := s.Validate(); err == nil {
			t.Fatalf("want error for %+v", s)
		}
	}
}

func TestSelectionAwtrixVersionAndWebUpdate(t *testing.T) {
	aw := []USBAppChoice{USBAppAwtrix}
	cases := []struct {
		name string
		sel  Selection
		ok   bool
	}{
		{"version", Selection{USBApps: aw, AwtrixVersion: "v1.2.3"}, true},
		{"version without v", Selection{USBApps: aw, AwtrixVersion: "1.2.3"}, true},
		{"version without app", Selection{AwtrixVersion: "v1.2.3"}, false},
		{"version not semver", Selection{USBApps: aw, AwtrixVersion: "v1.2"}, false},
		{"version with suffix", Selection{USBApps: aw, AwtrixVersion: "v1.2.3-rc1"}, false},
		{"version path", Selection{USBApps: aw, AwtrixVersion: "../v1.2.3"}, false},
		{"web update on needs experimental", Selection{USBApps: aw, AwtrixWebUpdate: "on"}, false},
		{"web update on", Selection{USBApps: aw, AwtrixWebUpdate: "on", Experimental: true}, true},
		{"web update off", Selection{AwtrixWebUpdate: "off"}, true},
		{"web update bogus", Selection{AwtrixWebUpdate: "maybe"}, false},
	}
	for _, c := range cases {
		err := c.sel.Normalize().Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: error = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if v := (Selection{USBApps: aw, AwtrixVersion: "1.2.3"}).Normalize().AwtrixVersion; v != "v1.2.3" {
		t.Errorf("normalized version = %q", v)
	}
}

func TestPreviewPassesAwtrixVersionToResolver(t *testing.T) {
	r := newFake()
	sel := Selection{USBApps: []USBAppChoice{USBAppAwtrix}, AwtrixVersion: "1.2.3"}
	if _, err := PreviewSetup(context.Background(), sel, r, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r.lastTag != "v1.2.3" {
		t.Fatalf("resolver tag = %q", r.lastTag)
	}
}
