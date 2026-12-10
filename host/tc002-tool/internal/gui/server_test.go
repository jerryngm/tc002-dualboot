package gui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/installer"
)

func TestLoopbackAuthentication(t *testing.T) {
	s, err := NewServer(0, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.listener.Close()
	url := s.URL()
	do := func(method, url, host, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, nil)
		if host != "" {
			r.Host = host
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	for _, host := range []string{"attacker.invalid", "localhost", "127.0.0.1:1"} {
		if w := do("GET", url, host, "", nil); w.Code != 403 {
			t.Fatalf("host %s accepted", host)
		}
	}
	w := do("GET", url, "", "", nil)
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("missing session cookie protections")
	}
	if w = do("GET", url, "", "", nil); w.Code != 403 {
		t.Fatal("launch link was reusable")
	}
	if w = do("GET", s.origin+"/api/about", "", "", nil); w.Code != 403 {
		t.Fatal("missing cookie accepted")
	}
	for _, origin := range []string{"", "null", "https://attacker.invalid"} {
		if w = do("POST", s.origin+"/api/heartbeat", "", origin, cookies[0]); w.Code != 403 {
			t.Fatalf("origin %q accepted", origin)
		}
	}
	if w = do("POST", s.origin+"/api/heartbeat", "", s.origin, cookies[0]); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = do("GET", s.origin+"/api/about", "", "", cookies[0]); w.Code != 200 || !strings.Contains(w.Body.String(), `"version":"test"`) {
		t.Fatal(w.Body)
	}
	if w.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP")
	}
	now := s.seen
	if s.idle(now.Add(59*time.Second), time.Minute) || !s.idle(now.Add(time.Minute), time.Minute) {
		t.Fatal("idle deadline")
	}
}
func TestSessionOneOperationAndAbandon(t *testing.T) {
	const action = "test-session-abandon"
	Register(action, func(ctx context.Context, s *Session, _ json.RawMessage) (any, error) {
		return s.Confirm(installer.ConfirmRequest{Title: "Confirm"})
	})
	defer delete(handlers, action)
	s := newSession()
	if err := s.start(action, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		s.mu.Lock()
		p, changed := s.pending, s.changed
		s.mu.Unlock()
		if p != nil {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("missing prompt")
		}
	}
	if err := s.start(action, nil); err == nil {
		t.Fatal("concurrent operation accepted")
	}
	select {
	case <-s.stop(true):
	case <-deadline:
		t.Fatal("abandoned operation is still waiting")
	}
	if s.pending != nil || s.events[len(s.events)-1].Type != "error" {
		t.Fatal("abandonment did not cancel prompt")
	}
	if s.start(action, nil) == nil {
		t.Fatal("closed session accepted new action")
	}
}
func TestSessionPromptAnswers(t *testing.T) {
	s := newSession()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	defer s.cancel()
	for _, value := range []string{"yes", "YES", ""} {
		result := make(chan bool, 1)
		go func() { accepted, err := s.Confirm(installer.ConfirmRequest{}); result <- accepted && err == nil }()
		deadline := time.After(3 * time.Second)
		var p *prompt
		for p == nil {
			s.mu.Lock()
			p = s.pending
			changed := s.changed
			s.mu.Unlock()
			if p == nil {
				select {
				case <-changed:
				case <-deadline:
					t.Fatal("missing confirm")
				}
			}
		}
		if s.answer("outdated", value, false) || s.answer(p.ID, value, true) || !s.answer(p.ID, value, false) || s.answer(p.ID, value, false) {
			t.Fatal("incorrect question ID or replay handling")
		}
		if got := <-result; got != (value == "YES") {
			t.Fatalf("unexpected consent for %q", value)
		}
	}
}

func TestIdleShutdownClosesListener(t *testing.T) {
	s, err := NewServer(0, "test")
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time, 1)
	ticks <- s.seen.Add(idleTimeout)
	done := make(chan error, 1)
	go func() { done <- s.run(context.Background(), ticks) }()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("idle server did not stop")
	}
	s.session.mu.Lock()
	closed := s.session.closed
	s.session.mu.Unlock()
	if !closed {
		t.Fatal("session remained open")
	}
}
func TestReconnectReplaysOnlyPendingQuestion(t *testing.T) {
	s, err := NewServer(0, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.listener.Close()
	sess := s.session
	old := &prompt{ID: "1", Kind: "text"}
	pending := &prompt{ID: "4", Kind: "text"}
	sess.pending = pending
	sess.emitLocked("start", "setup")
	sess.emitLocked("question", old)
	sess.emitLocked("answered", "1")
	sess.emitLocked("question", pending)
	for _, tc := range []struct {
		last      string
		wantStart bool
	}{{"", true}, {"3", false}} {
		r := httptest.NewRequest("GET", s.origin+"/api/events", nil)
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		r = r.WithContext(ctx)
		r.Header.Set("Last-Event-ID", tc.last)
		r.AddCookie(&http.Cookie{Name: s.cookieName, Value: s.cookie})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		body := w.Body.String()
		if !strings.HasSuffix(body, "event: ready\ndata: {}\n\n") {
			t.Fatal("stream must finish replay before the browser starts a new operation")
		}
		if w.Code != 200 || strings.Contains(body, `"id":"1"`) || !strings.Contains(body, `"id":"4"`) || strings.Contains(body, `"type":"start"`) != tc.wantStart {
			t.Fatalf("incorrect replay for %q: %s", tc.last, body)
		}
	}
}

// authedServer returns a server and a request helper that passes the
// cookie, Host and Origin checks.
func authedServer(t *testing.T) (*Server, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	s, err := NewServer(0, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.listener.Close() })
	return s, func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, s.origin+path, strings.NewReader(body))
		r.Header.Set("Origin", s.origin)
		r.AddCookie(&http.Cookie{Name: s.cookieName, Value: s.cookie})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
}

func TestCancelRefusedDuringCriticalStep(t *testing.T) {
	const action = "test-critical-cancel"
	entered, release := make(chan struct{}), make(chan struct{})
	Register(action, func(ctx context.Context, s *Session, args json.RawMessage) (any, error) {
		var word string
		json.Unmarshal(args, &word)
		err := s.Critical(word, func() error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		return nil, err
	})
	defer delete(handlers, action)

	for _, tc := range []struct {
		stopWord string
		body     string
		stops    bool
	}{
		{"", `{}`, false},
		{"", `{"confirm":"STOP"}`, false},
		{"STOP", `{}`, false},
		{"STOP", `{"confirm":"stop"}`, false},
		{"STOP", `{"confirm":"STOP"}`, true},
	} {
		entered, release = make(chan struct{}), make(chan struct{})
		s, do := authedServer(t)
		word, _ := json.Marshal(tc.stopWord)
		if err := s.session.start(action, word); err != nil {
			t.Fatal(err)
		}
		<-entered
		w := do("POST", "/api/cancel", tc.body)
		if tc.stops != (w.Code == 200) {
			t.Fatalf("stop word %q, body %s: status %d %s", tc.stopWord, tc.body, w.Code, w.Body)
		}
		s.session.mu.Lock()
		done := s.session.done
		s.session.mu.Unlock()
		close(release)
		<-done
		if last := s.session.events[len(s.session.events)-1]; (last.Type == "error") != tc.stops {
			t.Fatalf("stop word %q, body %s: operation ended with %+v", tc.stopWord, tc.body, last)
		}
		if active, _, _ := s.session.criticalState(); active {
			t.Fatal("critical state outlived the operation")
		}
		if w := do("POST", "/api/cancel", `{}`); w.Code != 200 {
			t.Fatalf("cancel without a running step refused: %d", w.Code)
		}
	}
}

func TestIdleShutdownWaitsForCriticalStep(t *testing.T) {
	s, _ := authedServer(t)
	start := s.seen
	s.session.setCritical(true, "")
	if s.idle(start.Add(10*time.Minute), time.Minute) {
		t.Fatal("idle shutdown during a critical step")
	}
	if !s.idle(start.Add(criticalIdleCap+time.Second), time.Minute) {
		t.Fatal("a critical step kept the app alive past the cap")
	}
	s.session.setCritical(false, "")
	_, _, ended := s.session.criticalState()
	if s.idle(ended.Add(59*time.Second), time.Minute) || !s.idle(ended.Add(time.Minute), time.Minute) {
		t.Fatal("silence before the critical step ended must not count")
	}

	// The run loop keeps serving while a critical step runs and stops once
	// the cap is reached.
	s.session.setCritical(true, "")
	_, since, _ := s.session.criticalState()
	ticks := make(chan time.Time)
	done := make(chan error, 1)
	go func() { done <- s.run(context.Background(), ticks) }()
	ticks <- since.Add(5 * time.Minute)
	// An unbuffered send only completes when the loop is still running.
	select {
	case ticks <- since.Add(10 * time.Minute):
	case <-done:
		t.Fatal("server stopped during a critical step")
	}
	ticks <- since.Add(criticalIdleCap + time.Minute)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server ignored the cap")
	}
}

func TestPanicInOperationBecomesError(t *testing.T) {
	const action = "test-panic"
	Register(action, func(context.Context, *Session, json.RawMessage) (any, error) { panic("boom") })
	defer delete(handlers, action)
	s := newSession()
	if err := s.start(action, nil); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	<-done
	last := s.events[len(s.events)-1]
	if last.Type != "error" || !strings.Contains(last.Data.(string), "boom") {
		t.Fatalf("last event %+v", last)
	}
	if err := s.start(action, nil); err != nil {
		t.Fatalf("session unusable after a panic: %v", err)
	}
}

func TestByeShutsDownAfterGraceAndReloadCancels(t *testing.T) {
	s, do := authedServer(t)

	// Unauthenticated or cross-origin /api/bye must be rejected.
	r := httptest.NewRequest("POST", s.origin+"/api/bye", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("unauthenticated /api/bye returned %d, want 403", w.Code)
	}

	// Authenticated /api/bye arms shutdown after closeGrace when no stream is open.
	if w := do("POST", "/api/bye", ""); w.Code != 200 {
		t.Fatalf("authenticated /api/bye returned %d: %s", w.Code, w.Body)
	}
	s.mu.Lock()
	closedAt := s.closingAt
	s.mu.Unlock()
	if closedAt.IsZero() {
		t.Fatal("closingAt not set after /api/bye")
	}
	if s.shouldStop(closedAt.Add(closeGrace-time.Millisecond), idleTimeout, closeGrace, false) {
		t.Fatal("server stopped before closeGrace")
	}
	// An active SSE stream prevents premature shutdown (e.g. reload race).
	s.mu.Lock()
	s.streams = 1
	s.mu.Unlock()
	if s.shouldStop(closedAt.Add(closeGrace+time.Second), idleTimeout, closeGrace, false) {
		t.Fatal("server stopped while an SSE stream was still open")
	}
	s.mu.Lock()
	s.streams = 0
	s.mu.Unlock()
	if !s.shouldStop(closedAt.Add(closeGrace), idleTimeout, closeGrace, false) {
		t.Fatal("server did not stop after closeGrace with no streams")
	}

	// Any subsequent authenticated request (like a page reload) cancels shutdown.
	if w := do("POST", "/api/heartbeat", "{}"); w.Code != 200 {
		t.Fatalf("heartbeat returned %d", w.Code)
	}
	if s.shouldStop(closedAt.Add(closeGrace+time.Second), idleTimeout, closeGrace, false) {
		t.Fatal("subsequent authenticated request did not cancel /api/bye")
	}

	// Re-arm /api/bye and verify s.run stops promptly on the grace tick.
	if w := do("POST", "/api/bye", ""); w.Code != 200 {
		t.Fatalf("second /api/bye returned %d", w.Code)
	}
	s.mu.Lock()
	closedAt = s.closingAt
	s.mu.Unlock()
	ticks := make(chan time.Time, 1)
	ticks <- closedAt.Add(closeGrace)
	done := make(chan error, 1)
	go func() { done <- s.run(context.Background(), ticks) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not shut down after /api/bye grace period")
	}
}

func TestWindowExitShutsDownPromptlyUnlessCritical(t *testing.T) {
	// Non-critical: closing the owned browser process stops s.run immediately.
	s, _ := authedServer(t)
	winDone := make(chan struct{})
	s.WatchWindow(winDone)
	ticks := make(chan time.Time)
	done := make(chan error, 1)
	go func() { done <- s.run(context.Background(), ticks) }()
	close(winDone)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop when owned browser exited")
	}

	// Critical: closing the owned browser process waits until the critical step ends.
	s2, _ := authedServer(t)
	s2.session.setCritical(true, "")
	winDone2 := make(chan struct{})
	s2.WatchWindow(winDone2)
	ticks2 := make(chan time.Time)
	done2 := make(chan error, 1)
	go func() { done2 <- s2.run(context.Background(), ticks2) }()
	close(winDone2)
	// Sending a tick while critical proves the run loop is still alive.
	select {
	case ticks2 <- time.Now().Add(time.Second):
	case <-done2:
		t.Fatal("server stopped during a critical step when window exited")
	}
	s2.session.setCritical(false, "")
	select {
	case ticks2 <- time.Now().Add(2 * time.Second):
	case <-done2:
		t.Fatal("server exited unexpectedly before tick")
	}
	select {
	case err := <-done2:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop after critical step finished following window exit")
	}
}

func TestByeWaitsForCriticalStep(t *testing.T) {
	s, do := authedServer(t)
	s.session.setCritical(true, "")
	if w := do("POST", "/api/bye", ""); w.Code != 200 {
		t.Fatalf("/api/bye returned %d", w.Code)
	}
	s.mu.Lock()
	closedAt := s.closingAt
	s.mu.Unlock()
	if s.shouldStop(closedAt.Add(time.Minute), idleTimeout, closeGrace, false) {
		t.Fatal("/api/bye stopped server during a critical step")
	}
	s.session.setCritical(false, "")
	_, _, ended := s.session.criticalState()
	if s.shouldStop(ended.Add(closeGrace-time.Millisecond), idleTimeout, closeGrace, false) {
		t.Fatal("stopped before closeGrace after critical step ended")
	}
	if !s.shouldStop(ended.Add(closeGrace), idleTimeout, closeGrace, false) {
		t.Fatal("did not stop after critical step ended following /api/bye")
	}
}
