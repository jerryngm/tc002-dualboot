package installer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

type fakeResolver struct {
	calls map[string]int
	fail  error
}

func (f *fakeResolver) Awtrix(context.Context) (packages.Artifact, error) {
	f.calls["awtrix"]++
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

func TestPreviewAwtrixBothToolbox(t *testing.T) {
	r := newFake()
	sel := Selection{USBApp: USBAppAwtrix, Toolbox: ToolboxBoth}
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
	if internal != 1 || mcu != 0 {
		t.Fatalf("want 1 internal write and no MCU change, got %+v", p.Destinations)
	}
}

func TestPreviewMCUOnlyWhenExplicit(t *testing.T) {
	p, err := PreviewSetup(context.Background(), Selection{USBApp: USBAppAwtrix, MCUUpdate: true}, newFake(), time.Now())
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

func TestPreviewAtomicstackGated(t *testing.T) {
	if _, err := PreviewSetup(context.Background(), Selection{InternalApp: InternalAppAtomic}, newFake(), time.Now()); err == nil {
		t.Fatal("Atomicstack must require --experimental")
	}
	r := newFake()
	p, err := PreviewSetup(context.Background(), Selection{USBApp: USBAppAtomic, InternalApp: InternalAppAtomic, Experimental: true}, r, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.calls["atomicstack"] != 1 || len(p.Packages) != 1 {
		t.Fatalf("Atomicstack must resolve once: calls=%v packages=%d", r.calls, len(p.Packages))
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
}

func TestPreviewResolveFailure(t *testing.T) {
	r := newFake()
	r.fail = errors.New("network down")
	if _, err := PreviewSetup(context.Background(), Selection{USBApp: USBAppAwtrix}, r, time.Now()); err == nil {
		t.Fatal("want error")
	}
}

func TestSelectionValidateUnknown(t *testing.T) {
	for _, s := range []Selection{
		{USBApp: "x", InternalApp: InternalAppStock, Toolbox: ToolboxNeither},
		{USBApp: USBAppStock, InternalApp: "x", Toolbox: ToolboxNeither},
		{USBApp: USBAppStock, InternalApp: InternalAppStock, Toolbox: "x"},
	} {
		if err := s.Validate(); err == nil {
			t.Fatalf("want error for %+v", s)
		}
	}
}
