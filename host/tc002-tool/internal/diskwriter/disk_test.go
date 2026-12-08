package diskwriter

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T, parts ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type expectation struct {
	eligible map[string]string // id -> warning
	hidden   map[string]string // id -> substring of the reason
}

func checkListing(t *testing.T, disks []Disk, p Protection, want expectation) Listing {
	t.Helper()
	l := Filter(disks, p)
	got := map[string]string{}
	for _, c := range l.Eligible {
		got[c.ID] = c.Warning
	}
	if len(got) != len(want.eligible) {
		t.Errorf("eligible = %v, want %v", got, want.eligible)
	}
	for id, warning := range want.eligible {
		if w, ok := got[id]; !ok || w != warning {
			t.Errorf("disk %s: eligible=%v warning=%q, want warning %q", id, ok, w, warning)
		}
	}
	hidden := map[string]string{}
	for _, h := range l.Hidden {
		hidden[h.ID] = h.Reason
	}
	if len(hidden) != len(want.hidden) {
		t.Errorf("hidden = %v, want %v", hidden, want.hidden)
	}
	for id, part := range want.hidden {
		if r, ok := hidden[id]; !ok || !strings.Contains(r, part) {
			t.Errorf("disk %s: hidden=%v reason %q, want it to contain %q", id, ok, r, part)
		}
	}
	return l
}

func darwinDisks(t *testing.T) []Disk {
	t.Helper()
	disks, err := parseDiskutil(fixture(t, "darwin", "list.plist"), func(id string) ([]byte, error) {
		return os.ReadFile(filepath.Join("testdata", "darwin", "info-"+id+".plist"))
	})
	if err != nil {
		t.Fatal(err)
	}
	return disks
}

func TestDarwinListing(t *testing.T) {
	disks := darwinDisks(t)
	p := Protection{
		SystemMounts: darwinSystemMounts,
		Guards: []Guard{
			{"/Volumes/Work/Users/me", "your home folder"},
			{"/Volumes/TC002 Setup/TC002 Setup.app/Contents/MacOS/tc002-gui", "this app"},
		},
	}
	l := checkListing(t, disks, p, expectation{
		eligible: map[string]string{"disk4": "", "disk9": SmallDiskWarning},
		hidden: map[string]string{
			"disk0": "Inside this computer",     // internal NVMe
			"disk2": "Holds the running system", // USB boot disk through its APFS container
			"disk6": "Holds your home folder",   // USB SSD holding the home folder
			"disk7": "Memory-card reader",       // built-in SD reader
			"disk8": "Too small",                // 512 MB stick
		},
	})
	stick := l.Eligible[0]
	if stick.Path != "/dev/disk4" || stick.Model != "SanDisk Ultra" || stick.Size != 16008609792 || stick.Bus != "USB" || !slices.Equal(stick.Labels, []string{"UNTITLED"}) {
		t.Fatalf("unexpected stick %+v", stick)
	}
	for _, d := range disks {
		if d.ID == "disk10" || d.ID == "disk3" || d.ID == "disk5" {
			t.Fatalf("disk image or synthesized container listed: %+v", d)
		}
	}
}

func TestDarwinUSBSerialsFromIoreg(t *testing.T) {
	serials, err := parseIoregUSBSerials(fixture(t, "darwin", "ioreg-usb.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if len(serials) != 1 || serials["disk4"] != "4C530001230512115034" {
		t.Fatalf("serials %v", serials)
	}
	disks := darwinDisks(t)
	applyUSBSerials(disks, serials)
	for _, d := range disks {
		want := ""
		if d.ID == "disk4" {
			want = "4C530001230512115034"
		}
		if d.Serial != want {
			t.Errorf("%s: serial %q, want %q", d.ID, d.Serial, want)
		}
	}
	if _, err := parseIoregUSBSerials([]byte("<plist><dict></dict></plist>")); err == nil {
		t.Fatal("a non-array ioreg document was accepted")
	}
}

func TestDarwinHidesDriveHoldingThisApp(t *testing.T) {
	p := Protection{SystemMounts: darwinSystemMounts, Guards: []Guard{{"/Volumes/KINGSTON/tc002-gui", "this app"}}}
	d, _ := Find(darwinDisks(t), "disk9")
	if r := Classify(d, p); !strings.Contains(r, "Holds this app") {
		t.Fatalf("drive holding the running binary: %q", r)
	}
}

func TestLinuxListing(t *testing.T) {
	disks, err := parseLsblk(fixture(t, "linux", "lsblk.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := Protection{SystemMounts: linuxSystemMounts, Guards: []Guard{{"/home/me", "your home folder"}}}
	checkListing(t, disks, p, expectation{
		eligible: map[string]string{"sdd": "", "sde": SmallDiskWarning},
		hidden: map[string]string{
			"sda":     "Holds the running system", // boot disk: / through dm-crypt, /boot/efi
			"sdb":     "Holds the running system", // USB SSD with /home
			"sdc":     "Too small",
			"sdf":     "No media",
			"mmcblk0": "Memory-card reader",
			"nvme0n1": "Not a USB disk (NVMe)", // internal NVMe
		},
	})
}

func TestLinuxHomeGuardOnRemovableMount(t *testing.T) {
	disks, err := parseLsblk(fixture(t, "linux", "lsblk.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := Protection{SystemMounts: linuxSystemMounts, Guards: []Guard{{"/media/me/UNTITLED/home/me", "your home folder"}}}
	d, _ := Find(disks, "sdd")
	if r := Classify(d, p); !strings.Contains(r, "your home folder") {
		t.Fatalf("stick holding the home folder: %q", r)
	}
}

func TestLinuxOldLsblkFormat(t *testing.T) {
	disks, err := parseLsblk(fixture(t, "linux", "lsblk-old.json"))
	if err != nil {
		t.Fatal(err)
	}
	l := checkListing(t, disks, Protection{SystemMounts: linuxSystemMounts}, expectation{
		eligible: map[string]string{"sdb": ""},
		hidden:   map[string]string{"sda": "running system", "sdc": "Read-only"},
	})
	if l.Eligible[0].Model != "Ultra" || !slices.Equal(l.Eligible[0].Mounts, []string{"/media/me/UNTITLED"}) {
		t.Fatalf("unexpected disk %+v", l.Eligible[0])
	}
}

func TestWindowsListing(t *testing.T) {
	disks, err := parseGetDisk(fixture(t, "windows", "get-disk.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := Protection{Windows: true, SystemMounts: []string{`C:\`}, Guards: []Guard{{`e:/Users/me`, "your home folder"}}}
	l := checkListing(t, disks, p, expectation{
		eligible: map[string]string{"5": "", "6": SmallDiskWarning},
		hidden: map[string]string{
			"0": "Holds the running system", // internal NVMe boot disk
			"1": "Not a USB disk (SATA)",
			"2": "Holds your home folder", // USB SSD holding the home folder
			"3": "Memory-card reader",
			"4": "Too small",
			"7": "Holds the running system", // Windows To Go boot disk
			"8": "Larger than 2 TiB",
		},
	})
	stick := l.Eligible[0]
	if stick.Path != `\\.\PhysicalDrive5` || stick.Serial != "4C530001230512115034" || !slices.Equal(stick.Mounts, []string{`F:\`}) ||
		!slices.Equal(stick.Volumes, []string{`\\?\Volume{55555555-0000-0000-0000-100000000000}\`}) {
		t.Fatalf("unexpected stick %+v", stick)
	}
}

func TestWindowsSingleDiskObject(t *testing.T) {
	disks, err := parseGetDisk([]byte("\xef\xbb\xbf" + `{"Number":4,"FriendlyName":"Stick","SerialNumber":" X1 ","Size":"16008609792","BusType":7,"IsBoot":false,"IsSystem":false,"IsReadOnly":false,"Partitions":null}`))
	if err != nil || len(disks) != 1 || disks[0].Bus != "USB" || disks[0].Serial != "X1" || disks[0].Size != 16008609792 {
		t.Fatalf("single disk: %+v, %v", disks, err)
	}
	if _, err := parseGetDisk([]byte(`[{"FriendlyName":"no number"}]`)); err == nil {
		t.Fatal("disk without number accepted")
	}
}

func TestProtectionPaths(t *testing.T) {
	unix := Protection{SystemMounts: linuxSystemMounts}
	for mount, held := range map[string]bool{"/": true, "/boot/efi": true, "/media/me/STICK": false, "/home/me/mnt": true, "[SWAP]": true, "/mnt/usb": false, "/usr/local": true} {
		if _, ok := unix.heldBy(mount); ok != held {
			t.Errorf("linux mount %q held=%v, want %v", mount, ok, held)
		}
	}
	win := Protection{Windows: true, SystemMounts: []string{"C:"}, Guards: []Guard{{`C:\Users\me`, "home"}}}
	for mount, held := range map[string]bool{`c:\`: true, `C:\mnt\usb`: false, `F:\`: false, `F:`: false} {
		if _, ok := win.heldBy(mount); ok != held {
			t.Errorf("windows mount %q held=%v, want %v", mount, ok, held)
		}
	}
	guarded := Protection{Windows: true, Guards: []Guard{{`F:\Apps\tc002-gui.exe`, "this app"}}}
	if what, ok := guarded.heldBy(`f:`); !ok || what != "this app" {
		t.Errorf("drive holding the app not protected: %q %v", what, ok)
	}
}

func TestSizeBounds(t *testing.T) {
	base := Disk{Bus: "USB", Size: 16e9}
	cases := map[int64]string{
		512_000_000:       "Too small",
		1_000_000_000:     "",
		4_000_000_000:     "",
		MaxDiskSize:       "",
		MaxDiskSize + 512: "Larger than 2 TiB",
	}
	for size, want := range cases {
		d := base
		d.Size = size
		if got := Classify(d, Protection{}); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("size %d: %q, want %q", size, got, want)
		}
	}
	if Warning(Disk{Size: 4e9}) == "" || Warning(Disk{Size: 8e9}) != "" || Warning(Disk{Size: 7_800_000_000}) != "" {
		t.Error("size warning thresholds")
	}
}

func TestSizeLabel(t *testing.T) {
	for n, want := range map[int64]string{512753664: "513 MB", 3951034368: "4.0 GB", 16008609792: "16 GB", 2000398934016: "2.0 TB"} {
		if got := SizeLabel(n); got != want {
			t.Errorf("SizeLabel(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestIdentityAndConfirmation(t *testing.T) {
	d := Disk{ID: "sdd", Path: "/dev/sdd", Size: 16008609792, Model: "Ultra", Serial: "S1", Bus: "USB"}
	want := d.Identity()
	if err := want.Check(d); err != nil {
		t.Fatal(err)
	}
	swapped := d
	swapped.Serial = "S2"
	if err := want.Check(swapped); err == nil || !strings.Contains(err.Error(), "serial") {
		t.Fatalf("swapped drive: %v", err)
	}
	if _, err := Eligible([]Disk{swapped}, Protection{}, want); err == nil {
		t.Fatal("Eligible accepted a swapped drive")
	}
	if _, err := Eligible(nil, Protection{}, want); err == nil {
		t.Fatal("Eligible accepted a missing drive")
	}
	system := d
	system.System = true
	if _, err := Eligible([]Disk{system}, Protection{}, want); err == nil {
		t.Fatal("Eligible accepted a system disk")
	}
	if got, err := Eligible([]Disk{d}, Protection{}, want); err != nil || got.ID != "sdd" {
		t.Fatalf("Eligible: %v", err)
	}
	for _, typed := range []string{"ERASE", " ERASE ", "16 GB", "16 gb"} {
		if err := CheckConfirmation(typed, d); err != nil {
			t.Errorf("confirmation %q rejected: %v", typed, err)
		}
	}
	for _, typed := range []string{"", "erase", "YES", "15 GB"} {
		if err := CheckConfirmation(typed, d); err == nil {
			t.Errorf("confirmation %q accepted", typed)
		}
	}
}

func TestPlistRejectsMalformedInput(t *testing.T) {
	for _, bad := range []string{"", "<plist><dict><key>a</key></dict></plist>", "<notplist/>", "<plist><integer>x</integer></plist>"} {
		if _, err := parsePlist([]byte(bad)); err == nil {
			t.Errorf("parsePlist(%q) accepted", bad)
		}
	}
}
