// Package resimage builds a clock's Atomicstack res image in memory from the
// clock's own stock res backup and the reviewed Atomicstack runtime tarball.
//
// It follows platform/tc002-res/build-res-image.sh (itself the upstream
// runtime/tools/tc002-mkimage.sh steps) without Docker or external tools: the
// stock SquashFS is unpacked with internal/squashfs, the runtime is added to
// bin/ and lib/, EasyUI.cfg is pointed at the Atomicstack bootstrap, and the
// tree is written back as xz SquashFS (128 KiB blocks, no xattrs, every inode
// owned by 1000:1000), padded with 0xFF to the 8 MiB partition. Both inputs
// are treated as hostile: sizes, entry counts and paths are bounded.
package resimage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"tc002-tool/internal/squashfs"
)

const (
	// ImageSize is the res partition (mtd3) size; stock backups are exactly
	// this long and built images are padded to it.
	ImageSize = 8 << 20
	// Owner is the uid and gid of every inode (mksquashfs -force-uid/-gid).
	Owner = 1000

	maxRuntimeTarGz   = 32 << 20
	maxRuntimeExpand  = 128 << 20
	maxRuntimeEntries = 4096
	maxRuntimeMember  = 32 << 20
	maxApplets        = 1024

	stockUILib     = "/res/lib/libzkgui.so"
	bootstrapLib   = "/res/lib/libtc002-bootstrap.so"
	easyUIConfig   = "etc/EasyUI.cfg"
	bootstrapName  = "libtc002-bootstrap.so"
	appletsMember  = "zig-out/bin/busybox.applets"
	bootstrapSrc   = "zig-out/lib/" + bootstrapName
	supervisorPath = "zig-out/bin/tc002-supervisor"
)

// ErrInput reports a stock image or runtime tarball the build refuses.
var ErrInput = errors.New("resimage: input rejected")

// runtimeBinaries are copied from zig-out/bin, bootScripts from boot, both to
// bin/ with mode 0755, in the reference script's order.
var (
	runtimeBinaries = []string{"tc002-supervisor", "tc002d", "tc002-netd", "tc002-ntfy", "tc002-audiod", "tc002-berryd", "busybox"}
	bootScripts     = []string{"tc002-netup.sh", "tc002-udhcpc.script"}
)

// Report describes a built image.
type Report struct {
	// SquashfsSize is the SquashFS length before the 0xFF padding.
	SquashfsSize int `json:"squashfsSize"`
	// SHA256 is the digest of the padded 8 MiB image, as read back from mtd3.
	SHA256 string `json:"sha256"`
	// RuntimeDir is the tarball's top-level directory, e.g. tc002-runtime-v0.3.8.
	RuntimeDir string `json:"runtimeDir"`
	// Applets is the number of BusyBox applet links created in bin/.
	Applets int `json:"applets"`
}

func reject(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInput}, args...)...)
}

// Build returns the padded Atomicstack res image for the clock whose stock
// res backup is stock (exactly ImageSize bytes), using runtimeTarGz, an
// Atomicstack tc002-runtime-*.tar.gz. The caller is responsible for checking
// the tarball against the reviewed digest.
//
// One reference step is not repeated: the script runs `sh -n` on the two boot
// scripts. There is no shell here; the scripts are copied byte for byte from
// the digest-pinned release, which is what the parity check compares.
func Build(stock, runtimeTarGz []byte) ([]byte, Report, error) {
	var rep Report
	if len(stock) != ImageSize {
		return nil, rep, reject("stock res must be exactly %d bytes, got %d", ImageSize, len(stock))
	}
	src, err := squashfs.Open(stock)
	if err != nil {
		return nil, rep, reject("stock res is not a readable SquashFS: %v", err)
	}
	if _, err := src.ReadFile("lib/libzkgui.so"); err != nil {
		return nil, rep, reject("stock res has no lib/libzkgui.so")
	}
	if cfg, err := src.ReadFile(easyUIConfig); err != nil || !bytes.Contains(cfg, []byte(stockUILib)) {
		return nil, rep, reject("EasyUI.cfg does not point at libzkgui.so")
	}

	rt, err := readRuntime(runtimeTarGz)
	if err != nil {
		return nil, rep, err
	}
	rep.RuntimeDir = rt.top
	if !bytes.Contains(rt.files[supervisorPath].data, []byte("/res/bin")) {
		return nil, rep, reject("runtime not built for /res/bin")
	}
	applets, err := parseApplets(rt.files[appletsMember].data)
	if err != nil {
		return nil, rep, err
	}

	tree, err := unpack(src)
	if err != nil {
		return nil, rep, err
	}
	copyIn := func(dst, member string) error {
		m := rt.files[member]
		if err := tree.WriteFile(dst, m.data, 0o755, m.mtime); err != nil {
			return reject("copy %s to %s: %v", member, dst, err)
		}
		return nil
	}
	for _, b := range runtimeBinaries {
		if err := copyIn("bin/"+b, "zig-out/bin/"+b); err != nil {
			return nil, rep, err
		}
	}
	for _, s := range bootScripts {
		if err := copyIn("bin/"+s, "boot/"+s); err != nil {
			return nil, rep, err
		}
	}
	linkTime := src.ModTime()
	for _, ap := range applets {
		if err := tree.Symlink("busybox", "bin/"+ap, linkTime); err != nil {
			return nil, rep, reject("link applet %s: %v", ap, err)
		}
	}
	rep.Applets = len(applets)
	if err := copyIn("lib/"+bootstrapName, bootstrapSrc); err != nil {
		return nil, rep, err
	}
	for _, d := range []string{"", "bin", "lib", "etc"} {
		if err := tree.Chmod(d, 0o755); err != nil {
			return nil, rep, reject("chmod %q: %v", d, err)
		}
	}
	st, err := tree.Stat(easyUIConfig)
	if err != nil || !st.Mode.IsRegular() {
		return nil, rep, reject("%s is not a regular file", easyUIConfig)
	}
	cfg, _ := tree.ReadFile(easyUIConfig)
	cfg = retarget(cfg)
	if !bytes.Contains(cfg, []byte("libtc002-bootstrap")) {
		return nil, rep, reject("EasyUI.cfg was not retargeted")
	}
	if err := tree.WriteFile(easyUIConfig, cfg, st.Mode&^fs.ModeType, st.ModTime); err != nil {
		return nil, rep, reject("rewrite %s: %v", easyUIConfig, err)
	}

	img, err := tree.Write(squashfs.WriteOptions{UID: Owner, GID: Owner, ModTime: src.ModTime()})
	if err != nil {
		return nil, rep, fmt.Errorf("resimage: write SquashFS: %w", err)
	}
	if len(img) > ImageSize {
		return nil, rep, reject("image is %d bytes; res holds %d", len(img), ImageSize)
	}
	rep.SquashfsSize = len(img)
	if err := selfCheck(img, rt.files[bootstrapSrc].data); err != nil {
		return nil, rep, err
	}
	out := make([]byte, ImageSize)
	copy(out, img)
	for i := len(img); i < ImageSize; i++ {
		out[i] = 0xFF // erased NOR, so the write covers all of res
	}
	sum := sha256.Sum256(out)
	rep.SHA256 = hex.EncodeToString(sum[:])
	return out, rep, nil
}

// unpack copies the stock image into a Tree, keeping modes, links and
// modification times. Ownership is replaced when writing.
func unpack(src *squashfs.FS) (*squashfs.Tree, error) {
	var tree *squashfs.Tree
	err := src.WalkAll(func(e squashfs.Entry) error {
		perm := e.Mode &^ fs.ModeType
		switch {
		case e.Path == ".":
			tree = squashfs.NewTree(perm, e.ModTime)
			return nil
		case e.Mode.IsDir():
			return tree.Mkdir(e.Path, perm, e.ModTime)
		case e.Mode&fs.ModeSymlink != 0:
			return tree.Symlink(e.Target, e.Path, e.ModTime)
		}
		data, err := src.ReadFile(e.Path)
		if err != nil {
			return err
		}
		return tree.WriteFile(e.Path, data, perm, e.ModTime)
	})
	if err != nil {
		return nil, reject("unpack stock res: %v", err)
	}
	return tree, nil
}

// retarget applies the script's sed "s#libzkgui#bootstrap#": the first
// occurrence on each line.
func retarget(cfg []byte) []byte {
	lines := strings.Split(string(cfg), "\n")
	for i, l := range lines {
		lines[i] = strings.Replace(l, stockUILib, bootstrapLib, 1)
	}
	return []byte(strings.Join(lines, "\n"))
}

// parseApplets reads busybox.applets like the script's `while read -r ap`:
// one name per newline-terminated line, surrounding blanks trimmed, empty
// lines and "busybox" skipped. Names with "/", "." and ".." are refused, as
// are control characters and an unterminated last line (which `read` would
// silently drop).
func parseApplets(raw []byte) ([]string, error) {
	text := string(raw)
	if text != "" && !strings.HasSuffix(text, "\n") {
		return nil, reject("busybox.applets does not end with a newline")
	}
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		ap := strings.Trim(line, " \t")
		if ap == "" || ap == "busybox" {
			continue
		}
		if strings.Contains(ap, "/") || ap == "." || ap == ".." || len(ap) > 255 ||
			strings.ContainsFunc(ap, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, reject("odd applet name: %q", ap)
		}
		if seen[ap] {
			continue // ln -sf again is a no-op
		}
		if seen[ap] = true; len(seen) > maxApplets {
			return nil, reject("more than %d applets", maxApplets)
		}
		out = append(out, ap)
	}
	return out, nil
}

// selfCheck reopens the image with the reader: the bootstrap library must
// read back intact and EasyUI.cfg must start it.
func selfCheck(img, bootstrap []byte) error {
	fsys, err := squashfs.Open(img)
	if err != nil {
		return fmt.Errorf("resimage: built image does not read back: %w", err)
	}
	got, err := fsys.ReadFile("lib/" + bootstrapName)
	if err != nil || !bytes.Equal(got, bootstrap) {
		return fmt.Errorf("resimage: built image: bootstrap library does not read back (%v)", err)
	}
	cfg, err := fsys.ReadFile(easyUIConfig)
	if err != nil || !bytes.Contains(cfg, []byte(bootstrapLib)) {
		return fmt.Errorf("resimage: built image: EasyUI.cfg does not start the bootstrap (%v)", err)
	}
	return nil
}

type member struct {
	data  []byte
	mtime uint32
}

type runtimeFiles struct {
	top   string            // the single "<top>/runtime" directory's parent
	files map[string]member // keyed by path relative to <top>/runtime
}

// wantedMembers are the runtime files the build reads.
func wantedMembers() map[string]bool {
	w := map[string]bool{appletsMember: true, bootstrapSrc: true}
	for _, b := range runtimeBinaries {
		w["zig-out/bin/"+b] = true
	}
	for _, s := range bootScripts {
		w["boot/"+s] = true
	}
	return w
}

// readRuntime extracts the wanted members of <top>/runtime/ from the tarball
// in memory. Exactly one top-level directory may hold a runtime/ directory
// (the script's `*/runtime` glob). Links, devices, absolute paths, "..",
// duplicates and oversize members are refused; macOS "._*" AppleDouble
// companions are skipped.
func readRuntime(tgz []byte) (*runtimeFiles, error) {
	if len(tgz) == 0 || len(tgz) > maxRuntimeTarGz {
		return nil, reject("runtime tarball of %d bytes", len(tgz))
	}
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, reject("runtime tarball is not gzip data: %v", err)
	}
	wanted := wantedMembers()
	byTop := map[string]map[string]member{}
	tops := map[string]bool{}
	seen := map[string]bool{}
	var total int64
	tr := tar.NewReader(io.LimitReader(zr, maxRuntimeExpand+1))
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, reject("runtime tarball: %v", err)
		}
		if n >= maxRuntimeEntries {
			return nil, reject("runtime tarball has more than %d entries", maxRuntimeEntries)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name ||
			name == ".." || strings.HasPrefix(name, "../") {
			return nil, reject("runtime entry %q is unsafe", h.Name)
		}
		if seen[name] {
			return nil, reject("runtime entry %q appears twice", name)
		}
		seen[name] = true
		switch h.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if h.Size < 0 || h.Size > maxRuntimeMember {
				return nil, reject("runtime entry %q is %d bytes", name, h.Size)
			}
			if total += h.Size; total > maxRuntimeExpand {
				return nil, reject("runtime tarball expands beyond %d bytes", maxRuntimeExpand)
			}
		default:
			return nil, reject("runtime entry %q is not a regular file or directory", name)
		}
		top, rest, _ := strings.Cut(name, "/")
		inRuntime := false
		rel := ""
		if r, ok := strings.CutPrefix(rest, "runtime"); ok && (r == "" || r[0] == '/') && !strings.HasPrefix(top, ".") {
			inRuntime, rel = true, strings.TrimPrefix(r, "/")
		}
		if inRuntime && rel == "" && h.Typeflag == tar.TypeDir {
			tops[top] = true
		}
		if h.Typeflag != tar.TypeReg || !inRuntime || !wanted[rel] {
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, reject("runtime tarball: %v", err)
			}
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, reject("runtime tarball: %v", err)
		}
		if int64(len(data)) != h.Size {
			return nil, reject("runtime entry %q is truncated", name)
		}
		if byTop[top] == nil {
			byTop[top] = map[string]member{}
		}
		mt := h.ModTime.Unix()
		byTop[top][rel] = member{data: data, mtime: uint32(min(max(mt, 0), 1<<32-1))}
		tops[top] = true
	}
	if len(tops) != 1 {
		return nil, reject("runtime tarball has %d top-level runtime directories, want 1", len(tops))
	}
	var top string
	for t := range tops {
		top = t
	}
	files := byTop[top]
	for rel := range wanted {
		if _, ok := files[rel]; !ok {
			return nil, reject("runtime tarball lacks %s/runtime/%s", top, rel)
		}
	}
	return &runtimeFiles{top: top, files: files}, nil
}
