package installer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

// USBAppChoice identifies the application that owns the panel when booted from USB.
type USBAppChoice string

const (
	USBAppStock  USBAppChoice = "stock"       // existing Ulanzi UI
	USBAppAwtrix USBAppChoice = "awtrix"      // AWTRIX NG latest stable
	USBAppAtomic USBAppChoice = "atomicstack" // Atomicstack (experimental)
)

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
	USBApp      USBAppChoice      `json:"usbApp"`
	InternalApp InternalAppChoice `json:"internalApp"`
	Toolbox     ToolboxTarget     `json:"toolbox"`
	// MCUUpdate opts into the persistent shared microphone MCU update. Only an
	// explicit, separate choice sets it; hook consent never implies it.
	MCUUpdate    bool `json:"mcuUpdate"`
	Experimental bool `json:"experimental"`
	// WifiSSID, when set, stages AWTRIX Wi-Fi credentials (USB AWTRIX only).
	// WifiReplace overwrites a network the clock already has. The password is
	// never serialized or printed; an empty one means an open network.
	WifiSSID     string `json:"wifiSsid,omitempty"`
	WifiReplace  bool   `json:"wifiReplace,omitempty"`
	WifiPassword Secret `json:"-"`
	// SSHKey, when set, is one canonical authorized_keys line the USB OS adds
	// to Dropbear's root authorized_keys. It is public data.
	SSHKey string `json:"sshKey,omitempty"`
}

// DefaultGuidedSelection is the preselection for a fresh guided setup.
func DefaultGuidedSelection() Selection {
	return Selection{USBApp: USBAppStock, InternalApp: InternalAppStock, Toolbox: ToolboxUSB}
}

// Normalize fills empty fields with "keep current" values.
func (s Selection) Normalize() Selection {
	if s.USBApp == "" {
		s.USBApp = USBAppStock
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

func (s Selection) validate() error {
	switch s.USBApp {
	case USBAppStock, USBAppAwtrix, USBAppAtomic:
	default:
		return fmt.Errorf("unknown USB app %q (stock|awtrix|atomicstack)", s.USBApp)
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
	if (s.USBApp == USBAppAtomic || s.InternalApp == InternalAppAtomic) && !s.Experimental {
		return fmt.Errorf("Atomicstack is gated until its hardware matrix passes; pass --experimental to preview it")
	}
	if s.MCUUpdate && s.USBApp != USBAppAwtrix {
		return fmt.Errorf("the microphone MCU update applies only to USB AWTRIX")
	}
	if s.WifiSSID != "" {
		if s.USBApp != USBAppAwtrix {
			return fmt.Errorf("Wi-Fi credentials apply only to USB AWTRIX")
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
	Awtrix(ctx context.Context) (packages.Artifact, error)
	Pinned(ctx context.Context, p packages.Pinned) (packages.Artifact, error)
}

// GitHubResolver resolves against the GitHub releases API.
type GitHubResolver struct{ Client packages.Doer }

func (g GitHubResolver) Awtrix(ctx context.Context) (packages.Artifact, error) {
	return packages.ResolveAwtrixRelease(ctx, g.Client, "")
}

func (g GitHubResolver) Pinned(ctx context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.ResolvePinned(ctx, g.Client, p)
}

const (
	usbAwtrixRelease = "TC002DATA:/tc002/apps/gens/<id>/runtime (tried once, kept if healthy)"
	usbWifiPath      = "TC002DATA:/awtrix-ng/network/wifi.cred"
	usbToolboxPath   = "TC002DATA:/tc002/tools/bin/nshbox (mounted as /data/tc002/tools/bin/nshbox)"
	stockToolboxPath = "internal /data/bin/nshbox (JFFS2 data partition)"
	usbAtomicPath    = "TC002DATA:/atomicstack"
	usbSSHKeyPath    = "TC002DATA:/etc/dropbear/authorized_keys"
	internalResPath  = "internal mtd3 res"
)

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

	switch sel.USBApp {
	case USBAppStock:
		p.USBBoot = "Ulanzi UI from the USB root (unchanged)"
	case USBAppAwtrix:
		art, err := r.Awtrix(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve AWTRIX NG: %w", err)
		}
		a := add(art)
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbAwtrixRelease, What: "AWTRIX NG " + art.Tag, Package: a})
		if sel.WifiSSID != "" {
			if art.Tag != wifiReviewedTag {
				return nil, fmt.Errorf("%w: Wi-Fi credentials can only be staged for the reviewed AWTRIX release %s, not %s",
					ErrInvalidSelection, wifiReviewedTag, art.Tag)
			}
			what := "Wi-Fi: " + sel.WifiSSID + " (password not shown)"
			if sel.WifiPassword.Len() == 0 {
				what = "Wi-Fi: " + sel.WifiSSID + " (open network, no password)"
			}
			note := "written for AWTRIX only and deleted from the drive after the first boot; a network the clock already has is kept"
			if sel.WifiReplace {
				note = "written for AWTRIX only and deleted from the drive after the first boot; replaces any network the clock already has"
			}
			p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbWifiPath, What: what, Note: note})
		}
		p.USBBoot = "AWTRIX NG " + art.Tag + " (the previous app returns if the first boot is unhealthy)"
		p.Warnings = append(p.Warnings, "AWTRIX microphone: the existing MCU is reused when capable.")
		if sel.MCUUpdate {
			p.Destinations = append(p.Destinations, Destination{Target: "mcu", Path: "shared microphone MCU",
				What: "MCU firmware update", Note: "persists across both boot modes"})
			p.Warnings = append(p.Warnings, "The MCU update persists after the USB drive is removed and affects stock mode.")
		}
	case USBAppAtomic:
		art, err := r.Pinned(ctx, packages.AtomicstackPinned)
		if err != nil {
			return nil, fmt.Errorf("resolve Atomicstack: %w", err)
		}
		a := add(art)
		p.Destinations = append(p.Destinations, Destination{Target: "usb", Path: usbAtomicPath, What: "Atomicstack " + art.Tag, Package: a,
			Note: "experimental; requires the drive to stay mounted"})
		p.USBBoot = "Atomicstack " + art.Tag + " (experimental)"
	}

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
	if sel.USBApp == USBAppAtomic || sel.InternalApp == InternalAppAtomic || sel.MCUUpdate ||
		sel.Toolbox == ToolboxStock || sel.Toolbox == ToolboxBoth {
		p.Warnings = append(p.Warnings, "Staging this selection is not available yet: only USB AWTRIX and USB nshbox can be written.")
	}
	return p, nil
}

func hasPackage(list []packages.Artifact, art packages.Artifact) bool {
	for _, a := range list {
		if a.Repo == art.Repo && a.Tag == art.Tag && a.AssetName == art.AssetName {
			return true
		}
	}
	return false
}
