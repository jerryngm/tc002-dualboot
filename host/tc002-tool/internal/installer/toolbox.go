package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"tc002-tool/internal/installer/packages"
)

// The nshbox command-line tools can live on the clock's internal /data
// partition, installed over Wi-Fi ADB from stock firmware. Only the single
// file StockToolboxPath is written: `nshbox install` is never run and no
// BusyBox links are created or replaced, so applets are invoked directly
// (`nshbox <applet>`). Remove deletes the file only when it is the reviewed
// nshbox this tool installs.
const (
	// StockToolboxPath is where nshbox is installed on the clock.
	StockToolboxPath = "/data/bin/nshbox"
	stockToolboxDir  = "/data/bin"
	// stockToolboxTemp receives the upload; it is renamed over
	// StockToolboxPath only after its SHA-256 has been verified.
	stockToolboxTemp = "/data/bin/.nshbox.tc002-new"
	// maxToolboxRead bounds the readback of a file found at StockToolboxPath.
	maxToolboxRead = 16 << 20
)

// toolboxProbeCmd reports what /data/bin and /data/bin/nshbox are. Only shell
// built-ins are used: the stock shell has no grep or stat.
const toolboxProbeCmd = "d=" + stockToolboxDir + "; p=" + StockToolboxPath + "; " +
	"if [ -L $d ]; then echo dir=link; elif [ -d $d ]; then echo dir=dir; elif [ -e $d ]; then echo dir=other; else echo dir=missing; fi; " +
	"if [ -L $p ]; then echo kind=link; elif [ -f $p ]; then echo kind=file; elif [ -e $p ]; then echo kind=other; else echo kind=missing; fi"

// ErrToolboxNotOurs reports a file at StockToolboxPath that this tool did not
// install (a link, a directory, or a file with another digest). It is never
// replaced or removed.
var ErrToolboxNotOurs = errors.New("installer: " + StockToolboxPath + " was not installed by this tool")

// Kinds of entry found at StockToolboxPath.
const (
	ToolboxMissing = "missing"
	ToolboxFile    = "file"
	ToolboxLink    = "link"
	ToolboxOther   = "other"
)

// ToolboxOptions configures the toolbox operations. The zero value uses the
// reviewed nshbox release and GitHub.
type ToolboxOptions struct {
	// Pin is the reviewed release; zero selects packages.NshboxPinned.
	Pin packages.Pinned
	// Resolver and Client fetch the release for InstallToolbox; nil selects
	// GitHubResolver{Client} and packages.DefaultDoer.
	Resolver Resolver
	Client   packages.Doer
}

func (o ToolboxOptions) pin() packages.Pinned {
	if o.Pin == (packages.Pinned{}) {
		return packages.NshboxPinned
	}
	return o.Pin
}

// ToolboxState is what the clock has at StockToolboxPath.
type ToolboxState struct {
	Path string `json:"path"`
	// Kind is missing, file, link or other.
	Kind string `json:"kind"`
	// SHA256 is the file's digest (Kind file only).
	SHA256 string `json:"sha256,omitempty"`
	// Installed is true when the file is the reviewed nshbox release.
	Installed bool `json:"installed"`
	// Tag is the reviewed release this tool installs.
	Tag string `json:"tag"`
}

// ToolboxResult reports an install or remove.
type ToolboxResult struct {
	State ToolboxState `json:"state"`
	// Changed is false when the clock already had the requested state.
	Changed bool `json:"changed"`
	// Replaced is true when install replaced another nshbox file.
	Replaced bool `json:"replaced,omitempty"`
}

// ToolboxStatus reports whether nshbox is installed on the clock. It does not
// change the clock.
func (in *Installer) ToolboxStatus(ctx context.Context, opts ToolboxOptions) (*ToolboxState, error) {
	tr, err := in.connectStock(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	st, _, err := in.probeToolbox(ctx, tr, opts.pin())
	return st, err
}

// InstallToolbox downloads the reviewed nshbox, uploads it next to
// StockToolboxPath, verifies the upload's SHA-256 on the clock and renames it
// into place. A link or non-file at the path is refused; a file with another
// digest is replaced.
func (in *Installer) InstallToolbox(ctx context.Context, opts ToolboxOptions) (*ToolboxResult, error) {
	pin := opts.pin()
	data, err := in.fetchToolbox(ctx, opts, pin)
	if err != nil {
		return nil, err
	}
	tr, err := in.connectStock(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()

	before, dir, err := in.probeToolbox(ctx, tr, pin)
	if err != nil {
		return nil, err
	}
	switch dir {
	case "dir", ToolboxMissing:
	default:
		return nil, fmt.Errorf("%w: %s is a %s, not a directory; nothing was written", ErrUnsupportedState, stockToolboxDir, dir)
	}
	switch {
	case before.Installed:
		in.emit("toolbox", LevelSuccess, "nshbox "+pin.Tag+" is already installed at "+StockToolboxPath)
		return &ToolboxResult{State: *before}, nil
	case before.Kind == ToolboxLink:
		return nil, fmt.Errorf("%w: it is a symbolic link; existing links are never replaced", ErrToolboxNotOurs)
	case before.Kind == ToolboxOther:
		return nil, fmt.Errorf("%w: it is not a regular file", ErrToolboxNotOurs)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	in.emit("toolbox", LevelWarning, "Writing nshbox to "+stockToolboxDir+" on the clock. Do not unplug power.")
	if out, rc, err := tr.Shell(ctx, "mkdir -p "+stockToolboxDir+" && rm -f "+stockToolboxTemp); err != nil || rc != 0 {
		return nil, fmt.Errorf("prepare %s (rc=%d, err=%v): %s", stockToolboxDir, rc, err, strings.TrimSpace(out))
	}
	if err := in.pushAndVerify(ctx, tr, data, pin.SHA256, stockToolboxTemp, 0o755); err != nil {
		// The verified-or-nothing rule: an unverified upload never takes the name.
		_, _, _ = tr.Shell(context.WithoutCancel(ctx), "rm -f "+stockToolboxTemp)
		return nil, fmt.Errorf("upload nshbox: %w; %s was not changed", err, StockToolboxPath)
	}
	// rename(2) within /data replaces the name atomically; sync commits it.
	if out, rc, err := tr.Shell(ctx, "mv -f "+stockToolboxTemp+" "+StockToolboxPath+" && sync"); err != nil || rc != 0 {
		_, _, _ = tr.Shell(context.WithoutCancel(ctx), "rm -f "+stockToolboxTemp)
		return nil, fmt.Errorf("move nshbox into place (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	after, _, err := in.probeToolbox(ctx, tr, pin)
	if err != nil {
		return nil, fmt.Errorf("check nshbox after install: %w", err)
	}
	if !after.Installed {
		return nil, fmt.Errorf("check nshbox after install: %s is a %s with SHA-256 %q, want %s", StockToolboxPath, after.Kind, after.SHA256, pin.SHA256)
	}
	in.emit("toolbox", LevelSuccess, "nshbox "+pin.Tag+" installed at "+StockToolboxPath+" and verified")
	return &ToolboxResult{State: *after, Changed: true, Replaced: before.Kind == ToolboxFile}, nil
}

// RemoveToolbox deletes StockToolboxPath when it is the reviewed nshbox. A
// link, a non-file or a file with another digest is left alone.
func (in *Installer) RemoveToolbox(ctx context.Context, opts ToolboxOptions) (*ToolboxResult, error) {
	pin := opts.pin()
	tr, err := in.connectStock(ctx)
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	before, _, err := in.probeToolbox(ctx, tr, pin)
	if err != nil {
		return nil, err
	}
	switch {
	case before.Kind == ToolboxMissing:
		in.emit("toolbox", LevelSuccess, "nshbox is not installed; nothing to remove")
		return &ToolboxResult{State: *before}, nil
	case before.Kind == ToolboxLink:
		return nil, fmt.Errorf("%w: it is a symbolic link; links are never removed", ErrToolboxNotOurs)
	case before.Kind != ToolboxFile:
		return nil, fmt.Errorf("%w: it is not a regular file", ErrToolboxNotOurs)
	case !before.Installed:
		return nil, fmt.Errorf("%w: its SHA-256 %s is not nshbox %s; remove it by hand if you want it gone", ErrToolboxNotOurs, before.SHA256, pin.Tag)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in.emit("toolbox", LevelWarning, "Removing "+StockToolboxPath+" from the clock")
	if out, rc, err := tr.Shell(ctx, "rm -f "+StockToolboxPath+" && sync"); err != nil || rc != 0 {
		return nil, fmt.Errorf("remove nshbox (rc=%d, err=%v): %s", rc, err, strings.TrimSpace(out))
	}
	after, _, err := in.probeToolbox(ctx, tr, pin)
	if err != nil {
		return nil, fmt.Errorf("check after remove: %w", err)
	}
	if after.Kind != ToolboxMissing {
		return nil, fmt.Errorf("check after remove: %s is still a %s", StockToolboxPath, after.Kind)
	}
	in.emit("toolbox", LevelSuccess, "nshbox removed from "+StockToolboxPath)
	return &ToolboxResult{State: *after, Changed: true}, nil
}

// connectStock connects, stages tc002-dualboot and refuses a clock running
// the USB system, whose /data is not the internal partition.
func (in *Installer) connectStock(ctx context.Context) (Transport, error) {
	tr, _, err := in.connectAndStageDualboot(ctx)
	if err != nil {
		return nil, err
	}
	st, err := runStatus(ctx, tr)
	if err != nil {
		_ = tr.Close()
		return nil, err
	}
	if st.Softboot {
		_ = tr.Close()
		return nil, ErrSoftbootActive
	}
	return tr, nil
}

// fetchToolbox resolves and downloads the reviewed release.
func (in *Installer) fetchToolbox(ctx context.Context, opts ToolboxOptions, pin packages.Pinned) ([]byte, error) {
	return in.fetchPinned(ctx, "toolbox", opts.Resolver, opts.Client, pin)
}

// probeToolbox reports the entry at StockToolboxPath and what /data/bin is.
func (in *Installer) probeToolbox(ctx context.Context, tr Transport, pin packages.Pinned) (*ToolboxState, string, error) {
	out, rc, err := tr.Shell(ctx, toolboxProbeCmd)
	if err != nil || rc != 0 {
		return nil, "", fmt.Errorf("inspect %s (rc=%d, err=%v): %s", StockToolboxPath, rc, err, strings.TrimSpace(out))
	}
	var dir, kind string
	for _, line := range strings.Fields(out) {
		if v, ok := strings.CutPrefix(line, "dir="); ok {
			dir = v
		} else if v, ok := strings.CutPrefix(line, "kind="); ok {
			kind = v
		}
	}
	switch kind {
	case ToolboxMissing, ToolboxFile, ToolboxLink, ToolboxOther:
	default:
		return nil, "", fmt.Errorf("inspect %s: unexpected reply %q", StockToolboxPath, strings.TrimSpace(out))
	}
	st := &ToolboxState{Path: StockToolboxPath, Kind: kind, Tag: pin.Tag}
	if kind == ToolboxFile {
		if st.SHA256, err = in.remoteSHA256(ctx, tr, StockToolboxPath); err != nil {
			return nil, "", err
		}
		st.Installed = strings.EqualFold(st.SHA256, pin.SHA256)
	}
	return st, dir, nil
}

// remoteSHA256 returns the digest of a file on the clock: from sha256sum when
// the shell has it, else by reading the file back (at most maxToolboxRead).
func (in *Installer) remoteSHA256(ctx context.Context, tr Transport, path string) (string, error) {
	if out, rc, err := tr.Shell(ctx, "sha256sum "+path); err == nil && rc == 0 {
		if sum := parseFirstHexToken(out); sum != "" {
			return sum, nil
		}
	}
	var buf limitedBuffer
	buf.limit = maxToolboxRead
	if _, err := tr.Pull(ctx, path, &buf); err != nil {
		return "", fmt.Errorf("read back %s: %w", path, err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

// limitedBuffer refuses writes past limit bytes.
type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("file is larger than %d bytes", b.limit)
	}
	return b.Buffer.Write(p)
}
