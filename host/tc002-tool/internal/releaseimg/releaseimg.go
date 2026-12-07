// Package releaseimg converts an AWTRIX release SquashFS image into the
// deterministic ustar archive and file list the USB system installs. The host
// stager and the on-clock unpacker share it so both produce identical bytes.
// It deliberately imports nothing beyond the SquashFS reader, which keeps the
// ARM unpacker small.
package releaseimg

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/squashfs"
)

// ManifestName is the image's root manifest. It is part of the archive and of
// the returned file list: the daemon reads the running release from it.
const ManifestName = "manifest.json"

const maxManifestBytes = 64 << 10

var (
	// ErrMismatch: the image differs from the expected list, or is malformed.
	ErrMismatch = errors.New("release image does not match")
	// ErrSpecial: the image holds an entry that is neither a file nor a directory.
	ErrSpecial = errors.New("release image holds a special file")
	// ErrBound: the image exceeds the size bound.
	ErrBound = errors.New("release image exceeds its size bound")
)

// File is one regular file of the image.
type File struct {
	Path   string
	Size   int64
	SHA256 string // lowercase hex
	Mode   fs.FileMode
}

// Manifest is the part of the image's root manifest.json the device checks.
type Manifest struct {
	Release string `json:"release"`
	Counter uint64 `json:"counter"`
}

var safePath = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// IsSafePath matches a relative path of safe components ("." and ".." are
// rejected).
func IsSafePath(p string) bool {
	if !safePath.MatchString(p) {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "." || c == ".." {
			return false
		}
	}
	return true
}

func mismatch(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrMismatch}, args...)...)
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type imageEntry struct {
	mode fs.FileMode
	size int64
}

// Convert streams the image as a ustar archive to out and returns the regular
// files it holds (including manifest.json) sorted by path, with the parsed
// manifest. Directories come first, parents before children; uid, gid and
// mtime are zero.
//
// With want given, the image's regular files must equal want plus
// manifest.json and each wanted file must match its size, SHA-256 and mode.
// With want nil, the list is derived from the image. maxBytes bounds the sum
// of file sizes and the archive.
func Convert(img []byte, want []File, out io.Writer, maxBytes int64) ([]File, Manifest, error) {
	var man Manifest
	sq, err := squashfs.Open(img)
	if err != nil {
		return nil, man, fmt.Errorf("read release image: %w", err)
	}
	dirs := map[string]bool{}
	have := map[string]imageEntry{}
	err = sq.Walk(func(p string, mode fs.FileMode, size int64) error {
		switch {
		case mode.IsDir():
			if !IsSafePath(p) {
				return mismatch("image directory %q is unsafe", p)
			}
			dirs[p] = true
		case mode.IsRegular():
			if !IsSafePath(p) {
				return mismatch("image file %q is unsafe", p)
			}
			have[p] = imageEntry{mode: mode.Perm(), size: size}
		default:
			return fmt.Errorf("%w: image entry %q is not a regular file or directory", ErrSpecial, p)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrSpecial) || errors.Is(err, ErrMismatch) {
			return nil, man, err
		}
		return nil, man, fmt.Errorf("read release image: %w", err)
	}
	if _, ok := have[ManifestName]; !ok {
		return nil, man, mismatch("image has no root %s", ManifestName)
	}

	wantByPath := map[string]File{}
	if want != nil {
		for _, w := range want {
			if _, dup := wantByPath[w.Path]; dup || !IsSafePath(w.Path) || w.Path == ManifestName {
				return nil, man, mismatch("runtime entry %q is duplicated or unsafe", w.Path)
			}
			wantByPath[w.Path] = w
		}
		for p := range have {
			if _, ok := wantByPath[p]; !ok && p != ManifestName {
				return nil, man, mismatch("image holds %q, which the manifest does not list", p)
			}
		}
		for p := range wantByPath {
			if _, ok := have[p]; !ok {
				return nil, man, mismatch("image lacks %q", p)
			}
		}
	}
	paths := make([]string, 0, len(have))
	need := map[string]bool{}
	for p := range have {
		paths = append(paths, p)
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			need[d] = true
		}
	}
	sort.Strings(paths)
	dirList := make([]string, 0, len(need))
	for d := range need {
		dirList = append(dirList, d)
	}
	sort.Strings(dirList)

	cw := &countingWriter{w: out}
	tw := tar.NewWriter(cw)
	epoch := time.Unix(0, 0).UTC()
	for _, d := range dirList {
		if !dirs[d] {
			return nil, man, mismatch("image lacks directory %q", d)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755,
			ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
			return nil, man, err
		}
	}
	files := make([]File, 0, len(paths))
	var total int64
	for _, p := range paths {
		e := have[p]
		if total += e.size; total > maxBytes {
			return nil, man, fmt.Errorf("%w: runtime files exceed %d bytes", ErrBound, maxBytes)
		}
		data, err := sq.ReadFile(p)
		if err != nil {
			return nil, man, fmt.Errorf("read %s from release image: %w", p, err)
		}
		sum := sha256.Sum256(data)
		f := File{Path: p, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Mode: e.mode}
		if f.Size != e.size {
			return nil, man, mismatch("%s size differs from its image entry", p)
		}
		if w, ok := wantByPath[p]; ok {
			if f.Size != w.Size || f.SHA256 != strings.ToLower(w.SHA256) {
				return nil, man, mismatch("%s differs from the manifest in size or sha256", p)
			}
			if f.Mode != w.Mode {
				return nil, man, mismatch("%s mode %04o, manifest says %04o", p, uint32(f.Mode), uint32(w.Mode))
			}
		}
		if p == ManifestName {
			if len(data) > maxManifestBytes || json.Unmarshal(data, &man) != nil {
				return nil, man, mismatch("%s is not a valid manifest", ManifestName)
			}
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Mode: int64(f.Mode), Size: f.Size,
			ModTime: epoch, Format: tar.FormatUSTAR}); err != nil {
			return nil, man, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, man, err
		}
		files = append(files, f)
	}
	if err := tw.Close(); err != nil {
		return nil, man, err
	}
	if cw.n > maxBytes {
		return nil, man, fmt.Errorf("%w: archive exceeds %d bytes", ErrBound, maxBytes)
	}
	return files, man, nil
}
