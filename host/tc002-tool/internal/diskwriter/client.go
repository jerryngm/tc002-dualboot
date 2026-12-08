package diskwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// WriteRequest is a write the user confirmed in the GUI.
type WriteRequest struct {
	Disk        Disk   // as listed and confirmed
	Confirm     string // typed confirmation
	ImagePath   string // approved custom image; empty for the embedded image
	ImageSHA256 string // digest the user approved for ImagePath
	Protect     []string
}

// Event is helper progress relayed to the GUI.
type Event struct {
	Phase string
	Done  int64
	Total int64
	Text  string
}

// helperProcess is a launched helper. exited is nil when the OS gives no
// handle to wait on (Windows ShellExecute); manual is a command the user
// can run in a terminal instead.
type helperProcess struct {
	exited <-chan error
	kill   func()
	manual string
	// fallback reports whether an early exit means "no elevation agent", in
	// which case the GUI offers the manual command and keeps waiting.
	fallback func(error) bool
}

const (
	helperConnectTimeout = 5 * time.Minute
	cancelGrace          = time.Minute
)

// launch starts the helper with the OS elevation mechanism. Tests replace it.
var launch = launchHelper

// Write launches the elevated helper, waits for it to connect with the
// one-time token, and relays its progress until it reports a result.
func Write(ctx context.Context, req WriteRequest, onEvent func(Event)) (*Result, error) {
	gate := WriterGate()
	if !gate.Open {
		return nil, ErrWriterGated
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate this app: %w", err)
	}
	l, err := listenHelper()
	if err != nil {
		return nil, fmt.Errorf("open progress channel: %w", err)
	}
	defer l.Close()
	spike := ""
	if gate.Source == "spike" {
		spike = GateSpikeValue
	}
	onEvent(Event{Phase: PhaseAuth, Text: "Waiting for administrator permission"})
	proc, err := launch(exe, helperArgs(req, l.port(), l.token, spike))
	if err != nil {
		return nil, err
	}
	c, err := waitForHelper(ctx, l, proc, onEvent)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return relay(ctx, c, onEvent)
}

func waitForHelper(ctx context.Context, l *helperListener, proc *helperProcess, onEvent func(Event)) (*conn, error) {
	type accepted struct {
		c   *conn
		err error
	}
	ch := make(chan accepted, 1)
	go func() {
		c, err := l.accept(time.Now().Add(helperConnectTimeout))
		ch <- accepted{c, err}
	}()
	stop := func(err error) (*conn, error) {
		if proc.kill != nil {
			proc.kill()
		}
		l.Close()
		if a := <-ch; a.c != nil {
			a.c.Close()
		}
		return nil, err
	}
	if proc.exited == nil && proc.manual != "" {
		onEvent(Event{Phase: PhaseAuth, Text: "Run this command in a terminal to continue: " + proc.manual})
	}
	exited := proc.exited
	for {
		select {
		case a := <-ch:
			return a.c, a.err
		case <-ctx.Done():
			return stop(ErrCancelled)
		case err := <-exited:
			exited = nil
			// The helper may have connected just before it exited.
			select {
			case a := <-ch:
				if a.c != nil {
					return a.c, nil
				}
			case <-time.After(500 * time.Millisecond):
			}
			if proc.fallback != nil && proc.fallback(err) && proc.manual != "" {
				onEvent(Event{Phase: PhaseAuth, Text: "No password prompt is available. Run this command in a terminal to continue: " + proc.manual})
				continue
			}
			if err == nil {
				err = errors.New("it exited before connecting")
			}
			return stop(fmt.Errorf("the writer helper did not start: %w; nothing was written", err))
		}
	}
}

func relay(ctx context.Context, c *conn, onEvent func(Event)) (*Result, error) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			c.send(message{Cancel: true})
			c.c.SetReadDeadline(time.Now().Add(cancelGrace))
		case <-done:
		}
	}()
	for {
		m, err := c.read()
		if err != nil {
			return nil, &UnusableError{fmt.Errorf("the writer helper stopped without a result (%v)", err)}
		}
		switch {
		case m.Result != nil:
			return m.Result, nil
		case m.Error != "":
			if m.Unusable {
				return nil, &UnusableError{errors.New(m.Error)}
			}
			return nil, errors.New(m.Error)
		case m.Phase != "":
			onEvent(Event{Phase: m.Phase, Done: m.Done, Total: m.Total})
		}
	}
}
