package adb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ADB transport wire-protocol commands (little-endian ASCII).
const (
	cmdCNXN uint32 = 0x4E584E43 // "CNXN"
	cmdAUTH uint32 = 0x48545541 // "AUTH"
	cmdOPEN uint32 = 0x4E45504F // "OPEN"
	cmdOKAY uint32 = 0x59414B4F // "OKAY"
	cmdCLSE uint32 = 0x45534C43 // "CLSE"
	cmdWRTE uint32 = 0x45545257 // "WRTE"

	adbVersion      uint32 = 0x01000000
	defaultMaxData  uint32 = 256 * 1024
	minMaxData      uint32 = 4096
	headerSize             = 24
	syncMaxDataSize        = 64 * 1024
)

// Sync sub-protocol tags.
const (
	syncSEND = "SEND"
	syncRECV = "RECV"
	syncDATA = "DATA"
	syncDONE = "DONE"
	syncOKAY = "OKAY"
	syncFAIL = "FAIL"
	syncQUIT = "QUIT"
)

// Sentinel errors for service negotiation and fallback detection.
var (
	ErrServiceRejected = errors.New("adb: service rejected by device")
	ErrExecUnsupported = errors.New("adb: exec service unsupported by device")
	ErrAuthRequired    = errors.New("adb: device requested AUTH handshake (unsupported over stock TCP :5555)")
)

type packet struct {
	Command uint32
	Arg0    uint32
	Arg1    uint32
	Data    []byte
}

func payloadChecksum(data []byte) uint32 {
	var sum uint32
	for _, b := range data {
		sum += uint32(b)
	}
	return sum
}

func writePacket(w io.Writer, cmd, arg0, arg1 uint32, data []byte) error {
	var hdr [headerSize]byte
	binary.LittleEndian.PutUint32(hdr[0:4], cmd)
	binary.LittleEndian.PutUint32(hdr[4:8], arg0)
	binary.LittleEndian.PutUint32(hdr[8:12], arg1)
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(len(data)))
	binary.LittleEndian.PutUint32(hdr[16:20], payloadChecksum(data))
	binary.LittleEndian.PutUint32(hdr[20:24], cmd^0xFFFFFFFF)

	if _, err := w.Write(hdr[:]); err != nil {
		return fmt.Errorf("adb write header: %w", err)
	}
	if len(data) > 0 {
		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("adb write payload: %w", err)
		}
	}
	return nil
}

func readPacket(r io.Reader, maxPayload uint32) (*packet, error) {
	var hdr [headerSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}

	cmd := binary.LittleEndian.Uint32(hdr[0:4])
	arg0 := binary.LittleEndian.Uint32(hdr[4:8])
	arg1 := binary.LittleEndian.Uint32(hdr[8:12])
	length := binary.LittleEndian.Uint32(hdr[12:16])
	crc := binary.LittleEndian.Uint32(hdr[16:20])
	magic := binary.LittleEndian.Uint32(hdr[20:24])

	if magic != (cmd ^ 0xFFFFFFFF) {
		return nil, fmt.Errorf("adb invalid packet magic: cmd=0x%08x magic=0x%08x", cmd, magic)
	}
	if maxPayload > 0 && length > maxPayload {
		return nil, fmt.Errorf("adb payload length %d exceeds max %d", length, maxPayload)
	}

	var data []byte
	if length > 0 {
		data = make([]byte, length)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("adb read payload (%d bytes): %w", length, err)
		}
		if got := payloadChecksum(data); got != crc {
			return nil, fmt.Errorf("adb payload checksum mismatch: got 0x%08x want 0x%08x", got, crc)
		}
	}

	return &packet{
		Command: cmd,
		Arg0:    arg0,
		Arg1:    arg1,
		Data:    data,
	}, nil
}

func negotiateMaxData(local, peer uint32) uint32 {
	if local == 0 {
		local = defaultMaxData
	}
	if peer == 0 {
		return minMaxData
	}
	if peer < local {
		return peer
	}
	return local
}
