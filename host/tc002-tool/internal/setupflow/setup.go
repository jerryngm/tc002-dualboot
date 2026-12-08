package setupflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

type Deps struct {
	Resolver     installer.Resolver
	Client       packages.Doer
	VerifyVolume func(string) error
	HomeDir      func() (string, error)
	HostTimezone func() string
	ToolVersion  string
}

func (d Deps) Guided(ctx context.Context, rec *runlog.Recorder, prompter installer.Prompter, sel installer.Selection, keys []installer.SSHPublicKey, timezone string) (installer.Selection, *installer.SetupPreview, error) {
	initial := installer.DefaultGuidedSelection()
	initial.Experimental = sel.Experimental
	initial.AwtrixWebUpdate = sel.AwtrixWebUpdate
	initial.InstalledUSBApps = sel.InstalledUSBApps
	initial.MCUStatus = sel.MCUStatus
	initial.Rootfs = sel.Rootfs
	if timezone == "" && d.HostTimezone != nil {
		timezone = d.HostTimezone()
	}
	end := rec.Step("setup", "host", "guided")
	s, p, e := installer.RunGuidedWith(ctx, prompter, initial, loggingResolver{d.Resolver, rec}, time.Now, installer.GuidedOptions{OfferSSHKey: true, SSHKeys: keys, PreselectSSHKey: true, Timezone: timezone})
	end(e)
	return s, p, e
}
func (d Deps) Preview(ctx context.Context, rec *runlog.Recorder, sel installer.Selection) (*installer.SetupPreview, error) {
	end := rec.Step("setup", "host", "preview")
	p, e := installer.PreviewSetup(ctx, sel, loggingResolver{d.Resolver, rec}, time.Now())
	end(e)
	return p, e
}
func RecordSelection(rec *runlog.Recorder, p *installer.SetupPreview) {
	sel := p.Selection
	wifi := "none"
	if sel.WifiSSID != "" {
		wifi = "set"
	}
	rec.Add(runlog.Record{Component: "setup", Target: "host", Step: "selection", Outcome: runlog.OutcomeInfo,
		Values: map[string]string{"usbApps": usbAppsValue(sel.USBApps), "usbDefault": string(sel.USBDefault), "internalApp": string(sel.InternalApp),
			"toolbox": string(sel.Toolbox), "mcuUpdate": strconv.FormatBool(sel.MCUUpdate), "rootfs": sel.Rootfs, "wifi": wifi,
			"downloadBytes": strconv.FormatInt(p.DownloadBytes, 10)}})
	sshChoice := "none"
	if p.SSHKey != nil {
		sshChoice = p.SSHKey.Type
	}
	rec.Add(runlog.Record{Component: "sshkey", Target: "usb", Step: "selection", Outcome: runlog.OutcomeInfo,
		Values: map[string]string{"choice": sshChoice}})
}
func (d Deps) Stage(ctx context.Context, rec *runlog.Recorder, volume string, p *installer.SetupPreview, drive *installer.DriveSSHKey, progress func(string, string, int64, int64)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if drive != nil && p.Selection.SSHKey == drive.Public.Line {
		end := rec.Step("sshkey", "usb", "drive-key")
		verify := d.VerifyVolume
		if verify == nil {
			verify = func(root string) error { return switcher.PreflightVolume(root, false) }
		}
		if err := verify(volume); err != nil {
			end(err)
			return err
		}
		err := drive.Save()
		end(err)
		if err != nil {
			return fmt.Errorf("clock-only SSH key: %w", err)
		}
		verb := "Created"
		if drive.Reused() {
			verb = "Reusing"
		}
		if progress != nil {
			progress("drive-key", fmt.Sprintf("%s the clock-only SSH key %s (%s %s). %s", verb, installer.DriveKeyPath(volume), drive.Public.TypeLabel(), drive.Public.Fingerprint, installer.DriveKeyWarning), 0, 0)
		}
	}
	st := installer.USBStager{VolumeRoot: volume, ToolVersion: d.ToolVersion, Preview: p, Client: d.Client, VerifyVolume: d.VerifyVolume, Progress: progress}
	end := rec.Step("usb", "usb", "stage")
	err := st.Stage(ctx)
	end(err)
	if err == nil && p.SSHKey != nil {
		rec.Add(runlog.Record{Component: "sshkey", Target: "usb", Step: "stage", Outcome: runlog.OutcomeOK, Values: map[string]string{"choice": p.SSHKey.Type}})
	}
	return err
}
func StageNextSteps(sel installer.Selection) []string {
	var steps []string
	switch {
	case len(sel.USBApps) > 0:
		steps = append(steps, "Eject the drive and boot the clock from USB; each new app is tried once and kept only if healthy.")
	case sel.USBDefault != installer.USBDefaultKeep:
		steps = append(steps, fmt.Sprintf("Eject the drive and boot the clock from USB; it starts %s.", installer.USBAppName(installer.USBAppChoice(sel.USBDefault))))
	case sel.Toolbox != installer.ToolboxNeither:
		steps = append(steps, "Eject the drive and boot the clock from USB to apply the changes.")
	}
	if len(sel.USBApps) > 1 {
		steps = append(steps, fmt.Sprintf("Both apps are installed: switch between them in the boot switcher at %s.", installer.SwitcherURL))
	}
	return steps
}

func (d Deps) SSHNextSteps(k *installer.SSHKeySummary, identity string) []string {
	login := "ssh root@<clock-ip>"
	if identity != "" {
		login = "ssh -i " + d.DisplayPath(identity) + " root@<clock-ip>"
	}
	connect := "Once it has booted from USB, log in with:\n       " + login + "\n"
	if identity == "" {
		connect += "     using the private key that matches " + k.Fingerprint + ".\n"
	}
	connect += "     The clock's IP address is shown on the AWTRIX screen at startup, or in your router's list of devices."
	return []string{
		"Eject the drive, plug it into the clock and power-cycle the clock (unplug and replug its power).",
		connect,
		"To check, put the drive back in this computer: tc002boot/provision/result.txt reports ssh=added\n     (or ssh=present if the key was already there).",
	}
}

// IdentityFor returns the private key path of the key whose line is line.
func IdentityFor(keys []installer.SSHPublicKey, line string) string {
	for _, k := range keys {
		if k.Line == line {
			return k.IdentityFile
		}
	}
	return ""
}

// DisplayPath shortens a path under the home directory to "~/...".
func (d Deps) DisplayPath(p string) string {
	lookup := d.HomeDir
	if lookup == nil {
		lookup = os.UserHomeDir
	}
	home, err := lookup()
	if err != nil || home == "" {
		return p
	}
	if rel, err := filepath.Rel(home, p); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		return "~" + string(filepath.Separator) + rel
	}
	return p
}

// usbAppsValue renders the app list for the debug log ("none" when empty).
func usbAppsValue(apps []installer.USBAppChoice) string {
	if len(apps) == 0 {
		return "none"
	}
	parts := make([]string, len(apps))
	for i, a := range apps {
		parts[i] = string(a)
	}
	return strings.Join(parts, "+")
}

// loggingResolver records each resolution with its verified identity.
type loggingResolver struct {
	r   installer.Resolver
	rec *runlog.Recorder
}

func (l loggingResolver) Awtrix(ctx context.Context, tag string) (packages.Artifact, error) {
	end := l.rec.Step("awtrix", "usb", "resolve")
	a, err := l.r.Awtrix(ctx, tag)
	endWithArtifact(end, "awtrix", a, err)
	return a, err
}

func (l loggingResolver) Pinned(ctx context.Context, p packages.Pinned) (packages.Artifact, error) {
	end := l.rec.Step(p.Name, "", "resolve")
	a, err := l.r.Pinned(ctx, p)
	endWithArtifact(end, p.Name, a, err)
	return a, err
}

// endWithArtifact records the verified identity only on success.
func endWithArtifact(end func(error, ...runlog.Artifact), name string, a packages.Artifact, err error) {
	if err != nil {
		end(err)
		return
	}
	end(nil, runlog.Artifact{Name: name, Tag: a.Tag, Size: a.Size, SHA256: a.SHA256})
}
