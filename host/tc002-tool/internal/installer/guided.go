package installer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

// USBAppChoice identifies an application that can run on the panel when the
// clock boots from USB.
type USBAppChoice string

const (
	USBAppStock  USBAppChoice = "stock"       // existing Ulanzi UI (not installable; --usb-app alias only)
	USBAppAwtrix USBAppChoice = "awtrix"      // AWTRIX NG latest stable
	USBAppAtomic USBAppChoice = "atomicstack" // Atomicstack, pinned release
)

// usbAppOrder is the canonical order of installable USB apps.
var usbAppOrder = []USBAppChoice{USBAppAwtrix, USBAppAtomic}

// USBDefaultChoice is the app the USB boot starts (FAT usb.app). Keep leaves
// the drive's current pick unchanged.
type USBDefaultChoice string

const (
	USBDefaultKeep   USBDefaultChoice = "keep"
	USBDefaultStock  USBDefaultChoice = "stock"
	USBDefaultAwtrix USBDefaultChoice = "awtrix"
	USBDefaultAtomic USBDefaultChoice = "atomicstack"
)

// DefaultAtomicstackNTP is time.cloudflare.com's anycast IPv4 address. A
// literal address works before DNS is configured.
const DefaultAtomicstackNTP = "162.159.200.123"

// InternalAppChoice identifies the application that runs when the USB drive is absent.
type InternalAppChoice string

const (
	InternalAppStock  InternalAppChoice = "stock"       // existing Ulanzi UI
	InternalAppAtomic InternalAppChoice = "atomicstack" // Atomicstack (experimental)
)

// ToolboxTarget identifies where nshbox is placed.
type ToolboxTarget string

const (
	ToolboxUSB     ToolboxTarget = "usb"
	ToolboxStock   ToolboxTarget = "stock"
	ToolboxBoth    ToolboxTarget = "both"
	ToolboxNeither ToolboxTarget = "neither"
)

// Selection is the single choice model shared by guided prompts, explicit
// unattended flags and dry-run output. The zero value keeps current behavior:
// no application or toolbox changes and no MCU update.
type Selection struct {
	// USBApps are installed on the drive now, each as a new trial generation.
	// Empty keeps the drive's apps unchanged.
	USBApps []USBAppChoice `json:"usbApps"`
	// USBDefault is the app the USB boot starts; it must be keep, stock, one
	// of USBApps or one of InstalledUSBApps.
	USBDefault USBDefaultChoice `json:"usbDefault"`
	// InstalledUSBApps are the apps the drive already has, as the clock last
	// reported them in tc002boot/usb.apps. Read from the drive; never a flag.
	InstalledUSBApps []USBAppChoice    `json:"installedUsbApps,omitempty"`
	InternalApp      InternalAppChoice `json:"internalApp"`
	Toolbox          ToolboxTarget     `json:"toolbox"`
	// MCUUpdate opts into the persistent shared microphone MCU update. Only an
	// explicit, separate choice sets it; hook consent never implies it.
	MCUUpdate bool `json:"mcuUpdate"`
	// MCUStatus is the chip the clock last reported in tc002boot/mcu.status.
	// Read from the drive; never a flag. The consent names this exact chip.
	MCUStatus *MCUStatus `json:"mcuStatus,omitempty"`
	// MCUClock is the clock the user approved the MCU update for (its uid as
	// reported in mcu.status). It must match the drive's report when staging.
	MCUClock     string `json:"mcuClock,omitempty"`
	Experimental bool   `json:"experimental"`
	// AtomicstackTimezone (IANA name or POSIX rule) and AtomicstackNTP (IPv4)
	// seed Atomicstack's settings when it has none yet. USB Atomicstack only.
	AtomicstackTimezone string `json:"atomicstackTimezone,omitempty"`
	AtomicstackNTP      string `json:"atomicstackNtp,omitempty"`
	// WifiSSID, when set, stages the clock's Wi-Fi for the selected USB apps.
	// WifiReplace overwrites a network the clock already has. The password is
	// never serialized or printed; an empty one means an open network.
	WifiSSID     string `json:"wifiSsid,omitempty"`
	WifiReplace  bool   `json:"wifiReplace,omitempty"`
	WifiPassword Secret `json:"-"`
	// SSHKey, when set, is one canonical authorized_keys line the USB OS adds
	// to Dropbear's root authorized_keys. It is public data.
	SSHKey string `json:"sshKey,omitempty"`
	// AwtrixWebUpdate is "" (keep), "on" or "off": whether the AWTRIX web UI
	// may install .awup releases on the USB drive. "on" is experimental.
	AwtrixWebUpdate string `json:"awtrixWebUpdate,omitempty"`
	// AwtrixVersion installs this AWTRIX release (vX.Y.Z) instead of the latest.
	AwtrixVersion string `json:"awtrixVersion,omitempty"`
	// Rootfs is the USB root filesystem mode: "keep" (default, no change),
	// "clean" (reset every boot) or "persistent" (overlay on TC002DATA).
	Rootfs string `json:"rootfs,omitempty"`
}

// Accepted values of Selection.Rootfs.
const (
	RootfsKeep       = "keep"
	RootfsClean      = "clean"
	RootfsPersistent = "persistent"
)

// Accepted values of Selection.AwtrixWebUpdate.
const (
	AwtrixWebUpdateOn  = "on"
	AwtrixWebUpdateOff = "off"
)

var awtrixVersionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// DefaultGuidedSelection is the preselection for a fresh guided setup.
func DefaultGuidedSelection() Selection {
	return Selection{USBApps: []USBAppChoice{}, USBDefault: USBDefaultKeep, InternalApp: InternalAppStock, Toolbox: ToolboxUSB}
}

// rootfsChange reports whether the selection asks to change the root filesystem mode.
func (s Selection) rootfsChange() bool {
	return s.Rootfs == RootfsClean || s.Rootfs == RootfsPersistent
}

// HasUSBApp reports whether app is installed on the drive by this selection.
func (s Selection) HasUSBApp(app USBAppChoice) bool {
	for _, a := range s.USBApps {
		if a == app {
			return true
		}
	}
	return false
}

func (s Selection) hasInstalledUSBApp(app USBAppChoice) bool {
	for _, a := range s.InstalledUSBApps {
		if a == app {
			return true
		}
	}
	return false
}

// Normalize fills empty fields with "keep current" values, orders USBApps
// canonically and picks the default app when none was given: the single
// installed app, AWTRIX when both are installed, else keep.
func (s Selection) Normalize() Selection {
	apps := make([]USBAppChoice, 0, len(s.USBApps))
	for _, want := range usbAppOrder {
		for _, a := range s.USBApps {
			if a == want {
				apps = append(apps, a)
			}
		}
	}
	for _, a := range s.USBApps {
		if a != USBAppAwtrix && a != USBAppAtomic {
			apps = append(apps, a) // kept so Validate reports it
		}
	}
	s.USBApps = apps
	if s.USBDefault == "" {
		switch {
		case s.HasUSBApp(USBAppAwtrix):
			s.USBDefault = USBDefaultAwtrix
		case s.HasUSBApp(USBAppAtomic):
			s.USBDefault = USBDefaultAtomic
		default:
			s.USBDefault = USBDefaultKeep
		}
	}
	if s.HasUSBApp(USBAppAtomic) && s.AtomicstackNTP == "" {
		s.AtomicstackNTP = DefaultAtomicstackNTP
	}
	if s.Rootfs == "" {
		s.Rootfs = RootfsKeep
	}
	if s.InternalApp == "" {
		s.InternalApp = InternalAppStock
	}
	if s.Toolbox == "" {
		s.Toolbox = ToolboxNeither
	}
	if s.SSHKey != "" {
		if k, err := ParseSSHPublicKey([]byte(s.SSHKey)); err == nil {
			s.SSHKey = k.Line
		}
	}
	if s.AwtrixVersion != "" && awtrixVersionPattern.MatchString(s.AwtrixVersion) && !strings.HasPrefix(s.AwtrixVersion, "v") {
		s.AwtrixVersion = "v" + s.AwtrixVersion
	}
	return s
}

// ErrInvalidSelection wraps every Selection.Validate failure.
var ErrInvalidSelection = errors.New("invalid selection")

// Validate rejects unknown values and gated or inconsistent combinations.
func (s Selection) Validate() error {
	if err := s.validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSelection, err)
	}
	return nil
}

var (
	timezonePattern = regexp.MustCompile(`^[A-Za-z0-9_+:,./<>-]{1,64}$`)
	ipv4Pattern     = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){3}$`)
)

// ValidAtomicstackTimezone reports whether tz is acceptable as an IANA zone
// name or POSIX TZ rule in the provisioning request.
func ValidAtomicstackTimezone(tz string) bool { return timezonePattern.MatchString(tz) }

func validIPv4(s string) bool {
	if !ipv4Pattern.MatchString(s) {
		return false
	}
	ip := net.ParseIP(s) // rejects octets over 255 and leading zeros
	return ip != nil && ip.To4() != nil
}

func (s Selection) validate() error {
	seen := map[USBAppChoice]bool{}
	for _, a := range s.USBApps {
		switch a {
		case USBAppAwtrix, USBAppAtomic:
		default:
			return fmt.Errorf("unknown USB app %q (awtrix|atomicstack)", a)
		}
		if seen[a] {
			return fmt.Errorf("USB app %q is listed twice", a)
		}
		seen[a] = true
	}
	switch s.USBDefault {
	case USBDefaultKeep, USBDefaultStock:
	case USBDefaultAwtrix, USBDefaultAtomic:
		if !s.HasUSBApp(USBAppChoice(s.USBDefault)) && !s.hasInstalledUSBApp(USBAppChoice(s.USBDefault)) {
			return fmt.Errorf("the default USB app %q is not on the drive and not being installed (add it to the USB apps, or use keep or stock)", s.USBDefault)
		}
	default:
		return fmt.Errorf("unknown default USB app %q (keep|stock|awtrix|atomicstack)", s.USBDefault)
	}
	switch s.InternalApp {
	case InternalAppStock, InternalAppAtomic:
	default:
		return fmt.Errorf("unknown internal app %q (stock|atomicstack)", s.InternalApp)
	}
	switch s.Toolbox {
	case ToolboxUSB, ToolboxStock, ToolboxBoth, ToolboxNeither:
	default:
		return fmt.Errorf("unknown toolbox target %q (usb|stock|both|neither)", s.Toolbox)
	}
	if s.InternalApp == InternalAppAtomic && !s.Experimental {
		return fmt.Errorf("internal Atomicstack is gated until its hardware matrix passes; pass --experimental to preview it")
	}
	if s.MCUUpdate && !s.HasUSBApp(USBAppAwtrix) && !s.hasInstalledUSBApp(USBAppAwtrix) {
		return fmt.Errorf("the microphone MCU update applies only to USB AWTRIX (install it or use a drive that has it)")
	}
	if s.MCUClock != "" && !s.MCUUpdate {
		return fmt.Errorf("--mcu-clock applies only with --mcu-update")
	}
	if s.AtomicstackTimezone != "" || s.AtomicstackNTP != "" {
		if !s.HasUSBApp(USBAppAtomic) {
			return fmt.Errorf("the Atomicstack time zone and NTP server apply only when USB Atomicstack is installed")
		}
		if s.AtomicstackTimezone != "" && !ValidAtomicstackTimezone(s.AtomicstackTimezone) {
			return fmt.Errorf("the Atomicstack time zone must be an IANA name or POSIX TZ rule of 1 to 64 characters from A-Z a-z 0-9 _ + : , . / < > -")
		}
		if s.AtomicstackNTP != "" && !validIPv4(s.AtomicstackNTP) {
			return fmt.Errorf("the Atomicstack NTP server must be a dotted IPv4 address")
		}
	}
	if s.WifiSSID != "" {
		if len(s.USBApps) == 0 {
			return fmt.Errorf("Wi-Fi credentials need a USB app to install (AWTRIX or Atomicstack)")
		}
		if err := validateWifi(s.WifiSSID, s.WifiPassword.Bytes()); err != nil {
			return err
		}
	} else if s.WifiReplace || s.WifiPassword.Len() > 0 {
		return fmt.Errorf("a Wi-Fi password or replace choice needs a network name")
	}
	if s.SSHKey != "" {
		if _, err := ParseSSHPublicKey([]byte(s.SSHKey)); err != nil {
			return err
		}
	}
	switch s.AwtrixWebUpdate {
	case "", AwtrixWebUpdateOff:
	case AwtrixWebUpdateOn:
		if !s.Experimental {
			return fmt.Errorf("AWTRIX web update on the USB drive is experimental; pass --experimental to enable it")
		}
	default:
		return fmt.Errorf("unknown AWTRIX web update choice %q (on|off)", s.AwtrixWebUpdate)
	}
	switch s.Rootfs {
	case "", RootfsKeep, RootfsClean, RootfsPersistent:
	default:
		return fmt.Errorf("unknown root filesystem mode %q (keep|clean|persistent)", s.Rootfs)
	}
	if s.AwtrixVersion != "" {
		if !s.HasUSBApp(USBAppAwtrix) {
			return fmt.Errorf("an AWTRIX version applies only when USB AWTRIX is installed")
		}
		if !awtrixVersionPattern.MatchString(s.AwtrixVersion) {
			return fmt.Errorf("the AWTRIX version must look like v1.2.3")
		}
	}
	return nil
}

// Destination describes one planned change.
type Destination struct {
	Target  string             `json:"target"` // "usb" | "internal" | "mcu"
	Path    string             `json:"path"`
	What    string             `json:"what"`
	Package *packages.Artifact `json:"package,omitempty"`
	Note    string             `json:"note,omitempty"`
}

// SetupPreview is the dry-run plan for a selection. It is computed without
// any device write and binds each package to an exact release identity.
type SetupPreview struct {
	Selection     Selection           `json:"selection"`
	Destinations  []Destination       `json:"destinations"`
	Packages      []packages.Artifact `json:"packages"`
	DownloadBytes int64               `json:"downloadBytes"`
	USBBoot       string              `json:"usbBoot"`
	UnpluggedBoot string              `json:"unpluggedBoot"`
	Media         []string            `json:"requiredMedia"`
	SSHKey        *SSHKeySummary      `json:"sshKey,omitempty"`
	Warnings      []string            `json:"warnings"`
	Implemented   bool                `json:"implemented"`
	GeneratedAt   time.Time           `json:"generatedAt"`
}

// Resolver resolves package artifacts. Tests inject an offline fake.
type Resolver interface {
	// Awtrix resolves the release tagged tag; "" selects the latest stable one.
	Awtrix(ctx context.Context, tag string) (packages.Artifact, error)
	Pinned(ctx context.Context, p packages.Pinned) (packages.Artifact, error)
}

// GitHubResolver resolves against the GitHub releases API.
type GitHubResolver struct{ Client packages.Doer }

func (g GitHubResolver) Awtrix(ctx context.Context, tag string) (packages.Artifact, error) {
	return packages.ResolveAwtrixRelease(ctx, g.Client, tag)
}

func (g GitHubResolver) Pinned(ctx context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.ResolvePinned(ctx, g.Client, p)
}

const (
	usbWifiPath       = "TC002DATA:/awtrix-ng/network/wifi.cred"
	usbAtomicWifiPath = "TC002DATA:/misc/wifi/wpa_supplicant.conf"
	usbAtomicConfig   = "TC002DATA:/tc002/apps/atomicstack-state/config/config.json"
	usbToolboxPath    = "TC002DATA:/tc002/tools/bin/nshbox (mounted as /data/tc002/tools/bin/nshbox)"
	stockToolboxPath  = "internal /data/bin/nshbox (JFFS2 data partition)"
	usbSSHKeyPath     = "TC002DATA:/tc002/ssh/authorized_keys"
	usbRootfsPath     = "TC002DATA:/tc002/rootfs/"
	usbWebUpdatePath  = "TC002DATA:/tc002/apps/awtrix-web-update"
	internalResPath   = "internal mtd3 res"
	// SwitcherURL is where the USB boot switcher offers the installed apps.
	SwitcherURL = "http://<clock-ip>:8088"
)

// usbAppRuntimePath is where the USB OS unpacks a new generation of app.
func usbAppRuntimePath(app USBAppChoice) string {
	return "TC002DATA:/tc002/apps/gens/<id>-" + string(app) + "/runtime (tried once, kept if healthy)"
}

// USBAppName is the display name of a USB app.
func USBAppName(app USBAppChoice) string {
	switch app {
	case USBAppAwtrix:
		return "AWTRIX NG"
	case USBAppAtomic:
		return "Atomicstack"
	case USBAppStock:
		return "Ulanzi UI"
	}
	return string(app)
}

// PreviewSetup resolves every selected package once and returns the plan.
// It only reads release metadata; nothing is downloaded or written.
func PreviewSetup(ctx context.Context, sel Selection, r Resolver, now time.Time) (*SetupPreview, error) {
	sel = sel.Normalize()
	if err := sel.Validate(); err != nil {
		return nil, err
	}
	p := &SetupPreview{Selection: sel, GeneratedAt: now.UTC(), Media: []string{"TC002BOOT USB drive (FAT32 p1, ext4 TC002DATA p2)"}}
	add := func(art packages.Artifact) *packages.Artifact {
		p.Packages = append(p.Packages, art)
		p.DownloadBytes += art.Size
		return &p.Packages[len(p.Packages)-1]
	}

	tags := map[USBAppChoice]string{}
	for _, app := range sel.USBApps {
		var (
			art  packages.Artifact
			err  error
			note string
		)
		switch app {
		case USBAppAwtrix:
			if art, err = r.Awtrix(ctx, sel.AwtrixVersion); err != nil {
				return nil, fmt.Errorf("resolve AWTRIX NG: %w", err)
			}
			if sel.WifiSSID != "" && art.Tag != wifiReviewedTag {
				return nil, fmt.Errorf("%w: Wi-Fi credentials can only be staged for the reviewed AWTRIX release %s, not %s",
					ErrInvalidSelection, wifiReviewedTag, art.Tag)
			}
			if !packages.IsReviewedAwtrix(art.Tag) {
				note = "not reviewed by this project; the zip and every file are still checked against its manifests"
			}
		case USBAppAtomic:
			if art, err = r.Pinned(ctx, packages.AtomicstackPinned); err != nil {
				return nil, fmt.Errorf("resolve Atomicstack: %w", err)
			}
			note = "runtime binaries checked against the release's MANIFEST.sha256 on this computer"
		}
		tags[app] = art.Tag
		a := add(art)
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbAppRuntimePath(app),
			What: USBAppName(app) + " " + art.Tag, Package: a, Note: note})
	}
	if sel.HasUSBApp(USBAppAtomic) && (sel.AtomicstackTimezone != "" || sel.AtomicstackNTP != "") {
		var parts []string
		if sel.AtomicstackTimezone != "" {
			parts = append(parts, "time zone "+sel.AtomicstackTimezone)
		}
		if sel.AtomicstackNTP != "" {
			parts = append(parts, "NTP server "+sel.AtomicstackNTP)
		}
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbAtomicConfig,
			What: "Atomicstack settings: " + strings.Join(parts, ", "),
			Note: "written only if Atomicstack has no settings yet; existing settings are kept"})
	}
	if sel.WifiSSID != "" {
		what := "Wi-Fi: " + sel.WifiSSID + " (password not shown)"
		if sel.WifiPassword.Len() == 0 {
			what = "Wi-Fi: " + sel.WifiSSID + " (open network, no password)"
		}
		var names []string
		for _, app := range sel.USBApps {
			names = append(names, USBAppName(app))
		}
		note := "written for " + strings.Join(names, " and ") + " and deleted from the drive after the first boot; "
		if sel.WifiReplace {
			note += "replaces any network the clock already has"
		} else {
			note += "a network the clock already has is kept"
		}
		paths := map[USBAppChoice]string{USBAppAwtrix: usbWifiPath, USBAppAtomic: usbAtomicWifiPath}
		for _, app := range sel.USBApps {
			p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: paths[app], What: what, Note: note})
		}
	}
	if sel.HasUSBApp(USBAppAwtrix) || sel.MCUUpdate {
		elig, why := sel.MCUStatus.Eligibility()
		if sel.HasUSBApp(USBAppAwtrix) {
			p.Warnings = append(p.Warnings, "AWTRIX microphone: the existing MCU is reused when capable.")
			if !sel.MCUUpdate && elig == MCUEligible {
				p.Warnings = append(p.Warnings, "This clock's stock microphone chip ("+sel.MCUStatus.Version+") can get full AWTRIX microphone support with the permanent MCU update (--mcu-update --mcu-clock "+sel.MCUStatus.UID+").")
			}
		}
		if sel.MCUUpdate {
			switch elig {
			case MCUEligible:
				p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbMCUConsentPath,
					What: "Microphone MCU update consent for clock " + sel.MCUStatus.UID + " (" + sel.MCUStatus.Version + " to AWTRIX build " + strconv.Itoa(mcuTargetBuild) + ")",
					Note: "used only after AWTRIX has been confirmed healthy; removed once the chip is verified"})
				p.Destinations = append(p.Destinations, Destination{Target: "mcu", Path: "shared microphone MCU",
					What: "AWTRIX flashes the chip by itself on a later boot", Note: "persists across both boot modes; no rollback"})
				p.Warnings = append(p.Warnings, MCURiskWarnings...)
				if sel.MCUClock == "" {
					p.Warnings = append(p.Warnings, "To approve the microphone MCU update for this clock, add --mcu-clock "+sel.MCUStatus.UID+".")
				}
			case MCUCapable:
				p.Warnings = append(p.Warnings, "Microphone MCU update not needed: "+why+". Nothing is staged for it.")
			default:
				p.Warnings = append(p.Warnings, "Microphone MCU update not possible: "+why+".")
			}
		}
	}
	p.USBBoot = usbBootText(sel, tags)

	switch sel.InternalApp {
	case InternalAppStock:
		p.UnpluggedBoot = "Ulanzi UI from internal storage (unchanged)"
	case InternalAppAtomic:
		art := packages.PinnedArtifact(packages.AtomicstackPinned)
		if !hasPackage(p.Packages, art) {
			var err error
			if art, err = r.Pinned(ctx, packages.AtomicstackPinned); err != nil {
				return nil, fmt.Errorf("resolve Atomicstack: %w", err)
			}
			add(art)
		}
		p.Destinations = append(p.Destinations, Destination{Target: "internal", Path: internalResPath, What: "Atomicstack res image built from this clock's res backup",
			Note: "returning to Ulanzi needs this clock's own res backup"})
		p.UnpluggedBoot = "Atomicstack from internal storage (experimental)"
		p.Warnings = append(p.Warnings, "Internal Atomicstack rewrites mtd3 res; the accepted backup's factory origin is checked structurally only.")
	}

	if sel.Toolbox != ToolboxNeither {
		art, err := r.Pinned(ctx, packages.NshboxPinned)
		if err != nil {
			return nil, fmt.Errorf("resolve nshbox: %w", err)
		}
		a := add(art)
		if sel.Toolbox == ToolboxUSB || sel.Toolbox == ToolboxBoth {
			p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbToolboxPath, What: "nshbox " + art.Tag, Package: a,
				Note: "boot BusyBox in /usr/local/bin is not replaced"})
		}
		if sel.Toolbox == ToolboxStock || sel.Toolbox == ToolboxBoth {
			p.Destinations = append(p.Destinations, Destination{Target: "internal", Path: stockToolboxPath, What: "nshbox " + art.Tag, Package: a,
				Note: "writes the internal data partition"})
			p.Warnings = append(p.Warnings, "Stock toolbox placement writes to the internal /data partition.")
		}
	}
	if sel.SSHKey != "" {
		k, err := ParseSSHPublicKey([]byte(sel.SSHKey))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidSelection, err)
		}
		sum := k.Summary()
		p.SSHKey = &sum
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbSSHKeyPath,
			What: "SSH key: " + k.Type + " " + k.Fingerprint,
			Note: "added for root when the clock boots from USB; existing keys are kept"})
	}
	switch sel.AwtrixWebUpdate {
	case AwtrixWebUpdateOn:
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbWebUpdatePath,
			What: "AWTRIX web update: on (experimental)",
			Note: "the web UI stages an .awup on the drive; it boots as a trial and rolls back if unhealthy"})
		p.Warnings = append(p.Warnings, "AWTRIX .awup files are unsigned and unreviewed; with LAN login off anyone on the network can install one. Internal flash and the MCU are never written.")
	case AwtrixWebUpdateOff:
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbWebUpdatePath, What: "AWTRIX web update: off"})
	}
	switch sel.Rootfs {
	case RootfsPersistent:
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbRootfsPath,
			What: "Root filesystem mode: persistent",
			Note: "changes to / are kept in an overlay on TC002DATA"})
		p.Warnings = append(p.Warnings,
			"Persistent root filesystem: edits to / are kept in an overlay upper layer on TC002DATA. Project-owned files (for example /etc/init.rc and /bin/ssd_init.sh) are restored every boot, and your copies of them are moved to /data/tc002/rootfs/shadowed/.",
			"Never edit /data/tc002/rootfs/upper directly while the USB OS runs.",
			"Put startup changes in /data/etc/rc.local.d/.",
			"Recover with `tc002-tool rootfs reset` or `tc002-tool rootfs safe-boot`, or by creating tc002boot/rootfs.reset or tc002boot/rootfs.safe on the FAT partition.")
	case RootfsClean:
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbRootfsPath,
			What: "Root filesystem mode: clean",
			Note: "root filesystem changes reset every boot; a previous persistent layer stays on TC002DATA unused until a reset"})
	}
	if sel.InternalApp == InternalAppAtomic || sel.Toolbox == ToolboxStock || sel.Toolbox == ToolboxBoth {
		p.Warnings = append(p.Warnings, "Staging this selection is not available yet: only USB apps (AWTRIX NG, Atomicstack), USB nshbox and SSH keys can be written.")
	}
	return p, nil
}

// usbBootText describes what the USB boot starts after this selection.
func usbBootText(sel Selection, tags map[USBAppChoice]string) string {
	label := func(app USBAppChoice) string { return USBAppName(app) + " " + tags[app] }
	var installed []string
	for _, app := range sel.USBApps {
		installed = append(installed, label(app))
	}
	switcher := "; other installed apps can be chosen in the boot switcher at " + SwitcherURL
	switch sel.USBDefault {
	case USBDefaultKeep:
		if len(sel.USBApps) == 0 {
			return "No change to the USB apps (the drive keeps its current app)"
		}
		return "The drive's current app (unchanged); " + strings.Join(installed, " and ") +
			" can be chosen in the boot switcher at " + SwitcherURL
	case USBDefaultStock:
		return "Ulanzi UI from the USB root" + switcher
	default:
		app := USBAppChoice(sel.USBDefault)
		if !sel.HasUSBApp(app) {
			return USBAppName(app) + " (already on the drive)" + switcher
		}
		return label(app) + " (the previous app returns if the first boot is unhealthy)" + switcher
	}
}

func hasPackage(list []packages.Artifact, art packages.Artifact) bool {
	for _, a := range list {
		if a.Repo == art.Repo && a.Tag == art.Tag && a.AssetName == art.AssetName {
			return true
		}
	}
	return false
}
