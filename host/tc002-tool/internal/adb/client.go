package adb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultPort is the stock TC002 Wi-Fi ADB TCP port.
const DefaultPort = "5555"

// ChunkSize is the bounded staging chunk size (512 KiB) used when legacy adbd
// rejects exec: and partitions must be copied through /tmp/ + sync:RECV.
const ChunkSize int64 = 512 * 1024

// DefaultDialTimeout is used when no deadline is set on the Connect context.
const DefaultDialTimeout = 5 * time.Second

// AWTRIX5555Warning is emitted when TCP :5555 connection fails or times out.
const AWTRIX5555Warning = "WARNING: Could not connect to ADB over Wi-Fi (:5555). " +
	"Stock factory firmware exposes ADB on :5555, whereas AWTRIX NG disables :5555 at boot. " +
	"If your clock is already running AWTRIX NG, either connect the clock to your computer via USB, " +
	"or install/enable Dropbear SSH on the clock for easier Wi-Fi updates."

// MacOSLocalNetworkWarning explains macOS 15+ Local Network privacy blocks on
// unsigned/ad-hoc .app bundles, which surface as "no route to host" or
// "operation not permitted" when dialing a LAN IP.
const MacOSLocalNetworkWarning = "macOS Local Network hint: \"no route to host\" on macOS usually means " +
	"macOS blocked local network access for this app (common after downloading a new unsigned release alongside an older copy). " +
	"Open System Settings -> Privacy & Security -> Local Network, toggle TC002 Dual-boot Setup off and back on " +
	"(and remove older copies of TC002 Dual-boot Setup.app), then quit and reopen the app."

func connectWarning(goos string, err error) string {
	if goos == "darwin" && err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no route to host") || strings.Contains(msg, "operation not permitted") {
			return MacOSLocalNetworkWarning + "\n" + AWTRIX5555Warning
		}
	}
	return AWTRIX5555Warning
}

// ConnectError wraps a TCP dial failure with actionable TC002/AWTRIX NG guidance.
type ConnectError struct {
	Addr    string
	Err     error
	Warning string
}

func (e *ConnectError) Error() string {
	return fmt.Sprintf("adb connect %s failed: %v\n%s", e.Addr, e.Err, e.Warning)
}

func (e *ConnectError) Unwrap() error { return e.Err }

// Options customizes the ADB client handshake and timeouts.
type Options struct {
	LocalMaxData uint32
	DialTimeout  time.Duration
}

// Client is a pure-Go ADB-over-TCP client implementing CNXN/OPEN/WRTE/OKAY/CLSE,
// shell:, exec:, and sync: (SEND/RECV).
type Client struct {
	addr    string
	conn    net.Conn
	maxData uint32
	banner  string

	mu            sync.Mutex
	nextLocalID   uint32
	execProbeDone bool
	execSupported bool
	ddMissing     bool
}

// NormalizeAddr ensures addr has a port, defaulting to :5555.
func NormalizeAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	// Bare IPv6 address without brackets or port.
	if strings.Contains(addr, ":") && !strings.HasPrefix(addr, "[") {
		return net.JoinHostPort(addr, DefaultPort)
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), DefaultPort)
}

// Connect dials an ADB-over-TCP endpoint and completes the CNXN handshake.
func Connect(ctx context.Context, addr string) (*Client, error) {
	return ConnectWithOptions(ctx, addr, Options{})
}

// ConnectWithOptions dials an ADB-over-TCP endpoint with custom handshake options.
func ConnectWithOptions(ctx context.Context, addr string, opts Options) (*Client, error) {
	target := NormalizeAddr(addr)
	if target == "" {
		return nil, errors.New("adb: empty target address")
	}

	timeout := opts.DialTimeout
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}
	localMax := opts.LocalMaxData
	if localMax == 0 {
		localMax = defaultMaxData
	}

	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return nil, &ConnectError{
			Addr:    target,
			Err:     err,
			Warning: connectWarning(runtime.GOOS, err),
		}
	}

	c := &Client{
		addr:        target,
		conn:        conn,
		maxData:     localMax,
		nextLocalID: 1,
	}

	if err := c.handshake(ctx, localMax); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) handshake(ctx context.Context, localMax uint32) error {
	if err := c.applyDeadline(ctx); err != nil {
		return err
	}
	defer c.clearDeadline()

	banner := []byte("host::tc002-tool\x00")
	if err := writePacket(c.conn, cmdCNXN, adbVersion, localMax, banner); err != nil {
		return fmt.Errorf("adb CNXN send: %w", err)
	}

	pkt, err := readPacket(c.conn, 1024*1024)
	if err != nil {
		return fmt.Errorf("adb CNXN recv: %w", err)
	}
	switch pkt.Command {
	case cmdCNXN:
		c.maxData = negotiateMaxData(localMax, pkt.Arg1)
		c.banner = strings.TrimRight(string(pkt.Data), "\x00")
		return nil
	case cmdAUTH:
		return ErrAuthRequired
	default:
		return fmt.Errorf("adb unexpected handshake command: 0x%08x", pkt.Command)
	}
}

// Close closes the underlying TCP connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

// Addr returns the normalized host:port target address.
func (c *Client) Addr() string { return c.addr }

// MaxData returns the negotiated min(localMaxData, peerMaxData) payload size.
func (c *Client) MaxData() uint32 { return c.maxData }

// Banner returns the device banner returned in CNXN.
func (c *Client) Banner() string { return c.banner }

func (c *Client) applyDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		return c.conn.SetDeadline(dl)
	}
	return c.conn.SetDeadline(time.Time{})
}

func (c *Client) clearDeadline() {
	if c.conn != nil {
		_ = c.conn.SetDeadline(time.Time{})
	}
}

func (c *Client) allocLocalID() uint32 {
	id := c.nextLocalID
	c.nextLocalID++
	if c.nextLocalID == 0 {
		c.nextLocalID = 1
	}
	return id
}

// openStreamLocked opens an ADB service stream; caller must hold c.mu.
func (c *Client) openStreamLocked(service string) (localID, remoteID uint32, err error) {
	if c.conn == nil {
		return 0, 0, errors.New("adb: client is closed")
	}
	localID = c.allocLocalID()
	payload := append([]byte(service), 0)
	if err := writePacket(c.conn, cmdOPEN, localID, 0, payload); err != nil {
		return 0, 0, fmt.Errorf("adb OPEN %q: %w", service, err)
	}

	for {
		pkt, err := readPacket(c.conn, c.maxData*2+4096)
		if err != nil {
			return 0, 0, fmt.Errorf("adb OPEN %q response: %w", service, err)
		}
		switch pkt.Command {
		case cmdOKAY:
			if pkt.Arg1 == localID {
				return localID, pkt.Arg0, nil
			}
		case cmdCLSE:
			if pkt.Arg1 == localID {
				return 0, 0, ErrServiceRejected
			}
		case cmdWRTE:
			// Ignore stray writes for closed streams, acknowledge if needed.
		}
	}
}

// readStreamToLocked drains WRTE packets until CLSE; caller must hold c.mu.
func (c *Client) readStreamToLocked(localID, remoteID uint32, dst io.Writer) error {
	for {
		pkt, err := readPacket(c.conn, c.maxData*2+4096)
		if err != nil {
			return err
		}
		switch pkt.Command {
		case cmdWRTE:
			if pkt.Arg1 != localID {
				continue
			}
			if len(pkt.Data) > 0 {
				if _, err := dst.Write(pkt.Data); err != nil {
					return err
				}
			}
			if err := writePacket(c.conn, cmdOKAY, localID, remoteID, nil); err != nil {
				return err
			}
		case cmdCLSE:
			if pkt.Arg1 != localID {
				continue
			}
			// Acknowledge close back to peer.
			_ = writePacket(c.conn, cmdCLSE, localID, remoteID, nil)
			return nil
		case cmdOKAY:
			// Flow control ack; continue reading.
		}
	}
}

// Shell executes cmd over the ADB shell: service and extracts its exit code
// reliably using `; __rc=$?; echo; echo RC=$__rc` (preserving $? before echo).
func (c *Client) Shell(ctx context.Context, cmd string) (string, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.applyDeadline(ctx); err != nil {
		return "", -1, err
	}
	defer c.clearDeadline()

	wrapped := fmt.Sprintf("shell:%s; __rc=$?; echo; echo RC=$__rc", strings.TrimRight(cmd, " \t\r\n;"))
	localID, remoteID, err := c.openStreamLocked(wrapped)
	if err != nil {
		return "", -1, err
	}

	var buf bytes.Buffer
	if err := c.readStreamToLocked(localID, remoteID, &buf); err != nil {
		return "", -1, fmt.Errorf("adb shell read: %w", err)
	}

	return parseShellOutput(buf.String())
}

func parseShellOutput(raw string) (string, int, error) {
	clean := strings.ReplaceAll(raw, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "")

	lines := strings.Split(clean, "\n")
	rcIdx := -1
	exitCode := -1
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "RC=") {
			val := strings.TrimPrefix(line, "RC=")
			n, err := strconv.Atoi(val)
			if err == nil {
				rcIdx = i
				exitCode = n
				break
			}
		}
	}
	if rcIdx == -1 {
		return clean, -1, fmt.Errorf("adb shell: missing RC= exit marker in output")
	}

	outLines := lines[:rcIdx]
	// Remove the single blank line inserted by `; echo;` right before `RC=`.
	if len(outLines) > 0 && outLines[len(outLines)-1] == "" {
		outLines = outLines[:len(outLines)-1]
	}
	return strings.Join(outLines, "\n"), exitCode, nil
}

// ExecStream runs cmd over ADB's raw `exec:` service (no PTY CRLF translation)
// and streams all bytes verbatim to dst. If the device rejects `exec:`, it
// returns ErrExecUnsupported without writing any bytes to dst.
func (c *Client) ExecStream(ctx context.Context, cmd string, dst io.Writer) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.applyDeadline(ctx); err != nil {
		return err
	}
	defer c.clearDeadline()

	localID, remoteID, err := c.openStreamLocked("exec:" + cmd)
	if err != nil {
		if errors.Is(err, ErrServiceRejected) {
			c.execProbeDone = true
			c.execSupported = false
			return ErrExecUnsupported
		}
		return err
	}
	c.execProbeDone = true
	c.execSupported = true

	return c.readStreamToLocked(localID, remoteID, dst)
}

// adbStream provides an io.ReadWriter over an open ADB stream, transparently
// splitting writes into <= c.maxData WRTE packets (supporting 4 KiB legacy adbd)
// and reassembling incoming WRTE packets on reads.
type adbStream struct {
	c        *Client
	localID  uint32
	remoteID uint32
	rxBuf    bytes.Buffer
	closed   bool
}

func (s *adbStream) Write(p []byte) (int, error) {
	total := 0
	maxChunk := int(s.c.maxData)
	if maxChunk <= 0 {
		maxChunk = int(minMaxData)
	}
	for len(p) > 0 {
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
		if err := writePacket(s.c.conn, cmdWRTE, s.localID, s.remoteID, p[:n]); err != nil {
			return total, err
		}
		// Wait for OKAY before sending the next WRTE packet.
		for {
			pkt, err := readPacket(s.c.conn, s.c.maxData*2+4096)
			if err != nil {
				return total, err
			}
			switch pkt.Command {
			case cmdOKAY:
				if pkt.Arg1 == s.localID {
					goto chunkAcked
				}
			case cmdWRTE:
				if pkt.Arg1 == s.localID {
					s.rxBuf.Write(pkt.Data)
					if err := writePacket(s.c.conn, cmdOKAY, s.localID, s.remoteID, nil); err != nil {
						return total, err
					}
				}
			case cmdCLSE:
				if pkt.Arg1 == s.localID {
					s.closed = true
					_ = writePacket(s.c.conn, cmdCLSE, s.localID, s.remoteID, nil)
					return total, io.ErrClosedPipe
				}
			}
		}
	chunkAcked:
		total += n
		p = p[n:]
	}
	return total, nil
}

func (s *adbStream) Read(p []byte) (int, error) {
	for s.rxBuf.Len() == 0 {
		if s.closed {
			return 0, io.EOF
		}
		pkt, err := readPacket(s.c.conn, s.c.maxData*2+4096)
		if err != nil {
			return 0, err
		}
		switch pkt.Command {
		case cmdWRTE:
			if pkt.Arg1 != s.localID {
				continue
			}
			s.rxBuf.Write(pkt.Data)
			if err := writePacket(s.c.conn, cmdOKAY, s.localID, s.remoteID, nil); err != nil {
				return 0, err
			}
		case cmdCLSE:
			if pkt.Arg1 != s.localID {
				continue
			}
			s.closed = true
			_ = writePacket(s.c.conn, cmdCLSE, s.localID, s.remoteID, nil)
			if s.rxBuf.Len() == 0 {
				return 0, io.EOF
			}
		case cmdOKAY:
		}
	}
	return s.rxBuf.Read(p)
}

func (s *adbStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	_ = writePacket(s.c.conn, cmdCLSE, s.localID, s.remoteID, nil)
	return nil
}

func writeSyncReq(w io.Writer, tag string, arg uint32, data []byte) error {
	var hdr [8]byte
	copy(hdr[0:4], tag)
	binary.LittleEndian.PutUint32(hdr[4:8], arg)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return nil
}

func readSyncHdr(r io.Reader) (string, uint32, error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return "", 0, err
	}
	return string(hdr[0:4]), binary.LittleEndian.Uint32(hdr[4:8]), nil
}

// Push transfers data from src to remotePath on the device using ADB `sync:SEND`.
func (c *Client) Push(ctx context.Context, src io.Reader, remotePath string, mode os.FileMode) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.applyDeadline(ctx); err != nil {
		return 0, err
	}
	defer c.clearDeadline()

	localID, remoteID, err := c.openStreamLocked("sync:")
	if err != nil {
		return 0, fmt.Errorf("adb sync open for push: %w", err)
	}
	stream := &adbStream{c: c, localID: localID, remoteID: remoteID}
	defer stream.Close()

	// Regular file mode bits (S_IFREG = 0100000) | permissions.
	perm := uint32(mode.Perm())
	if perm == 0 {
		perm = 0o644
	}
	spec := fmt.Sprintf("%s,%d", remotePath, 0o100000|perm)
	if err := writeSyncReq(stream, syncSEND, uint32(len(spec)), []byte(spec)); err != nil {
		return 0, fmt.Errorf("adb sync SEND header: %w", err)
	}

	buf := make([]byte, syncMaxDataSize)
	var total int64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if err := writeSyncReq(stream, syncDATA, uint32(n), buf[:n]); err != nil {
				return total, fmt.Errorf("adb sync SEND data: %w", err)
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return total, fmt.Errorf("adb sync SEND read src: %w", readErr)
		}
	}

	if err := writeSyncReq(stream, syncDONE, uint32(time.Now().Unix()), nil); err != nil {
		return total, fmt.Errorf("adb sync SEND DONE: %w", err)
	}

	tag, length, err := readSyncHdr(stream)
	if err != nil {
		return total, fmt.Errorf("adb sync SEND status: %w", err)
	}
	switch tag {
	case syncOKAY:
		_ = writeSyncReq(stream, syncQUIT, 0, nil)
		return total, nil
	case syncFAIL:
		msg := make([]byte, length)
		_, _ = io.ReadFull(stream, msg)
		return total, fmt.Errorf("adb sync SEND failed: %s", string(msg))
	default:
		return total, fmt.Errorf("adb sync SEND unexpected response: %q", tag)
	}
}

// Pull transfers remotePath from the device into dst using ADB `sync:RECV`.
func (c *Client) Pull(ctx context.Context, remotePath string, dst io.Writer) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.applyDeadline(ctx); err != nil {
		return 0, err
	}
	defer c.clearDeadline()

	localID, remoteID, err := c.openStreamLocked("sync:")
	if err != nil {
		return 0, fmt.Errorf("adb sync open for pull: %w", err)
	}
	stream := &adbStream{c: c, localID: localID, remoteID: remoteID}
	defer stream.Close()

	if err := writeSyncReq(stream, syncRECV, uint32(len(remotePath)), []byte(remotePath)); err != nil {
		return 0, fmt.Errorf("adb sync RECV header: %w", err)
	}

	var total int64
	for {
		tag, length, err := readSyncHdr(stream)
		if err != nil {
			return total, fmt.Errorf("adb sync RECV response: %w", err)
		}
		switch tag {
		case syncDATA:
			if length > 0 {
				n, err := io.CopyN(dst, stream, int64(length))
				total += n
				if err != nil {
					return total, fmt.Errorf("adb sync RECV data: %w", err)
				}
			}
		case syncDONE:
			_ = writeSyncReq(stream, syncQUIT, 0, nil)
			return total, nil
		case syncFAIL:
			msg := make([]byte, length)
			_, _ = io.ReadFull(stream, msg)
			return total, fmt.Errorf("adb sync RECV failed: %s", string(msg))
		default:
			return total, fmt.Errorf("adb sync RECV unexpected tag: %q", tag)
		}
	}
}

type progressWriter struct {
	w        io.Writer
	total    int64
	written  int64
	progress func(done, total int64)
}

func (pw *progressWriter) Write(p []byte) (int, error) {
	n, err := pw.w.Write(p)
	pw.written += int64(n)
	if pw.progress != nil && n > 0 {
		pw.progress(pw.written, pw.total)
	}
	return n, err
}

// ExecOrChunkedPull reads a device file/partition verbatim into dst.
// It probes `exec:cat <devicePath>` first. If the device's adbd rejects `exec:`,
// it automatically falls back to bounded 512 KiB `dd` chunks staged through
// `/tmp/.tc002-chunk.bin` and transferred with `sync:RECV`, avoiding /tmp tmpfs
// OOM and PTY CRLF mangling.
//
// Returns usedFallback=true when the legacy 512 KiB dd + sync:RECV path ran.
func (c *Client) ExecOrChunkedPull(
	ctx context.Context,
	devicePath string,
	totalSize int64,
	dst io.Writer,
	progress func(done, total int64),
) (usedFallback bool, err error) {
	c.mu.Lock()
	skipExec := c.execProbeDone && !c.execSupported
	c.mu.Unlock()

	if !skipExec {
		pw := &progressWriter{w: dst, total: totalSize, progress: progress}
		err := c.ExecStream(ctx, "cat "+devicePath, pw)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, ErrExecUnsupported) {
			return false, err
		}
		// exec: was rejected at OPEN (zero bytes written to dst); fall back below.
	}

	const tmpChunk = "/tmp/.tc002-chunk.bin"
	defer func() {
		_, _, _ = c.Shell(ctx, "rm -f "+tmpChunk)
	}()

	var written int64
	for skip := int64(0); ; skip++ {
		if totalSize > 0 && written >= totalSize {
			break
		}
		c.mu.Lock()
		noDD := c.ddMissing
		c.mu.Unlock()

		var (
			out string
			rc  int
			err error
		)
		if !noDD {
			ddCmd := fmt.Sprintf("dd if=%s of=%s bs=%d skip=%d count=1 2>/dev/null",
				devicePath, tmpChunk, ChunkSize, skip)
			out, rc, err = c.Shell(ctx, ddCmd)
			if err != nil {
				return true, fmt.Errorf("chunked dd skip=%d: %w", skip, err)
			}
			if rc == 127 {
				c.mu.Lock()
				c.ddMissing = true
				c.mu.Unlock()
				noDD = true
			} else if rc != 0 {
				return true, fmt.Errorf("chunked dd skip=%d failed (rc=%d): %s", skip, rc, out)
			}
		}
		if noDD {
			rcmd := fmt.Sprintf("/tmp/tc002-dualboot read-chunk --src %s --offset %d --len %d --out %s",
				devicePath, skip*ChunkSize, ChunkSize, tmpChunk)
			out, rc, err = c.Shell(ctx, rcmd)
			if err != nil {
				return true, fmt.Errorf("chunked read-chunk offset=%d: %w", skip*ChunkSize, err)
			}
			if rc != 0 {
				return true, fmt.Errorf("chunked read-chunk offset=%d failed (rc=%d): %s", skip*ChunkSize, rc, out)
			}
		}

		n, err := c.Pull(ctx, tmpChunk, dst)
		if err != nil {
			return true, fmt.Errorf("chunked pull skip=%d: %w", skip, err)
		}
		written += n
		if progress != nil && n > 0 {
			progress(written, totalSize)
		}
		if n == 0 || n < ChunkSize {
			break
		}
	}

	return true, nil
}
