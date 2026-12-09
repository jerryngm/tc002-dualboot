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
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"tc002-tool/internal/assets"
	"tc002-tool/internal/squashfs"
)

// Device paths and sizes from the tc002-dualboot frozen contract.
const (
	DualbootPath = "/tmp/tc002-dualboot"
	ResPath      = "/tmp/res.img"
	resSize      = 8 << 20
	// ToolboxDir and ToolboxPath are where the installer places nshbox.
	ToolboxDir  = "/data/bin"
	ToolboxPath = "/data/bin/nshbox"
	// ResCheckImage is where the res mount check stages its image.
	ResCheckImage = "/tmp/tc002-resck.img"
	// ResLogPath is where the detached res writer logs its result.
	ResLogPath = "/data/tc002-res-write.log"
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

// TC002ProcMTD is a /proc/mtd with the real TC002 flash layout markers (the
// BOOT0 partition and the 8 MiB res partition). NewMockTransport uses small
// partitions so most tests stay fast; set ProcMTD to this where the clock
// must look like a real TC002 to the installer's identity check.
const TC002ProcMTD = "dev:    size   erasesize  name\nmtd0: 00050000 00010000 \"BOOT0\"\nmtd3: 00800000 00010000 \"res\"\n"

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

	CorruptRemoteSHA string // return a wrong sha256sum for this path
	MissingSha256sum bool   // stock busybox without sha256sum
	CorruptPullData  bool   // corrupt bytes returned by Pull
	InstallExitCode  int
	RestoreCalled    bool
	RestoreCmd       string
	RamlogOut        string

	// The detached res writer. ResResult is the status its log reports after
	// the restart: "" or "ok", "rolled_back", "failed_unrestored",
	// "not_written", or "none" (the clock restarted without a result line).
	// ResRefuse makes the launch fail synchronously. After a launch the link
	// is down: ResEarlyDials connections reach the same boot (writer still
	// busy), then ResDropDials dials fail, then the clock is back rebooted.
	// ResNeverBack keeps every dial failing. ResDigest overrides the
	// `res-digest` reply.
	ResResult     string
	ResRefuse     bool
	ResEarlyDials int
	ResDropDials  int
	ResNeverBack  bool
	ResDigestOut  string
	ResLaunched   bool
	BootID        int
	Dials         int
	resPending    bool
	linkDown      bool

	// Links marks paths that are symbolic links (for example ToolboxPath or
	// ToolboxDir). Files live in Pushed, which also models /data.
	Links map[string]bool
	// FailRename makes the `mv -f` into ToolboxPath fail.
	FailRename bool

	// MemAvailableKB is reported in /proc/meminfo. NoLoop hides the loop
	// devices. MountUnsupported makes `mount -o loop` fail without a kernel
	// message; MountKernelError makes it fail with a SQUASHFS error in dmesg.
	MemAvailableKB   int
	NoLoop           bool
	MountUnsupported bool
	MountKernelError bool
	// Mounted counts successful res check mounts.
	Mounted int

	// WlanAddress is the clock's /sys/class/net/wlan0/address, from which
	// tc002-dualboot derives device_id; it must sanitize to the device_id in
	// StatusBefore and StatusAfter. Empty: the identity files are unreadable
	// and only `status --json` reports the id.
	WlanAddress string

	// BeforeDevicePull, when set, runs before each partition read. A non-nil
	// error aborts the read; tests use it to block until cancellation.
	BeforeDevicePull func(ctx context.Context, devicePath string) error
}

// NewMockTransport returns a factory-state clock with small partitions.
func NewMockTransport() *MockTransport {
	return &MockTransport{
		Pushed: make(map[string][]byte),
		Links:  make(map[string]bool),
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
		RamlogOut:      "RAMLOG: boot ok\n",
		MemAvailableKB: 40000,
		// Sanitizes to the device_id of StatusBefore and StatusAfter.
		WlanAddress: "tc002-unit-42",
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

// Dial models one connection attempt; test Dial funcs call it before
// returning the mock. While a detached res write runs it fails or reaches
// the clock before its restart as scripted, then completes the write.
func (m *MockTransport) Dial() error {
	m.Dials++
	if !m.resPending {
		return nil
	}
	if m.ResEarlyDials > 0 {
		m.ResEarlyDials--
		m.linkDown = false
		return nil
	}
	if m.ResNeverBack || m.ResDropDials > 0 {
		m.ResDropDials--
		m.linkDown = true
		return errors.New("dial tcp: connect: no route to host")
	}
	m.finishResWrite()
	return nil
}

// finishResWrite does what the clock does on its own: write res (on ok),
// log the result to /data, and restart.
func (m *MockTransport) finishResWrite() {
	img := m.Pushed[ResPath]
	status := m.ResResult
	if status == "" {
		status = "ok"
	}
	sum := sha256.Sum256(img)
	logText := "[+0.000s] detached pid=4242\n[+0.001s] RES_WRITE_START image_sha256=" + hex.EncodeToString(sum[:]) + "\n"
	switch status {
	case "ok":
		m.MTDData["/dev/mtd/mtd3"] = append([]byte(nil), img...)
		logText += "[+40.000s] RES_WRITE_RESULT ok reason=none image_sha256=" + hex.EncodeToString(sum[:]) + " res_sha256=" + ResDigest(img) + "\n"
	case "rolled_back":
		logText += "[+9.000s] ERROR: write failed at 0x010000 (verify mismatch); res is unchanged\n" +
			"[+9.001s] RES_WRITE_RESULT rolled_back reason=write_failed image_sha256=x res_sha256=unknown\n"
	case "failed_unrestored":
		m.MTDData["/dev/mtd/mtd3"] = bytes.Repeat([]byte{0x99}, 2048)
		logText += "[+9.000s] ERROR: CRITICAL: write failed at 0x020000 (verify mismatch); res is partly written\n" +
			"[+9.001s] RES_WRITE_RESULT failed_unrestored reason=write_failed image_sha256=x res_sha256=unknown\n"
	case "not_written":
		logText += "[+15.000s] ERROR: the stock UI or its watchdog did not stop (ui_stop_timeout); res not written\n" +
			"[+15.001s] RES_WRITE_RESULT not_written reason=ui_stop_timeout image_sha256=x res_sha256=unknown\n"
	}
	if status != "none" {
		logText += "[+40.100s] RES_WRITE_REBOOT\n"
	}
	m.Pushed[ResLogPath] = []byte(logText)
	m.resPending, m.linkDown = false, false
	m.reboot()
}

func (m *MockTransport) reboot() {
	m.Rebooted = true
	m.BootID++
	// /tmp is tmpfs and cleared across reboot; /data persists.
	for p := range m.Pushed {
		if !strings.HasPrefix(p, "/data/") {
			delete(m.Pushed, p)
		}
	}
}

// Shell answers the commands the installer sends.
func (m *MockTransport) Shell(_ context.Context, cmd string) (string, int, error) {
	m.Commands = append(m.Commands, cmd)
	if m.linkDown {
		return "", -1, errors.New("read tcp: connection reset by peer")
	}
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

	case strings.HasPrefix(cmd, DualbootPath+" write-res ") && strings.Contains(cmd, " --detach "):
		img, ok := m.Pushed[ResPath]
		if !ok || m.ResRefuse {
			return "ERROR: image SHA-256 mismatch", 1, nil
		}
		sum := sha256.Sum256(img)
		m.ResLaunched, m.resPending, m.linkDown = true, true, true
		return "RES_WRITE_ACCEPTED pid=4242 log=" + ResLogPath + " image_sha256=" + hex.EncodeToString(sum[:]) + "\n", 0, nil

	case cmd == "cat /sys/class/net/wlan0/address" && m.WlanAddress != "":
		return m.WlanAddress + "\n", 0, nil

	case cmd == "cat /sys/class/net/wlan0/address", cmd == "cat /sys/class/net/eth0/address", cmd == "cat /etc/machine-id":
		return "cat: " + strings.TrimPrefix(cmd, "cat ") + ": No such file or directory", 1, nil

	case cmd == "cat /proc/sys/kernel/random/boot_id":
		return fmt.Sprintf("6f1c2d3e-0000-4000-8000-%012d\n", m.BootID), 0, nil

	case cmd == "cat "+ResLogPath:
		b, ok := m.Pushed[ResLogPath]
		if !ok {
			return "cat: " + ResLogPath + ": No such file or directory", 1, nil
		}
		return string(b), 0, nil

	case cmd == "rm -f "+ResLogPath:
		delete(m.Pushed, ResLogPath)
		return "", 0, nil

	case cmd == DualbootPath+" res-digest":
		if m.ResDigestOut != "" {
			return "RES_SHA256 " + m.ResDigestOut + "\n", 0, nil
		}
		return "RES_SHA256 " + ResDigest(m.MTDData["/dev/mtd/mtd3"]) + "\n", 0, nil

	case cmd == "rm -f "+ResPath:
		delete(m.Pushed, ResPath)
		return "", 0, nil

	case strings.HasPrefix(cmd, "cat /proc/meminfo; echo ==fs=="):
		out := fmt.Sprintf("MemTotal:  62000 kB\nMemAvailable:  %d kB\n==fs==\nnodev\ttmpfs\n\tsquashfs\n==loop==\n", m.MemAvailableKB)
		if !m.NoLoop {
			out += "loop=/dev/block/loop0\n"
		}
		return out + "==end==\n", 0, nil

	case strings.HasPrefix(cmd, "d=/tmp/tc002-resck.d; mkdir -p $d && mount -t squashfs"):
		return m.mountResCheck(), 0, nil

	case cmd == "dmesg":
		if m.MountKernelError {
			return "[  1.0] boot\n[ 99.1] SQUASHFS error: xz decompression failed, data probably corrupt\n", 0, nil
		}
		return "[  1.0] boot\n", 0, nil

	case cmd == "rm -f "+ResCheckImage:
		delete(m.Pushed, ResCheckImage)
		return "", 0, nil

	case cmd == DualbootPath+" ramlog-dump":
		return m.RamlogOut, 0, nil

	case cmd == "sync; reboot":
		m.reboot()
		return "", 0, nil

	case strings.HasPrefix(cmd, "d="+ToolboxDir+"; p="+ToolboxPath+"; "):
		return "dir=" + m.dirKind() + "\nkind=" + m.kind(ToolboxPath) + "\n", 0, nil

	case strings.HasPrefix(cmd, "mkdir -p "+ToolboxDir+" && rm -f "):
		delete(m.Pushed, strings.TrimPrefix(cmd, "mkdir -p "+ToolboxDir+" && rm -f "))
		return "", 0, nil

	case strings.HasPrefix(cmd, "mv -f ") && strings.HasSuffix(cmd, " && sync"):
		args := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(cmd, "mv -f "), " && sync"))
		b, ok := m.Pushed[args[0]]
		if len(args) != 2 || !ok || m.FailRename {
			return "mv: can't rename", 1, nil
		}
		delete(m.Pushed, args[0])
		delete(m.Links, args[1])
		m.Pushed[args[1]] = b
		return "", 0, nil

	case strings.HasPrefix(cmd, "rm -f "+ToolboxDir+"/"):
		path := strings.TrimSuffix(strings.TrimPrefix(cmd, "rm -f "), " && sync")
		delete(m.Pushed, path)
		delete(m.Links, path)
		return "", 0, nil
	}
	return "unexpected command: " + cmd, 1, nil
}

// mountResCheck answers the res mount check by reading the staged image with
// the host's SquashFS reader, as the clock's kernel would.
func (m *MockTransport) mountResCheck() string {
	img, ok := m.Pushed[ResCheckImage]
	if !ok || m.MountUnsupported {
		return "mount: mounting " + ResCheckImage + " failed: Invalid argument\n==done==\n"
	}
	fsys, err := squashfs.Open(img)
	if err != nil || m.MountKernelError {
		return "mount: mounting " + ResCheckImage + " failed: Invalid argument\n==done==\n"
	}
	m.Mounted++
	var b strings.Builder
	if _, err := fsys.ReadFile("lib/libtc002-bootstrap.so"); err == nil {
		b.WriteString("bootstrap=ok\n")
	}
	cfg, err := fsys.ReadFile("etc/EasyUI.cfg")
	if err != nil {
		b.WriteString("readfail=etc/EasyUI.cfg\n")
	}
	b.WriteString("==cfg==\n" + string(cfg) + "\n==cfgend==\nRESCK_MOUNT_OK\n==done==\n")
	return b.String()
}

func (m *MockTransport) dirKind() string {
	if m.Links[ToolboxDir] {
		return "link"
	}
	return "dir"
}

func (m *MockTransport) kind(path string) string {
	switch {
	case m.Links[path]:
		return "link"
	case m.Pushed[path] != nil:
		return "file"
	}
	return "missing"
}

// Close is a no-op.
func (m *MockTransport) Close() error { return nil }

// Wrote reports whether any command that changes the clock's flash, its
// /data/tc002 directory or /data/bin ran, or anything was pushed to /data.
func (m *MockTransport) Wrote() bool {
	for _, p := range m.PushedPaths {
		if strings.HasPrefix(p, "/data/") {
			return true
		}
	}
	for _, c := range m.Commands {
		if strings.HasPrefix(c, "mv -f ") || strings.HasPrefix(c, "rm -f "+ToolboxDir) || strings.HasPrefix(c, "mkdir -p "+ToolboxDir) {
			return true
		}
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
