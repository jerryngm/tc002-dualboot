// Package installertest provides an in-memory TC002 for tests of code built on
// internal/installer. It answers the shell commands, pushes and pulls the
// installer issues over ADB, and records them for assertions.
//
// The package deliberately does not import internal/installer, so the
// installer package's own tests can use it without an import cycle.
// MockTransport satisfies installer.Transport structurally, and Status and
// Plan have the same fields as installer.StatusResult and PlanResult (the
// installer tests convert between them, so the compiler catches drift).
package installertest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/awtrix-weather/tc002-tool/internal/assets"
)

// Device paths and sizes from the tc002-dualboot frozen contract.
const (
	DualbootPath = "/tmp/tc002-dualboot"
	ResPath      = "/tmp/res.img"
	resSize      = 8 << 20
)

// Status mirrors installer.StatusResult (`status --json`).
type Status struct {
	State        string `json:"state"`
	HookVersion  int    `json:"hook_version"`
	Softboot     bool   `json:"softboot"`
	RamUnlocked  bool   `json:"ram_unlocked"`
	MTD0SHA256   string `json:"mtd0_sha256"`
	UbootSHA256  string `json:"uboot_sha256"`
	Stage1SHA256 string `json:"stage1_sha256"`
	UnameV       string `json:"uname_v"`
	DeviceID     string `json:"device_id"`
}

// Plan mirrors installer.PlanResult (`plan --json`).
type Plan struct {
	State              string `json:"state"`
	Action             string `json:"action"`
	RamUnlockedCurrent bool   `json:"ram_unlocked_current"`
	RamUnlockedTarget  bool   `json:"ram_unlocked_target"`
	BootargsBefore     string `json:"bootargs_before"`
	BootargsAfter      string `json:"bootargs_after"`
	CurrentMTD0SHA256  string `json:"current_mtd0_sha256"`
	ExpectedMTD0SHA256 string `json:"expected_mtd0_sha256"`
	UbootTailInvariant bool   `json:"uboot_tail_invariant"`
}

// MockTransport is a scripted TC002 on stock firmware. It is not safe for
// concurrent use: read its fields after the operation under test returned.
type MockTransport struct {
	Pushed      map[string][]byte
	PushedPaths []string
	Commands    []string
	MTDData     map[string][]byte
	ProcMTD     string

	StatusBefore Status // reported until the clock reboots
	StatusAfter  Status // reported after `sync; reboot`
	PlanRes      Plan
	Rebooted     bool

	CorruptRemoteSHA    string // return a wrong sha256sum for this path
	MissingSha256sum    bool   // stock busybox without sha256sum
	CorruptPullData     bool   // corrupt bytes returned by Pull
	InstallExitCode     int
	RestoreCalled       bool
	RestoreCmd          string
	RamlogOut           string
	ResWriteFails       bool
	ServicesKeepRunning bool

	// BeforeDevicePull, when set, runs before each partition read. A non-nil
	// error aborts the read; tests use it to block until cancellation.
	BeforeDevicePull func(ctx context.Context, devicePath string) error
}

// NewMockTransport returns a factory-state clock with small partitions.
func NewMockTransport() *MockTransport {
	return &MockTransport{
		Pushed: make(map[string][]byte),
		MTDData: map[string][]byte{
			"/dev/mtd/mtd0": bytes.Repeat([]byte{0xA5, 0x0A, 0x0D, 0x5A}, 1024), // 4096 bytes for fast tests
			"/dev/mtd/mtd1": bytes.Repeat([]byte{0x11}, 2048),
			"/dev/mtd/mtd2": bytes.Repeat([]byte{0x22}, 2048),
			"/dev/mtd/mtd3": bytes.Repeat([]byte{0x33}, 2048),
			"/dev/mtd/mtd4": bytes.Repeat([]byte{0x44}, 1024),
			"/dev/mtd/mtd5": bytes.Repeat([]byte{0x55}, 1024),
		},
		ProcMTD: `dev:    size   erasesize  name
mtd0: 00001000 00001000 "BOOT0"
mtd1: 00000800 00000800 "KERNEL"
mtd2: 00000800 00000800 "rootfs"
mtd3: 00000800 00000800 "res"
mtd4: 00000400 00000400 "config"
mtd5: 00000400 00000400 "MISC"
`,
		StatusBefore: Status{
			State:    "factory",
			DeviceID: "tc002-unit-42",
			UnameV:   "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026",
		},
		StatusAfter: Status{
			State:       "installed",
			HookVersion: 1,
			DeviceID:    "tc002-unit-42",
			UnameV:      "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026",
		},
		PlanRes: Plan{
			State:              "factory",
			Action:             "install",
			BootargsBefore:     "init=/sbin/init mtdparts=...",
			BootargsAfter:      "init=/bin/sh mtdparts=... -- -c ...",
			CurrentMTD0SHA256:  "aaaa",
			ExpectedMTD0SHA256: "bbbb",
			UbootTailInvariant: true,
		},
		RamlogOut: "RAMLOG: boot ok\n",
	}
}

// Push stores the pushed bytes under remotePath.
func (m *MockTransport) Push(_ context.Context, src io.Reader, remotePath string, _ os.FileMode) (int64, error) {
	b, err := io.ReadAll(src)
	if err != nil {
		return 0, err
	}
	m.Pushed[remotePath] = b
	m.PushedPaths = append(m.PushedPaths, remotePath)
	return int64(len(b)), nil
}

// Pull returns a previously pushed file.
func (m *MockTransport) Pull(_ context.Context, remotePath string, dst io.Writer) (int64, error) {
	b, ok := m.Pushed[remotePath]
	if !ok {
		return 0, fmt.Errorf("missing mock pushed file %s", remotePath)
	}
	out := append([]byte(nil), b...)
	if m.CorruptPullData && len(out) > 0 {
		out[0] ^= 0xFF
	}
	n, err := dst.Write(out)
	return int64(n), err
}

// ExecOrChunkedPull returns the scripted partition contents.
func (m *MockTransport) ExecOrChunkedPull(ctx context.Context, devicePath string, _ int64, dst io.Writer, _ func(done, total int64)) (bool, error) {
	if m.BeforeDevicePull != nil {
		if err := m.BeforeDevicePull(ctx, devicePath); err != nil {
			return false, err
		}
	}
	data, ok := m.MTDData[devicePath]
	if !ok {
		return false, fmt.Errorf("missing mock device %s", devicePath)
	}
	_, err := dst.Write(data)
	return false, err
}

// Shell answers the commands the installer sends.
func (m *MockTransport) Shell(_ context.Context, cmd string) (string, int, error) {
	m.Commands = append(m.Commands, cmd)
	switch {
	case strings.HasPrefix(cmd, "chmod "):
		return "", 0, nil

	case strings.HasPrefix(cmd, "sha256sum "):
		if m.MissingSha256sum {
			return "/bin/sh: sha256sum: not found", 127, nil
		}
		path := strings.TrimSpace(strings.TrimPrefix(cmd, "sha256sum "))
		if m.CorruptRemoteSHA == path {
			return strings.Repeat("0", 64) + "  " + path, 0, nil
		}
		b, ok := m.Pushed[path]
		if !ok {
			return "no such file", 1, nil
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:]) + "  " + path, 0, nil

	case cmd == "[ -e /dev/mtd/mtd0 ] && echo SUBDIR || echo ROOT":
		return "SUBDIR", 0, nil

	case cmd == "cat /proc/mtd":
		return m.ProcMTD, 0, nil

	case cmd == "cat /proc/cmdline":
		return "console=ttyS0,115200 init=/sbin/init mtdparts=NOR_FLASH:320K(BOOT0)", 0, nil

	case cmd == DualbootPath+" status --json":
		st := m.StatusBefore
		if m.Rebooted {
			st = m.StatusAfter
		}
		b, _ := json.Marshal(st)
		return string(b), 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" plan --json "):
		b, _ := json.Marshal(m.PlanRes)
		return string(b), 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" upgrade-stage1 "):
		return "STAGE1_OK", 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" install "):
		if m.InstallExitCode != 0 {
			return "FLASH_VERIFY_FAIL", m.InstallExitCode, nil
		}
		return "INSTALL_OK", 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" restore-block4 "):
		m.RestoreCalled = true
		m.RestoreCmd = cmd
		return "RESTORE_OK", 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" ram-unlock "):
		return "RAM_UNLOCK_OK", 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" uninstall "):
		return "UNINSTALL_OK", 0, nil

	case strings.HasPrefix(cmd, "setprop ctl.stop zkdaemon"):
		if m.ServicesKeepRunning {
			return "zkdaemon=running zkswe=running", 0, nil
		}
		return "zkdaemon=stopped zkswe=stopped", 0, nil

	case strings.HasPrefix(cmd, DualbootPath+" write-res "):
		img, ok := m.Pushed[ResPath]
		if !ok || m.ResWriteFails {
			return "ERROR: write failed; res is unchanged\nrc=1", 0, nil
		}
		return "RES_WRITE_OK image_sha256=x res_sha256=" + ResDigest(img) + "\nrc=0", 0, nil

	case cmd == "rm -f "+ResPath:
		delete(m.Pushed, ResPath)
		return "", 0, nil

	case cmd == DualbootPath+" ramlog-dump":
		return m.RamlogOut, 0, nil

	case cmd == "sync; reboot":
		m.Rebooted = true
		// /tmp is tmpfs and cleared across reboot.
		m.Pushed = make(map[string][]byte)
		return "", 0, nil
	}
	return "unexpected command: " + cmd, 1, nil
}

// Close is a no-op.
func (m *MockTransport) Close() error { return nil }

// Wrote reports whether any command that changes the clock's flash or its
// /data/tc002 directory ran.
func (m *MockTransport) Wrote() bool {
	for _, c := range m.Commands {
		for _, op := range []string{" install ", " upgrade-stage1 ", " restore-block4 ", " ram-unlock ", " uninstall ", " write-res "} {
			if strings.HasPrefix(c, DualbootPath+op) {
				return true
			}
		}
	}
	return false
}

// FakeAssets returns a valid-looking bundle of device binaries.
func FakeAssets() (*assets.Bundle, error) {
	db := []byte("\x7fELF-fake-dualboot-binary")
	s1 := []byte("\x7fELF-fake-stage1-binary")
	hDB := sha256.Sum256(db)
	hS1 := sha256.Sum256(s1)
	return &assets.Bundle{
		Dualboot:       db,
		DualbootSHA256: hex.EncodeToString(hDB[:]),
		Stage1:         s1,
		Stage1SHA256:   hex.EncodeToString(hS1[:]),
	}, nil
}

// ResDigest is the SHA-256 of img padded with erased flash (0xFF) to the
// 8 MiB res partition, as tc002-dualboot reports after write-res. The
// installer tests check it equals installer.ResDigest.
func ResDigest(img []byte) string {
	h := sha256.New()
	h.Write(img)
	pad := bytes.Repeat([]byte{0xFF}, 64<<10)
	for left := resSize - len(img); left > 0; {
		n := min(left, len(pad))
		h.Write(pad[:n])
		left -= n
	}
	return hex.EncodeToString(h.Sum(nil))
}
