// Package usbimagetest builds small synthetic TC002 USB images for tests.
package usbimagetest

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/ulikunitz/xz"
)

// Raw returns an uncompressed image of size bytes: an MBR whose first
// partition starts at 64 KiB with type 0x0c, holding a FAT32 boot sector
// labelled label. The remaining bytes follow a fixed pattern.
func Raw(size int, label string) []byte {
	const start = 64 << 10
	img := make([]byte, size)
	for i := range img {
		img[i] = byte(i*7 + i/4096)
	}
	mbr := img[:512]
	clear(mbr)
	entry := mbr[446:462]
	entry[4] = 0x0c
	binary.LittleEndian.PutUint32(entry[8:], start/512)
	binary.LittleEndian.PutUint32(entry[12:], uint32((size-start)/512))
	mbr[510], mbr[511] = 0x55, 0xAA
	boot := img[start : start+512]
	clear(boot)
	boot[0], boot[1], boot[2] = 0xEB, 0x58, 0x90
	copy(boot[71:82], []byte(label + "           ")[:11])
	copy(boot[82:90], "FAT32   ")
	boot[510], boot[511] = 0x55, 0xAA
	return img
}

// Compress xz-compresses raw.
func Compress(t testing.TB, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := xz.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Image returns a compressed TC002 image of size bytes and its raw bytes.
func Image(t testing.TB, size int, label string) (compressed, raw []byte) {
	raw = Raw(size, label)
	return Compress(t, raw), raw
}
