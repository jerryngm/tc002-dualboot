// Package switcher provisions the verifier on a physically attached boot volume.
package switcher

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"golang.org/x/crypto/pbkdf2"
)

const recordName = "switcher.auth"

var claimed = regexp.MustCompile("^pbkdf2-sha256:600000:[0-9a-f]{32}:[0-9a-f]{64}\n$")

// ValidatePassword enforces the shared switcher password length and character contract.
func ValidatePassword(password []byte) error {
	if len(password) < 1 || len(password) > 128 || bytes.IndexFunc(password, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return errors.New("password must be 1–128 bytes and contain no control characters")
	}
	return nil
}

func openVerifiedBootDir(volume string) (string, string, os.FileInfo, error) {
	root, err := filepath.Abs(volume)
	if err != nil {
		return "", "", nil, err
	}
	actual, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", nil, err
	}
	root = actual
	if err = verifyVolume(root); err != nil {
		return "", "", nil, err
	}
	dir := filepath.Join(root, "tc002boot")
	info, err := os.Lstat(dir)
	if err != nil {
		return "", "", nil, err
	}
	if !info.IsDir() {
		return "", "", nil, errors.New("invalid tc002boot directory")
	}
	return root, dir, info, nil
}

func readAndValidateAuth(dir string, setup bool) error {
	path := filepath.Join(dir, recordName)
	stat, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() {
		return errors.New("invalid credential store")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, 130))
	f.Close()
	if err != nil {
		return err
	}
	if !bytes.Equal(data, []byte("unclaimed\n")) {
		if !claimed.Match(data) {
			return errors.New("credential store is damaged")
		}
		if setup {
			return errors.New("switcher is already claimed")
		}
	}
	return nil
}

// PreflightVolume verifies that volume is an eligible TC002BOOT target without mutating it.
func PreflightVolume(volume string, setup bool) error {
	root, dir, info, err := openVerifiedBootDir(volume)
	if err != nil {
		return err
	}
	unlock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := verifyVolume(root); err != nil {
		return err
	}
	now, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !os.SameFile(info, now) {
		return errors.New("boot directory changed")
	}
	return readAndValidateAuth(dir, setup)
}

// SetPassword updates an existing image record. Setup refuses to replace a claim.
func SetPassword(volume string, password []byte, setup bool) error {
	if err := ValidatePassword(password); err != nil {
		return err
	}
	root, dir, info, err := openVerifiedBootDir(volume)
	if err != nil {
		return err
	}
	unlock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	check := func() error {
		if err := verifyVolume(root); err != nil {
			return err
		}
		now, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !os.SameFile(info, now) {
			return errors.New("boot directory changed")
		}
		return nil
	}
	return update(dir, password, setup, check)
}

func update(dir string, password []byte, setup bool, check func() error) error {
	if err := check(); err != nil {
		return err
	}
	if err := readAndValidateAuth(dir, setup); err != nil {
		return err
	}
	path := filepath.Join(dir, recordName)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	digest := pbkdf2.Key(password, salt, 600000, 32, sha256.New)
	record := fmt.Sprintf("pbkdf2-sha256:600000:%s:%s\n", hex.EncodeToString(salt), hex.EncodeToString(digest))
	if err := check(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".switcher-auth-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = io.WriteString(tmp, record); err == nil {
		err = tmp.Sync()
	}
	cerr := tmp.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if err = check(); err != nil {
		return err
	}
	return commit(name, path, dir)
}
