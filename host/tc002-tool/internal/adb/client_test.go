package adb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeADBServer is an in-process TCP ADB server simulating both modern (exec:)
// and legacy 4 KiB adbd (rejecting exec:, supporting shell: + sync:).
type fakeADBServer struct {
	ln             net.Listener
	peerMaxData    uint32
	allowExec      bool
	ddMissing      bool
	mu             sync.Mutex
	files          map[string][]byte // device paths -> contents (including /dev/mtd/* and /tmp/*)
	ddChunksSeen   int
	readChunksSeen int
	maxTmpSize     int
}

func startFakeADBServer(t *testing.T, peerMaxData uint32, allowExec bool, files map[string][]byte) *fakeADBServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake adb: %v", err)
	}
	s := &fakeADBServer{
		ln:          ln,
		peerMaxData: peerMaxData,
		allowExec:   allowExec,
		files:       make(map[string][]byte),
	}
	for k, v := range files {
		cp := make([]byte, len(v))
		copy(cp, v)
		s.files[k] = cp
	}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeADBServer) Addr() string { return s.ln.Addr().String() }

func (s *fakeADBServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeADBServer) handleConn(conn net.Conn) {
	defer conn.Close()
	nextRemoteID := uint32(100)

	// Handshake
	pkt, err := readPacket(conn, 1024*1024)
	if err != nil || pkt.Command != cmdCNXN {
		return
	}
	negotiated := negotiateMaxData(pkt.Arg1, s.peerMaxData)
	_ = writePacket(conn, cmdCNXN, adbVersion, s.peerMaxData, []byte("device::tc002-fake\x00"))

	for {
		pkt, err := readPacket(conn, 1024*1024)
		if err != nil {
			return
		}
		if pkt.Command != cmdOPEN {
			continue
		}
		localID := pkt.Arg0
		remoteID := nextRemoteID
		nextRemoteID++
		service := strings.TrimRight(string(pkt.Data), "\x00")

		switch {
		case strings.HasPrefix(service, "exec:"):
			if !s.allowExec {
				_ = writePacket(conn, cmdCLSE, 0, localID, nil)
				continue
			}
			_ = writePacket(conn, cmdOKAY, remoteID, localID, nil)
			cmd := strings.TrimPrefix(service, "exec:")
			data := s.runExec(cmd)
			s.writeStream(conn, remoteID, localID, data, negotiated)
			_ = writePacket(conn, cmdCLSE, remoteID, localID, nil)
			_, _ = readPacket(conn, 1024*1024) // client CLSE ack

		case strings.HasPrefix(service, "shell:"):
			_ = writePacket(conn, cmdOKAY, remoteID, localID, nil)
			cmd := strings.TrimPrefix(service, "shell:")
			out := s.runShell(cmd)
			// Simulate PTY CRLF translation on shell: output.
			ptyOut := strings.ReplaceAll(out, "\n", "\r\n")
			s.writeStream(conn, remoteID, localID, []byte(ptyOut), negotiated)
			_ = writePacket(conn, cmdCLSE, remoteID, localID, nil)
			_, _ = readPacket(conn, 1024*1024) // client CLSE ack

		case service == "sync:":
			_ = writePacket(conn, cmdOKAY, remoteID, localID, nil)
			s.handleSync(conn, remoteID, localID, negotiated)

		default:
			_ = writePacket(conn, cmdCLSE, 0, localID, nil)
		}
	}
}

func (s *fakeADBServer) writeStream(conn net.Conn, remoteID, localID uint32, data []byte, maxData uint32) {
	chunk := int(maxData)
	if chunk <= 0 {
		chunk = 4096
	}
	for len(data) > 0 {
		n := len(data)
		if n > chunk {
			n = chunk
		}
		_ = writePacket(conn, cmdWRTE, remoteID, localID, data[:n])
		pkt, err := readPacket(conn, 1024*1024)
		if err != nil || pkt.Command != cmdOKAY {
			return
		}
		data = data[n:]
	}
}

func (s *fakeADBServer) runExec(cmd string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(cmd, "cat ") {
		path := strings.TrimSpace(strings.TrimPrefix(cmd, "cat "))
		return s.files[path]
	}
	return nil
}

func (s *fakeADBServer) runShell(cmd string) string {
	// Strip the `; __rc=$?; echo; echo RC=$__rc` wrapper to dispatch the inner command.
	// Fail explicitly if the buggy `; echo; echo RC=$?` form is ever sent.
	if strings.Contains(cmd, "; echo; echo RC=$?") {
		return "clobbered RC by intermediate echo\nRC=0\n"
	}
	inner := cmd
	hasRC := false
	if idx := strings.Index(cmd, "; __rc=$?; echo; echo RC=$__rc"); idx >= 0 {
		inner = strings.TrimSpace(cmd[:idx])
		hasRC = true
	}

	rc := 0
	var out string

	switch {
	case strings.HasPrefix(inner, "dd "):
		s.mu.Lock()
		ddMissing := s.ddMissing
		s.mu.Unlock()
		if ddMissing {
			out = "/bin/sh: dd: not found"
			rc = 127
		} else {
			rc = s.handleDD(inner)
		}
	case strings.HasPrefix(inner, "/tmp/tc002-dualboot read-chunk "):
		rc = s.handleReadChunk(inner)
	case strings.HasPrefix(inner, "rm -f "):
		path := strings.TrimSpace(strings.TrimPrefix(inner, "rm -f "))
		s.mu.Lock()
		delete(s.files, path)
		s.mu.Unlock()
	case inner == "echo hello":
		out = "hello"
	case inner == "false":
		rc = 1
	case inner == "exit 2":
		rc = 2
	default:
		out = "unknown:" + inner
		rc = 127
	}

	if hasRC {
		return fmt.Sprintf("%s\n\nRC=%d\n", out, rc)
	}
	return out
}

func (s *fakeADBServer) handleDD(cmd string) int {
	var inPath, outPath string
	var bs, skip, count int64
	for _, tok := range strings.Fields(cmd) {
		switch {
		case strings.HasPrefix(tok, "if="):
			inPath = strings.TrimPrefix(tok, "if=")
		case strings.HasPrefix(tok, "of="):
			outPath = strings.TrimPrefix(tok, "of=")
		case strings.HasPrefix(tok, "bs="):
			bs, _ = strconv.ParseInt(strings.TrimPrefix(tok, "bs="), 10, 64)
		case strings.HasPrefix(tok, "skip="):
			skip, _ = strconv.ParseInt(strings.TrimPrefix(tok, "skip="), 10, 64)
		case strings.HasPrefix(tok, "count="):
			count, _ = strconv.ParseInt(strings.TrimPrefix(tok, "count="), 10, 64)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src, ok := s.files[inPath]
	if !ok {
		return 1
	}
	start := skip * bs
	if start >= int64(len(src)) {
		s.files[outPath] = []byte{}
		return 0
	}
	end := start + count*bs
	if end > int64(len(src)) {
		end = int64(len(src))
	}
	chunk := make([]byte, end-start)
	copy(chunk, src[start:end])
	s.files[outPath] = chunk
	s.ddChunksSeen++
	if len(chunk) > s.maxTmpSize {
		s.maxTmpSize = len(chunk)
	}
	return 0
}

func (s *fakeADBServer) handleReadChunk(cmd string) int {
	var inPath, outPath string
	var offset, length int64
	fields := strings.Fields(cmd)
	for i := 0; i < len(fields); i++ {
		switch fields[i] {
		case "--src":
			if i+1 < len(fields) {
				inPath = fields[i+1]
				i++
			}
		case "--out":
			if i+1 < len(fields) {
				outPath = fields[i+1]
				i++
			}
		case "--offset":
			if i+1 < len(fields) {
				offset, _ = strconv.ParseInt(fields[i+1], 10, 64)
				i++
			}
		case "--len":
			if i+1 < len(fields) {
				length, _ = strconv.ParseInt(fields[i+1], 10, 64)
				i++
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src, ok := s.files[inPath]
	if !ok {
		return 1
	}
	if offset >= int64(len(src)) {
		s.files[outPath] = []byte{}
		return 0
	}
	end := offset + length
	if end > int64(len(src)) {
		end = int64(len(src))
	}
	chunk := make([]byte, end-offset)
	copy(chunk, src[offset:end])
	s.files[outPath] = chunk
	s.readChunksSeen++
	if len(chunk) > s.maxTmpSize {
		s.maxTmpSize = len(chunk)
	}
	return 0
}

type serverStream struct {
	conn     net.Conn
	remoteID uint32
	localID  uint32
	maxData  uint32
	rxBuf    bytes.Buffer
	closed   bool
}

func (ss *serverStream) Read(p []byte) (int, error) {
	for ss.rxBuf.Len() == 0 {
		if ss.closed {
			return 0, io.EOF
		}
		pkt, err := readPacket(ss.conn, 1024*1024)
		if err != nil {
			return 0, err
		}
		switch pkt.Command {
		case cmdWRTE:
			ss.rxBuf.Write(pkt.Data)
			_ = writePacket(ss.conn, cmdOKAY, ss.remoteID, ss.localID, nil)
		case cmdCLSE:
			ss.closed = true
			return 0, io.EOF
		}
	}
	return ss.rxBuf.Read(p)
}

func (ss *serverStream) Write(p []byte) (int, error) {
	total := 0
	chunk := int(ss.maxData)
	if chunk <= 0 {
		chunk = 4096
	}
	for len(p) > 0 {
		n := len(p)
		if n > chunk {
			n = chunk
		}
		if err := writePacket(ss.conn, cmdWRTE, ss.remoteID, ss.localID, p[:n]); err != nil {
			return total, err
		}
		for {
			pkt, err := readPacket(ss.conn, 1024*1024)
			if err != nil {
				return total, err
			}
			if pkt.Command == cmdOKAY {
				break
			}
			if pkt.Command == cmdWRTE {
				ss.rxBuf.Write(pkt.Data)
				_ = writePacket(ss.conn, cmdOKAY, ss.remoteID, ss.localID, nil)
			}
			if pkt.Command == cmdCLSE {
				ss.closed = true
				return total, io.EOF
			}
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (s *fakeADBServer) handleSync(conn net.Conn, remoteID, localID, maxData uint32) {
	ss := &serverStream{conn: conn, remoteID: remoteID, localID: localID, maxData: maxData}
	for {
		tag, length, err := readSyncHdr(ss)
		if err != nil {
			return
		}
		switch tag {
		case syncRECV:
			pathBuf := make([]byte, length)
			if _, err := io.ReadFull(ss, pathBuf); err != nil {
				return
			}
			path := string(pathBuf)
			s.mu.Lock()
			data, ok := s.files[path]
			s.mu.Unlock()
			if !ok {
				msg := "no such file"
				_ = writeSyncReq(ss, syncFAIL, uint32(len(msg)), []byte(msg))
				continue
			}
			for off := 0; off < len(data); off += syncMaxDataSize {
				end := off + syncMaxDataSize
				if end > len(data) {
					end = len(data)
				}
				_ = writeSyncReq(ss, syncDATA, uint32(end-off), data[off:end])
			}
			_ = writeSyncReq(ss, syncDONE, 0, nil)

		case syncSEND:
			specBuf := make([]byte, length)
			if _, err := io.ReadFull(ss, specBuf); err != nil {
				return
			}
			path := strings.SplitN(string(specBuf), ",", 2)[0]
			var fileBuf bytes.Buffer
			for {
				subTag, subLen, err := readSyncHdr(ss)
				if err != nil {
					return
				}
				if subTag == syncDATA {
					if _, err := io.CopyN(&fileBuf, ss, int64(subLen)); err != nil {
						return
					}
				} else if subTag == syncDONE {
					s.mu.Lock()
					s.files[path] = fileBuf.Bytes()
					s.mu.Unlock()
					_ = writeSyncReq(ss, syncOKAY, 0, nil)
					break
				}
			}

		case syncQUIT:
			_ = writePacket(conn, cmdCLSE, remoteID, localID, nil)
			return
		}
	}
}

func makeBinaryFixture(size int) []byte {
	// Include 0x00, 0x0A (\n), 0x0D (\r), 0x0D 0x0A (\r\n), 0xFF across boundaries.
	out := make([]byte, size)
	pattern := []byte{0x00, 0x0A, 0x0D, 0x0A, 0x0D, 0x0D, 0x0A, 0xFF, 0x55, 0xAA, 0x1B}
	for i := range out {
		out[i] = pattern[i%len(pattern)] ^ byte(i>>8)
	}
	return out
}

func TestExecRawBinaryFidelity(t *testing.T) {
	// 128 KiB fixture containing raw 0x0A / 0x0D bytes.
	want := makeBinaryFixture(128 * 1024)
	srv := startFakeADBServer(t, 64*1024, true, map[string][]byte{
		"/dev/mtd/mtd0": want,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := Connect(ctx, srv.Addr())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()

	if got := client.MaxData(); got != 64*1024 {
		t.Fatalf("negotiated maxData = %d, want 65536", got)
	}

	var got bytes.Buffer
	usedFallback, err := client.ExecOrChunkedPull(ctx, "/dev/mtd/mtd0", int64(len(want)), &got, nil)
	if err != nil {
		t.Fatalf("ExecOrChunkedPull: %v", err)
	}
	if usedFallback {
		t.Fatalf("expected direct exec: streaming, got fallback")
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("binary mismatch: got %d bytes, want %d bytes (0x0A/0x0D mangled?)", got.Len(), len(want))
	}
}

func TestLegacyADBDExecRejectionFallsBackTo512KiBDDChunks(t *testing.T) {
	// 1.2 MiB fixture (> 2 chunks of 512 KiB) over legacy 4 KiB adbd that rejects exec:.
	want := makeBinaryFixture(1200 * 1024)
	srv := startFakeADBServer(t, 4096, false, map[string][]byte{
		"/dev/mtd/mtd3": want,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := Connect(ctx, srv.Addr())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()

	if got := client.MaxData(); got != 4096 {
		t.Fatalf("negotiated legacy maxData = %d, want 4096", got)
	}

	var got bytes.Buffer
	var progressCalls int
	usedFallback, err := client.ExecOrChunkedPull(ctx, "/dev/mtd/mtd3", int64(len(want)), &got, func(done, total int64) {
		progressCalls++
	})
	if err != nil {
		t.Fatalf("ExecOrChunkedPull fallback: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected legacy 512 KiB dd + sync:RECV fallback")
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("fallback binary mismatch: got %d bytes, want %d bytes", got.Len(), len(want))
	}
	if srv.ddChunksSeen != 3 {
		t.Fatalf("expected 3 dd chunks (512K + 512K + 176K), got %d", srv.ddChunksSeen)
	}
	if srv.maxTmpSize > int(ChunkSize) {
		t.Fatalf("tmp chunk exceeded 512 KiB bound: %d", srv.maxTmpSize)
	}
	if progressCalls == 0 {
		t.Fatalf("expected progress callback invocations")
	}
	// Verify temporary chunk was cleaned up.
	srv.mu.Lock()
	_, leftover := srv.files["/tmp/.tc002-chunk.bin"]
	srv.mu.Unlock()
	if leftover {
		t.Fatalf("expected /tmp/.tc002-chunk.bin to be removed after pull")
	}
}

func TestLegacyADBDWithoutDDFallsBackToDualbootReadChunk(t *testing.T) {
	want := makeBinaryFixture(1200 * 1024)
	srv := startFakeADBServer(t, 4096, false, map[string][]byte{
		"/dev/mtd/mtd3": want,
	})
	srv.mu.Lock()
	srv.ddMissing = true
	srv.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := Connect(ctx, srv.Addr())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()

	var got bytes.Buffer
	usedFallback, err := client.ExecOrChunkedPull(ctx, "/dev/mtd/mtd3", int64(len(want)), &got, nil)
	if err != nil {
		t.Fatalf("ExecOrChunkedPull read-chunk fallback: %v", err)
	}
	if !usedFallback {
		t.Fatalf("expected fallback=true")
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("read-chunk fallback binary mismatch: got %d bytes, want %d bytes", got.Len(), len(want))
	}
	if srv.readChunksSeen != 3 {
		t.Fatalf("expected 3 read-chunk calls, got %d", srv.readChunksSeen)
	}
	if srv.maxTmpSize > int(ChunkSize) {
		t.Fatalf("tmp chunk exceeded 512 KiB bound: %d", srv.maxTmpSize)
	}
}

func TestShellExitCodeAndSyncPushPull(t *testing.T) {
	srv := startFakeADBServer(t, 4096, false, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := Connect(ctx, srv.Addr())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()

	out, rc, err := client.Shell(ctx, "echo hello")
	if err != nil || rc != 0 || out != "hello" {
		t.Fatalf("Shell echo: out=%q rc=%d err=%v", out, rc, err)
	}

	_, rc, err = client.Shell(ctx, "false")
	if err != nil || rc != 1 {
		t.Fatalf("Shell false: rc=%d err=%v", rc, err)
	}

	_, rc, err = client.Shell(ctx, "exit 2")
	if err != nil || rc != 2 {
		t.Fatalf("Shell exit 2: rc=%d err=%v", rc, err)
	}

	// Push 100 KiB across 4 KiB WRTE packets and Pull it back.
	payload := makeBinaryFixture(100 * 1024)
	n, err := client.Push(ctx, bytes.NewReader(payload), "/tmp/test.bin", 0o755)
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("Push: n=%d err=%v", n, err)
	}

	var pulled bytes.Buffer
	m, err := client.Pull(ctx, "/tmp/test.bin", &pulled)
	if err != nil || m != int64(len(payload)) {
		t.Fatalf("Pull: m=%d err=%v", m, err)
	}
	if !bytes.Equal(pulled.Bytes(), payload) {
		t.Fatalf("Push/Pull binary mismatch")
	}
}

func TestConnectFailureEmitsAWTRIX5555Warning(t *testing.T) {
	// Bind and immediately close a local port so dialing gets connection refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err = Connect(ctx, addr)
	if err == nil {
		t.Fatalf("expected connection error")
	}
	var ce *ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("expected *ConnectError, got %T: %v", err, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "AWTRIX NG") || !strings.Contains(msg, "USB") || !strings.Contains(msg, "Dropbear SSH") {
		t.Fatalf("ConnectError missing AWTRIX NG / USB / Dropbear SSH guidance: %s", msg)
	}
}

func TestConnectWarningDarwinLocalNetwork(t *testing.T) {
	noRoute := errors.New("dial tcp 192.168.1.146:5555: connect: no route to host")
	permErr := errors.New("dial tcp 192.168.1.146:5555: connect: operation not permitted")
	refused := errors.New("dial tcp 192.168.1.146:5555: connect: connection refused")

	for _, err := range []error{noRoute, permErr} {
		got := connectWarning("darwin", err)
		if !strings.Contains(got, "Local Network") || !strings.Contains(got, AWTRIX5555Warning) {
			t.Fatalf("darwin %v warning missing Local Network or AWTRIX guidance: %s", err, got)
		}
	}
	if got := connectWarning("darwin", refused); got != AWTRIX5555Warning {
		t.Fatalf("darwin refused should only emit AWTRIX5555Warning, got: %s", got)
	}
	for _, goos := range []string{"linux", "windows"} {
		if got := connectWarning(goos, noRoute); got != AWTRIX5555Warning {
			t.Fatalf("%s noRoute should only emit AWTRIX5555Warning, got: %s", goos, got)
		}
	}
}

func TestProtocolNegotiateMaxData(t *testing.T) {
	if got := negotiateMaxData(256*1024, 4096); got != 4096 {
		t.Fatalf("got %d, want 4096", got)
	}
	if got := negotiateMaxData(64*1024, 1024*1024); got != 64*1024 {
		t.Fatalf("got %d, want 65536", got)
	}
	if got := negotiateMaxData(64*1024, 0); got != 4096 {
		t.Fatalf("got %d, want 4096", got)
	}
	// Quick sanity check on binary.LittleEndian framing.
	var buf bytes.Buffer
	if err := writePacket(&buf, cmdCNXN, adbVersion, 4096, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(buf.Bytes()[0:4]); got != cmdCNXN {
		t.Fatalf("cmd = 0x%x", got)
	}
}
