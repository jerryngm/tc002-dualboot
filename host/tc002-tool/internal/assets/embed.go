package assets

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const placeholderPrefix = "TC002_PLACEHOLDER"

// ARM 32-bit ELF header constants (ELF32, little-endian, EM_ARM=40).
const (
	elfClass32 = 1
	elfData2LE = 1
	elfEMARM   = 40
)

// ErrPlaceholderAssets is returned when tc002-tool was built with development
// stub files instead of real CI-built static ARMv7 device binaries.
var ErrPlaceholderAssets = errors.New("assets: embedded device binaries are development placeholders; rebuild with real ARMv7 tc002-dualboot and stage1 binaries (see host/tc002-tool/Makefile)")

//go:embed bins/tc002-dualboot
var embeddedDualboot []byte

//go:embed bins/stage1
var embeddedStage1 []byte

//go:embed bins/SHA256SUMS
var embeddedSHA256Sums string

// Bundle holds verified ARMv7 device binaries ready to be staged to /tmp/.
type Bundle struct {
	Dualboot       []byte
	DualbootSHA256 string
	Stage1         []byte
	Stage1SHA256   string
}

// Load validates and returns the compile-time embedded ARMv7 device binaries.
// It fails closed if placeholder/empty stubs are present or if embedded SHA-256
// digests do not match.
func Load() (*Bundle, error) {
	return loadFrom(embeddedDualboot, embeddedStage1, embeddedSHA256Sums)
}

func loadFrom(dualboot, stage1 []byte, sumsRaw string) (*Bundle, error) {
	if isPlaceholder(dualboot) || isPlaceholder(stage1) {
		return nil, ErrPlaceholderAssets
	}
	if err := validateARMv7ELF("tc002-dualboot", dualboot); err != nil {
		return nil, err
	}
	if err := validateARMv7ELF("stage1", stage1); err != nil {
		return nil, err
	}

	sums, err := parseSHA256Sums(sumsRaw)
	if err != nil {
		return nil, fmt.Errorf("assets: invalid embedded SHA256SUMS: %w", err)
	}

	wantDualboot, ok := sums["tc002-dualboot"]
	if !ok {
		return nil, fmt.Errorf("assets: SHA256SUMS missing tc002-dualboot entry")
	}
	wantStage1, ok := sums["stage1"]
	if !ok {
		return nil, fmt.Errorf("assets: SHA256SUMS missing stage1 entry")
	}

	gotDualboot := sha256Hex(dualboot)
	if gotDualboot != wantDualboot {
		return nil, fmt.Errorf("assets: tc002-dualboot sha256 mismatch (got %s, want %s)", gotDualboot, wantDualboot)
	}
	gotStage1 := sha256Hex(stage1)
	if gotStage1 != wantStage1 {
		return nil, fmt.Errorf("assets: stage1 sha256 mismatch (got %s, want %s)", gotStage1, wantStage1)
	}

	return &Bundle{
		Dualboot:       dualboot,
		DualbootSHA256: gotDualboot,
		Stage1:         stage1,
		Stage1SHA256:   gotStage1,
	}, nil
}

func isPlaceholder(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	return bytes.HasPrefix(b, []byte(placeholderPrefix))
}

func validateARMv7ELF(name string, b []byte) error {
	if len(b) < 20 {
		return fmt.Errorf("assets: %s too short (%d bytes) to be a valid ARMv7 ELF binary", name, len(b))
	}
	if b[0] != 0x7f || b[1] != 'E' || b[2] != 'L' || b[3] != 'F' {
		return fmt.Errorf("assets: %s is not an ELF binary", name)
	}
	if b[4] != elfClass32 || b[5] != elfData2LE {
		return fmt.Errorf("assets: %s is not a 32-bit little-endian ELF binary", name)
	}
	machine := binary.LittleEndian.Uint16(b[18:20])
	if machine != elfEMARM {
		return fmt.Errorf("assets: %s ELF machine=%d, expected ARM (%d)", name, machine, elfEMARM)
	}
	return nil
}

func parseSHA256Sums(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, placeholderPrefix) {
		return nil, ErrPlaceholderAssets
	}
	out := make(map[string]string)
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("malformed checksum line: %q", line)
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return nil, fmt.Errorf("invalid sha256 length for %s", fields[1])
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("invalid sha256 hex for %s: %w", fields[1], err)
		}
		out[fields[1]] = digest
	}
	return out, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
