package diskwriter

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/awtrix-weather/tc002-tool/internal/usbimage"
)

// HelperCommand is the hidden tc002-gui subcommand that runs elevated.
const HelperCommand = "write-image"

// job is everything the helper needs, parsed from its arguments.
type job struct {
	expect    Identity
	image     string // custom image path; empty for the embedded image
	imageSHA  string // SHA-256 the user approved for the custom image
	confirm   string
	protect   []string
	port      int
	token     string
	spikeGate string
}

// platform is the OS-specific part of the helper.
type platform interface {
	List(context.Context) ([]Disk, error)
	Protection(extra []string) Protection
	// Unmount releases every volume on d; release undoes any volume locks.
	Unmount(context.Context, Disk) (release func(), err error)
	// Open opens the whole disk for reading and writing and reports the size
	// the device itself returns. On macOS it may wait for the user to answer
	// the system password dialog for as long as they like.
	Open(context.Context, Disk) (Device, int64, error)
	// SameDevice returns an error unless dev is the device node at d.Path.
	SameDevice(dev Device, d Disk) error
	DropCache(Device) error
	// Reread asks the OS to re-read the new partition table (best effort).
	Reread(Device)
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// helperArgs builds the helper's arguments. The GUI and the helper share it,
// so the two sides cannot drift apart.
func helperArgs(req WriteRequest, port int, token, spikeGate string) []string {
	d := req.Disk
	args := []string{
		"--device", d.ID, "--expect-path", d.Path, "--expect-size", strconv.FormatInt(d.Size, 10),
		"--expect-model", d.Model, "--expect-serial", d.Serial,
		"--confirm", req.Confirm, "--port", strconv.Itoa(port), "--token", token,
	}
	if req.ImagePath != "" {
		args = append(args, "--image", req.ImagePath, "--image-sha256", req.ImageSHA256)
	}
	for _, p := range req.Protect {
		args = append(args, "--protect", p)
	}
	if spikeGate != "" {
		args = append(args, "--spike-gate", spikeGate)
	}
	return args
}

func parseHelperArgs(args []string) (job, error) {
	var j job
	fs := flag.NewFlagSet(HelperCommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&j.expect.ID, "device", "", "")
	fs.StringVar(&j.expect.Path, "expect-path", "", "")
	fs.Int64Var(&j.expect.Size, "expect-size", 0, "")
	fs.StringVar(&j.expect.Model, "expect-model", "", "")
	fs.StringVar(&j.expect.Serial, "expect-serial", "", "")
	fs.StringVar(&j.image, "image", "", "")
	fs.StringVar(&j.imageSHA, "image-sha256", "", "")
	fs.StringVar(&j.confirm, "confirm", "", "")
	fs.Var((*stringList)(&j.protect), "protect", "")
	fs.IntVar(&j.port, "port", 0, "")
	fs.StringVar(&j.token, "token", "", "")
	fs.StringVar(&j.spikeGate, "spike-gate", "", "")
	if err := fs.Parse(args); err != nil {
		return job{}, err
	}
	switch {
	case fs.NArg() > 0:
		return job{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case j.expect.ID == "" || j.expect.Path == "" || j.expect.Size <= 0:
		return job{}, errors.New("--device, --expect-path and --expect-size are required")
	case j.port <= 0 || j.port > 65535:
		return job{}, errors.New("--port must be a TCP port")
	case !validToken(j.token):
		return job{}, errors.New("--token is invalid")
	case (j.image == "") != (j.imageSHA == ""):
		return job{}, errors.New("--image and --image-sha256 go together")
	}
	return j, nil
}

// HelperMain runs the elevated helper and returns the process exit code.
func HelperMain(args []string) int { return helperMain(args, nativePlatform()) }

func helperMain(args []string, p platform) int {
	j, err := parseHelperArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "write-image:", err)
		return 2
	}
	c, err := dialGUI(j.port, j.token)
	if err != nil {
		fmt.Fprintln(os.Stderr, "write-image:", err)
		return 1
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The GUI cancels with a message; a lost connection cancels too, so the
	// helper never keeps writing after its controller has gone.
	go func() {
		for {
			m, err := c.read()
			if err != nil || m.Cancel {
				cancel()
				return
			}
		}
	}()
	gateOpen := WriterGate().Open || j.spikeGate == GateSpikeValue
	res, err := runJob(ctx, j, gateOpen, p, func(phase string, done, total int64) {
		c.send(message{Phase: phase, Done: done, Total: total})
	})
	if err != nil {
		m := message{Error: err.Error()}
		var unusable *UnusableError
		if errors.As(err, &unusable) {
			m.Error, m.Unusable = unusable.Err.Error(), true
		}
		c.send(m)
		return 1
	}
	c.send(message{Result: res})
	return 0
}

// runJob applies every safety rule, then writes and verifies the drive.
func runJob(ctx context.Context, j job, gateOpen bool, p platform, progress ProgressFunc) (*Result, error) {
	if !gateOpen {
		return nil, ErrWriterGated
	}
	var src *usbimage.Source
	var err error
	if j.image == "" {
		src, err = usbimage.Embedded()
	} else {
		src, err = usbimage.ReadApproved(j.image, j.imageSHA)
	}
	if err != nil {
		return nil, err
	}
	prot := p.Protection(j.protect)
	disks, err := p.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list drives: %w", err)
	}
	d, err := Eligible(disks, prot, j.expect)
	if err != nil {
		return nil, err
	}
	if err := CheckConfirmation(j.confirm, d); err != nil {
		return nil, err
	}
	progress(PhasePrepare, 0, 0)
	info, err := usbimage.Inspect(ctx, src.Data, min(d.Size, usbimage.MaxImageSize), func(n int64) { progress(PhasePrepare, n, 0) })
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, ErrCancelled
		}
		return nil, err
	}
	if roundUp(info.Size, alignment) > d.Size {
		return nil, fmt.Errorf("%w (image %d bytes, drive %d bytes)", usbimage.ErrTooLarge, info.Size, d.Size)
	}
	release, err := p.Unmount(ctx, d)
	if err != nil {
		return nil, err
	}
	defer release()
	// Re-check identity right before opening: the volumes are gone now, but
	// the disk must still be the one the user confirmed.
	disks, err = p.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list drives: %w", err)
	}
	if d, err = Eligible(disks, prot, j.expect); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ErrCancelled
	}
	dev, size, err := p.Open(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", d.Path, err)
	}
	defer dev.Close()
	// Opening may have waited on a password dialog, during which the drive
	// could have been swapped for another that the OS gave the same name.
	// Check once more that the confirmed drive is at this path and that the
	// opened descriptor is that device node, before writing a byte.
	disks, err = p.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list drives: %w", err)
	}
	if d, err = Eligible(disks, prot, j.expect); err != nil {
		return nil, err
	}
	if err := p.SameDevice(dev, d); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ErrCancelled
	}
	if size != j.expect.Size {
		return nil, fmt.Errorf("%w (the device reports %d bytes, expected %d)", ErrIdentityChanged, size, j.expect.Size)
	}
	r, err := usbimage.NewReader(src.Data)
	if err != nil {
		return nil, err
	}
	if err := writeAndVerify(ctx, dev, r, info, size, func() error { return p.DropCache(dev) }, progress); err != nil {
		return nil, err
	}
	p.Reread(dev)
	return &Result{Written: info.Size, SHA256: info.SHA256, Image: src.Name}, nil
}
