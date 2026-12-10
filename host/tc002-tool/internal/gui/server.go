package gui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"tc002-tool/internal/backup"
)

//go:embed web
var assets embed.FS

type Server struct {
	listener                          net.Listener
	session                           *Session
	http                              *http.Server
	mu                                sync.Mutex
	token, cookie, cookieName, origin string
	seen                              time.Time
	closingAt                         time.Time
	streams                           int
	windowClosed                      <-chan struct{}
	version                           string
}

func randomKey() (string, error) {
	var b [32]byte
	_, err := rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:]), err
}
func NewServer(port int, version string) (*Server, error) {
	token, err := randomKey()
	if err != nil {
		return nil, err
	}
	cookie, err := randomKey()
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	s := &Server{listener: l, session: newSession(), token: token, cookie: cookie, cookieName: "tc002_" + token[:12], origin: "http://" + l.Addr().String(), seen: time.Now(), version: version}
	s.session.version = version
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 32768}
	return s, nil
}
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.origin + "/?token=" + s.token
}

// criticalIdleCap bounds how long a step that must not be interrupted keeps
// the app running without a heartbeat from the window.
const criticalIdleCap = 30 * time.Minute

// idleTimeout leaves room for Chrome's intensive throttling, which fires the
// heartbeat timer of a window minimised for five minutes only once a minute.
const idleTimeout = 3 * time.Minute

// closeGrace gives a page reload on loopback enough time to reconnect after
// pagehide sends /api/bye, while shutting down promptly when the window closes.
const closeGrace = time.Second

// WatchWindow registers a channel that closes when an owned browser process
// exits, so Run can shut down promptly once no critical step is active.
func (s *Server) WatchWindow(done <-chan struct{}) {
	s.mu.Lock()
	s.windowClosed = done
	s.mu.Unlock()
}

// shouldStop reports whether the server should shut down at now.
// During a critical step it never stops early (only criticalIdleCap applies).
func (s *Server) shouldStop(now time.Time, timeout, grace time.Duration, windowExited bool) bool {
	active, _, ended := s.session.criticalState()
	if active {
		return s.idle(now, timeout)
	}
	if windowExited {
		return true
	}
	s.mu.Lock()
	closingAt := s.closingAt
	streams := s.streams
	s.mu.Unlock()
	if streams == 0 && !closingAt.IsZero() && now.Sub(latest(closingAt, ended)) >= grace {
		return true
	}
	return s.idle(now, timeout)
}

// idle reports whether the window has been silent for timeout. A browser
// throttles timers in a hidden or minimised window, so silence during a
// critical step only counts after criticalIdleCap, and the time before a
// critical step ended does not count at all.
func (s *Server) idle(now time.Time, timeout time.Duration) bool {
	active, since, ended := s.session.criticalState()
	s.mu.Lock()
	last := s.seen
	s.mu.Unlock()
	if active {
		return now.Sub(latest(last, since)) >= criticalIdleCap
	}
	return now.Sub(latest(last, ended)) >= timeout
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
func (s *Server) Run(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	return s.run(ctx, tick.C)
}

func (s *Server) run(ctx context.Context, ticks <-chan time.Time) error {
	errs := make(chan error, 1)
	go func() { errs <- s.http.Serve(s.listener) }()
	s.mu.Lock()
	windowClosed := s.windowClosed
	s.mu.Unlock()
	windowExited := false
	var err error
loop:
	for {
		select {
		case err = <-errs:
			break loop
		case <-ctx.Done():
			break loop
		case <-windowClosed:
			windowClosed = nil
			windowExited = true
			if active, _, _ := s.session.criticalState(); !active {
				break loop
			}
		case now := <-ticks:
			if s.shouldStop(now, idleTimeout, closeGrace, windowExited) {
				if active, _, _ := s.session.criticalState(); active {
					log.Printf("tc002-gui: no heartbeat from the window for %v during a step that must not be interrupted; shutting down", criticalIdleCap)
				}
				break loop
			}
		}
	}
	done := s.session.stop(true)
	s.http.Close()
	s.listener.Close()
	if done != nil {
		<-done
	}
	customImage.clear()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers := w.Header()
	headers.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'none'")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("Referrer-Policy", "no-referrer")
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Frame-Options", "DENY")
	origin := r.Header.Get("Origin")
	if r.Host != s.listener.Addr().String() || (origin != "" && origin != s.origin) || (r.Method == "POST" && origin != s.origin) {
		http.Error(w, "Forbidden", 403)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/" && r.URL.Query().Has("token") {
		s.mu.Lock()
		ok := s.token != "" && same(r.URL.Query().Get("token"), s.token)
		if ok {
			s.token = ""
		}
		s.mu.Unlock()
		if !ok {
			http.Error(w, "Invalid launch link", 403)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: s.cookieName, Value: s.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	cookie, err := r.Cookie(s.cookieName)
	if err != nil || !same(cookie.Value, s.cookie) {
		http.Error(w, "Forbidden", 403)
		return
	}
	route := r.Method + " " + r.URL.Path
	if route == "POST /api/bye" {
		s.mu.Lock()
		s.closingAt = time.Now()
		s.mu.Unlock()
		headers.Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
		return
	}
	s.mu.Lock()
	s.closingAt = time.Time{}
	s.mu.Unlock()
	switch route {
	case "POST /api/heartbeat":
		s.mu.Lock()
		s.seen = time.Now()
		s.mu.Unlock()
	case "POST /api/start":
		var req struct {
			Action string
			Args   json.RawMessage
		}
		if !decode(w, r, &req, 12<<20) {
			return
		}
		id, err := s.session.startWithID(req.Action, req.Args)
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		headers.Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]uint64{"operationId": id})
		return
	case "POST /api/cancel":
		var req struct{ Confirm string }
		if !decode(w, r, &req, 1<<10) {
			return
		}
		if err := s.session.requestCancel(req.Confirm); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
	case "POST /api/answer":
		var req struct {
			ID, Value string
			Back      bool
		}
		if !decode(w, r, &req, 1<<16) {
			return
		}
		if !s.session.answer(req.ID, req.Value, req.Back) {
			http.Error(w, "Invalid or expired answer", 409)
			return
		}
	case "POST /api/candidate":
		var req struct{ Addr string }
		if !decode(w, r, &req, 1<<10) {
			return
		}
		addr, err := parseClockAddr(req.Addr)
		if err != nil {
			message := err.Error()
			var friendly userError
			if errors.As(err, &friendly) {
				message = friendly.UserMessage()
			}
			http.Error(w, message, 400)
			return
		}
		if err := s.session.addCandidate(addr); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
	case "GET /api/events":
		s.stream(w, r)
		return
	case "GET /api/about":
		dir, _ := backup.BaseDir()
		home, _ := os.UserHomeDir()
		usbStatus := "Not bundled in this development build (download tc002-usb-boot.img.xz from GitHub Releases)"
		if _, err := embeddedUSBImage(); err == nil {
			usbStatus = "Bundled in app (experimental built-in drive writer)"
		}
		headers.Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"version": s.version, "os": runtime.GOOS, "usbImage": usbStatus, "backupDir": dir, "debugLogDir": filepath.Join(home, ".tc002", "logs")})
		return
	default:
		if r.Method != "GET" {
			http.Error(w, "Method not allowed", 405)
			return
		}
		web, _ := fs.Sub(assets, "web")
		http.FileServer(http.FS(web)).ServeHTTP(w, r)
		return
	}
	headers.Set("Content-Type", "application/json")
	io.WriteString(w, "{}")
}
func decode(w http.ResponseWriter, r *http.Request, dest any, limit int64) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := d.Decode(dest); err != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid request", 400)
		return false
	}
	return true
}
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	f.Flush()
	s.mu.Lock()
	s.streams++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.streams--
		s.mu.Unlock()
	}()
	initialReplay := true
	last, _ := strconv.ParseUint(r.Header.Get("Last-Event-ID"), 10, 64)
	for {
		s.session.mu.Lock()
		events := append([]event(nil), s.session.events...)
		if len(events) > 0 && events[0].Type != "start" && last < s.session.startEvent.ID {
			events = append([]event{s.session.startEvent}, events...)
		}
		changed := s.session.changed
		pending := s.session.pending
		s.session.mu.Unlock()
		for _, e := range events {
			if e.ID <= last {
				continue
			}
			last = e.ID
			if e.Type == "question" && e.Data != pending {
				continue
			}
			b, err := json.Marshal(e)
			if err != nil {
				return
			}
			if _, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.ID, b); err != nil {
				return
			}
		}
		if initialReplay {
			if _, err := io.WriteString(w, "event: ready\ndata: {}\n\n"); err != nil {
				return
			}
			initialReplay = false
		}
		f.Flush()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}
