package installer

import (
	"bytes"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"
)

// SSHPublicKey is a validated public key ready for Dropbear's authorized_keys.
// Line is the canonical "<type> <base64>[ <comment>]" form that is staged;
// everything else describes it for prompts and next-step output.
type SSHPublicKey struct {
	Path        string `json:"path,omitempty"`
	Line        string `json:"line"`
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"` // RSA only
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
	// IdentityFile is the matching private key when it sits next to the .pub
	// file (the path without ".pub"); empty when unknown.
	IdentityFile string `json:"identityFile,omitempty"`
	// FromPrivate reports that a private key path was given and its .pub
	// sibling was used instead.
	FromPrivate bool `json:"fromPrivate,omitempty"`
	// ClockOnly marks the clock-only key whose private half is on the drive.
	ClockOnly bool `json:"clockOnly,omitempty"`
}

// SSHKeySummary is the public identity of a staged key shown in previews.
type SSHKeySummary struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
}

const (
	// maxSSHKeyFile bounds the staged file: the line plus its newline.
	maxSSHKeyFile = 8192
	// maxSSHKeyRead bounds how much of a user-named file is read.
	maxSSHKeyRead = 16 << 10
	minRSABits    = 2048
	sshKeyNone    = "none"
)

// errSSHKey wraps every SSH key validation failure. Messages never include
// the file content.
var errSSHKey = errors.New("invalid SSH public key")

// ParseSSHPublicKey validates one authorized_keys line and returns its
// canonical form. Options prefixes, certificates, security-key types, DSA and
// RSA below 2048 bits are refused. A comment that is not plain printable ASCII
// is dropped rather than staged.
func ParseSSHPublicKey(data []byte) (SSHPublicKey, error) {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return SSHPublicKey{}, fmt.Errorf("%w: the file is empty", errSSHKey)
	}
	if strings.ContainsAny(s, "\r\n") {
		return SSHPublicKey{}, fmt.Errorf("%w: expected exactly one key line", errSSHKey)
	}
	pk, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil {
		// The parser's error text may quote input; keep it out.
		return SSHPublicKey{}, fmt.Errorf("%w: not an OpenSSH public key line (expected \"ssh-ed25519 AAAA... comment\")", errSSHKey)
	}
	if len(options) > 0 {
		return SSHPublicKey{}, fmt.Errorf("%w: key options such as command= or from= are not allowed", errSSHKey)
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return SSHPublicKey{}, fmt.Errorf("%w: expected exactly one key line", errSSHKey)
	}
	k := SSHPublicKey{Type: pk.Type(), Fingerprint: ssh.FingerprintSHA256(pk)}
	switch k.Type {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
	case ssh.KeyAlgoRSA:
		cpk, ok := pk.(ssh.CryptoPublicKey)
		if !ok {
			return SSHPublicKey{}, fmt.Errorf("%w: unreadable RSA key", errSSHKey)
		}
		rk, ok := cpk.CryptoPublicKey().(*rsa.PublicKey)
		if !ok {
			return SSHPublicKey{}, fmt.Errorf("%w: unreadable RSA key", errSSHKey)
		}
		if k.Bits = rk.N.BitLen(); k.Bits < minRSABits {
			return SSHPublicKey{}, fmt.Errorf("%w: RSA key has %d bits; at least %d are required (or create an ed25519 key: ssh-keygen -t ed25519)",
				errSSHKey, k.Bits, minRSABits)
		}
	default:
		return SSHPublicKey{}, fmt.Errorf("%w: key type %s is not supported; use ed25519, ECDSA or RSA (2048+ bits)", errSSHKey, k.Type)
	}
	base := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
	k.Line, k.Comment = base, cleanSSHComment(comment)
	if k.Comment != "" {
		if line := base + " " + k.Comment; len(line)+1 <= maxSSHKeyFile {
			k.Line = line
		} else {
			k.Comment = ""
		}
	}
	if len(k.Line)+1 > maxSSHKeyFile {
		return SSHPublicKey{}, fmt.Errorf("%w: the key is larger than %d bytes", errSSHKey, maxSSHKeyFile)
	}
	return k, nil
}

// cleanSSHComment keeps a comment only when it is printable ASCII.
func cleanSSHComment(c string) string {
	c = strings.TrimSpace(c)
	for i := 0; i < len(c); i++ {
		if c[i] < 0x20 || c[i] > 0x7e {
			return ""
		}
	}
	return c
}

// Summary returns the public identity shown in previews.
func (k SSHPublicKey) Summary() SSHKeySummary {
	return SSHKeySummary{Type: k.Type, Fingerprint: k.Fingerprint, Comment: k.Comment}
}

// TypeLabel is a short human name such as "ED25519" or "RSA 3072".
func (k SSHPublicKey) TypeLabel() string {
	switch k.Type {
	case ssh.KeyAlgoED25519:
		return "ED25519"
	case ssh.KeyAlgoECDSA256:
		return "ECDSA P-256"
	case ssh.KeyAlgoECDSA384:
		return "ECDSA P-384"
	case ssh.KeyAlgoECDSA521:
		return "ECDSA P-521"
	case ssh.KeyAlgoRSA:
		return fmt.Sprintf("RSA %d", k.Bits)
	}
	return k.Type
}

// LoadSSHPublicKey reads a public key file. A leading "~/" is expanded. When
// path is a private key and path+".pub" exists, the .pub is used and
// FromPrivate is set; a private key without one is refused. The file content
// is never echoed in errors.
func LoadSSHPublicKey(path string) (SSHPublicKey, error) {
	path, err := expandHome(path)
	if err != nil {
		return SSHPublicKey{}, err
	}
	data, err := readSmallFile(path)
	if err != nil {
		return SSHPublicKey{}, err
	}
	defer clear(data)
	if looksLikePrivateKey(data) {
		pub := path + ".pub"
		if st, serr := os.Stat(pub); serr != nil || !st.Mode().IsRegular() {
			return SSHPublicKey{}, fmt.Errorf("%w: %s is a private key and no %s exists next to it; pass the public key "+
				"(create it with: ssh-keygen -y -f %s > %s)", errSSHKey, path, filepath.Base(pub), path, pub)
		}
		k, err := loadPublicFile(pub)
		if err != nil {
			return SSHPublicKey{}, err
		}
		k.FromPrivate, k.IdentityFile = true, path
		return k, nil
	}
	if bytes.Contains(data, []byte("PuTTY-User-Key-File")) {
		return SSHPublicKey{}, fmt.Errorf("%w: %s is a PuTTY key; export the OpenSSH public key from PuTTYgen first", errSSHKey, path)
	}
	k, err := ParseSSHPublicKey(data)
	if err != nil {
		return SSHPublicKey{}, fmt.Errorf("%s: %w", path, err)
	}
	k.Path, k.IdentityFile = path, identityFor(path)
	return k, nil
}

// FindSSHPublicKeys lists the usable public keys in home/.ssh, ed25519 first
// and then by file name. Unreadable, private or unsupported files are skipped.
func FindSSHPublicKeys(home string) ([]SSHPublicKey, error) {
	if home == "" {
		return nil, nil
	}
	matches, err := filepath.Glob(filepath.Join(home, ".ssh", "*.pub"))
	if err != nil {
		return nil, err
	}
	var keys []SSHPublicKey
	for _, m := range matches {
		if k, err := loadPublicFile(m); err == nil {
			keys = append(keys, k)
		}
	}
	sort.SliceStable(keys, func(i, j int) bool {
		ri, rj := keys[i].Type != ssh.KeyAlgoED25519, keys[j].Type != ssh.KeyAlgoED25519
		if ri != rj {
			return !ri
		}
		return filepath.Base(keys[i].Path) < filepath.Base(keys[j].Path)
	})
	return keys, nil
}

// loadPublicFile reads and validates a file that must hold a public key.
func loadPublicFile(path string) (SSHPublicKey, error) {
	data, err := readSmallFile(path)
	if err != nil {
		return SSHPublicKey{}, err
	}
	defer clear(data)
	if looksLikePrivateKey(data) {
		return SSHPublicKey{}, fmt.Errorf("%w: %s holds a private key, not a public key", errSSHKey, path)
	}
	k, err := ParseSSHPublicKey(data)
	if err != nil {
		return SSHPublicKey{}, fmt.Errorf("%s: %w", path, err)
	}
	k.Path, k.IdentityFile = path, identityFor(path)
	return k, nil
}

func readSmallFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errSSHKey, err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", errSSHKey, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSSHKeyRead+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %v", errSSHKey, path, err)
	}
	if len(data) > maxSSHKeyRead {
		clear(data)
		return nil, fmt.Errorf("%w: %s is larger than %d KiB, so it is not a public key file", errSSHKey, path, maxSSHKeyRead>>10)
	}
	return data, nil
}

func looksLikePrivateKey(data []byte) bool {
	if bytes.Contains(data, []byte("PRIVATE KEY")) {
		return true
	}
	_, err := ssh.ParseRawPrivateKey(data)
	var missing *ssh.PassphraseMissingError
	return err == nil || errors.As(err, &missing)
}

// identityFor returns the private key next to a .pub file, if present.
func identityFor(pubPath string) string {
	if !strings.HasSuffix(pubPath, ".pub") {
		return ""
	}
	priv := strings.TrimSuffix(pubPath, ".pub")
	if st, err := os.Stat(priv); err == nil && st.Mode().IsRegular() {
		return priv
	}
	return ""
}

func expandHome(p string) (string, error) {
	rest, ok := "", false
	switch {
	case p == "~":
		ok = true
	case strings.HasPrefix(p, "~/"):
		rest, ok = p[2:], true
	case runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`):
		rest, ok = p[2:], true
	}
	if !ok {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("%w: cannot expand ~: %v", errSSHKey, err)
	}
	return filepath.Join(home, rest), nil
}

// SSHKeyQuestion builds the guided SSH question from discovered keys. The
// default is the key already selected, else the first key when preselect is
// set, else "Don't add a key".
func SSHKeyQuestion(keys []SSHPublicKey, sel Selection, preselect bool) Question {
	q := Question{ID: QuestionSSHKey, Title: "SSH access to the USB system", Default: sshKeyNone}
	for _, k := range keys {
		desc := k.Fingerprint
		if k.Comment != "" {
			desc += " (" + k.Comment + ")"
		}
		label := filepath.Base(k.Path) + " (" + k.TypeLabel() + ")"
		if k.ClockOnly {
			label = "Clock-only key saved on the USB drive (" + k.TypeLabel() + ")"
			desc += ". " + DriveKeyWarning
		}
		q.Options = append(q.Options, Option{Value: k.Path, Label: label, Description: desc})
		if sel.SSHKey != "" && k.Line == sel.SSHKey && q.Default == sshKeyNone {
			q.Default = k.Path
		}
	}
	// The clock-only key is never preselected: it is an explicit opt-in.
	if sel.SSHKey == "" && preselect && len(keys) > 0 && !keys[0].ClockOnly {
		q.Default = keys[0].Path
	}
	q.Options = append(q.Options, Option{Value: sshKeyNone, Label: "Don't add a key", Description: "No SSH key is written."})
	if len(keys) == 0 {
		q.Help = "No public key was found in ~/.ssh. To create one, run: ssh-keygen -t ed25519 " +
			"then run setup again (or pass --ssh-key PATH)."
	} else {
		q.Help = "Optional. Adds your public key so you can log in as root over SSH when the clock runs from the USB drive. " +
			"Only the public key is copied; the private key stays on this computer."
	}
	return q
}
