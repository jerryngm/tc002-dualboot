package usbimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ulikunitz/xz"
)

// BootLabel is the FAT32 volume label of the image's first partition.
const BootLabel = "TC002BOOT"

const sectorSize = 512

// MaxImageSize bounds a decompressed image. The TC002 USB image is 512 MiB;
// the bound stops a small .xz file from expanding for hours.
const MaxImageSize int64 = 1 << 30

// ErrNotTC002Image is returned when the decompressed image lacks an MBR whose
// first partition is a FAT32 volume labelled TC002BOOT.
var ErrNotTC002Image = errors.New("not a TC002 USB boot image")

// ErrTooLarge is returned when the decompressed image exceeds the limit,
// normally the size of the target drive.
var ErrTooLarge = errors.New("the image is larger than the drive")

// Info describes a decompressed image.
type Info struct {
	Size           int64  // decompressed bytes
	SHA256         string // SHA-256 of the decompressed bytes
	Label          string
	PartitionStart int64 // byte offset of partition 1
	PartitionSize  int64
}

// NewReader returns a reader of the decompressed image.
func NewReader(compressed []byte) (io.Reader, error) {
	r, err := xz.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("%w: not an xz file (%v)", ErrNotTC002Image, err)
	}
	return r, nil
}

// Inspect decompresses the image once, measures and hashes it, and checks its
// layout. It stops as soon as the image grows past limit. progress, when not
// nil, receives the number of decompressed bytes read so far.
func Inspect(ctx context.Context, compressed []byte, limit int64, progress func(int64)) (Info, error) {
	r, err := NewReader(compressed)
	if err != nil {
		return Info{}, err
	}
	h := sha256.New()
	probe := &layoutProbe{}
	buf := make([]byte, 1<<20)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return Info{}, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			size += int64(n)
			if size > limit {
				return Info{}, fmt.Errorf("%w (the image expands to more than %d bytes)", ErrTooLarge, limit)
			}
			h.Write(buf[:n])
			probe.Write(buf[:n])
			if progress != nil {
				progress(size)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Info{}, fmt.Errorf("%w: decompression failed (%v)", ErrNotTC002Image, err)
		}
	}
	info, err := probe.validate(size)
	if err != nil {
		return Info{}, err
	}
	info.Size = size
	info.SHA256 = hex.EncodeToString(h.Sum(nil))
	return info, nil
}

// layoutProbe records the MBR and the first sector of partition 1 while the
// image streams past.
type layoutProbe struct {
	offset int64
	mbr    []byte
	boot   []byte
	start  int64 // -1 when the MBR does not name a usable partition
}

func (p *layoutProbe) Write(b []byte) {
	for len(b) > 0 {
		switch {
		case len(p.mbr) < sectorSize:
			n := min(sectorSize-len(p.mbr), len(b))
			p.mbr = append(p.mbr, b[:n]...)
			p.advance(b[:n])
			b = b[n:]
			if len(p.mbr) == sectorSize {
				p.start = partitionStart(p.mbr)
			}
		case p.start > 0 && len(p.boot) < sectorSize && p.offset >= p.start:
			n := min(sectorSize-len(p.boot), len(b))
			p.boot = append(p.boot, b[:n]...)
			p.advance(b[:n])
			b = b[n:]
		case p.start > 0 && p.offset < p.start:
			n := int(min(p.start-p.offset, int64(len(b))))
			p.advance(b[:n])
			b = b[n:]
		default:
			p.advance(b)
			b = nil
		}
	}
}

func (p *layoutProbe) advance(b []byte) { p.offset += int64(len(b)) }

func partitionStart(mbr []byte) int64 {
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return -1
	}
	lba := binary.LittleEndian.Uint32(mbr[446+8:])
	if lba == 0 {
		return -1
	}
	return int64(lba) * sectorSize
}

func (p *layoutProbe) validate(size int64) (Info, error) {
	if len(p.mbr) < sectorSize || p.mbr[510] != 0x55 || p.mbr[511] != 0xAA {
		return Info{}, fmt.Errorf("%w: no MBR partition table", ErrNotTC002Image)
	}
	entry := p.mbr[446:462]
	if kind := entry[4]; kind != 0x0B && kind != 0x0C {
		return Info{}, fmt.Errorf("%w: partition 1 has type 0x%02x, expected FAT32 (0x0b or 0x0c)", ErrNotTC002Image, kind)
	}
	start := int64(binary.LittleEndian.Uint32(entry[8:])) * sectorSize
	length := int64(binary.LittleEndian.Uint32(entry[12:])) * sectorSize
	if start == 0 || length == 0 || start+length > size {
		return Info{}, fmt.Errorf("%w: partition 1 lies outside the image", ErrNotTC002Image)
	}
	boot := p.boot
	if len(boot) < sectorSize || boot[510] != 0x55 || boot[511] != 0xAA || string(boot[82:90]) != "FAT32   " {
		return Info{}, fmt.Errorf("%w: partition 1 is not a FAT32 volume", ErrNotTC002Image)
	}
	label := strings.TrimRight(string(boot[71:82]), " \x00")
	if label != BootLabel {
		return Info{}, fmt.Errorf("%w: partition 1 is labelled %q, expected %s", ErrNotTC002Image, label, BootLabel)
	}
	return Info{Label: label, PartitionStart: start, PartitionSize: length}, nil
}
