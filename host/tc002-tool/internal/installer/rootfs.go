package installer

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

// RootfsAction is a recovery request for the persistent root filesystem.
type RootfsAction string

const (
	// RootfsReset asks the USB OS to discard the persistent layer on the next boot.
	RootfsReset RootfsAction = "reset"
	// RootfsSafeBoot asks the USB OS to boot once without the persistent layer.
	RootfsSafeBoot RootfsAction = "safe-boot"
	// RootfsResume releases the hold that a failed persistent boot left, so the
	// next boot uses the persistent layer again.
	RootfsResume RootfsAction = "resume"
)

// RootfsFile is one control file the recovery writes under TC002BOOT.
type RootfsFile struct {
	// Path is relative to the volume root, slash separated.
	Path string
	Data []byte
}

// RootfsFiles lists the control files for action, in write order.
func RootfsFiles(action RootfsAction) ([]RootfsFile, error) {
	switch action {
	case RootfsReset:
		return []RootfsFile{{Path: "tc002boot/rootfs.reset", Data: []byte("reset\n")}}, nil
	case RootfsSafeBoot:
		// boot.once grants one Stage1 trial boot even after last=giveup.
		return []RootfsFile{
			{Path: "tc002boot/rootfs.safe", Data: []byte("safe\n")},
			{Path: "tc002boot/boot.once", Data: []byte{}},
		}, nil
	case RootfsResume:
		// No boot.once: a resume is for a clock that already boots.
		return []RootfsFile{{Path: "tc002boot/rootfs.resume", Data: []byte("resume\n")}}, nil
	}
	return nil, fmt.Errorf("%w: unknown rootfs action %q (reset|safe-boot|resume)", ErrInvalidSelection, action)
}

// RootfsRecovery writes the root filesystem recovery control files to a
// mounted TC002BOOT volume.
type RootfsRecovery struct {
	VolumeRoot string
	Action     RootfsAction
	DryRun     bool
	// VerifyVolume overrides the volume preflight; nil uses the switcher check
	// that Stage uses.
	VerifyVolume func(root string) error
}

// Run checks the volume and its media, then writes the control files
// atomically (or only lists them for a dry run). It returns the volume-relative
// paths written or, for a dry run, that would be written. Media that predate
// the persistent root filesystem are refused before anything is written.
func (r RootfsRecovery) Run() ([]string, error) {
	if r.VolumeRoot == "" {
		return nil, errors.New("volume root not set")
	}
	files, err := RootfsFiles(r.Action)
	if err != nil {
		return nil, err
	}
	verify := r.VerifyVolume
	if verify == nil {
		verify = func(root string) error { return switcher.PreflightVolume(root, false) }
	}
	if err := verify(r.VolumeRoot); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadVolume, err)
	}
	if err := DetectProvisioningSupport(r.VolumeRoot); err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	if r.DryRun {
		return paths, nil
	}
	for _, f := range files {
		if err := writeAtomic(filepath.Join(r.VolumeRoot, filepath.FromSlash(f.Path)), f.Data); err != nil {
			return nil, fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	return paths, nil
}
