package installer

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	provisionMarkerPath = "etc/tc002-provision"
	// provisionMarkerLine is the schema the host writes; the marker file lists
	// every accepted schema, one per line, and must include it.
	provisionMarkerLine = provisionSchema
	maxProvisionMarker  = 4096
	maxInitrdSize       = 64 << 20
	maxInitrdExpanded   = 128 << 20
	maxBootManifestSize = 64 << 10
	cpioHeaderLen       = 110
	cpioMaxName         = 4096
)

// safeRelPath matches a relative path of safe components. "." and ".." are
// rejected separately.
var safeRelPath = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

func isSafeRelPath(p string) bool {
	if !safeRelPath.MatchString(p) {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "." || c == ".." {
			return false
		}
	}
	return true
}

func unsupportedMedia(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupportedMedia, fmt.Sprintf(format, args...))
}

// DetectProvisioningSupport reads the drive's own boot manifest, verifies the
// initrd it names and requires the provisioning marker inside it. A marker
// file on the FAT partition is never trusted: any user could create one.
func DetectProvisioningSupport(volumeRoot string) error {
	bootDir := filepath.Join(volumeRoot, "tc002boot")
	raw, err := readRegularBounded(filepath.Join(bootDir, "manifest.txt"), maxBootManifestSize)
	if err != nil {
		return unsupportedMedia("boot manifest unreadable (%v)", err)
	}
	var initrd, wantSHA string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || (key != "initrd" && key != "initrd_sha256") {
			continue
		}
		if seen[key] {
			return unsupportedMedia("duplicate %s in boot manifest", key)
		}
		seen[key] = true
		if key == "initrd" {
			initrd = val
		} else {
			wantSHA = strings.ToLower(val)
		}
	}
	if initrd == "" || wantSHA == "" {
		return unsupportedMedia("boot manifest has no initrd digest")
	}
	if !isSafeRelPath(initrd) {
		return unsupportedMedia("boot manifest initrd path is unsafe")
	}
	if len(wantSHA) != 64 || strings.Trim(wantSHA, "0123456789abcdef") != "" {
		return unsupportedMedia("boot manifest initrd digest is malformed")
	}
	data, err := readRegularBounded(filepath.Join(bootDir, filepath.FromSlash(initrd)), maxInitrdSize)
	if err != nil {
		return unsupportedMedia("initrd unreadable (%v)", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != wantSHA {
		return unsupportedMedia("initrd does not match its manifest digest")
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return unsupportedMedia("initrd is not gzip data")
	}
	archive, err := io.ReadAll(io.LimitReader(zr, maxInitrdExpanded+1))
	if err != nil {
		return unsupportedMedia("initrd decompression failed")
	}
	if len(archive) > maxInitrdExpanded {
		return unsupportedMedia("initrd expands beyond %d bytes", maxInitrdExpanded)
	}
	found, err := cpioHasProvisionMarker(archive)
	if err != nil {
		return unsupportedMedia("initrd archive: %v", err)
	}
	if !found {
		return unsupportedMedia("initrd has no provisioning marker")
	}
	return nil
}

// readRegularBounded reads a regular file (not a symlink) of at most limit bytes.
func readRegularBounded(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

// cpioHasProvisionMarker walks a newc (070701) archive up to TRAILER!!! and
// reports whether the last entry named etc/tc002-provision is a regular file
// that lists the host's schema (the last entry wins, as on extraction).
func cpioHasProvisionMarker(b []byte) (bool, error) {
	result := false
	off := 0
	for {
		if off+cpioHeaderLen > len(b) {
			return false, fmt.Errorf("truncated header")
		}
		h := b[off : off+cpioHeaderLen]
		if string(h[:6]) != "070701" {
			return false, fmt.Errorf("not a newc archive")
		}
		field := func(i int) (uint64, error) {
			return strconv.ParseUint(string(h[6+8*i:14+8*i]), 16, 32)
		}
		mode, err1 := field(1)
		size, err2 := field(6)
		nameSize, err3 := field(11)
		if err1 != nil || err2 != nil || err3 != nil {
			return false, fmt.Errorf("malformed header")
		}
		if nameSize == 0 || nameSize > cpioMaxName {
			return false, fmt.Errorf("bad name length")
		}
		nameStart := off + cpioHeaderLen
		nameEnd := nameStart + int(nameSize)
		if nameEnd > len(b) || b[nameEnd-1] != 0 {
			return false, fmt.Errorf("bad entry name")
		}
		name := string(b[nameStart : nameEnd-1])
		dataStart := (nameEnd + 3) &^ 3
		if dataStart > len(b) || size > uint64(len(b)-dataStart) {
			return false, fmt.Errorf("truncated entry data")
		}
		dataEnd := dataStart + int(size)
		if name == "TRAILER!!!" {
			return result, nil
		}
		if strings.TrimPrefix(name, "./") == provisionMarkerPath {
			result = mode&0o170000 == 0o100000 && markerListsSchema(b[dataStart:dataEnd])
		}
		off = (dataEnd + 3) &^ 3
	}
}

// markerListsSchema reports whether the marker body is LF-terminated lines of
// "tc002-provision/<n>" and one of them is the host's schema. Anything else
// (other text, CR, a missing final newline) is refused.
func markerListsSchema(body []byte) bool {
	if len(body) == 0 || len(body) > maxProvisionMarker || body[len(body)-1] != '\n' {
		return false
	}
	found := false
	for _, line := range strings.Split(string(body[:len(body)-1]), "\n") {
		n, ok := strings.CutPrefix(line, "tc002-provision/")
		if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
			return false
		}
		found = found || line == provisionMarkerLine
	}
	return found
}
