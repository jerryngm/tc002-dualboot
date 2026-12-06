package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
)

// atomicstackPinned is the reviewed Atomicstack release the stager accepts.
// Tests replace it with a synthetic release.
var atomicstackPinned = packages.AtomicstackPinned

const (
	atomicManifestName = "MANIFEST.sha256"
	maxAtomicManifest  = 64 << 10
	maxAtomicEntries   = 4096
	atomicFileMode     = "755"
)

// atomicstackRuntimeFiles maps each runtime/bin/<name> in the staged archive
// to its path inside the release tarball (relative to the top directory).
var atomicstackRuntimeFiles = map[string]string{
	"busybox":             "runtime/zig-out/bin/busybox",
	"tc002-audiod":        "runtime/zig-out/bin/tc002-audiod",
	"tc002-berryd":        "runtime/zig-out/bin/tc002-berryd",
	"tc002-netd":          "runtime/zig-out/bin/tc002-netd",
	"tc002-ntfy":          "runtime/zig-out/bin/tc002-ntfy",
	"tc002-supervisor":    "runtime/zig-out/bin/tc002-supervisor",
	"tc002d":              "runtime/zig-out/bin/tc002d",
	"tc002-netup.sh":      "runtime/boot/tc002-netup.sh",
	"tc002-udhcpc.script": "runtime/boot/tc002-udhcpc.script",
}

// atomicstackTopDir is the tarball's single top-level directory, named after
// the asset ("tc002-runtime-v0.3.8.tar.gz" -> "tc002-runtime-v0.3.8").
func atomicstackTopDir(art packages.Artifact) (string, error) {
	top, ok := strings.CutSuffix(art.AssetName, ".tar.gz")
	if !ok || !isSafeRelPath(top) || strings.Contains(top, "/") {
		return "", fmt.Errorf("%w: Atomicstack asset name %q is not a .tar.gz", packages.ErrUnsupportedFormat, art.AssetName)
	}
	return top, nil
}

// buildAtomicstackArchive unpacks the verified release tarball in memory and
// returns a deterministic flat ustar archive (bin/ plus the runtime files,
// 0755, uid/gid 0, epoch mtime) and its file list. Every runtime file must be
// listed in the tarball's MANIFEST.sha256 and match it. Links, devices,
// absolute paths, ".." and entries outside the top directory are refused;
// regular "._*" AppleDouble files are skipped.
func buildAtomicstackArchive(art packages.Artifact, tgz []byte) (archive, list []byte, err error) {
	top, err := atomicstackTopDir(art)
	if err != nil {
		return nil, nil, err
	}
	mismatch := func(format string, args ...any) error {
		return fmt.Errorf("%w: Atomicstack "+format, append([]any{packages.ErrManifestMismatch}, args...)...)
	}
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: Atomicstack release is not gzip data", packages.ErrUnsupportedFormat)
	}
	wanted := map[string]bool{atomicManifestName: true}
	for _, src := range atomicstackRuntimeFiles {
		wanted[src] = true
	}
	contents := map[string][]byte{}
	seen := map[string]bool{}
	var total int64
	tr := tar.NewReader(io.LimitReader(zr, maxArchiveSize+1))
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: Atomicstack release: %v", packages.ErrUnsupportedFormat, err)
		}
		if n >= maxAtomicEntries {
			return nil, nil, fmt.Errorf("%w: Atomicstack release has more than %d entries", packages.ErrBoundExceeded, maxAtomicEntries)
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !isSafeRelPath(name) || path.Clean(name) != name {
			return nil, nil, fmt.Errorf("%w: Atomicstack entry %q is unsafe", packages.ErrPathEscape, h.Name)
		}
		// The release is packed on macOS, so each member has a "._name"
		// AppleDouble companion, one of them beside the top directory. They
		// hold only Finder metadata and are never staged.
		if h.Typeflag == tar.TypeReg && strings.HasPrefix(path.Base(name), "._") {
			if total += h.Size; h.Size < 0 || total > maxArchiveSize {
				return nil, nil, fmt.Errorf("%w: Atomicstack release expands beyond %d bytes", packages.ErrBoundExceeded, maxArchiveSize)
			}
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, nil, fmt.Errorf("%w: Atomicstack release: %v", packages.ErrUnsupportedFormat, err)
			}
			continue
		}
		if name != top && !strings.HasPrefix(name, top+"/") {
			return nil, nil, fmt.Errorf("%w: Atomicstack entry %q is outside %s/", packages.ErrPathEscape, h.Name, top)
		}
		if seen[name] {
			return nil, nil, mismatch("entry %q appears twice", name)
		}
		seen[name] = true
		rel := strings.TrimPrefix(strings.TrimPrefix(name, top), "/")
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, nil, fmt.Errorf("%w: Atomicstack entry %q", packages.ErrSpecialFile, h.Name)
		}
		if h.Size < 0 {
			return nil, nil, mismatch("entry %q has a negative size", name)
		}
		if total += h.Size; total > maxArchiveSize {
			return nil, nil, fmt.Errorf("%w: Atomicstack release expands beyond %d bytes", packages.ErrBoundExceeded, maxArchiveSize)
		}
		if !wanted[rel] {
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, nil, fmt.Errorf("%w: Atomicstack release: %v", packages.ErrUnsupportedFormat, err)
			}
			continue
		}
		if rel == atomicManifestName && h.Size > maxAtomicManifest {
			return nil, nil, fmt.Errorf("%w: Atomicstack %s exceeds %d bytes", packages.ErrBoundExceeded, atomicManifestName, maxAtomicManifest)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: Atomicstack release: %v", packages.ErrUnsupportedFormat, err)
		}
		if int64(len(data)) != h.Size {
			return nil, nil, mismatch("entry %q is truncated", name)
		}
		contents[rel] = data
	}
	rawManifest, ok := contents[atomicManifestName]
	if !ok {
		return nil, nil, mismatch("release lacks %s", atomicManifestName)
	}
	manifest, err := parseAtomicManifest(rawManifest)
	if err != nil {
		return nil, nil, err
	}

	names := make([]string, 0, len(atomicstackRuntimeFiles))
	for name := range atomicstackRuntimeFiles {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	var lb strings.Builder
	tw := tar.NewWriter(&buf)
	epoch := time.Unix(0, 0).UTC()
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "bin/", Mode: 0o755, ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		src := atomicstackRuntimeFiles[name]
		want, listed := manifest[src]
		if !listed {
			return nil, nil, mismatch("%s does not list %s", atomicManifestName, src)
		}
		data, present := contents[src]
		if !present {
			return nil, nil, mismatch("release lacks %s", src)
		}
		if len(data) == 0 {
			return nil, nil, mismatch("%s is empty", src)
		}
		sum := sha256Hex(data)
		if sum != want {
			return nil, nil, mismatch("%s differs from %s", src, atomicManifestName)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "bin/" + name, Mode: 0o755, Size: int64(len(data)),
			ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
			return nil, nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, nil, err
		}
		fmt.Fprintf(&lb, "%s %d %s bin/%s\n", sum, len(data), atomicFileMode, name)
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if buf.Len() > maxArchiveSize {
		return nil, nil, fmt.Errorf("%w: Atomicstack archive exceeds %d bytes", packages.ErrBoundExceeded, maxArchiveSize)
	}
	return buf.Bytes(), []byte(lb.String()), nil
}

// parseAtomicManifest reads "<sha256>  <relpath>" lines (sha256sum format).
// Any malformed or duplicated line fails the whole manifest.
func parseAtomicManifest(raw []byte) (map[string]string, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: Atomicstack %s: "+format, append([]any{packages.ErrManifestMismatch, atomicManifestName}, args...)...)
	}
	out := map[string]string{}
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil, bad("is empty")
	}
	for i, line := range strings.Split(text, "\n") {
		sum, rel, ok := strings.Cut(line, "  ")
		if !ok || len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
			return nil, bad("line %d is malformed", i+1)
		}
		rel = strings.TrimPrefix(rel, "./")
		if !isSafeRelPath(rel) {
			return nil, bad("line %d has an unsafe path", i+1)
		}
		if _, dup := out[rel]; dup {
			return nil, bad("lists %s twice", rel)
		}
		out[rel] = sum
	}
	return out, nil
}
