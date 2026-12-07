// Command tc002-awup-unpack converts an AWTRIX .awup payload (a SquashFS
// image) into the ustar archive and file list the USB system installs as a new
// AWTRIX generation. It runs in the USB initramfs on the clock.
//
// Usage: tc002-awup-unpack <payload.img> <out.tar> <out.files> --release NAME --counter N
//
// Exit codes: 0 ok, 3 invalid image, 1 I/O or argument error.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/awtrix-weather/tc002-tool/internal/releaseimg"
	"github.com/awtrix-weather/tc002-tool/internal/squashfs"
)

const (
	exitOK      = 0
	exitIO      = 1
	exitInvalid = 3

	maxImageBytes   = 16 << 20
	maxArchiveBytes = 64 << 20
	memoryLimit     = 12 << 20
)

func main() {
	debug.SetMemoryLimit(memoryLimit)
	os.Exit(run(os.Args[1:], os.Stderr))
}

type options struct {
	img, tar, files string
	release         string
	counter         uint64
}

func parseArgs(args []string) (options, error) {
	var o options
	var pos []string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--release", "--counter":
			if seen[a] || i+1 >= len(args) {
				return o, fmt.Errorf("%s needs exactly one value", a)
			}
			seen[a] = true
			i++
			if a == "--release" {
				o.release = args[i]
				continue
			}
			n, err := strconv.ParseUint(args[i], 10, 64)
			if err != nil {
				return o, fmt.Errorf("--counter must be a decimal number")
			}
			o.counter = n
		default:
			if strings.HasPrefix(a, "--") {
				return o, fmt.Errorf("unknown option %s", a)
			}
			pos = append(pos, a)
		}
	}
	if len(pos) != 3 || !seen["--release"] || !seen["--counter"] || o.release == "" {
		return o, errors.New("usage: tc002-awup-unpack <payload.img> <out.tar> <out.files> --release NAME --counter N")
	}
	o.img, o.tar, o.files = pos[0], pos[1], pos[2]
	return o, nil
}

func run(args []string, stderr io.Writer) int {
	o, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}
	img, err := readBounded(o.img, maxImageBytes)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, errTooLarge) {
			return exitInvalid
		}
		return exitIO
	}
	tmpTar, err := os.CreateTemp(filepath.Dir(o.tar), ".tmp-*")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}
	defer os.Remove(tmpTar.Name()) // no-op after a successful rename
	defer tmpTar.Close()
	bw := bufio.NewWriterSize(tmpTar, 64<<10)
	files, man, err := releaseimg.Convert(img, nil, bw, maxArchiveBytes)
	img = nil
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if isInvalid(err) {
			return exitInvalid
		}
		return exitIO
	}
	if man.Release != o.release || man.Counter != o.counter {
		fmt.Fprintf(stderr, "error: image manifest release %q counter %d, expected %q counter %d\n",
			man.Release, man.Counter, o.release, o.counter)
		return exitInvalid
	}
	if err := bw.Flush(); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}
	if err := tmpTar.Sync(); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}

	var list strings.Builder
	for _, f := range files {
		fmt.Fprintf(&list, "%s %d %04o %s\n", f.SHA256, f.Size, uint32(f.Mode), f.Path)
	}
	if err := writeFileSynced(o.files, []byte(list.String())); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}
	if err := os.Rename(tmpTar.Name(), o.tar); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitIO
	}
	syncDir(filepath.Dir(o.tar))
	return exitOK
}

func isInvalid(err error) bool {
	return errors.Is(err, releaseimg.ErrMismatch) || errors.Is(err, releaseimg.ErrSpecial) ||
		errors.Is(err, releaseimg.ErrBound) || errors.Is(err, squashfs.ErrCorrupt) ||
		errors.Is(err, squashfs.ErrUnsupported) || errors.Is(err, squashfs.ErrBound) ||
		errors.Is(err, squashfs.ErrNotFound)
}

var errTooLarge = errors.New("image is larger than the allowed bound")

func readBounded(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errTooLarge, limit)
	}
	return data, nil
}

// writeFileSynced writes data to path through a synced temp file in the same
// directory and renames it into place.
func writeFileSynced(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return err
	}
	syncDir(filepath.Dir(p))
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
