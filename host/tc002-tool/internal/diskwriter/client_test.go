package diskwriter

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/awtrix-weather/tc002-tool/internal/usbimage"
)

func addr(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }

// inProcessLaunch replaces the OS elevation with a goroutine that runs the
// helper against p, so the GUI side is exercised over the real loopback
// protocol.
func inProcessLaunch(t *testing.T, p platform) (gotArgs func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	old := launch
	t.Cleanup(func() { launch = old })
	done := make(chan struct{})
	launch = func(_ string, args []string) (*helperProcess, error) {
		mu.Lock()
		seen = args
		mu.Unlock()
		exited := make(chan error, 1)
		go func() {
			defer close(done)
			if code := helperMain(args, p); code != 0 {
				exited <- errors.New("helper failed")
				return
			}
			exited <- nil
		}()
		return &helperProcess{exited: exited}, nil
	}
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("helper goroutine did not finish")
		}
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return seen }
}

func TestWriteThroughHelperProtocol(t *testing.T) {
	t.Setenv(GateEnv, GateSpikeValue)
	j, raw := customImage(t, 3<<20, usbimage.BootLabel)
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	args := inProcessLaunch(t, p)
	var events []Event
	res, err := Write(context.Background(), WriteRequest{Disk: stick, Confirm: ConfirmWord, ImagePath: j.image, ImageSHA256: j.imageSHA}, func(e Event) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.SHA256 != usbimage.Digest(raw) || res.Written != int64(len(raw)) {
		t.Fatalf("unexpected result %+v", res)
	}
	if events[0].Phase != PhaseAuth || events[len(events)-1].Phase != PhaseVerify || events[len(events)-1].Done != int64(len(raw)) {
		t.Fatalf("unexpected events %+v … %+v", events[0], events[len(events)-1])
	}
	if !strings.Contains(strings.Join(args(), " "), "--spike-gate "+GateSpikeValue) {
		t.Fatalf("the run-time gate was not forwarded: %v", args())
	}
}

func TestWriteRefusedWhileGated(t *testing.T) {
	t.Setenv(GateEnv, "")
	old := launch
	defer func() { launch = old }()
	launch = func(string, []string) (*helperProcess, error) {
		t.Fatal("helper launched while the gate is closed")
		return nil, nil
	}
	if _, err := Write(context.Background(), WriteRequest{Disk: stick, Confirm: ConfirmWord}, func(Event) {}); !errors.Is(err, ErrWriterGated) {
		t.Fatalf("gated write: %v", err)
	}
}

func TestHelperGateIsEnforcedInHelper(t *testing.T) {
	// The GUI's gate is open, but the helper is started without the
	// forwarded spike gate: it must refuse on its own.
	t.Setenv(GateEnv, GateSpikeValue)
	j, _ := customImage(t, 1<<20, usbimage.BootLabel)
	p := &fakePlatform{disks: []Disk{stick}, dev: newFakeDevice(t)}
	old := launch
	defer func() { launch = old }()
	launch = func(_ string, args []string) (*helperProcess, error) {
		var kept []string
		for i := 0; i < len(args); i++ {
			if args[i] == "--spike-gate" {
				i++
				continue
			}
			kept = append(kept, args[i])
		}
		t.Setenv(GateEnv, "")
		exited := make(chan error, 1)
		go func() { helperMain(kept, p); exited <- nil }()
		return &helperProcess{exited: exited}, nil
	}
	_, err := Write(context.Background(), WriteRequest{Disk: stick, Confirm: ConfirmWord, ImagePath: j.image, ImageSHA256: j.imageSHA}, func(Event) {})
	if err == nil || !strings.Contains(err.Error(), "awaiting hardware verification") || p.unmounted {
		t.Fatalf("helper without gate: %v", err)
	}
}

func TestCancelThroughHelperProtocol(t *testing.T) {
	t.Setenv(GateEnv, GateSpikeValue)
	j, _ := customImage(t, 8<<20, usbimage.BootLabel)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev := newFakeDevice(t)
	dev.onWrite = func(n int) {
		if n == 1 {
			cancel()
		}
		time.Sleep(20 * time.Millisecond)
	}
	p := &fakePlatform{disks: []Disk{stick}, dev: dev}
	inProcessLaunch(t, p)
	_, err := Write(ctx, WriteRequest{Disk: stick, Confirm: ConfirmWord, ImagePath: j.image, ImageSHA256: j.imageSHA}, func(Event) {})
	var unusable *UnusableError
	if !errors.As(err, &unusable) || !strings.Contains(err.Error(), UnusableNote) {
		t.Fatalf("cancel mid-write: %v", err)
	}
	if n := len(dev.writeOffsets()); n >= 8 {
		t.Fatalf("helper kept writing after cancel (%d writes)", n)
	}
}

func TestHelperExitBeforeConnect(t *testing.T) {
	t.Setenv(GateEnv, GateSpikeValue)
	old := launch
	defer func() { launch = old }()
	launch = func(string, []string) (*helperProcess, error) {
		exited := make(chan error, 1)
		exited <- errors.New("exit status 126: Request dismissed")
		return &helperProcess{exited: exited}, nil
	}
	_, err := Write(context.Background(), WriteRequest{Disk: stick, Confirm: ConfirmWord}, func(Event) {})
	if err == nil || !strings.Contains(err.Error(), "did not start") || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("early exit: %v", err)
	}
}

func TestManualFallbackKeepsWaiting(t *testing.T) {
	l, err := listenHelper()
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	exited <- errors.New("exit status 127")
	proc := &helperProcess{exited: exited, manual: "sudo tc002-gui write-image …", fallback: func(error) bool { return true }}
	var texts []string
	var mu sync.Mutex
	go func() {
		time.Sleep(700 * time.Millisecond)
		c, err := dialGUI(l.port(), l.token)
		if err == nil {
			c.send(message{Result: &Result{Written: 1}})
		}
	}()
	c, err := waitForHelper(context.Background(), l, proc, func(e Event) { mu.Lock(); texts = append(texts, e.Text); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(texts) != 1 || !strings.Contains(texts[0], "sudo tc002-gui") {
		t.Fatalf("manual instructions not shown: %v", texts)
	}
}

func TestListenerAcceptsOnlyTheToken(t *testing.T) {
	l, err := listenHelper()
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		c   *conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := l.accept(time.Now().Add(5 * time.Second))
		ch <- result{c, err}
	}()
	wrong, _ := newToken()
	bad, err := dialGUI(l.port(), wrong)
	if err != nil {
		t.Fatal(err)
	}
	bad.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := bad.read(); err == nil {
		t.Fatal("connection with a wrong token stayed open")
	}
	good, err := dialGUI(l.port(), l.token)
	if err != nil {
		t.Fatal(err)
	}
	defer good.Close()
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.c.Close()
	if err := good.send(message{Phase: PhaseWrite, Done: 1}); err != nil {
		t.Fatal(err)
	}
	if m, err := r.c.read(); err != nil || m.Phase != PhaseWrite {
		t.Fatalf("authenticated connection: %+v %v", m, err)
	}
	// The token is single use: the listener is closed after a match.
	if c, err := net.DialTimeout("tcp4", l.ln.Addr().String(), time.Second); err == nil {
		c.Close()
		t.Fatal("listener still accepts after the token was used")
	}
}

func TestAcceptTimesOut(t *testing.T) {
	l, err := listenHelper()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.accept(time.Now().Add(50 * time.Millisecond)); !errors.Is(err, errHelperTimeout) {
		t.Fatalf("timeout: %v", err)
	}
}
