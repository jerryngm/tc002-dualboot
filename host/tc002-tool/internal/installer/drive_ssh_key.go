package installer

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
)

// The clock-only key lives on the drive's FAT partition so any computer
// holding the drive can log in. Anyone with the drive can log in as root.
const (
	driveKeyDir     = "ssh"
	driveKeyName    = "tc002_ed25519"
	driveKeyComment = "tc002-clock-key"
	driveKeyReadme  = `TC002 clock SSH key (clock-only)

Anyone with this drive can use tc002_ed25519 to log in to the clock as root.
It is used only for this clock. Do not add it to other machines.

From any computer:
  1. Copy tc002_ed25519 from this folder to that computer.
  2. macOS/Linux: chmod 600 tc002_ed25519
  3. ssh -i tc002_ed25519 root@<clock-ip>
The clock's IP is on the AWTRIX screen at startup or in your router's device list.
`
)

// DriveKeyWarning is shown wherever the clock-only key is offered.
const DriveKeyWarning = "The private key is saved on the USB drive: anyone holding the drive can log in to the clock as root."

// DriveSSHKey is a clock-only key pair. The private half is only ever written
// to the drive, never printed or logged.
type DriveSSHKey struct {
	Public    SSHPublicKey
	private   []byte // OpenSSH PEM until saved; nil when reusing the drive's key
	generated bool   // created in this run rather than found on the drive
	readme    bool   // write README.txt (missing on the drive)
}

// Reused reports that the drive already had this key.
func (k *DriveSSHKey) Reused() bool { return !k.generated }

// DriveKeyPath is the private key's location on the drive, for messages.
func DriveKeyPath(volumeRoot string) string {
	return filepath.Join(volumeRoot, "tc002boot", driveKeyDir, driveKeyName)
}

// PrepareDriveSSHKey reuses the clock-only key on the drive when both halves
// are present, otherwise generates a new ed25519 key in memory. Nothing is
// written until Save.
func PrepareDriveSSHKey(volumeRoot string) (*DriveSSHKey, error) {
	priv := DriveKeyPath(volumeRoot)
	_, privErr := os.Lstat(priv)
	pubData, pubErr := readSmallFile(priv + ".pub")
	_, readmeErr := os.Lstat(filepath.Join(filepath.Dir(priv), "README.txt"))
	switch {
	case privErr == nil && pubErr == nil:
		pub, err := ParseSSHPublicKey(pubData)
		if err != nil {
			return nil, fmt.Errorf("existing drive key %s.pub: %w", priv, err)
		}
		// The staged public key must open with the private key on the drive.
		privData, err := os.ReadFile(priv)
		if err != nil {
			return nil, fmt.Errorf("read existing drive key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(privData)
		clear(privData)
		if err != nil {
			return nil, fmt.Errorf("existing drive key %s is not an unencrypted OpenSSH private key", priv)
		}
		if ssh.FingerprintSHA256(signer.PublicKey()) != pub.Fingerprint {
			return nil, fmt.Errorf("the drive's %s.pub does not match its private key; remove both to create a new pair", priv)
		}
		pub.Path, pub.IdentityFile, pub.ClockOnly = priv+".pub", priv, true
		return &DriveSSHKey{Public: pub, readme: errors.Is(readmeErr, os.ErrNotExist)}, nil
	case privErr == nil || pubErr == nil:
		return nil, fmt.Errorf("the drive has only half of the clock key in %s; remove it or restore the missing file", filepath.Dir(priv))
	case !errors.Is(privErr, os.ErrNotExist):
		return nil, fmt.Errorf("inspect drive key: %w", privErr)
	}
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(privKey, driveKeyComment)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}
	line := string(ssh.MarshalAuthorizedKey(sshPub))
	pub, err := ParseSSHPublicKey([]byte(line[:len(line)-1] + " " + driveKeyComment))
	if err != nil {
		return nil, err
	}
	pub.Path, pub.IdentityFile, pub.ClockOnly = priv+".pub", priv, true
	return &DriveSSHKey{Public: pub, private: pem.EncodeToMemory(block), generated: true, readme: true}, nil
}

// Save writes a newly generated key (private key first, then the public key)
// and the README. An existing key is left untouched. Setup calls it just
// before staging, so the drive never authorizes a key whose private half is
// not on it; a staging failure afterwards leaves an unused key that the next
// run reuses.
func (k *DriveSSHKey) Save() error {
	dir := filepath.Dir(k.Public.IdentityFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if k.private != nil {
		if err := writeNew(k.Public.IdentityFile, k.private, 0o600); err != nil {
			return err
		}
		if err := writeNew(k.Public.Path, []byte(k.Public.Line+"\n"), 0o644); err != nil {
			return err
		}
		clear(k.private)
		k.private = nil
	}
	if k.readme {
		if err := writeNew(filepath.Join(dir, "README.txt"), []byte(driveKeyReadme), 0o644); err != nil {
			return err
		}
		k.readme = false
	}
	return nil
}

// writeNew creates path and refuses to overwrite an existing file.
func writeNew(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return f.Close()
}
