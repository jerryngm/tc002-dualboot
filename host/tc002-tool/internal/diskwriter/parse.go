package diskwriter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// flexBool decodes true/false, 0/1 and "0"/"1": lsblk and PowerShell differ
// between versions.
type flexBool bool

func (b *flexBool) UnmarshalJSON(raw []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(raw)), `"`)
	switch strings.ToLower(s) {
	case "true", "1":
		*b = true
	case "false", "0", "", "null":
		*b = false
	default:
		return fmt.Errorf("invalid boolean %s", raw)
	}
	return nil
}

// flexInt decodes a number or a numeric string.
type flexInt int64

func (n *flexInt) UnmarshalJSON(raw []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(raw)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid integer %s", raw)
	}
	*n = flexInt(v)
	return nil
}

// flexStrings decodes a JSON string, an array of strings or null.
type flexStrings []string

func (l *flexStrings) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var items []*string
		if err := json.Unmarshal(raw, &items); err != nil {
			return err
		}
		*l = nil
		for _, s := range items {
			if s != nil {
				*l = append(*l, *s)
			}
		}
		return nil
	}
	var s *string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	*l = nil
	if s != nil {
		*l = flexStrings{*s}
	}
	return nil
}

// ---- macOS: diskutil list -plist / diskutil info -plist ----

var wholeDiskRE = regexp.MustCompile(`^(disk[0-9]+)`)

func wholeDiskOf(id string) string { return wholeDiskRE.FindString(id) }

// parseDiskutil builds physical disks from `diskutil list -plist` and the
// `diskutil info -plist <id>` output that info returns for each whole disk.
// Volumes of a synthesized APFS container are credited to the physical disk
// that stores the container, so a disk booting "/" through APFS is seen as
// holding "/".
func parseDiskutil(list []byte, info func(id string) ([]byte, error)) ([]Disk, error) {
	v, err := parsePlist(list)
	if err != nil {
		return nil, err
	}
	root := asDict(v)
	if root == nil {
		return nil, fmt.Errorf("diskutil list: unexpected plist")
	}
	mounts := map[string][]string{}
	labels := map[string][]string{}
	add := func(disk string, d plistDict) {
		if mp := d.str("MountPoint"); mp != "" {
			mounts[disk] = append(mounts[disk], mp)
		}
		for _, snap := range d.list("MountedSnapshots") {
			if mp := snap.str("SnapshotMountPoint"); mp != "" {
				mounts[disk] = append(mounts[disk], mp)
			}
		}
		if name := d.str("VolumeName"); name != "" {
			labels[disk] = append(labels[disk], name)
		}
	}
	var physical []string
	for _, e := range root.list("AllDisksAndPartitions") {
		id := e.str("DeviceIdentifier")
		if wholeDiskOf(id) != id {
			continue
		}
		if stores := e.list("APFSPhysicalStores"); len(stores) > 0 {
			for _, s := range stores {
				owner := wholeDiskOf(s.str("DeviceIdentifier"))
				if owner == "" {
					continue
				}
				add(owner, e)
				for _, vol := range e.list("APFSVolumes") {
					add(owner, vol)
				}
			}
			continue
		}
		physical = append(physical, id)
		add(id, e)
		for _, p := range e.list("Partitions") {
			add(id, p)
		}
	}
	disks := []Disk{}
	for _, id := range physical {
		raw, err := info(id)
		if err != nil {
			return nil, fmt.Errorf("diskutil info %s: %w", id, err)
		}
		v, err := parsePlist(raw)
		if err != nil {
			return nil, fmt.Errorf("diskutil info %s: %w", id, err)
		}
		in := asDict(v)
		if in == nil {
			return nil, fmt.Errorf("diskutil info %s: unexpected plist", id)
		}
		bus := in.str("BusProtocol")
		if in.str("VirtualOrPhysical") == "Virtual" || bus == "Disk Image" {
			continue
		}
		if whole, ok := in.flag("WholeDisk"); ok && !whole {
			continue
		}
		size := in.num("TotalSize")
		if size == 0 {
			size = in.num("Size")
		}
		model := strings.TrimSpace(in.str("MediaName"))
		if model == "" {
			model = strings.TrimSpace(in.str("IORegistryEntryName"))
		}
		internal, _ := in.flag("Internal")
		writable, known := in.flag("WritableMedia")
		node := in.str("DeviceNode")
		if node == "" {
			node = "/dev/" + id
		}
		disks = append(disks, Disk{
			ID: id, Path: node, Size: size, Model: model,
			Bus: macBus(bus), Internal: internal, ReadOnly: known && !writable,
			Mounts: mounts[id], Labels: labels[id],
		})
	}
	return disks, nil
}

// ioregUSBArgs lists USB devices with every property of every descendant,
// in XML: `ioreg -a -l -r -c IOUSBHostDevice`.
var ioregUSBArgs = []string{"-a", "-l", "-r", "-c", "IOUSBHostDevice"}

// parseIoregUSBSerials maps BSD disk names ("disk4") to the serial number of
// the nearest USB device above them in the I/O Registry. diskutil does not
// report USB serial numbers; the registry does when the device has one.
func parseIoregUSBSerials(out []byte) (map[string]string, error) {
	v, err := parsePlist(out)
	if err != nil {
		return nil, fmt.Errorf("ioreg: %w", err)
	}
	roots, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("ioreg: unexpected plist")
	}
	serials := map[string]string{}
	var walk func(n plistDict, serial string)
	walk = func(n plistDict, serial string) {
		for _, key := range []string{"USB Serial Number", "kUSBSerialNumberString"} {
			if s := strings.TrimSpace(n.str(key)); s != "" {
				serial = s
				break
			}
		}
		if name := n.str("BSD Name"); name != "" && wholeDiskOf(name) == name && serial != "" {
			serials[name] = serial
		}
		for _, child := range n.list("IORegistryEntryChildren") {
			walk(child, serial)
		}
	}
	for _, r := range roots {
		if d := asDict(r); d != nil {
			walk(d, "")
		}
	}
	return serials, nil
}

// applyUSBSerials fills Serial for USB disks the registry knows.
func applyUSBSerials(disks []Disk, serials map[string]string) {
	for i := range disks {
		if disks[i].Bus == "USB" && disks[i].Serial == "" {
			disks[i].Serial = serials[disks[i].ID]
		}
	}
}

func macBus(protocol string) string {
	switch protocol {
	case "Secure Digital":
		return "SD"
	case "PCI-Express":
		return "PCIe"
	}
	return protocol
}

// ---- Linux: lsblk -J -b ----

// LsblkColumns are the columns the Linux lister requests. MOUNTPOINTS needs
// util-linux 2.37; older versions are queried without it.
const LsblkColumns = "NAME,PATH,TYPE,SIZE,RM,HOTPLUG,RO,TRAN,MODEL,SERIAL,LABEL,MOUNTPOINT,MOUNTPOINTS"

type lsblkDevice struct {
	Name        string
	Path        string
	Type        string
	Size        flexInt
	RO          flexBool
	Tran        string
	Model       string
	Serial      string
	Label       string
	Mountpoint  string
	Mountpoints flexStrings
	Children    []lsblkDevice
}

func parseLsblkTree(out []byte) ([]lsblkDevice, error) {
	var doc struct {
		Blockdevices []lsblkDevice
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	return doc.Blockdevices, nil
}

// parseLsblk returns whole disks; loop, zram and optical devices are skipped.
func parseLsblk(out []byte) ([]Disk, error) {
	devices, err := parseLsblkTree(out)
	if err != nil {
		return nil, err
	}
	disks := []Disk{}
	for _, dev := range devices {
		if dev.Type != "disk" || strings.HasPrefix(dev.Name, "zram") {
			continue
		}
		d := Disk{
			ID: dev.Name, Path: dev.Path, Size: int64(dev.Size),
			Model: strings.TrimSpace(dev.Model), Serial: strings.TrimSpace(dev.Serial),
			Bus: linuxBus(dev), ReadOnly: bool(dev.RO),
		}
		if d.Path == "" {
			d.Path = "/dev/" + dev.Name
		}
		walkLsblk(dev, func(n lsblkDevice) {
			d.Mounts = append(d.Mounts, n.mounts()...)
			if n.Label != "" {
				d.Labels = append(d.Labels, n.Label)
			}
		})
		disks = append(disks, d)
	}
	return disks, nil
}

func walkLsblk(dev lsblkDevice, fn func(lsblkDevice)) {
	fn(dev)
	for _, c := range dev.Children {
		walkLsblk(c, fn)
	}
}

func (d lsblkDevice) mounts() []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range append([]string{d.Mountpoint}, d.Mountpoints...) {
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func linuxBus(dev lsblkDevice) string {
	switch strings.ToLower(dev.Tran) {
	case "usb":
		return "USB"
	case "nvme":
		return "NVMe"
	case "sata", "ata":
		return "SATA"
	case "mmc":
		return "SD"
	case "":
		if strings.HasPrefix(dev.Name, "mmcblk") {
			return "SD"
		}
		if strings.HasPrefix(dev.Name, "nvme") {
			return "NVMe"
		}
		return ""
	}
	return strings.ToUpper(dev.Tran)
}

// ---- Windows: Get-Disk / Get-Partition JSON ----

// windowsListScript prints every disk with its partitions as JSON. It runs
// unelevated; BusType is cast to a string where PowerShell allows it, and the
// parser also accepts the numeric enum.
const windowsListScript = `$ErrorActionPreference='Stop'
$disks = @(Get-Disk | ForEach-Object {
  $d = $_
  [pscustomobject]@{
    Number = $d.Number; FriendlyName = $d.FriendlyName; SerialNumber = $d.SerialNumber
    Size = $d.Size; BusType = [string]$d.BusType
    IsBoot = $d.IsBoot; IsSystem = $d.IsSystem; IsReadOnly = $d.IsReadOnly; IsOffline = $d.IsOffline
    Partitions = @(Get-Partition -DiskNumber $d.Number -ErrorAction SilentlyContinue | ForEach-Object {
      [pscustomobject]@{
        Number = $_.PartitionNumber; DriveLetter = [string]$_.DriveLetter; AccessPaths = @($_.AccessPaths)
        Label = [string](Get-Volume -Partition $_ -ErrorAction SilentlyContinue).FileSystemLabel
      }
    })
  }
})
ConvertTo-Json -InputObject $disks -Depth 5 -Compress`

type psDisk struct {
	Number       *int
	FriendlyName string
	SerialNumber string
	Size         flexInt
	BusType      json.RawMessage
	IsBoot       flexBool
	IsSystem     flexBool
	IsReadOnly   flexBool
	Partitions   psPartitions
}

type psPartition struct {
	DriveLetter string
	AccessPaths flexStrings
	Label       string
}

// psPartitions accepts a single object, an array or null.
type psPartitions []psPartition

func (p *psPartitions) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '{' {
		var one psPartition
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		*p = psPartitions{one}
		return nil
	}
	var many []psPartition
	if err := json.Unmarshal(raw, &many); err != nil {
		return err
	}
	*p = many
	return nil
}

var windowsBusTypes = map[int]string{
	1: "SCSI", 2: "ATAPI", 3: "ATA", 4: "1394", 5: "SSA", 6: "Fibre Channel", 7: "USB", 8: "RAID",
	9: "iSCSI", 10: "SAS", 11: "SATA", 12: "SD", 13: "MMC", 14: "Virtual", 15: "File Backed Virtual",
	16: "Storage Spaces", 17: "NVMe",
}

func windowsBus(raw json.RawMessage) string {
	s := strings.Trim(string(bytes.TrimSpace(raw)), `"`)
	if n, err := strconv.Atoi(s); err == nil {
		return windowsBusTypes[n]
	}
	if s == "null" {
		return ""
	}
	return s
}

func parseGetDisk(out []byte) ([]Disk, error) {
	out = bytes.TrimSpace(bytes.TrimPrefix(out, []byte("\xef\xbb\xbf")))
	var list []psDisk
	if len(out) > 0 && out[0] == '{' {
		var one psDisk
		if err := json.Unmarshal(out, &one); err != nil {
			return nil, fmt.Errorf("Get-Disk: %w", err)
		}
		list = []psDisk{one}
	} else if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("Get-Disk: %w", err)
	}
	disks := []Disk{}
	for _, pd := range list {
		if pd.Number == nil || *pd.Number < 0 {
			return nil, fmt.Errorf("Get-Disk: disk without a number")
		}
		n := strconv.Itoa(*pd.Number)
		d := Disk{
			ID: n, Path: `\\.\PhysicalDrive` + n, Size: int64(pd.Size),
			Model: strings.TrimSpace(pd.FriendlyName), Serial: strings.TrimSpace(pd.SerialNumber),
			Bus: windowsBus(pd.BusType), System: bool(pd.IsBoot) || bool(pd.IsSystem), ReadOnly: bool(pd.IsReadOnly),
		}
		for _, p := range pd.Partitions {
			seen := map[string]bool{}
			letter := strings.Trim(p.DriveLetter, "\x00 ")
			if len(letter) == 1 {
				root := strings.ToUpper(letter) + `:\`
				seen[root] = true
				d.Mounts = append(d.Mounts, root)
			}
			for _, ap := range p.AccessPaths {
				switch {
				case strings.HasPrefix(ap, `\\?\Volume{`):
					d.Volumes = append(d.Volumes, ap)
				case ap != "" && !seen[strings.ToUpper(ap)]:
					seen[strings.ToUpper(ap)] = true
					d.Mounts = append(d.Mounts, ap)
				}
			}
			if p.Label != "" {
				d.Labels = append(d.Labels, p.Label)
			}
		}
		disks = append(disks, d)
	}
	return disks, nil
}
