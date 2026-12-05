package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/switcher"
)

// USBStager stages verified packages onto a TC002BOOT USB drive.
type USBStager struct {
	VolumeRoot  string // e.g. "/Volumes/TC002BOOT"
	ToolVersion string
	Preview     *SetupPreview
	Progress    func(step, msg string, current, total int64)
}

// USBRequest is written to tc002boot/request.json on the FAT32 partition.
// The USB initramfs/early userspace reads this and performs the installation.
type USBRequest struct {
	SchemaVersion int          `json:"schema_version"`
	GeneratedAt   string       `json:"generated_at"`
	ToolVersion   string       `json:"tool_version"`
	Selection     Selection    `json:"selection"`
	Packages      []USBPackage `json:"packages"`
	// Activation is the generation ID to activate after successful install.
	Activation string `json:"activation"`
}

// USBPackage describes one package staged on FAT32 for USB installation.
type USBPackage struct {
	Artifact    packages.Artifact `json:"artifact"`
	Dest        string            `json:"dest"`                   // "usb" | "internal" | "mcu"
	StagedPath  string            `json:"staged_path"`            // relative to tc002boot/staging/
	TargetPath  string            `json:"target_path"`            // where to extract on ext4
	Extract     bool              `json:"extract"`                // whether to extract (vs copy as-is)
	VerifyFiles []FileVerify      `json:"verify_files,omitempty"` // for AWTRIX: verify 23 files inside release.img
}

// FileVerify describes one file to verify inside an extracted archive.
type FileVerify struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   string `json:"mode"`
}

const (
	stagingDirName   = "staging"
	requestFileName  = "request.json"
	awtrixReleaseImg = "bundle/release.img"
)

// Stage downloads, verifies and writes packages to the USB drive.
// It writes the request file last, atomically.
func (s *USBStager) Stage(ctx context.Context) error {
	if s.VolumeRoot == "" {
		return errors.New("volume root not set")
	}
	if s.Preview == nil {
		return errors.New("preview not set")
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Preview.Selection.Validate(); err != nil {
		return err
	}
	// Fail closed until the USB-side activation and rollback protocol is available.
	if err := checkProvisioningSupport(s.VolumeRoot); err != nil {
		return err
	}

	// Verify the volume is a TC002BOOT drive
	if err := switcher.PreflightVolume(s.VolumeRoot, false); err != nil {
		return fmt.Errorf("volume check failed: %w", err)
	}

	// Check free space
	freeBytes, err := freeSpace(s.VolumeRoot)
	if err != nil {
		return fmt.Errorf("free space check: %w", err)
	}
	needBytes := s.Preview.DownloadBytes + 10<<20 // packages + 10 MiB headroom
	if freeBytes < needBytes {
		return fmt.Errorf("insufficient space on TC002BOOT: need %d bytes, have %d", needBytes, freeBytes)
	}

	stagingDir := filepath.Join(s.VolumeRoot, "tc002boot", stagingDirName)
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}

	var req USBRequest
	req.SchemaVersion = 1
	req.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	req.ToolVersion = s.ToolVersion
	req.Selection = s.Preview.Selection
	req.Activation = fmt.Sprintf("gen-%d", time.Now().Unix())

	// Download and stage each package
	for i, art := range s.Preview.Packages {
		s.progress("download", fmt.Sprintf("Downloading %s %s", art.Repo, art.Tag), int64(i+1), int64(len(s.Preview.Packages)))

		data, err := packages.Fetch(ctx, packages.DefaultDoer, art)
		if err != nil {
			return fmt.Errorf("download %s: %w", art.AssetName, err)
		}

		// Verify artifact
		if err := art.Check(data); err != nil {
			return fmt.Errorf("verify %s: %w", art.AssetName, err)
		}

		// Determine staging path and target
		stagedName := sanitizeStagedName(art.AssetName)
		stagedPath := filepath.Join(stagingDirName, stagedName)
		fullStagedPath := filepath.Join(s.VolumeRoot, "tc002boot", stagedPath)

		s.progress("write", fmt.Sprintf("Writing %s to USB", art.AssetName), int64(i+1), int64(len(s.Preview.Packages)))

		// Write to staging (atomic via temp + rename)
		if err := writeAtomic(fullStagedPath, data); err != nil {
			return fmt.Errorf("stage %s: %w", art.AssetName, err)
		}

		// Build package entry
		pkg := USBPackage{
			Artifact:   art,
			StagedPath: stagedPath,
		}

		// Map to destination and target path
		for _, d := range s.Preview.Destinations {
			if d.Package != nil && *d.Package == art {
				pkg.Dest = d.Target
				pkg.TargetPath = targetPathForDestination(d.Target, art)
				break
			}
		}

		// Special handling for AWTRIX: extract release.img and verify 23 files
		if art.Repo == "Blueforcer/awtrix-ng" && strings.HasSuffix(art.AssetName, ".zip") {
			pkg.Extract = true
			pkg.TargetPath = "/data/awtrix-ng/release"
			verifyFiles, err := extractAwtrixVerifyList(art, data)
			if err != nil {
				return fmt.Errorf("awtrix verify list: %w", err)
			}
			pkg.VerifyFiles = verifyFiles
		}

		// nshbox: copy as executable to /data/bin/nshbox
		if art.Repo == "Daniel-Nashed/tc002-tools" {
			pkg.Extract = false
			if pkg.Dest == "usb" {
				pkg.TargetPath = "/data/bin/nshbox"
			} else {
				pkg.TargetPath = "/data/bin/nshbox"
			}
		}

		req.Packages = append(req.Packages, pkg)
	}

	// Write request.json atomically
	reqPath := filepath.Join(s.VolumeRoot, "tc002boot", requestFileName)
	reqData, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	if err := writeAtomic(reqPath, reqData); err != nil {
		return fmt.Errorf("write request: %w", err)
	}

	s.progress("complete", "Staging complete; request written", 1, 1)
	return nil
}

func (s *USBStager) progress(step, msg string, current, total int64) {
	if s.Progress != nil {
		s.Progress(step, msg, current, total)
	}
}

func freeSpace(path string) (int64, error) {
	return availableUSBBytes(path)
}

// checkProvisioningSupport verifies the USB drive has the provisioning-aware
// layout (manifest.txt, payload dirs) needed for staged installs.
func checkProvisioningSupport(volumeRoot string) error {
	// A manifest and payload directory identify a bootable image, not a
	// provisioning consumer. No released image implements this draft protocol.
	// Do not accept a user-created marker as evidence of activation support.
	return fmt.Errorf("%w: USB generation activation and rollback are unavailable", ErrNotImplemented)
}

func sanitizeStagedName(name string) string {
	// Replace problematic chars
	name = strings.ReplaceAll(name, " ", "_")
	name = strings.ReplaceAll(name, "/", "_")
	return name
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".staging-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func targetPathForDestination(dest string, art packages.Artifact) string {
	switch dest {
	case "usb":
		if art.Repo == "Blueforcer/awtrix-ng" {
			return "/data/awtrix-ng/release"
		}
		if art.Repo == "Daniel-Nashed/tc002-tools" {
			return "/data/bin/nshbox"
		}
		if art.Repo == "atomicstack/tc002-customisation" {
			return "/data/atomicstack"
		}
	case "internal":
		if art.Repo == "Daniel-Nashed/tc002-tools" {
			return "/data/bin/nshbox"
		}
		if art.Repo == "atomicstack/tc002-customisation" {
			return "mtd3:res"
		}
	case "mcu":
		return "/data/awtrix-ng/release/share/mcu/extension.bin"
	}
	return ""
}

// extractAwtrixVerifyList reads the AWTRIX ZIP and returns the runtime files
// from bundle/manifest.json that need on-device verification.
func extractAwtrixVerifyList(art packages.Artifact, zipData []byte) ([]FileVerify, error) {
	pkg, err := packages.VerifyAwtrixZip(art, zipData)
	if err != nil {
		return nil, err
	}
	var files []FileVerify
	for _, ref := range pkg.Manifest.Files {
		files = append(files, FileVerify{
			Path:   ref.Path,
			Size:   ref.Size,
			SHA256: ref.SHA256,
			Mode:   ref.Mode,
		})
	}
	return files, nil
}

// VerifyUSBDrive checks that the volume is a valid TC002BOOT drive with
// sufficient free space and the expected layout.
func VerifyUSBDrive(volumeRoot string) error {
	if err := switcher.PreflightVolume(volumeRoot, false); err != nil {
		return err
	}
	// Check for tc002boot directory
	bootDir := filepath.Join(volumeRoot, "tc002boot")
	info, err := os.Stat(bootDir)
	if err != nil {
		return fmt.Errorf("tc002boot directory not found: %w", err)
	}
	if !info.IsDir() {
		return errors.New("tc002boot is not a directory")
	}
	// Check manifest.txt exists
	manifestPath := filepath.Join(bootDir, "manifest.txt")
	if _, err := os.Stat(manifestPath); err != nil {
		return fmt.Errorf("manifest.txt not found: %w", err)
	}
	return nil
}
