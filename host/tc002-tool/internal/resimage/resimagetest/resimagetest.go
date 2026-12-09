// Package resimagetest builds small synthetic inputs for resimage.Build: a
// stock-like res image and an Atomicstack-like runtime tarball. They have
// the real layout but no third-party or per-unit content.
package resimagetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"tc002-tool/internal/backup"
	"tc002-tool/internal/installer/packages"
	"tc002-tool/internal/squashfs"
)

// StockConfig is the synthetic stock EasyUI.cfg.
const StockConfig = "{\n  \"startupLibPath\" : \"/res/lib/libzkgui.so\",\n  \"other\" : \"/res/lib/libzkgui.so is the stock UI\"\n}\n"

// RuntimeTop is the synthetic tarball's top-level directory.
const RuntimeTop = "tc002-runtime-v0.0.1"

// Stock returns an 8 MiB stock-like res image: bin/, etc/EasyUI.cfg,
// lib/libzkgui.so and a ui/ tree, with the stock 0770 modes, owned by
// 1000:1000, padded with 0xFF. mutate may change the tree first.
func Stock(mutate func(*squashfs.Tree) error) ([]byte, error) {
	t := squashfs.NewTree(0o770, 1700000000)
	steps := []error{
		t.Mkdir("bin", 0o770, 1700000001),
		t.Mkdir("etc", 0o770, 1700000002),
		t.Mkdir("lib", 0o770, 1700000003),
		t.Mkdir("ui", 0o770, 1700000004),
		t.WriteFile("bin/hciconfig", bytes.Repeat([]byte("hci"), 5000), 0o770, 1700000005),
		t.WriteFile("etc/EasyUI.cfg", []byte(StockConfig), 0o660, 1700000006),
		t.WriteFile("lib/libzkgui.so", bytes.Repeat([]byte("zkgui"), 40000), 0o770, 1700000007),
		t.WriteFile("ui/icon.png", []byte("\x89PNG icon"), 0o660, 1700000008),
	}
	for _, err := range steps {
		if err != nil {
			return nil, err
		}
	}
	if mutate != nil {
		if err := mutate(t); err != nil {
			return nil, err
		}
	}
	img, err := t.Write(squashfs.WriteOptions{UID: 1000, GID: 1000, ModTime: 1700000009})
	if err != nil {
		return nil, err
	}
	if len(img) > 8<<20 {
		return nil, fmt.Errorf("synthetic stock image is %d bytes", len(img))
	}
	return append(img, bytes.Repeat([]byte{0xFF}, 8<<20-len(img))...), nil
}

// Entry is one tarball member.
type Entry struct {
	Name     string
	Data     []byte
	Typeflag byte // 0 means tar.TypeReg (or TypeDir for names ending in "/")
	Linkname string
}

// RuntimeEntries returns the members of a valid runtime tarball, including
// the macOS "._" companions the real release carries.
func RuntimeEntries() []Entry {
	r := RuntimeTop + "/runtime/"
	bin := func(name string) Entry {
		data := []byte("ELF " + name + " built for /res/bin\n")
		return Entry{Name: r + "zig-out/bin/" + name, Data: bytes.Repeat(data, 64)}
	}
	return []Entry{
		{Name: RuntimeTop + "/"},
		{Name: "._" + RuntimeTop, Data: []byte("apple double")},
		{Name: RuntimeTop + "/README-FIRST.md", Data: []byte("readme")},
		{Name: r},
		{Name: r + "boot/"},
		{Name: r + "zig-out/"},
		{Name: r + "zig-out/bin/"},
		{Name: r + "zig-out/lib/"},
		bin("tc002-supervisor"), bin("tc002d"), bin("tc002-netd"), bin("tc002-ntfy"),
		bin("tc002-audiod"), bin("tc002-berryd"), bin("busybox"),
		{Name: r + "zig-out/bin/._busybox", Data: []byte("apple double")},
		{Name: r + "zig-out/bin/busybox.applets", Data: []byte("ash\nbusybox\ncat\n\n  ls  \nsh\n")},
		{Name: r + "zig-out/lib/libtc002-bootstrap.so", Data: []byte("bootstrap library")},
		{Name: r + "boot/tc002-netup.sh", Data: []byte("#!/bin/sh\necho up\n")},
		{Name: r + "boot/tc002-udhcpc.script", Data: []byte("#!/bin/sh\necho dhcp\n")},
		{Name: r + "tools/tc002-mkimage.sh", Data: []byte("#!/bin/sh\n")},
	}
}

// Tarball gzips entries as a ustar archive with a fixed modification time.
func Tarball(entries []Entry) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	mtime := time.Unix(1764832320, 0)
	for _, e := range entries {
		h := &tar.Header{Name: e.Name, Typeflag: e.Typeflag, Linkname: e.Linkname, Mode: 0o755, ModTime: mtime, Size: int64(len(e.Data))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
			if len(e.Name) > 0 && e.Name[len(e.Name)-1] == '/' {
				h.Typeflag = tar.TypeDir
			}
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(e.Data); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Runtime returns a valid synthetic runtime tarball.
func Runtime() ([]byte, error) { return Tarball(RuntimeEntries()) }

// Pin is a reviewed-release identity for a synthetic runtime tarball.
func Pin(tgz []byte) packages.Pinned {
	sum := sha256.Sum256(tgz)
	return packages.Pinned{Name: "atomicstack", Repo: "atomicstack/tc002-customisation", Tag: "v0.0.1",
		AssetName: RuntimeTop + ".tar.gz", Size: int64(len(tgz)), SHA256: hex.EncodeToString(sum[:])}
}

// WriteBackup creates a backup directory for deviceID in base holding
// mtd3-res.bin and a SHA256SUMS.txt that lists it, and returns its path.
func WriteBackup(base, deviceID string, ts time.Time, res []byte) (string, error) {
	dir := backup.TargetDirIn(base, deviceID, ts)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "mtd3-res.bin"), res, 0o600); err != nil {
		return "", err
	}
	sum := sha256.Sum256(res)
	return dir, backup.WriteSHA256Sums(dir, map[string]string{"mtd3-res.bin": hex.EncodeToString(sum[:])})
}
