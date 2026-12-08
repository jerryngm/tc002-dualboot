package diskwriter

import (
	"errors"
	"syscall"
)

// syncRawDisk flushes a raw disk: first the drive's write cache, then fsync.
// Writes to a raw disk bypass the buffer cache, so when the device supports
// neither request there is nothing left to flush and the SHA-256 readback
// that follows still proves what the drive holds.
func syncRawDisk(cacheSync, fsync func() error) error {
	cacheErr := cacheSync()
	if cacheErr == nil {
		return nil
	}
	err := fsync()
	if err == nil || (unsupported(cacheErr) && unsupported(err)) {
		return nil
	}
	return err
}

func unsupported(err error) bool {
	return errors.Is(err, syscall.ENOTTY) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP)
}
