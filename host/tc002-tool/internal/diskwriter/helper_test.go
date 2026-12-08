package diskwriter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/usbimage"
	"github.com/awtrix-weather/tc002-tool/internal/usbimage/usbimagetest"
)

// fakeDevice is a temp file standing in for a whole disk.
type fakeDevice struct {
	*os.File
	mu       sync.Mutex
	offsets  []int64
	onWrite  func(n int)
	corrupt  bool
	writeErr error
	closed   bool
}

func (d *fakeDevice) Write(p []byte) (int, error) {
	off, _ := d.File.Seek(0, io.SeekCurrent)
	d.mu.Lock()
	d.offsets = append(d.offsets, off)
	n := len(d.offsets)
	d.mu.Unlock()
	if d.onWrite != nil {
		d.onWrite(n)
	}
	if d.writeErr != nil && n > 1 {
		return 0, d.writeErr
	}
	return d.File.Write(p)
}

func (d *fakeDevice) Read(p []byte) (int, error) {
	n, err := d.File.Read(p)
	if d.corrupt && n > 600 {
		p[600] ^= 0xFF
	}
	return n, err
}

func (d *fakeDevice) Close() error {
	d.closed = true
	return d.File.Close()
}

func (d *fakeDevice) writeOffsets() []int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]int64(nil), d.offsets...)
}

type fakePlatform struct {
	disks        []Disk
	afterUnmount []Disk
	afterOpen    []Disk
	sameDevErr   error
	dev          *fakeDevice
	devSize      int64
	unmounted    bool
	released     bool
	opened       bool
	prot         Protection
}

func (p *fakePlatform) List(context.Context) ([]Disk, error) {
	if p.opened && p.afterOpen != nil {
		return p.afterOpen, nil
	}
	if p.unmounted && p.afterUnmount != nil {
		return p.afterUnmount, nil
	}
	return p.disks, nil
}
func (p *fakePlatform) Protection([]string) Protection { return p.prot }
func (p *fakePlatform) Unmount(context.Context, Disk) (func(), error) {
	p.unmounted = true
	return func() { p.released = true }, nil
}
func (p *fakePlatform) Open(_ context.Context, d Disk) (Device, int64, error) {
	p.opened = true
	size := p.devSize
	if size == 0 {
		size = d.Size
	}
	return p.dev, size, nil
}
func (p *fakePlatform) SameDevice(Device, Disk) error { return p.sameDevErr }
func (p *fakePlatform) DropCache(Device) error        { return nil }
func (p *fakePlatform) Reread(Device)                 {}

var stick = Disk{ID: "sdd", Path: "/dev/sdd", Size: 16008609792, Model: "Ultra", Serial: "4C53", Bus: "USB", Mounts: []string{"/media/me/UNTITLED"}}

func newFakeDevice(t *testing.T) *fakeDevice {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "disk"))
	if err != nil {
		t.Fatal(err)
	}
	// Old contents the write must replace.
	if _, err := f.Write(bytes.Repeat([]byte{0xAB}, 4<<20)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return &fakeDevice{File: f}
}

// customImage writes a compressed image to a temp file and returns a job for
// it, approved with its current digest.
func customImage(t *testing.T, size int, label string) (job, []byte) {
	t.Helper()
	compressed, raw := usbimagetest.Image(t, size, label)
	path := filepath.Join(t.TempDir(), "custom.img.xz")
	if err := os.WriteFile(path, compressed, 0o600); err != nil {
		t.Fatal(err)
	}
	return job{expect: stick.Identity(), image: path, imageSHA: usbimage.Digest(compressed), confirm: ConfirmWord}, raw
}

func noProgress(string, int64, int64) {}

func TestRunJobWritesAndVerifies(t *testing.T) {
	j, raw := customImage(t, 3<<20+512, usbimage.BootLabel)
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	var phases []string
	res, err := runJob(context.Background(), j, true, p, func(phase string, done, total int64) {
		if len(phases) == 0 || phases[len(phases)-1] != phase {
			phases = append(phases, phase)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Written != int64(len(raw)) || res.SHA256 != usbimage.Digest(raw) || res.Image != "custom.img.xz" {
		t.Fatalf("unexpected result %+v", res)
	}
	got, err := os.ReadFile(p.dev.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(raw)], raw) {
		t.Fatal("device does not hold the image")
	}
	if !p.unmounted || !p.released || !p.dev.closed {
		t.Fatalf("unmount/release/close not done: %+v", p)
	}
	if strings.Join(phases, ",") != "prepare,write,verify" {
		t.Fatalf("phases %v", phases)
	}
	offsets := p.dev.writeOffsets()
	if offsets[len(offsets)-1] != 0 || offsets[0] != chunkSize {
		t.Fatalf("the partition table must be written last: offsets %v", offsets)
	}
}

func TestRunJobRefusesWhenGateClosed(t *testing.T) {
	j, _ := customImage(t, 1<<20, usbimage.BootLabel)
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	if _, err := runJob(context.Background(), j, false, p, noProgress); !errors.Is(err, ErrWriterGated) || p.unmounted {
		t.Fatalf("closed gate: %v", err)
	}
}

func TestRunJobRefusesPlaceholderImage(t *testing.T) {
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	j := job{expect: stick.Identity(), confirm: ConfirmWord}
	if _, err := runJob(context.Background(), j, true, p, noProgress); !errors.Is(err, usbimage.ErrPlaceholder) || p.unmounted {
		t.Fatalf("placeholder image: %v", err)
	}
}

func TestRunJobRefusesCustomImageTamperedAfterApproval(t *testing.T) {
	j, _ := customImage(t, 1<<20, usbimage.BootLabel)
	other, _ := usbimagetest.Image(t, 1<<20, usbimage.BootLabel+"X")
	if err := os.WriteFile(j.image, other, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	if _, err := runJob(context.Background(), j, true, p, noProgress); !errors.Is(err, usbimage.ErrDigestMismatch) || p.unmounted || p.opened {
		t.Fatalf("tampered image: %v", err)
	}
}

func TestRunJobRefusesNonTC002Image(t *testing.T) {
	j, _ := customImage(t, 1<<20, "BOOT")
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	if _, err := runJob(context.Background(), j, true, p, noProgress); !errors.Is(err, usbimage.ErrNotTC002Image) || p.unmounted {
		t.Fatalf("non-TC002BOOT image: %v", err)
	}
}

func TestCustomImageLargerThanDiskIsRefusedBeforeWriting(t *testing.T) {
	compressed, _ := usbimagetest.Image(t, 3<<20, usbimage.BootLabel)
	// The helper inspects with the target size as the limit...
	if _, err := usbimage.Inspect(context.Background(), compressed, 2<<20, nil); !errors.Is(err, usbimage.ErrTooLarge) {
		t.Fatalf("Inspect: %v", err)
	}
	// ...and the writer refuses an image that does not fit the device.
	info, err := usbimage.Inspect(context.Background(), compressed, 4<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	dev := newFakeDevice(t)
	r, _ := usbimage.NewReader(compressed)
	if err := writeAndVerify(context.Background(), dev, r, info, 2<<20, nil, noProgress); !errors.Is(err, usbimage.ErrTooLarge) || len(dev.writeOffsets()) != 0 {
		t.Fatalf("writeAndVerify: %v (writes %v)", err, dev.writeOffsets())
	}
}

func TestRunJobRechecksIdentityBeforeOpen(t *testing.T) {
	j, _ := customImage(t, 1<<20, usbimage.BootLabel)
	swapped := stick
	swapped.Serial = "OTHER"
	swapped.Mounts = nil
	p := &fakePlatform{disks: []Disk{stick}, afterUnmount: []Disk{swapped}, dev: newFakeDevice(t)}
	if _, err := runJob(context.Background(), j, true, p, noProgress); !errors.Is(err, ErrIdentityChanged) || p.opened || !p.released {
		t.Fatalf("swapped drive: %v (opened %v released %v)", err, p.opened, p.released)
	}
}

func TestRunJobRechecksIdentityAfterOpen(t *testing.T) {
	// A password dialog inside Open can stay up while the stick is swapped
	// for one the OS gives the same name.
	sameName := stick
	sameName.Mounts = nil
	sameName.Serial = "OTHER"
	unplugged := []Disk{}
	internal := sameName
	internal.Serial, internal.Internal = stick.Serial, true
	cases := map[string]*fakePlatform{
		"another stick at the same path": {afterOpen: []Disk{sameName}},
		"stick unplugged":                {afterOpen: unplugged},
		"now reported internal":          {afterOpen: []Disk{internal}},
		"descriptor is another device":   {sameDevErr: fmt.Errorf("%w (the opened device is not /dev/sdd)", ErrIdentityChanged)},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			j, _ := customImage(t, 1<<20, usbimage.BootLabel)
			p.disks, p.dev = []Disk{stick}, newFakeDevice(t)
			_, err := runJob(context.Background(), j, true, p, noProgress)
			if err == nil || !p.opened || len(p.dev.writeOffsets()) != 0 || !p.dev.closed {
				t.Fatalf("accepted or wrote: %v (writes %v)", err, p.dev.writeOffsets())
			}
			var unusable *UnusableError
			if errors.As(err, &unusable) {
				t.Fatalf("nothing was written, but the error says the drive is unusable: %v", err)
			}
		})
	}
}

func TestRunJobRefusesUnsafeDisks(t *testing.T) {
	cases := map[string]func(*Disk, *job){
		"system disk":       func(d *Disk, _ *job) { d.System = true },
		"root mount":        func(d *Disk, _ *job) { d.Mounts = []string{"/"} },
		"internal":          func(d *Disk, _ *job) { d.Internal = true },
		"sd reader":         func(d *Disk, _ *job) { d.Bus = "SD" },
		"too small":         func(d *Disk, j *job) { d.Size = 512e6; j.expect.Size = d.Size },
		"wrong size":        func(_ *Disk, j *job) { j.expect.Size++ },
		"wrong model":       func(_ *Disk, j *job) { j.expect.Model = "Other" },
		"no confirmation":   func(_ *Disk, j *job) { j.confirm = "yes" },
		"home on the drive": func(d *Disk, j *job) { j.protect = []string{"/media/me/UNTITLED/home"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			j, _ := customImage(t, 1<<20, usbimage.BootLabel)
			d := stick
			mutate(&d, &j)
			p := &fakePlatform{disks: []Disk{d}, dev: newFakeDevice(t), prot: Protection{SystemMounts: linuxSystemMounts}}
			if len(j.protect) > 0 {
				p.prot.Guards = []Guard{{j.protect[0], "a folder this app protects"}}
			}
			if _, err := runJob(context.Background(), j, true, p, noProgress); err == nil || p.unmounted || p.opened {
				t.Fatalf("accepted (%v)", err)
			}
		})
	}
}

func TestRunJobRefusesDeviceSizeMismatch(t *testing.T) {
	j, _ := customImage(t, 1<<20, usbimage.BootLabel)
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t), devSize: stick.Size - 4096}
	if _, err := runJob(context.Background(), j, true, p, noProgress); !errors.Is(err, ErrIdentityChanged) || len(p.dev.writeOffsets()) != 0 {
		t.Fatalf("size mismatch: %v", err)
	}
}

func TestReadbackMismatchFailsWithoutRetry(t *testing.T) {
	j, _ := customImage(t, 2<<20, usbimage.BootLabel)
	dev := newFakeDevice(t)
	dev.corrupt = true
	p := &fakePlatform{disks: []Disk{stick}, dev: dev}
	_, err := runJob(context.Background(), j, true, p, noProgress)
	var unusable *UnusableError
	if !errors.Is(err, ErrVerifyMismatch) || !errors.As(err, &unusable) || !strings.Contains(err.Error(), UnusableNote) {
		t.Fatalf("readback mismatch: %v", err)
	}
	if n := len(dev.writeOffsets()); n != 2 {
		t.Fatalf("expected exactly one pass of 2 writes, got %d", n)
	}
}

func TestWriteErrorLeavesDriveUnusable(t *testing.T) {
	j, _ := customImage(t, 3<<20, usbimage.BootLabel)
	dev := newFakeDevice(t)
	dev.writeErr = errors.New("I/O error")
	p := &fakePlatform{disks: []Disk{stick}, dev: dev}
	_, err := runJob(context.Background(), j, true, p, noProgress)
	var unusable *UnusableError
	if !errors.As(err, &unusable) {
		t.Fatalf("write error: %v", err)
	}
}

func TestCancelMidWriteReportsUnusableDrive(t *testing.T) {
	j, _ := customImage(t, 4<<20, usbimage.BootLabel)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev := newFakeDevice(t)
	dev.onWrite = func(n int) {
		if n == 1 {
			cancel()
		}
	}
	p := &fakePlatform{disks: []Disk{stick}, dev: dev}
	_, err := runJob(ctx, j, true, p, noProgress)
	var unusable *UnusableError
	if !errors.As(err, &unusable) || !strings.Contains(err.Error(), "cancelled") || !strings.Contains(err.Error(), UnusableNote) {
		t.Fatalf("cancel mid-write: %v", err)
	}
}

func TestCancelBeforeWriteChangesNothing(t *testing.T) {
	j, _ := customImage(t, 2<<20, usbimage.BootLabel)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	if _, err := runJob(ctx, j, true, p, noProgress); !errors.Is(err, ErrCancelled) || len(p.dev.writeOffsets()) != 0 {
		t.Fatalf("cancel before write: %v", err)
	}
}

func TestAlignedBuffer(t *testing.T) {
	for i := 0; i < 8; i++ {
		b := alignedBuffer(chunkSize)
		if len(b) != chunkSize || cap(b) != chunkSize || addr(b)%alignment != 0 {
			t.Fatalf("buffer not aligned: len %d cap %d addr %x", len(b), cap(b), addr(b))
		}
	}
}

func TestHelperArgsRoundTrip(t *testing.T) {
	token, _ := newToken()
	d := stick
	d.Model = `SanDisk "Ultra" 3.0`
	req := WriteRequest{Disk: d, Confirm: "16 GB", ImagePath: "/tmp/a b.img.xz", ImageSHA256: strings.Repeat("a", 64), Protect: []string{"/home/me", "/opt/app"}}
	j, err := parseHelperArgs(helperArgs(req, 5555, token, GateSpikeValue))
	if err != nil {
		t.Fatal(err)
	}
	if j.expect != d.Identity() || j.confirm != "16 GB" || j.image != req.ImagePath || j.imageSHA != req.ImageSHA256 ||
		strings.Join(j.protect, "|") != "/home/me|/opt/app" || j.port != 5555 || j.token != token || j.spikeGate != GateSpikeValue {
		t.Fatalf("round trip lost data: %+v", j)
	}
	for _, bad := range [][]string{
		helperArgs(req, 0, token, ""),
		helperArgs(req, 5555, "short", ""),
		helperArgs(WriteRequest{Disk: d, ImagePath: "/x"}, 5555, token, ""),
		append(helperArgs(req, 5555, token, ""), "extra"),
		{"--token", token, "--port", "1"},
	} {
		if _, err := parseHelperArgs(bad); err == nil {
			t.Errorf("parseHelperArgs(%q) accepted", bad)
		}
	}
}

func TestWriterGate(t *testing.T) {
	t.Setenv(GateEnv, "")
	if WriterGate().Open {
		t.Fatal("gate open without a build or run-time setting")
	}
	t.Setenv(GateEnv, "yes")
	if WriterGate().Open {
		t.Fatal("gate opened by a wrong value")
	}
	t.Setenv(GateEnv, GateSpikeValue)
	if g := WriterGate(); !g.Open || g.Source != "spike" {
		t.Fatalf("spike gate: %+v", g)
	}
	t.Setenv(GateEnv, "")
	old := buildGate
	buildGate = GateBuildValue
	defer func() { buildGate = old }()
	if g := WriterGate(); !g.Open || g.Source != "build" {
		t.Fatalf("build gate: %+v", g)
	}
}

func TestWaitForVolume(t *testing.T) {
	calls := 0
	v, err := waitForVolume(context.Background(), time.Second, time.Millisecond, func(int) (string, error) {
		calls++
		if calls < 3 {
			return "", nil
		}
		return "/Volumes/TC002BOOT", nil
	})
	if err != nil || v != "/Volumes/TC002BOOT" || calls != 3 {
		t.Fatalf("waitForVolume: %q %v after %d calls", v, err, calls)
	}
	_, err = waitForVolume(context.Background(), 20*time.Millisecond, 5*time.Millisecond, func(int) (string, error) { return "", errors.New("lsblk failed") })
	if err == nil || !strings.Contains(err.Error(), "did not appear") || !strings.Contains(err.Error(), "lsblk failed") {
		t.Fatalf("timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitForVolume(ctx, time.Second, 10*time.Millisecond, func(int) (string, error) { return "", nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestBootVolumeParsers(t *testing.T) {
	mount, id, err := bootVolumeFromDiskutil(fixture(t, "darwin", "list-disk4-written.plist"))
	if err != nil || mount != "/Volumes/TC002BOOT" || id != "disk4s1" {
		t.Fatalf("diskutil: %q %q %v", mount, id, err)
	}
	mount, dev, err := bootVolumeFromLsblk(fixture(t, "linux", "lsblk-sdd-written.json"))
	if err != nil || mount != "" || dev != "/dev/sdd1" {
		t.Fatalf("lsblk: %q %q %v", mount, dev, err)
	}
	parts, err := lsblkMountedPartitions(fixture(t, "linux", "lsblk-sdd-written.json"))
	if err != nil || strings.Join(parts, ",") != "/dev/sdd2" {
		t.Fatalf("mounted partitions: %v %v", parts, err)
	}
}

func TestDriveRoot(t *testing.T) {
	for in, want := range map[string]string{"E": `E:\`, "e:": `E:\`, "F:\\": `F:\`, "\x00": "", "\r\nG\r\n": `G:\`, "": "", "AB": "", `\\?\Volume{1}\`: ""} {
		if got := driveRoot(in); got != want {
			t.Errorf("driveRoot(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEjectRefusal(t *testing.T) {
	p := Protection{SystemMounts: linuxSystemMounts, Guards: []Guard{{"/media/me/APP/tc002-gui", "this app"}}}
	if ejectRefusal(stick, p) != "" {
		t.Fatal("plain stick refused")
	}
	app := stick
	app.Mounts = []string{"/media/me/APP"}
	internal := stick
	internal.Internal = true
	for _, d := range []Disk{app, internal} {
		if ejectRefusal(d, p) == "" {
			t.Fatalf("eject of %+v allowed", d)
		}
	}
}

func TestQuoting(t *testing.T) {
	got := shellJoin([]string{"/Applications/TC002 Setup.app/Contents/MacOS/tc002-gui", "--expect-model", `It's "x"`, "--port", "123"})
	want := `'/Applications/TC002 Setup.app/Contents/MacOS/tc002-gui' --expect-model 'It'\''s "x"' --port 123`
	if got != want {
		t.Fatalf("shellJoin = %s", got)
	}
	if s := appleScriptString(`a\b "c"`); s != `"a\\b \"c\""` {
		t.Fatalf("appleScriptString = %s", s)
	}
}
