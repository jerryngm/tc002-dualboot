package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"tc002-tool/internal/diskwriter"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/usbimage"
)

func init() {
	Register("drive.list", listDrives)
	Register("drive.image", chooseDriveImage)
	Register("drive.write", writeDrive)
	Register("drive.eject", ejectDrive)
}

// Seams replaced by tests; nothing in the tests touches a real disk.
var (
	diskList          = diskwriter.List
	diskProtection    = func() diskwriter.Protection { return diskwriter.DefaultProtection() }
	diskWrite         = diskwriter.Write
	diskRemount       = diskwriter.Remount
	diskEjectDisk     = diskwriter.EjectDisk
	diskEjectVolume   = diskwriter.EjectVolume
	embeddedUSBImage  = usbimage.Embedded
	pinnedUSBImage    = usbimage.Pinned
	writerGate        = diskwriter.WriterGate
	checkWrittenDrive = checkSetupVolume
)

const defaultBootImageURL = "https://github.com/jerryngm/tc002-dualboot/releases/latest/download/" + usbimage.ImageName

// maxUploadImage keeps a custom image within the 12 MiB request limit of
// /api/start after base64 encoding.
const maxUploadImage = 8 << 20

// StopWord is the word the user types to stop a drive write. Only a cancel
// request carrying it stops the write; the header Cancel button is hidden.
const StopWord = "STOP"

type driveView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Serial    string `json:"serial"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SizeLabel string `json:"sizeLabel"`
	Bus       string `json:"bus"`
	Holds     string `json:"holds"`
	Warning   string `json:"warning,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type imageView struct {
	Available bool   `json:"available"`
	Name      string `json:"name,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
	ImageSize int64  `json:"imageSize,omitempty"`
	Pinned    bool   `json:"pinned"`
	Custom    bool   `json:"custom"`
	Problem   string `json:"problem,omitempty"`
}

type driveListing struct {
	Gate        diskwriter.Gate `json:"gate"`
	GateNote    string          `json:"gateNote,omitempty"`
	DownloadURL string          `json:"downloadUrl"`
	Image       imageView       `json:"image"`
	Custom      *imageView      `json:"custom"`
	Disks       []driveView     `json:"disks"`
	Hidden      []driveView     `json:"hidden"`
	Elevation   string          `json:"elevation"`
	ConfirmWord string          `json:"confirmWord"`
	StopWord    string          `json:"stopWord"`
}

func viewDisk(d diskwriter.Disk) driveView {
	name := d.Model
	if name == "" {
		name = "USB drive"
	}
	holds := strings.Join(d.Labels, ", ")
	if holds == "" {
		holds = "no named volumes"
	}
	return driveView{ID: d.ID, Name: name, Model: d.Model, Serial: d.Serial, Path: d.Path, Size: d.Size,
		SizeLabel: diskwriter.SizeLabel(d.Size), Bus: d.Bus, Holds: holds}
}

func elevationNote() string {
	switch runtime.GOOS {
	case "darwin":
		return "macOS shows its own password window. This app never sees your password."
	case "windows":
		return "Windows asks “Do you want to allow this app to make changes to your device?”. Choose Yes."
	default:
		return "Your system shows its own password prompt. If none appears, this app shows a command to run in a terminal instead."
	}
}

func embeddedView() imageView {
	src, err := embeddedUSBImage()
	if err != nil {
		return imageView{Problem: err.Error()}
	}
	return imageView{Available: true, Name: src.Name, SHA256: src.SHA256, Bytes: int64(len(src.Data)), Pinned: src.Pinned}
}

func bootImageDownloadURL() string {
	if pin, err := pinnedUSBImage(); err == nil && pin.URL != "" {
		return pin.URL
	}
	return defaultBootImageURL
}

func listDrives(ctx context.Context, _ *Session, _ json.RawMessage) (any, error) {
	disks, err := diskList(ctx)
	if err != nil {
		return nil, fmt.Errorf("list drives: %w", err)
	}
	l := diskwriter.Filter(disks, diskProtection())
	out := driveListing{Gate: writerGate(), DownloadURL: bootImageDownloadURL(), Image: embeddedView(), Custom: customImage.view(),
		Disks: []driveView{}, Hidden: []driveView{}, Elevation: elevationNote(), ConfirmWord: diskwriter.ConfirmWord, StopWord: StopWord}
	if !out.Gate.Open {
		out.GateNote = diskwriter.ErrWriterGated.Error()
	}
	for _, c := range l.Eligible {
		v := viewDisk(c.Disk)
		v.Warning = c.Warning
		out.Disks = append(out.Disks, v)
	}
	for _, h := range l.Hidden {
		v := viewDisk(h.Disk)
		v.Reason = h.Reason
		out.Hidden = append(out.Hidden, v)
	}
	return out, nil
}

// approvedImage is the custom image the user chose. The GUI stores it in a
// private temporary folder; the helper re-reads it and accepts it only if
// its SHA-256 still equals the digest shown to the user.
type approvedImage struct {
	mu        sync.Mutex
	dir, path string
	name, sha string
	bytes     int64
	imageSize int64
}

var customImage approvedImage

func (a *approvedImage) view() *imageView {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.path == "" {
		return nil
	}
	return &imageView{Available: true, Custom: true, Name: a.name, SHA256: a.sha, Bytes: a.bytes, ImageSize: a.imageSize}
}

func (a *approvedImage) get() (path, sha string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.path, a.sha, a.path != ""
}

func (a *approvedImage) clearLocked() {
	if a.dir != "" {
		os.RemoveAll(a.dir)
	}
	a.dir, a.path, a.name, a.sha, a.bytes, a.imageSize = "", "", "", "", 0, 0
}

func (a *approvedImage) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clearLocked()
}

func chooseDriveImage(ctx context.Context, _ *Session, raw json.RawMessage) (any, error) {
	var req struct {
		Name string
		Data []byte
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if len(req.Data) == 0 {
		customImage.clear()
		return nil, nil
	}
	if len(req.Data) > maxUploadImage {
		return nil, fmt.Errorf("choose an image of at most %d MiB", maxUploadImage>>20)
	}
	// A TC002 image expands to 512 MiB; the bound stops a crafted .xz from
	// keeping the session busy. Inspect stops when ctx is cancelled.
	info, err := usbimage.Inspect(ctx, req.Data, usbimage.MaxImageSize, nil)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "tc002-gui-image-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, usbimage.ImageName)
	if err := os.WriteFile(path, req.Data, 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	name := filepath.Base(strings.ReplaceAll(req.Name, `\`, "/"))
	if name == "." || name == "/" || name == "" {
		name = usbimage.ImageName
	}
	customImage.mu.Lock()
	customImage.clearLocked()
	customImage.dir, customImage.path, customImage.name = dir, path, name
	customImage.sha, customImage.bytes, customImage.imageSize = usbimage.Digest(req.Data), int64(len(req.Data)), info.Size
	customImage.mu.Unlock()
	return customImage.view(), nil
}

type driveWriteRequest struct {
	Disk, Path, Model, Serial string
	Size                      int64
	Confirm                   string
	Custom                    bool
	// ImageSHA256 is the image digest the confirmation showed; the write
	// uses that image or none.
	ImageSHA256 string
}

type driveWriteResult struct {
	Disk    string `json:"disk"`
	Name    string `json:"name"`
	Volume  string `json:"volume"`
	Written int64  `json:"written"`
	SHA256  string `json:"sha256"`
	Image   string `json:"image"`
	Problem string `json:"problem,omitempty"`
}

var phaseSteps = map[string][2]string{
	diskwriter.PhaseAuth:    {"ADMIN", "Waiting for administrator permission"},
	diskwriter.PhasePrepare: {"CHECK", "Checking the image"},
	diskwriter.PhaseWrite:   {"WRITE", "Writing image"},
	diskwriter.PhaseVerify:  {"VERIFY", "Checking what was written"},
	diskwriter.PhaseRemount: {"OPEN", "Opening TC002BOOT"},
}

func progressFor(e diskwriter.Event) installer.ProgressEvent {
	step := phaseSteps[e.Phase]
	msg := step[1]
	if e.Text != "" {
		msg = e.Text
	}
	return installer.ProgressEvent{Step: step[0], Message: msg, Current: e.Done, Total: e.Total}
}

// protectedPaths are sent to the helper, which may run as root with root's
// home folder: the user's home and this app must stay protected.
func protectedPaths() []string {
	var out []string
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, home)
	}
	if exe, err := os.Executable(); err == nil {
		out = append(out, exe)
	}
	return out
}

func writeDrive(ctx context.Context, s *Session, raw json.RawMessage) (any, error) {
	var req driveWriteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if !writerGate().Open {
		return nil, diskwriter.ErrWriterGated
	}
	if req.ImageSHA256 == "" {
		return nil, errors.New("the request does not name the image you confirmed")
	}
	changed := errors.New("the image changed after you confirmed it; choose it again")
	wr := diskwriter.WriteRequest{Confirm: req.Confirm, Protect: protectedPaths()}
	if req.Custom {
		path, sha, ok := customImage.get()
		if !ok {
			return nil, errors.New("choose the custom image again")
		}
		if !usbimage.SameDigest(sha, req.ImageSHA256) {
			return nil, changed
		}
		wr.ImagePath, wr.ImageSHA256 = path, sha
	} else if src, err := embeddedUSBImage(); err != nil {
		return nil, err
	} else if !usbimage.SameDigest(src.SHA256, req.ImageSHA256) {
		return nil, changed
	}
	disks, err := diskList(ctx)
	if err != nil {
		return nil, fmt.Errorf("list drives: %w", err)
	}
	want := diskwriter.Identity{ID: req.Disk, Path: req.Path, Size: req.Size, Model: req.Model, Serial: req.Serial}
	d, err := diskwriter.Eligible(disks, diskProtection(), want)
	if err != nil {
		return nil, err
	}
	if err := diskwriter.CheckConfirmation(req.Confirm, d); err != nil {
		return nil, err
	}
	wr.Disk = d
	if req.Custom {
		// The private copy is removed whatever the outcome; a retry needs the
		// image chosen and checked again.
		defer customImage.clear()
	}
	var res *diskwriter.Result
	err = s.Critical(StopWord, func() (err error) {
		res, err = diskWrite(ctx, wr, func(e diskwriter.Event) { s.Progress(progressFor(e)) })
		return err
	})
	if err != nil {
		return nil, err
	}
	out := driveWriteResult{Disk: d.ID, Name: viewDisk(d).Name, Written: res.Written, SHA256: res.SHA256, Image: res.Image}
	s.Progress(progressFor(diskwriter.Event{Phase: diskwriter.PhaseRemount}))
	vol, err := diskRemount(ctx, d)
	if err != nil {
		out.Problem = err.Error()
	} else if err := checkWrittenDrive(vol); err != nil {
		out.Volume, out.Problem = vol, err.Error()
	} else {
		out.Volume = vol
	}
	s.Progress(progressFor(diskwriter.Event{Phase: diskwriter.PhaseRemount, Done: 1, Total: 1}))
	return out, nil
}

func ejectDrive(ctx context.Context, _ *Session, raw json.RawMessage) (any, error) {
	var req struct{ Disk, Volume string }
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	var err error
	switch {
	case req.Disk != "":
		err = diskEjectDisk(ctx, req.Disk)
	case req.Volume != "":
		err = diskEjectVolume(ctx, req.Volume)
	default:
		err = errors.New("choose a drive to eject")
	}
	if err != nil {
		return nil, err
	}
	return "Drive ejected. You can unplug it now.", nil
}
