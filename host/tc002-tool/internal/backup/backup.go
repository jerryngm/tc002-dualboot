package backup

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PersonalBackupWarning warns users that NOR backups contain unit-specific data.
const PersonalBackupWarning = "NOTE: NOR backups contain unit-specific calibration, serial/device IDs, " +
	"and Wi-Fi credentials. Keep this backup directory private and do not share or commit it to git."

// Partition describes one entry parsed from /proc/mtd.
type Partition struct {
	Index     int
	Dev       string
	Size      int64
	EraseSize int64
	Name      string
}

// DevicePath returns the default MTD device path (/dev/mtd/mtdN) or fallback (/dev/mtdN).
func (p Partition) DevicePath(useSubdir bool) string {
	if useSubdir {
		return fmt.Sprintf("/dev/mtd/%s", p.Dev)
	}
	return fmt.Sprintf("/dev/%s", p.Dev)
}

// Filename returns the deterministic backup filename for this partition.
func (p Partition) Filename() string {
	clean := sanitizeToken(p.Name)
	if clean == "" {
		clean = "part"
	}
	return fmt.Sprintf("%s-%s.bin", p.Dev, clean)
}

// Manifest records the verified files saved in a backup directory.
type Manifest struct {
	Dir        string            `json:"dir"`
	DeviceID   string            `json:"device_id"`
	Timestamp  string            `json:"timestamp"`
	Files      map[string]string `json:"files"` // filename -> sha256 hex
	Sizes      map[string]int64  `json:"sizes"` // filename -> bytes
	MTD0Path   string            `json:"mtd0_path"`
	MTD0SHA256 string            `json:"mtd0_sha256"`
}

// BaseDir returns the OS-native user data directory for tc002-tool backups:
//   - Windows: %APPDATA%\tc002-tool\backups
//   - macOS:   ~/Library/Application Support/tc002-tool/backups
//   - Linux:   $XDG_DATA_HOME/tc002-tool/backups (or ~/.local/share/tc002-tool/backups)
func BaseDir() (string, error) {
	return baseDirForOS(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

func baseDirForOS(goos string, getenv func(string) string, homeFn func() (string, error)) (string, error) {
	switch goos {
	case "windows":
		appData := strings.TrimSpace(getenv("APPDATA"))
		if appData != "" {
			return filepath.Join(appData, "tc002-tool", "backups"), nil
		}
		home, err := homeFn()
		if err != nil {
			return "", fmt.Errorf("resolve windows backup dir: %w", err)
		}
		return filepath.Join(home, "AppData", "Roaming", "tc002-tool", "backups"), nil

	case "darwin":
		home, err := homeFn()
		if err != nil {
			return "", fmt.Errorf("resolve macOS backup dir: %w", err)
		}
		return filepath.Join(home, "Library", "Application Support", "tc002-tool", "backups"), nil

	default:
		xdg := strings.TrimSpace(getenv("XDG_DATA_HOME"))
		if xdg != "" {
			return filepath.Join(xdg, "tc002-tool", "backups"), nil
		}
		home, err := homeFn()
		if err != nil {
			return "", fmt.Errorf("resolve linux backup dir: %w", err)
		}
		return filepath.Join(home, ".local", "share", "tc002-tool", "backups"), nil
	}
}

// TargetDir builds `<BaseDir>/<device_id>-<YYYYMMDD-HHMMSS>`.
func TargetDir(deviceID string, now time.Time) (string, error) {
	base, err := BaseDir()
	if err != nil {
		return "", err
	}
	return TargetDirIn(base, deviceID, now), nil
}

// TargetDirIn builds `<parent>/<device_id>-<YYYYMMDD-HHMMSS>`.
func TargetDirIn(parent, deviceID string, now time.Time) string {
	ts := now.UTC().Format(dirTimeLayout)
	return filepath.Join(parent, fmt.Sprintf("%s-%s", DeviceToken(deviceID), ts))
}

const dirTimeLayout = "20060102-150405"

// DeviceToken is deviceID as it appears in backup directory names.
func DeviceToken(deviceID string) string {
	if id := sanitizeToken(deviceID); id != "" {
		return id
	}
	return "tc002"
}

// ParseDirName splits a backup directory name made by TargetDirIn into its
// device token and UTC timestamp.
func ParseDirName(name string) (device string, ts time.Time, ok bool) {
	n := len(dirTimeLayout)
	if len(name) < n+2 || name[len(name)-n-1] != '-' {
		return "", time.Time{}, false
	}
	ts, err := time.Parse(dirTimeLayout, name[len(name)-n:])
	device = name[:len(name)-n-1]
	if err != nil || device == "" || sanitizeToken(device) != device {
		return "", time.Time{}, false
	}
	return device, ts, true
}

// ReadVerifiedFile reads the file name (at most maxSize bytes) from the backup
// directory dir and checks it against its line in dir/SHA256SUMS.txt. A file
// that is not listed is refused.
func ReadVerifiedFile(dir, name string, maxSize int64) ([]byte, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, fmt.Errorf("invalid backup filename %q", name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	sums, err := root.ReadFile("SHA256SUMS.txt")
	if err != nil {
		return nil, fmt.Errorf("read SHA256SUMS.txt: %w", err)
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			if want != "" {
				return nil, fmt.Errorf("SHA256SUMS.txt lists %s twice", name)
			}
			want = strings.ToLower(fields[0])
		}
	}
	if want == "" {
		return nil, fmt.Errorf("SHA256SUMS.txt does not list %s", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, fmt.Errorf("%s is not a file of at most %d bytes", name, maxSize)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxSize {
		return nil, fmt.Errorf("%s grew beyond %d bytes", name, maxSize)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != want {
		return nil, fmt.Errorf("%s: sha256 mismatch (got %s, want %s)", name, got, want)
	}
	return data, nil
}

func sanitizeToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "._-")
}

// ParseProcMTD parses Linux `/proc/mtd` content into Partition records.
func ParseProcMTD(content string) ([]Partition, error) {
	var parts []Partition
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "dev:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return nil, fmt.Errorf("malformed /proc/mtd line: %q", line)
		}
		dev := strings.TrimSuffix(fields[0], ":")
		if !strings.HasPrefix(dev, "mtd") {
			return nil, fmt.Errorf("unexpected mtd device %q in /proc/mtd", dev)
		}
		idx, err := strconv.Atoi(strings.TrimPrefix(dev, "mtd"))
		if err != nil {
			return nil, fmt.Errorf("invalid mtd index in %q: %w", dev, err)
		}
		size, err := strconv.ParseInt(fields[1], 16, 64)
		if err != nil || size <= 0 {
			return nil, fmt.Errorf("invalid mtd size %q for %s", fields[1], dev)
		}
		eraseSize, err := strconv.ParseInt(fields[2], 16, 64)
		if err != nil || eraseSize <= 0 {
			return nil, fmt.Errorf("invalid mtd erasesize %q for %s", fields[2], dev)
		}
		nameRaw := strings.Join(fields[3:], " ")
		name := strings.Trim(nameRaw, "\"")
		parts = append(parts, Partition{
			Index:     idx,
			Dev:       dev,
			Size:      size,
			EraseSize: eraseSize,
			Name:      name,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("no partitions found in /proc/mtd")
	}
	return parts, nil
}

// SelectRequiredPartitions returns mtd0..mtd5 sorted by index, failing if any is missing.
func SelectRequiredPartitions(all []Partition) ([]Partition, error) {
	byIdx := make(map[int]Partition, len(all))
	for _, p := range all {
		byIdx[p.Index] = p
	}
	selected := make([]Partition, 0, 6)
	for idx := 0; idx <= 5; idx++ {
		p, ok := byIdx[idx]
		if !ok {
			return nil, fmt.Errorf("required partition mtd%d missing from /proc/mtd", idx)
		}
		selected = append(selected, p)
	}
	return selected, nil
}

// WriteSHA256Sums writes a deterministic SHA256SUMS.txt file inside dir.
func WriteSHA256Sums(dir string, checksums map[string]string) error {
	names := make([]string, 0, len(checksums))
	for name := range checksums {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%s  %s\n", strings.ToLower(checksums[name]), name)
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS.txt"), []byte(b.String()), 0o600)
}

// VerifyFileSizeAndSHA256 checks that path has exactSize bytes (when exactSize > 0)
// and returns its lowercase hex SHA-256 digest and actual byte size.
func VerifyFileSizeAndSHA256(path string, exactSize int64) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	if exactSize > 0 && n != exactSize {
		return "", n, fmt.Errorf("%s: size=%d, expected %d", filepath.Base(path), n, exactSize)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// VerifyDirectory verifies every entry listed in `<dir>/SHA256SUMS.txt`.
func VerifyDirectory(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, err := root.ReadFile("SHA256SUMS.txt")
	if err != nil {
		return fmt.Errorf("read SHA256SUMS.txt: %w", err)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	count := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return fmt.Errorf("malformed SHA256SUMS.txt line: %q", line)
		}
		wantHex := strings.ToLower(fields[0])
		name := fields[1]
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			return fmt.Errorf("invalid backup filename %q", name)
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		gotHex := hex.EncodeToString(h.Sum(nil))
		if err != nil {
			return err
		}
		if gotHex != wantHex {
			return fmt.Errorf("%s: sha256 mismatch (got %s, want %s)", name, gotHex, wantHex)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("SHA256SUMS.txt is empty")
	}
	return nil
}
