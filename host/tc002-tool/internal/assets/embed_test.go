package assets

import (
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
)

func makeFakeARMv7ELF(tag string) []byte {
	buf := make([]byte, 64)
	buf[0] = 0x7f
	buf[1] = 'E'
	buf[2] = 'L'
	buf[3] = 'F'
	buf[4] = elfClass32
	buf[5] = elfData2LE
	buf[6] = 1
	binary.LittleEndian.PutUint16(buf[18:20], elfEMARM)
	copy(buf[32:], tag)
	return buf
}

func TestLoadPlaceholderFailsClosed(t *testing.T) {
	_, err := Load()
	if !errors.Is(err, ErrPlaceholderAssets) {
		t.Fatalf("Load() with dev placeholders = %v, want ErrPlaceholderAssets", err)
	}
}

func TestLoadFromValidARMv7BinariesAndMatchingSHA256(t *testing.T) {
	db := makeFakeARMv7ELF("dualboot")
	s1 := makeFakeARMv7ELF("stage1")
	sums := fmt.Sprintf("%s  tc002-dualboot\n%s  stage1\n", sha256Hex(db), sha256Hex(s1))

	bundle, err := loadFrom(db, s1, sums)
	if err != nil {
		t.Fatalf("loadFrom valid: %v", err)
	}
	if bundle.DualbootSHA256 != sha256Hex(db) || bundle.Stage1SHA256 != sha256Hex(s1) {
		t.Fatalf("unexpected bundle hashes: %+v", bundle)
	}
}

func TestLoadFromRejectsMismatchedSHA256(t *testing.T) {
	db := makeFakeARMv7ELF("dualboot")
	s1 := makeFakeARMv7ELF("stage1")
	badSums := fmt.Sprintf("%s  tc002-dualboot\n%s  stage1\n",
		"0000000000000000000000000000000000000000000000000000000000000000", sha256Hex(s1))

	if _, err := loadFrom(db, s1, badSums); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
}

func TestLoadFromRejectsNonARMELF(t *testing.T) {
	db := makeFakeARMv7ELF("dualboot")
	binary.LittleEndian.PutUint16(db[18:20], 62) // EM_X86_64
	s1 := makeFakeARMv7ELF("stage1")
	sums := fmt.Sprintf("%s  tc002-dualboot\n%s  stage1\n", sha256Hex(db), sha256Hex(s1))

	if _, err := loadFrom(db, s1, sums); err == nil {
		t.Fatalf("expected non-ARM ELF rejection")
	}
}
