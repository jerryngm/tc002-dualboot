package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The AWTRIX microphone MCU update. AWTRIX flashes the clock's shared MCU by
// itself whenever its release has share/mcu/manifest.json; the change persists
// in every boot mode and cannot be rolled back. The USB OS withholds share/mcu
// in every generation and publishes it only for a consent record that names one
// clock, the stock firmware it was approved on and the reviewed payload digests.

// MCU payload identity, byte-identical in AWTRIX v1.2.3 and v1.3.0. The device
// publishes only withheld files with these digests.
const (
	mcuTargetBuild     = 13
	mcuVendorEligible  = "V1.0.17"
	mcuManifestSHA256  = "fd3630ceeb59d598c6e156087e99112626e57dedf32f329fabd0354ca40ae6be"
	mcuExtensionSHA256 = "f49bea97f5686ed289b30504f6241683901b3fcadf6c925fcd7842c1a71288ac"
	mcuStatusLimit     = 4096
	usbMCUConsentPath  = "TC002DATA:/tc002/apps/awtrix-mcu-consent"
)

// MCURiskWarnings disclose what approving the MCU update means.
var MCURiskWarnings = []string{
	"The microphone MCU update is permanent: it stays after the USB drive is removed, after rolling back the USB app and after restoring stock. There is no way back to the vendor firmware.",
	"Flashing is not power-loss safe: keep the clock on its dock (USB power) until it restarts by itself. It needs network access and a valid clock time to fetch the vendor original.",
	"Whether the Ulanzi app still works with the updated chip has not been verified upstream.",
}

// MCUStatus is the chip state the clock last reported in tc002boot/mcu.status.
type MCUStatus struct {
	// Read is false when the daemon could not report the chip.
	Read      bool   `json:"read"`
	UID       string `json:"uid,omitempty"` // Wi-Fi MAC, 12 lowercase hex digits
	Version   string `json:"version,omitempty"`
	Installed int    `json:"installed,omitempty"` // AWTRIX build; 0: none
	PCM       bool   `json:"pcm"`
	Stream    bool   `json:"stream"`
	Firmware  string `json:"firmware,omitempty"`
	Consent   string `json:"consent,omitempty"` // none|approved|published|done
}

// MCUEligibility is the outcome of checking a reported chip.
type MCUEligibility string

const (
	MCUUnknown  MCUEligibility = "unknown"  // no report yet
	MCUCapable  MCUEligibility = "capable"  // full microphone support already
	MCUEligible MCUEligibility = "eligible" // stock chip that the update supports
	MCUBlocked  MCUEligibility = "blocked"  // anything else
)

var (
	mcuUIDPattern     = regexp.MustCompile(`^[0-9a-f]{12}$`)
	mcuVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	mcuTokenPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{0,32}$`)
)

// ReadMCUStatus reads tc002boot/mcu.status, which the clock rewrites after a
// healthy AWTRIX boot. A drive that has not booted AWTRIX with a current image
// has none: the result is then nil with no error.
func ReadMCUStatus(volumeRoot string) (*MCUStatus, error) {
	b, err := readRegularBounded(filepath.Join(volumeRoot, "tc002boot", "mcu.status"), mcuStatusLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read mcu.status: %w", err)
	}
	return parseMCUStatus(string(b))
}

func parseMCUStatus(body string) (*MCUStatus, error) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if strings.TrimSpace(lines[0]) != "schema=1" {
		return nil, errors.New("mcu.status: unsupported schema")
	}
	st := &MCUStatus{}
	bad := func(k string) error { return fmt.Errorf("mcu.status: malformed %s", k) }
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		switch k {
		case "read":
			st.Read = v == "ok"
		case "uid":
			if v != "" && !mcuUIDPattern.MatchString(v) {
				return nil, bad(k)
			}
			st.UID = v
		case "version":
			if v != "" && !mcuVersionPattern.MatchString(v) {
				return nil, bad(k)
			}
			st.Version = v
		case "installed":
			if v == "" {
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || len(v) > 10 {
				return nil, bad(k)
			}
			st.Installed = n
		case "pcm":
			st.PCM = v == "1"
		case "stream":
			st.Stream = v == "1"
		case "firmware", "consent":
			if !mcuTokenPattern.MatchString(v) {
				return nil, bad(k)
			}
			if k == "firmware" {
				st.Firmware = v
			} else {
				st.Consent = v
			}
		}
	}
	if !st.Read {
		st.Version, st.Installed, st.PCM, st.Stream = "", 0, false, false
	}
	return st, nil
}

// Eligibility classifies the reported chip and gives the reason in words.
func (st *MCUStatus) Eligibility() (MCUEligibility, string) {
	switch {
	case st == nil:
		return MCUUnknown, "the clock has not reported its microphone chip yet; boot AWTRIX from this drive once with a current USB image, then run setup again"
	case !st.Read:
		return MCUUnknown, "the clock could not read its microphone chip on the last boot; boot AWTRIX again, then run setup again"
	case st.Installed >= mcuTargetBuild || (st.PCM && st.Stream):
		return MCUCapable, fmt.Sprintf("the chip (%s, AWTRIX build %d) already supports microphone snapshot and streaming", st.Version, st.Installed)
	case st.Installed > 0:
		return MCUBlocked, fmt.Sprintf("the chip runs AWTRIX build %d; only a stock chip can be updated", st.Installed)
	case st.Version != mcuVendorEligible:
		return MCUBlocked, fmt.Sprintf("the chip reports %q; only the stock %s firmware is supported", st.Version, mcuVendorEligible)
	case st.UID == "":
		return MCUUnknown, "the clock did not report its identity; boot AWTRIX again with a current USB image"
	}
	return MCUEligible, fmt.Sprintf("stock %s chip on clock %s", st.Version, st.UID)
}

// MCUConsentRecord is the record staged as pkg/<id>.mcu for the clock the user
// approved. The device checks it field by field before storing it as the
// consent, and the launcher checks the uid against the running clock.
func MCUConsentRecord(st *MCUStatus, approvedClock string) ([]byte, error) {
	if e, why := st.Eligibility(); e != MCUEligible {
		return nil, fmt.Errorf("%w: the microphone MCU update cannot be approved: %s", ErrInvalidSelection, why)
	}
	if approvedClock == "" {
		return nil, fmt.Errorf("%w: the microphone MCU update needs approval for this exact clock: pass --mcu-clock %s", ErrInvalidSelection, st.UID)
	}
	if !strings.EqualFold(strings.ReplaceAll(approvedClock, ":", ""), st.UID) {
		return nil, fmt.Errorf("%w: the drive reports clock %s, not the approved %s; nothing was written", ErrInvalidSelection, st.UID, approvedClock)
	}
	return []byte(fmt.Sprintf("schema=1\nuid=%s\nvendor=%s\ntarget=%d\nmanifest_sha256=%s\nextension_sha256=%s\n",
		st.UID, st.Version, mcuTargetBuild, mcuManifestSHA256, mcuExtensionSHA256)), nil
}
