package installer

import (
	"crypto/sha1" //nolint:gosec // the AWTRIX credential record format mandates a SHA-1 trailer
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/pbkdf2"
)

// wifiReviewedTag is the only AWTRIX release whose credential store layout was
// reviewed; a Wi-Fi record is staged for no other tag.
var wifiReviewedTag = "v1.3.0"

// Secret holds a password. It never prints, marshals or formats its content,
// so a stray %v, JSON encoding or panic message cannot leak it.
type Secret struct{ b []byte }

// NewSecret wraps b without copying; Zero clears the caller's buffer.
func NewSecret(b []byte) Secret { return Secret{b: b} }

// Bytes returns the secret content. Callers must not retain or log it.
func (s Secret) Bytes() []byte { return s.b }

// Len is the content length in bytes.
func (s Secret) Len() int { return len(s.b) }

// Zero overwrites the content.
func (s Secret) Zero() { clear(s.b) }

func (Secret) String() string               { return "[redacted]" }
func (Secret) GoString() string             { return "[redacted]" }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }
func (Secret) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }
func (Secret) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, "[redacted]") }

// errWifiInvalid wraps every Wi-Fi input validation failure. Messages never
// include the password.
var errWifiInvalid = errors.New("invalid Wi-Fi credentials")

// validateWifi applies the same rules as AWTRIX: SSID 1-32 bytes; password
// empty (open network), 8-63 printable bytes, or exactly 64 hex digits.
func validateWifi(ssid string, password []byte) error {
	if n := len(ssid); n < 1 || n > 32 {
		return fmt.Errorf("%w: the network name must be 1 to 32 bytes", errWifiInvalid)
	}
	switch n := len(password); {
	case n == 0:
	case n == 64 && isHex(password):
	case n >= 8 && n <= 63:
		for _, c := range password {
			if c < 0x20 || c == 0x7f {
				return fmt.Errorf("%w: the password contains a control character", errWifiInvalid)
			}
		}
	default:
		return fmt.Errorf("%w: the password must be empty (open network), 8 to 63 characters, or 64 hex digits", errWifiInvalid)
	}
	return nil
}

func isHex(b []byte) bool {
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// EncodeAwtrixWifi builds the complete AWTRIX NG wifi.cred record so the clock
// never derives keys or handles the passphrase. The caller owns password and
// should zero it afterwards; the derived key buffer is cleared here.
func EncodeAwtrixWifi(ssid string, password []byte) ([]byte, error) {
	if err := validateWifi(ssid, password); err != nil {
		return nil, err
	}
	var flags byte
	var psk []byte
	switch {
	case len(password) == 0:
		flags = 1
	case len(password) == 64 && isHex(password):
		psk = make([]byte, 32)
		if _, err := hex.Decode(psk, password); err != nil {
			return nil, fmt.Errorf("%w: the password is not valid hex", errWifiInvalid)
		}
	default:
		psk = pbkdf2.Key(password, []byte(ssid), 4096, 32, sha1.New)
	}
	defer clear(psk)

	rec := make([]byte, 0, 16+len(ssid)+len(psk)+sha1.Size)
	rec = append(rec, "AWNGWIFI"...)
	rec = append(rec, 1, flags, byte(len(ssid)), byte(len(psk)), 0, 0, 0, 0)
	rec = append(rec, ssid...)
	rec = append(rec, psk...)
	sum := sha1.Sum(rec) //nolint:gosec // format-mandated integrity trailer
	return append(rec, sum[:]...), nil
}
