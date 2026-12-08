package diskwriter

import (
	"errors"
	"syscall"
	"testing"
)

func TestSyncRawDisk(t *testing.T) {
	ok := func() error { return nil }
	notty := func() error { return syscall.ENOTTY }
	eio := func() error { return syscall.EIO }
	for name, tc := range map[string]struct {
		cache, fsync func() error
		want         error
	}{
		"cache flush succeeds":             {ok, eio, nil},
		"fsync succeeds after cache fails": {notty, ok, nil},
		"neither supported on raw disk":    {notty, notty, nil},
		"real fsync failure is reported":   {notty, eio, syscall.EIO},
		"cache I/O error then fsync error": {eio, notty, syscall.ENOTTY},
	} {
		if err := syncRawDisk(tc.cache, tc.fsync); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}
