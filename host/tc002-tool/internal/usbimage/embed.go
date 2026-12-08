// Package usbimage provides the TC002 USB boot image that the desktop app
// writes to a drive, and the checks every image must pass before it is
// written: digest, MBR layout and the TC002BOOT FAT32 boot partition.
package usbimage

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ImageName is the release asset and embedded file name.
const ImageName = "tc002-usb-boot.img.xz"

// MaxCustomImageBytes bounds a custom compressed image read into memory.
const MaxCustomImageBytes = 256 << 20

const placeholderPrefix = "TC002_PLACEHOLDER"

// ErrPlaceholder is returned when the build carries the development
// placeholder instead of the pinned release image.
var ErrPlaceholder = errors.New("this build does not include the TC002 USB image; release builds embed it with `make embed-usb-image`")

// ErrDigestMismatch is returned when image bytes differ from the approved or
// recorded SHA-256.
var ErrDigestMismatch = errors.New("image SHA-256 does not match")

//go:embed bins/tc002-usb-boot.img.xz
var embeddedImage []byte

//go:embed bins/SHA256SUMS
var embeddedSums string

//go:embed pinned.txt
var pinnedFile string

// Source is a compressed image whose bytes match SHA256.
type Source struct {
	Name   string
	Data   []byte
	SHA256 string
	// Pinned reports that the embedded image matches pinned.txt. A build made
	// with ALLOW_UNPINNED=1 embeds an image that is digest-checked but unpinned.
	Pinned bool
	Custom bool
}

// Pin is the release asset recorded in pinned.txt.
type Pin struct {
	URL    string
	SHA256 string
}

// Embedded returns the image compiled into this binary. It fails closed on
// the development placeholder and on any digest mismatch.
func Embedded() (*Source, error) {
	return embedded(embeddedImage, embeddedSums, pinnedFile)
}

// Pinned returns the release asset recorded in pinned.txt.
func Pinned() (Pin, error) { return ParsePin(pinnedFile) }

func embedded(image []byte, sums, pinned string) (*Source, error) {
	if len(image) == 0 || bytes.HasPrefix(image, []byte(placeholderPrefix)) {
		return nil, ErrPlaceholder
	}
	want, err := sumFor(sums, ImageName)
	if err != nil {
		return nil, err
	}
	got := Digest(image)
	if !SameDigest(got, want) {
		return nil, fmt.Errorf("embedded %s: %w (got %s, SHA256SUMS lists %s)", ImageName, ErrDigestMismatch, got, want)
	}
	src := &Source{Name: ImageName, Data: image, SHA256: got}
	if pin, err := ParsePin(pinned); err == nil && SameDigest(pin.SHA256, got) {
		src.Pinned = true
	}
	return src, nil
}

func sumFor(raw, name string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, placeholderPrefix) {
		return "", ErrPlaceholder
	}
	for _, line := range strings.Split(trimmed, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 2 {
			return "", fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		if strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		if !ValidDigest(fields[0]) {
			return "", fmt.Errorf("invalid SHA-256 for %s in SHA256SUMS", name)
		}
		return strings.ToLower(fields[0]), nil
	}
	return "", fmt.Errorf("SHA256SUMS has no entry for %s", name)
}

// ParsePin reads the url= and sha256= lines of pinned.txt.
func ParsePin(raw string) (Pin, error) {
	var pin Pin
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return Pin{}, fmt.Errorf("malformed pinned.txt line %q", line)
		}
		switch strings.TrimSpace(key) {
		case "url":
			pin.URL = strings.TrimSpace(value)
		case "sha256":
			pin.SHA256 = strings.ToLower(strings.TrimSpace(value))
		default:
			return Pin{}, fmt.Errorf("unknown pinned.txt key %q", key)
		}
	}
	if strings.HasPrefix(pin.URL, placeholderPrefix) || strings.HasPrefix(strings.ToUpper(pin.SHA256), placeholderPrefix) {
		return Pin{}, ErrPlaceholder
	}
	if !strings.HasPrefix(pin.URL, "https://") || !strings.HasSuffix(pin.URL, "/"+ImageName) {
		return Pin{}, fmt.Errorf("pinned.txt url must be an https URL ending in /%s", ImageName)
	}
	if !ValidDigest(pin.SHA256) {
		return Pin{}, errors.New("pinned.txt sha256 must be 64 hexadecimal characters")
	}
	return pin, nil
}

// ReadApproved reads a custom compressed image and requires its SHA-256 to
// equal the digest the user approved. The caller works from the returned
// bytes only, so a file changed after this check cannot reach the drive.
func ReadApproved(path, approved string) (*Source, error) {
	if !ValidDigest(approved) {
		return nil, errors.New("the approved image SHA-256 is not a valid digest")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect image: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("the image must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxCustomImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	if len(data) > MaxCustomImageBytes {
		return nil, fmt.Errorf("the image file is larger than %d MiB", MaxCustomImageBytes>>20)
	}
	got := Digest(data)
	if !SameDigest(got, approved) {
		return nil, fmt.Errorf("%w: the file changed after you approved it (approved %s, now %s)", ErrDigestMismatch, approved, got)
	}
	return &Source{Name: info.Name(), Data: data, SHA256: got, Custom: true}, nil
}

// Digest returns the lowercase hex SHA-256 of b.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ValidDigest reports whether s is a 64-character hexadecimal SHA-256.
func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// SameDigest compares two hex digests case-insensitively in constant time.
func SameDigest(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(a)), []byte(strings.ToLower(b))) == 1
}
