package gui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tc002-tool/internal/diskwriter"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/usbimage"
	"tc002-tool/internal/usbimage/usbimagetest"
)

var testStick = diskwriter.Disk{ID: "sdd", Path: "/dev/sdd", Size: 16008609792, Model: "Ultra", Serial: "4C53", Bus: "USB", Labels: []string{"UNTITLED"}}

type diskSeams struct {
	writes   []diskwriter.WriteRequest
	ejected  []string
	remount  string
	writeErr error
}

func fakeDisks(t *testing.T, gateOpen bool, disks ...diskwriter.Disk) *diskSeams {
	t.Helper()
	f := &diskSeams{remount: "/media/me/TC002BOOT"}
	saved := []any{diskList, diskProtection, diskWrite, diskRemount, diskEjectDisk, diskEjectVolume, embeddedUSBImage, pinnedUSBImage, writerGate, checkWrittenDrive}
	t.Cleanup(func() {
		diskList = saved[0].(func(context.Context) ([]diskwriter.Disk, error))
		diskProtection = saved[1].(func() diskwriter.Protection)
		diskWrite = saved[2].(func(context.Context, diskwriter.WriteRequest, func(diskwriter.Event)) (*diskwriter.Result, error))
		diskRemount = saved[3].(func(context.Context, diskwriter.Disk) (string, error))
		diskEjectDisk = saved[4].(func(context.Context, string) error)
		diskEjectVolume = saved[5].(func(context.Context, string) error)
		embeddedUSBImage = saved[6].(func() (*usbimage.Source, error))
		pinnedUSBImage = saved[7].(func() (usbimage.Pin, error))
		writerGate = saved[8].(func() diskwriter.Gate)
		checkWrittenDrive = saved[9].(func(string) error)
		customImage.clear()
	})
	diskList = func(context.Context) ([]diskwriter.Disk, error) { return disks, nil }
	diskProtection = func() diskwriter.Protection {
		return diskwriter.Protection{SystemMounts: []string{"/"}, Guards: []diskwriter.Guard{{Path: "/home/me", What: "your home folder"}}}
	}
	diskWrite = func(_ context.Context, req diskwriter.WriteRequest, on func(diskwriter.Event)) (*diskwriter.Result, error) {
		f.writes = append(f.writes, req)
		on(diskwriter.Event{Phase: diskwriter.PhaseWrite, Done: 1, Total: 2})
		if f.writeErr != nil {
			return nil, f.writeErr
		}
		return &diskwriter.Result{Written: 2, SHA256: strings.Repeat("c", 64), Image: usbimage.ImageName}, nil
	}
	diskRemount = func(context.Context, diskwriter.Disk) (string, error) { return f.remount, nil }
	diskEjectDisk = func(_ context.Context, id string) error { f.ejected = append(f.ejected, "disk:"+id); return nil }
	diskEjectVolume = func(_ context.Context, v string) error { f.ejected = append(f.ejected, "volume:"+v); return nil }
	embeddedUSBImage = func() (*usbimage.Source, error) {
		return &usbimage.Source{Name: usbimage.ImageName, Data: []byte("x"), SHA256: strings.Repeat("b", 64), Pinned: true}, nil
	}
	writerGate = func() diskwriter.Gate { return diskwriter.Gate{Open: gateOpen} }
	checkWrittenDrive = func(string) error { return nil }
	return f
}

func call(t *testing.T, h Handler, args any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return h(context.Background(), newSession(), raw)
}

func writeArgs(d diskwriter.Disk) map[string]any {
	return map[string]any{"disk": d.ID, "path": d.Path, "size": d.Size, "model": d.Model, "serial": d.Serial, "confirm": "ERASE", "imageSha256": strings.Repeat("b", 64)}
}

func TestListDrivesSplitsAndReportsGate(t *testing.T) {
	system := diskwriter.Disk{ID: "sda", Path: "/dev/sda", Size: 256e9, Model: "SSD", Bus: "SATA", Mounts: []string{"/"}}
	small := testStick
	small.ID, small.Size = "sde", 4e9
	fakeDisks(t, false, testStick, system, small)
	embeddedUSBImage = func() (*usbimage.Source, error) { return nil, usbimage.ErrPlaceholder }
	got, err := call(t, listDrives, nil)
	if err != nil {
		t.Fatal(err)
	}
	l := got.(driveListing)
	if l.Gate.Open || !strings.Contains(l.GateNote, "hardware verification") {
		t.Fatalf("gate: %+v %q", l.Gate, l.GateNote)
	}
	if l.Image.Available || !strings.Contains(l.Image.Problem, "does not include") {
		t.Fatalf("placeholder image: %+v", l.Image)
	}
	if len(l.Disks) != 2 || l.Disks[0].ID != "sdd" || l.Disks[0].SizeLabel != "16 GB" || l.Disks[0].Holds != "UNTITLED" || l.Disks[1].Warning == "" {
		t.Fatalf("eligible: %+v", l.Disks)
	}
	if len(l.Hidden) != 1 || l.Hidden[0].ID != "sda" || !strings.Contains(l.Hidden[0].Reason, "running system") {
		t.Fatalf("hidden: %+v", l.Hidden)
	}
	if l.ConfirmWord != "ERASE" || l.Elevation == "" || !strings.HasPrefix(l.DownloadURL, "https://") || !strings.HasSuffix(l.DownloadURL, "/"+usbimage.ImageName) {
		t.Fatalf("listing: %+v", l)
	}
	pinnedUSBImage = func() (usbimage.Pin, error) { return usbimage.Pin{}, usbimage.ErrPlaceholder }
	gotFallback, err := call(t, listDrives, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fb := gotFallback.(driveListing); fb.DownloadURL != defaultBootImageURL {
		t.Fatalf("fallback downloadUrl = %q, want %q", fb.DownloadURL, defaultBootImageURL)
	}
}

func TestWriteDriveRefusedWhileGated(t *testing.T) {
	f := fakeDisks(t, false, testStick)
	if _, err := call(t, writeDrive, writeArgs(testStick)); !errors.Is(err, diskwriter.ErrWriterGated) || len(f.writes) != 0 {
		t.Fatalf("gated: %v", err)
	}
}

func TestWriteDriveRefusesPlaceholderImage(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	embeddedUSBImage = func() (*usbimage.Source, error) { return nil, usbimage.ErrPlaceholder }
	if _, err := call(t, writeDrive, writeArgs(testStick)); !errors.Is(err, usbimage.ErrPlaceholder) || len(f.writes) != 0 {
		t.Fatalf("placeholder: %v", err)
	}
}

func TestWriteDriveChecksIdentitySafetyAndConfirmation(t *testing.T) {
	cases := map[string]func(map[string]any){
		"serial changed":  func(a map[string]any) { a["serial"] = "OTHER" },
		"size changed":    func(a map[string]any) { a["size"] = testStick.Size + 1 },
		"missing drive":   func(a map[string]any) { a["disk"] = "sdz" },
		"no confirmation": func(a map[string]any) { a["confirm"] = "YES" },
		"other image":     func(a map[string]any) { a["imageSha256"] = strings.Repeat("d", 64) },
		"no image digest": func(a map[string]any) { delete(a, "imageSha256") },
		"home on drive":   func(a map[string]any) { a["disk"] = "home" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			homeDisk := testStick
			homeDisk.ID, homeDisk.Mounts = "home", []string{"/home/me/.."}
			f := fakeDisks(t, true, testStick, homeDisk)
			args := writeArgs(testStick)
			mutate(args)
			if _, err := call(t, writeDrive, args); err == nil || len(f.writes) != 0 {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
}

func TestWriteDriveSuccessRemountsAndChecksVolume(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	var checked string
	checkWrittenDrive = func(v string) error { checked = v; return nil }
	s := newSession()
	raw, _ := json.Marshal(writeArgs(testStick))
	got, err := writeDrive(context.Background(), s, raw)
	if err != nil {
		t.Fatal(err)
	}
	res := got.(driveWriteResult)
	if res.Volume != f.remount || checked != f.remount || res.Problem != "" || res.Disk != "sdd" || res.Name != "Ultra" {
		t.Fatalf("result %+v (checked %q)", res, checked)
	}
	if len(f.writes) != 1 || f.writes[0].Disk.Serial != "4C53" || f.writes[0].ImagePath != "" || len(f.writes[0].Protect) == 0 {
		t.Fatalf("write request %+v", f.writes)
	}
	var steps []string
	for _, e := range s.events {
		if p, ok := e.Data.(installer.ProgressEvent); ok {
			steps = append(steps, p.Step)
		}
	}
	if strings.Join(steps, ",") != "WRITE,OPEN,OPEN" {
		t.Fatalf("progress steps %v", steps)
	}
}

func TestWriteDriveReportsUnsupportedVolume(t *testing.T) {
	fakeDisks(t, true, testStick)
	checkWrittenDrive = func(string) error { return installer.ErrUnsupportedMedia }
	got, err := call(t, writeDrive, writeArgs(testStick))
	if err != nil {
		t.Fatal(err)
	}
	if res := got.(driveWriteResult); res.Problem == "" || res.Volume == "" {
		t.Fatalf("result %+v", res)
	}
}

func TestWriteDrivePassesUnusableError(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	f.writeErr = &diskwriter.UnusableError{Err: errors.New("writing was cancelled")}
	_, err := call(t, writeDrive, writeArgs(testStick))
	if err == nil || !strings.Contains(err.Error(), diskwriter.UnusableNote) {
		t.Fatalf("unusable: %v", err)
	}
}

func TestCustomImageApprovalFlow(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	compressed, _ := usbimagetest.Image(t, 1<<20, usbimage.BootLabel)
	got, err := call(t, chooseDriveImage, map[string]any{"name": `C:\images\my.img.xz`, "data": compressed})
	if err != nil {
		t.Fatal(err)
	}
	v := got.(*imageView)
	if v.Name != "my.img.xz" || v.SHA256 != usbimage.Digest(compressed) || !v.Custom || v.ImageSize != 1<<20 {
		t.Fatalf("custom image view %+v", v)
	}
	path, _, ok := customImage.get()
	if !ok {
		t.Fatal("custom image not kept")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("custom image file: %v %v", info, err)
	}
	args := writeArgs(testStick)
	args["custom"] = true
	// The digest shown for the built-in image does not approve the custom one.
	if _, err := call(t, writeDrive, args); err == nil || len(f.writes) != 0 {
		t.Fatalf("custom write approved with another digest: %v", err)
	}
	args["imageSha256"] = strings.ToUpper(usbimage.Digest(compressed))
	if _, err := call(t, writeDrive, args); err != nil {
		t.Fatal(err)
	}
	if f.writes[0].ImagePath != path || f.writes[0].ImageSHA256 != usbimage.Digest(compressed) {
		t.Fatalf("custom write request %+v", f.writes[0])
	}
	if _, _, ok := customImage.get(); ok {
		t.Fatal("custom image kept after a successful write")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("custom image file not removed: %v", err)
	}
	if _, err := call(t, writeDrive, args); err == nil {
		t.Fatal("custom write without an approved image")
	}
}

func TestCustomImageRemovedAfterFailedWrite(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	f.writeErr = &diskwriter.UnusableError{Err: errors.New("I/O error")}
	compressed, _ := usbimagetest.Image(t, 1<<20, usbimage.BootLabel)
	if _, err := call(t, chooseDriveImage, map[string]any{"name": "my.img.xz", "data": compressed}); err != nil {
		t.Fatal(err)
	}
	path, _, _ := customImage.get()
	args := writeArgs(testStick)
	args["custom"], args["imageSha256"] = true, usbimage.Digest(compressed)
	if _, err := call(t, writeDrive, args); err == nil {
		t.Fatal("failed write reported success")
	}
	if _, _, ok := customImage.get(); ok {
		t.Fatal("custom image kept after a failed write")
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("custom image folder not removed: %v", err)
	}
}

func TestCustomImageCleanedOnShutdown(t *testing.T) {
	fakeDisks(t, true, testStick)
	compressed, _ := usbimagetest.Image(t, 1<<20, usbimage.BootLabel)
	if _, err := call(t, chooseDriveImage, map[string]any{"name": "my.img.xz", "data": compressed}); err != nil {
		t.Fatal(err)
	}
	path, _, _ := customImage.get()
	s, err := NewServer(0, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("custom image folder left after shutdown: %v", err)
	}
}

func TestCustomImageInspectionHonoursCancel(t *testing.T) {
	fakeDisks(t, true, testStick)
	compressed, _ := usbimagetest.Image(t, 1<<20, usbimage.BootLabel)
	raw, _ := json.Marshal(map[string]any{"name": "my.img.xz", "data": compressed})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := chooseDriveImage(ctx, newSession(), raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled inspection: %v", err)
	}
	if _, _, ok := customImage.get(); ok {
		t.Fatal("image kept after a cancelled inspection")
	}
}

func TestDriveWriteIsCriticalWithTypedStop(t *testing.T) {
	f := fakeDisks(t, true, testStick)
	s := newSession()
	var plain, typed error
	var active bool
	diskWrite = func(_ context.Context, req diskwriter.WriteRequest, _ func(diskwriter.Event)) (*diskwriter.Result, error) {
		f.writes = append(f.writes, req)
		active, _, _ = s.criticalState()
		plain, typed = s.requestCancel(""), s.requestCancel(StopWord)
		return &diskwriter.Result{Written: 2, SHA256: strings.Repeat("c", 64), Image: usbimage.ImageName}, nil
	}
	raw, _ := json.Marshal(writeArgs(testStick))
	if _, err := writeDrive(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	if !active || !errors.Is(plain, errCancelRefused) || typed != nil {
		t.Fatalf("during the write: critical %v, plain cancel %v, typed stop %v", active, plain, typed)
	}
	if active, _, _ := s.criticalState(); active {
		t.Fatal("critical state outlived the write")
	}
}

func TestCustomImageRejectsOtherImages(t *testing.T) {
	fakeDisks(t, true, testStick)
	other, _ := usbimagetest.Image(t, 1<<20, "RASPIFIRM")
	if _, err := call(t, chooseDriveImage, map[string]any{"name": "x.img.xz", "data": other}); !errors.Is(err, usbimage.ErrNotTC002Image) {
		t.Fatalf("non-TC002 image: %v", err)
	}
	if _, _, ok := customImage.get(); ok {
		t.Fatal("rejected image kept")
	}
	if _, err := call(t, chooseDriveImage, map[string]any{"name": "big", "data": make([]byte, maxUploadImage+1)}); err == nil {
		t.Fatal("oversized image accepted")
	}
}

func TestEjectDrive(t *testing.T) {
	f := fakeDisks(t, true)
	if _, err := call(t, ejectDrive, map[string]string{"disk": "sdd"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, ejectDrive, map[string]string{"volume": "/media/me/TC002BOOT"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, ejectDrive, map[string]string{}); err == nil {
		t.Fatal("eject without a target")
	}
	if strings.Join(f.ejected, ",") != "disk:sdd,volume:/media/me/TC002BOOT" {
		t.Fatalf("ejected %v", f.ejected)
	}
}
