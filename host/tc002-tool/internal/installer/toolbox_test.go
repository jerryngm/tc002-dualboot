package installer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"tc002-tool/internal/installer/installertest"
	"tc002-tool/internal/installer/packages"
)

// toolboxFixture is a synthetic reviewed nshbox release served offline.
type toolboxFixture struct {
	mock  *installertest.MockTransport
	bin   []byte
	opts  ToolboxOptions
	http  *fakeHTTP
	dials int
}

func newToolboxFixture(t *testing.T) *toolboxFixture {
	t.Helper()
	bin := []byte("\x7fELF-synthetic-nshbox-arm32")
	pin := packages.NshboxPinned
	pin.Size, pin.SHA256 = int64(len(bin)), shaHex(bin)
	f := &toolboxFixture{mock: installertest.NewMockTransport(), bin: bin, http: &fakeHTTP{bodies: map[string][]byte{nshboxURL: bin}}}
	f.opts = ToolboxOptions{Pin: pin, Resolver: newFake(), Client: f.http}
	return f
}

func (f *toolboxFixture) installer() *Installer {
	return New(Config{Addr: "192.168.1.50", LoadAssets: installertest.FakeAssets,
		Dial: func(context.Context, string) (Transport, error) { f.dials++; return f.mock, nil }})
}

func (f *toolboxFixture) ran(prefix string) bool {
	for _, c := range f.mock.Commands {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestInstallToolboxVerifiesBeforeRename(t *testing.T) {
	f := newToolboxFixture(t)
	res, err := f.installer().InstallToolbox(context.Background(), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Replaced || !res.State.Installed || res.State.Kind != ToolboxFile || res.State.SHA256 != shaHex(f.bin) {
		t.Fatalf("result %+v", res)
	}
	if string(f.mock.Pushed[installertest.ToolboxPath]) != string(f.bin) {
		t.Fatal("nshbox not at /data/bin/nshbox")
	}
	if _, left := f.mock.Pushed[stockToolboxTemp]; left {
		t.Fatal("temporary upload left behind")
	}
	if len(f.mock.PushedPaths) != 2 || f.mock.PushedPaths[1] != stockToolboxTemp {
		t.Fatalf("pushed %v: nshbox must be uploaded under the temporary name only", f.mock.PushedPaths)
	}
	verify, rename := -1, -1
	for i, c := range f.mock.Commands {
		switch {
		case c == "sha256sum "+stockToolboxTemp:
			verify = i
		case strings.HasPrefix(c, "mv -f "+stockToolboxTemp+" "+StockToolboxPath):
			rename = i
		case strings.Contains(c, "nshbox install"), strings.HasPrefix(c, "ln "):
			t.Fatalf("must not create applet links: %q", c)
		}
	}
	if verify < 0 || rename < verify {
		t.Fatalf("verify at %d, rename at %d: %v", verify, rename, f.mock.Commands)
	}
	if !f.ran("chmod 0755 " + stockToolboxTemp) {
		t.Fatal("nshbox was not made executable")
	}
}

func TestInstallToolboxReadbackMismatchKeepsOldName(t *testing.T) {
	f := newToolboxFixture(t)
	f.mock.CorruptRemoteSHA = stockToolboxTemp
	_, err := f.installer().InstallToolbox(context.Background(), f.opts)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("want a digest mismatch, got %v", err)
	}
	if f.ran("mv -f ") {
		t.Fatal("an unverified upload was renamed into place")
	}
	if _, ok := f.mock.Pushed[installertest.ToolboxPath]; ok {
		t.Fatal("/data/bin/nshbox was created")
	}
	if _, ok := f.mock.Pushed[stockToolboxTemp]; ok {
		t.Fatal("the failed upload was not removed")
	}
}

func TestToolboxRefusesSoftboot(t *testing.T) {
	for name, op := range map[string]func(*Installer, ToolboxOptions) error{
		"install": func(in *Installer, o ToolboxOptions) error {
			_, err := in.InstallToolbox(context.Background(), o)
			return err
		},
		"remove": func(in *Installer, o ToolboxOptions) error {
			_, err := in.RemoveToolbox(context.Background(), o)
			return err
		},
		"status": func(in *Installer, o ToolboxOptions) error {
			_, err := in.ToolboxStatus(context.Background(), o)
			return err
		},
	} {
		f := newToolboxFixture(t)
		f.mock.StatusBefore.Softboot = true
		if err := op(f.installer(), f.opts); !errors.Is(err, ErrSoftbootActive) {
			t.Errorf("%s: want ErrSoftbootActive, got %v", name, err)
		}
		if f.mock.Wrote() || f.ran("d=") {
			t.Errorf("%s: touched /data under softboot: %v", name, f.mock.Commands)
		}
	}
}

func TestRemoveToolboxRefusesLinkAndForeignFile(t *testing.T) {
	f := newToolboxFixture(t)
	f.mock.Links[installertest.ToolboxPath] = true
	if _, err := f.installer().RemoveToolbox(context.Background(), f.opts); !errors.Is(err, ErrToolboxNotOurs) || !strings.Contains(err.Error(), "link") {
		t.Fatalf("link: %v", err)
	}
	if f.mock.Wrote() {
		t.Fatalf("link touched: %v", f.mock.Commands)
	}

	f = newToolboxFixture(t)
	f.mock.Pushed[installertest.ToolboxPath] = []byte("someone else's nshbox")
	if _, err := f.installer().RemoveToolbox(context.Background(), f.opts); !errors.Is(err, ErrToolboxNotOurs) {
		t.Fatalf("foreign file: %v", err)
	}
	if f.ran("rm -f " + StockToolboxPath) {
		t.Fatal("foreign file removed")
	}
}

func TestRemoveToolboxDeletesReviewedFile(t *testing.T) {
	f := newToolboxFixture(t)
	f.mock.Pushed[installertest.ToolboxPath] = f.bin
	res, err := f.installer().RemoveToolbox(context.Background(), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.State.Kind != ToolboxMissing {
		t.Fatalf("result %+v", res)
	}
	if _, ok := f.mock.Pushed[installertest.ToolboxPath]; ok {
		t.Fatal("still present")
	}
	// Removing again is a no-op.
	res, err = f.installer().RemoveToolbox(context.Background(), f.opts)
	if err != nil || res.Changed {
		t.Fatalf("second remove: %+v %v", res, err)
	}
}

func TestInstallToolboxIdempotentAndRefusesLinks(t *testing.T) {
	f := newToolboxFixture(t)
	f.mock.Pushed[installertest.ToolboxPath] = f.bin
	res, err := f.installer().InstallToolbox(context.Background(), f.opts)
	if err != nil || res.Changed || !res.State.Installed {
		t.Fatalf("already installed: %+v %v", res, err)
	}
	if f.mock.Wrote() {
		t.Fatal("rewrote an installed nshbox")
	}

	for _, link := range []string{installertest.ToolboxPath, installertest.ToolboxDir} {
		f = newToolboxFixture(t)
		f.mock.Links[link] = true
		if _, err := f.installer().InstallToolbox(context.Background(), f.opts); err == nil {
			t.Fatalf("%s link: install accepted", link)
		}
		if f.mock.Wrote() {
			t.Fatalf("%s link: wrote %v", link, f.mock.Commands)
		}
	}
}

func TestInstallToolboxReplacesOlderFile(t *testing.T) {
	f := newToolboxFixture(t)
	f.mock.Pushed[installertest.ToolboxPath] = []byte("nshbox-0.8")
	res, err := f.installer().InstallToolbox(context.Background(), f.opts)
	if err != nil || !res.Changed || !res.Replaced {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestInstallToolboxBadDownloadNeverConnects(t *testing.T) {
	f := newToolboxFixture(t)
	f.http.bodies[nshboxURL] = []byte("\x7fELF-tampered-nshbox-arm32!")[:len(f.bin)]
	if _, err := f.installer().InstallToolbox(context.Background(), f.opts); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
	f.http.bodies[nshboxURL] = f.bin
	other := f.opts
	// A resolver reporting a release other than the reviewed one is refused.
	other.Resolver = pinnedAs{packages.NshboxPinned}
	if _, err := f.installer().InstallToolbox(context.Background(), other); !errors.Is(err, packages.ErrDigestMismatch) {
		t.Fatalf("resolved identity mismatch: %v", err)
	}
	if f.dials != 0 {
		t.Fatalf("connected %d times after a bad download", f.dials)
	}
}

// pinnedAs resolves every pin to the identity of p.
type pinnedAs struct{ p packages.Pinned }

func (pinnedAs) Awtrix(context.Context, string) (packages.Artifact, error) {
	return packages.Artifact{}, errors.New("unused")
}
func (r pinnedAs) Pinned(context.Context, packages.Pinned) (packages.Artifact, error) {
	return packages.PinnedArtifact(r.p), nil
}

func TestToolboxStatusReportsState(t *testing.T) {
	f := newToolboxFixture(t)
	st, err := f.installer().ToolboxStatus(context.Background(), f.opts)
	if err != nil || st.Installed || st.Kind != ToolboxMissing || st.Tag != packages.NshboxPinned.Tag || st.Path != StockToolboxPath {
		t.Fatalf("missing: %+v %v", st, err)
	}
	f.mock.Pushed[installertest.ToolboxPath] = f.bin
	f.mock.MissingSha256sum = true // read back instead
	st, err = f.installer().ToolboxStatus(context.Background(), f.opts)
	if err != nil || !st.Installed || st.SHA256 != shaHex(f.bin) {
		t.Fatalf("installed: %+v %v", st, err)
	}
	if f.mock.Wrote() {
		t.Fatal("status wrote to the clock")
	}
}
