package diskwriter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"unsafe"

	"github.com/awtrix-weather/tc002-tool/internal/usbimage"
)

const (
	chunkSize = 1 << 20
	// alignment covers 512-byte and 4K-native sectors and the buffer address
	// alignment unbuffered Windows device I/O requires.
	alignment = 4096
)

// Progress phases reported by the helper and the GUI.
const (
	PhaseAuth    = "auth"
	PhasePrepare = "prepare"
	PhaseWrite   = "write"
	PhaseVerify  = "verify"
	PhaseRemount = "remount"
)

// UnusableNote tells the user what an interrupted write leaves behind.
const UnusableNote = "The drive is now unusable until it is written again."

// ErrVerifyMismatch is returned when the readback differs from the image.
var ErrVerifyMismatch = errors.New("the drive returned different data than was written, so it may be faulty or counterfeit; the write was not retried")

// ErrCancelled is returned when the user cancels before anything was written.
var ErrCancelled = errors.New("cancelled; nothing was written to the drive")

// UnusableError wraps a failure that happened after the drive was changed.
type UnusableError struct{ Err error }

func (e *UnusableError) Error() string { return e.Err.Error() + ". " + UnusableNote }
func (e *UnusableError) Unwrap() error { return e.Err }

// Device is an opened whole disk.
type Device interface {
	io.Reader
	io.Writer
	io.Seeker
	Sync() error
	Close() error
}

// ProgressFunc receives phase progress in bytes. total is 0 when unknown.
type ProgressFunc func(phase string, done, total int64)

// alignedBuffer returns a size-byte slice whose address is a multiple of
// alignment.
func alignedBuffer(size int) []byte {
	b := make([]byte, size+alignment)
	off := int(uintptr(unsafe.Pointer(&b[0])) & (alignment - 1))
	if off != 0 {
		off = alignment - off
	}
	return b[off : off+size : off+size]
}

func roundUp(n, to int64) int64 { return (n + to - 1) / to * to }

// writeAndVerify streams the decompressed image from src to dev. The first
// chunk, which holds the partition table, is written last so no OS mounts a
// half-written volume. After a flush and a cache drop it reads the written
// length back and compares its SHA-256 with info.SHA256. Any failure after
// the first write is an *UnusableError; nothing is retried.
func writeAndVerify(ctx context.Context, dev Device, src io.Reader, info usbimage.Info, deviceSize int64, dropCache func() error, progress ProgressFunc) error {
	padded := roundUp(info.Size, alignment)
	if info.Size <= 0 || padded > deviceSize {
		return fmt.Errorf("%w (image %d bytes, drive %d bytes)", usbimage.ErrTooLarge, info.Size, deviceSize)
	}
	started := false
	fail := func(err error) error {
		if started {
			return &UnusableError{err}
		}
		return err
	}
	cancelled := func() error {
		if started {
			return &UnusableError{errors.New("writing was cancelled")}
		}
		return ErrCancelled
	}
	head := alignedBuffer(chunkSize)
	buf := alignedBuffer(chunkSize)
	h := sha256.New()
	headLen, err := io.ReadFull(src, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("decompress image: %w", err)
	}
	h.Write(head[:headLen])
	offset := int64(headLen)
	if headLen == chunkSize {
		if _, err := dev.Seek(offset, io.SeekStart); err != nil {
			return fmt.Errorf("seek drive: %w", err)
		}
	}
	for headLen == chunkSize {
		if ctx.Err() != nil {
			return cancelled()
		}
		n, err := io.ReadFull(src, buf)
		if n > 0 {
			h.Write(buf[:n])
			w := roundUp(int64(n), alignment)
			clear(buf[n:w])
			started = true
			if _, err := dev.Write(buf[:w]); err != nil {
				return fail(fmt.Errorf("write drive at byte %d: %w", offset, err))
			}
			offset += int64(n)
			progress(PhaseWrite, offset, info.Size)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return fail(fmt.Errorf("decompress image: %w", err))
		}
	}
	if offset != info.Size || !usbimage.SameDigest(hex.EncodeToString(h.Sum(nil)), info.SHA256) {
		return fail(errors.New("the image changed between its check and the write"))
	}
	if ctx.Err() != nil {
		return cancelled()
	}
	if _, err := dev.Seek(0, io.SeekStart); err != nil {
		return fail(fmt.Errorf("seek drive: %w", err))
	}
	w := roundUp(int64(headLen), alignment)
	clear(head[headLen:w])
	started = true
	if _, err := dev.Write(head[:w]); err != nil {
		return fail(fmt.Errorf("write partition table: %w", err))
	}
	progress(PhaseWrite, info.Size, info.Size)
	if err := dev.Sync(); err != nil {
		return fail(fmt.Errorf("flush drive: %w", err))
	}
	if dropCache != nil {
		if err := dropCache(); err != nil {
			return fail(fmt.Errorf("drop cached drive data before the check: %w", err))
		}
	}
	if _, err := dev.Seek(0, io.SeekStart); err != nil {
		return fail(fmt.Errorf("seek drive: %w", err))
	}
	v := sha256.New()
	var read int64
	for read < padded {
		if ctx.Err() != nil {
			return &UnusableError{errors.New("the check was cancelled before it finished")}
		}
		want := min(int64(chunkSize), padded-read)
		n, err := io.ReadFull(dev, buf[:want])
		if err != nil {
			return fail(fmt.Errorf("read back drive at byte %d: %w", read, err))
		}
		v.Write(buf[:min(int64(n), max(info.Size-read, 0))])
		read += int64(n)
		progress(PhaseVerify, min(read, info.Size), info.Size)
	}
	if !usbimage.SameDigest(hex.EncodeToString(v.Sum(nil)), info.SHA256) {
		return fail(ErrVerifyMismatch)
	}
	return nil
}
