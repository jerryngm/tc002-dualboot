// Package diskwriter lists USB drives that are safe to erase, writes the TC002
// USB image to one of them through an elevated helper, verifies it by
// readback, and remounts or ejects the result.
//
// Every safety rule is enforced by the helper itself, not only by the GUI:
// whole USB disks only, never a boot or system disk or one holding a
// protected mount, size bounds, an identity re-check right before opening the
// device, a typed confirmation, and a readback comparison after the write.
package diskwriter

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Size bounds. Drive makers sell capacities in decimal units and lose a few
// percent to formatting, so the thresholds sit just below the nominal sizes:
// a drive sold as 1 GB is accepted, one sold as 8 GB does not warn.
const (
	// MinDiskSize refuses drives below a nominal 1 GB: the 512 MiB image
	// needs room for the TC002DATA partition the clock creates on first boot.
	MinDiskSize int64 = 960_000_000
	// WarnDiskSize warns below a nominal 8 GB, the size the guide recommends.
	WarnDiskSize int64 = 7_500_000_000
	// MaxDiskSize is the largest disk an MBR partition table can address.
	MaxDiskSize int64 = 2 << 40
)

// SmallDiskWarning is shown for eligible drives below WarnDiskSize.
const SmallDiskWarning = "Smaller than 8 GB. The clock will work, but app packages may not fit."

// Disk is one physical disk as reported by the operating system.
type Disk struct {
	ID       string // diskutil identifier ("disk4"), kernel name ("sdb") or disk number ("3")
	Path     string // device node: /dev/disk4, /dev/sdb or \\.\PhysicalDrive3
	Size     int64
	Model    string
	Serial   string
	Bus      string // normalised: USB, NVMe, SATA, SD, Thunderbolt, …
	Internal bool   // the OS reports the disk as built into this computer
	System   bool   // the OS reports a boot or system disk
	ReadOnly bool
	// Mounts lists mount points of the disk, its partitions and any volume
	// stored on it (APFS containers, LVM, dm-crypt).
	Mounts []string
	// Labels lists volume labels for display ("now holds").
	Labels []string
	// Volumes lists OS volume handles that must be locked before writing
	// (Windows volume GUID paths). Empty elsewhere.
	Volumes []string
}

// Guard is a path whose holding volume must never be erased.
type Guard struct {
	Path string
	What string // shown to the user: "your home folder", "this app"
}

// Protection decides which mounts make a disk untouchable.
type Protection struct {
	Guards []Guard
	// SystemMounts are mount points owned by the operating system. A mount
	// equal to one, or below one that is not a root directory, is protected.
	SystemMounts []string
	// Windows compares paths case-insensitively with backslash separators.
	Windows bool
}

// Candidate is a disk the user may erase.
type Candidate struct {
	Disk
	Warning string
}

// HiddenDisk is a disk that is never offered, with the reason.
type HiddenDisk struct {
	Disk
	Reason string
}

// Listing splits disks into eligible and hidden ones.
type Listing struct {
	Eligible []Candidate
	Hidden   []HiddenDisk
}

// Filter applies the safety rules to every disk.
func Filter(disks []Disk, p Protection) Listing {
	l := Listing{Eligible: []Candidate{}, Hidden: []HiddenDisk{}}
	for _, d := range disks {
		if reason := Classify(d, p); reason != "" {
			l.Hidden = append(l.Hidden, HiddenDisk{d, reason})
			continue
		}
		l.Eligible = append(l.Eligible, Candidate{d, Warning(d)})
	}
	return l
}

// Classify returns why d must not be erased, or "" when it is eligible.
func Classify(d Disk, p Protection) string {
	if d.Size <= 0 {
		return "No media inserted"
	}
	if d.System {
		return "Holds the running system"
	}
	for _, m := range d.Mounts {
		if what, ok := p.heldBy(m); ok {
			return fmt.Sprintf("Holds %s (%s)", what, m)
		}
	}
	bus := strings.ToUpper(d.Bus)
	switch {
	case bus == "SD" || bus == "MMC" || bus == "SECURE DIGITAL":
		return "Memory-card reader (not supported yet)"
	case d.Internal:
		return "Inside this computer"
	case bus != "USB":
		if d.Bus == "" {
			return "Not a USB disk"
		}
		return "Not a USB disk (" + d.Bus + ")"
	case d.ReadOnly:
		return "Read-only"
	case d.Size < MinDiskSize:
		return "Too small (" + SizeLabel(d.Size) + "); needs at least 1 GB"
	case d.Size > MaxDiskSize:
		return "Larger than 2 TiB, the limit of this image's partition table"
	}
	return ""
}

// Warning returns the size warning for an eligible disk, or "".
func Warning(d Disk) string {
	if d.Size < WarnDiskSize {
		return SmallDiskWarning
	}
	return ""
}

func (p Protection) heldBy(mount string) (string, bool) {
	m := p.normalize(mount)
	if m == "" {
		return "", false
	}
	for _, s := range p.SystemMounts {
		if p.within(m, p.normalize(s)) {
			return "the running system", true
		}
	}
	for _, g := range p.Guards {
		if g.Path != "" && p.contains(m, p.normalize(g.Path)) {
			return g.What, true
		}
	}
	return "", false
}

// within reports whether mount m is the system mount s or lies below it. A
// root directory ("/" or "c:\") only matches itself: a USB stick mounted at
// /media/stick or C:\mnt\stick does not hold the system.
func (p Protection) within(m, s string) bool {
	if m == s {
		return true
	}
	if p.isRoot(s) || s == "[swap]" {
		return false
	}
	return strings.HasPrefix(m, s+p.sep())
}

// contains reports whether the volume mounted at m holds path g.
func (p Protection) contains(m, g string) bool {
	if g == m {
		return true
	}
	if p.isRoot(m) {
		return strings.HasPrefix(g, m)
	}
	return strings.HasPrefix(g, m+p.sep())
}

func (p Protection) sep() string {
	if p.Windows {
		return `\`
	}
	return "/"
}

func (p Protection) isRoot(s string) bool {
	if p.Windows {
		return len(s) == 3 && s[1] == ':' && s[2] == '\\'
	}
	return s == "/"
}

func (p Protection) normalize(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !p.Windows {
		if s == "[SWAP]" {
			return "[swap]"
		}
		return path.Clean(s)
	}
	s = strings.ToLower(strings.ReplaceAll(s, "/", `\`))
	if len(s) == 2 && s[1] == ':' {
		return s + `\`
	}
	if len(s) > 3 {
		s = strings.TrimRight(s, `\`)
	}
	return s
}

// SizeLabel formats bytes in the decimal units drive makers use.
func SizeLabel(n int64) string {
	switch {
	case n >= 1e12:
		return fmt.Sprintf("%.1f TB", float64(n)/1e12)
	case n >= 10e9:
		return fmt.Sprintf("%.0f GB", float64(n)/1e9)
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	default:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	}
}

// Identity is what the user confirmed: it must still match right before the
// device is opened.
type Identity struct {
	ID     string
	Path   string
	Size   int64
	Model  string
	Serial string
}

// Identity returns the identity of d.
func (d Disk) Identity() Identity {
	return Identity{ID: d.ID, Path: d.Path, Size: d.Size, Model: d.Model, Serial: d.Serial}
}

// ErrIdentityChanged is returned when the disk no longer matches what the
// user confirmed.
var ErrIdentityChanged = errors.New("the drive changed after you confirmed it; nothing was written")

// Check returns ErrIdentityChanged unless d matches the confirmed identity.
func (want Identity) Check(d Disk) error {
	var diffs []string
	if d.ID != want.ID {
		diffs = append(diffs, "identifier")
	}
	if d.Path != want.Path {
		diffs = append(diffs, "device path")
	}
	if d.Size != want.Size {
		diffs = append(diffs, "size")
	}
	if strings.TrimSpace(d.Model) != strings.TrimSpace(want.Model) {
		diffs = append(diffs, "model")
	}
	if strings.TrimSpace(d.Serial) != strings.TrimSpace(want.Serial) {
		diffs = append(diffs, "serial number")
	}
	if len(diffs) > 0 {
		return fmt.Errorf("%w (%s differs)", ErrIdentityChanged, strings.Join(diffs, ", "))
	}
	return nil
}

// ConfirmWord is the word the user types to erase a drive. Typing the size
// shown for the drive is accepted too.
const ConfirmWord = "ERASE"

// CheckConfirmation accepts ConfirmWord or the drive's size label.
func CheckConfirmation(typed string, d Disk) error {
	typed = strings.TrimSpace(typed)
	if typed == ConfirmWord || (typed != "" && strings.EqualFold(typed, SizeLabel(d.Size))) {
		return nil
	}
	return errors.New("type ERASE to confirm that all data on the drive will be erased")
}

// Find returns the disk with id.
func Find(disks []Disk, id string) (Disk, bool) {
	for _, d := range disks {
		if d.ID == id {
			return d, true
		}
	}
	return Disk{}, false
}

// Eligible re-lists safety for one disk: it must exist, pass Classify and
// match the confirmed identity.
func Eligible(disks []Disk, p Protection, want Identity) (Disk, error) {
	d, ok := Find(disks, want.ID)
	if !ok {
		return Disk{}, fmt.Errorf("%w (the drive is no longer connected)", ErrIdentityChanged)
	}
	if reason := Classify(d, p); reason != "" {
		return Disk{}, fmt.Errorf("refusing to write %s: %s", d.Path, reason)
	}
	if err := want.Check(d); err != nil {
		return Disk{}, err
	}
	return d, nil
}
