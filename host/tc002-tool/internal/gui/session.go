package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/runlog"
)

type Handler func(context.Context, *Session, json.RawMessage) (any, error)

var handlers = map[string]Handler{}

func Register(action string, h Handler) {
	if _, exists := handlers[action]; exists {
		panic("duplicate GUI action: " + action)
	}
	handlers[action] = h
}

type event struct {
	ID          uint64 `json:"-"`
	OperationID uint64 `json:"operationId"`
	Type        string `json:"type"`
	Data        any    `json:"data"`
	// Detail and Code accompany "error" events from a userError: Data holds
	// the plain-language message, Detail the technical error text.
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code,omitempty"`
}

// userError is an error with a plain-language message for the UI.
type userError interface {
	error
	UserMessage() string
	Code() string
}
type prompt struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Question any    `json:"question"`
	answer   chan response
}

type response struct {
	value string
	err   error
}

type Session struct {
	version    string
	setupLog   *runlog.Recorder
	opID       uint64
	startEvent event
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	pending    *prompt
	seq        uint64
	events     []event
	changed    chan struct{}
	closed     bool
	// critical is set while the running operation is in a step that must not
	// be interrupted, such as a flash or drive write. See setCritical.
	critical      bool
	stopWord      string
	criticalSince time.Time
	criticalEnded time.Time
	// candidates are addresses the user entered for a clock the running
	// operation waits for; see addCandidate.
	candidates []string
}

// maxCandidates bounds the addresses kept for one operation.
const maxCandidates = 8

// errNoWait answers a candidate address when no operation runs.
var errNoWait = errors.New("no operation is waiting for the clock")

// addCandidate offers addr (host:port, validated by the caller) as the
// clock's new address to the running operation, which checks the clock's
// identity there before using it.
func (s *Session) addCandidate(addr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel == nil {
		return errNoWait
	}
	if slices.Contains(s.candidates, addr) {
		return nil
	}
	s.candidates = append(s.candidates, addr)
	if len(s.candidates) > maxCandidates {
		s.candidates = s.candidates[len(s.candidates)-maxCandidates:]
	}
	s.emitLocked("progress", installer.ProgressEvent{Timestamp: time.Now(), Step: "reconnect", Level: installer.LevelInfo,
		Message: "Checking " + addr + " for the clock"})
	return nil
}

// candidateList returns the addresses entered for the running operation.
func (s *Session) candidateList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.candidates)
}

// errCancelRefused answers a cancel request during a step that must not be
// interrupted.
var errCancelRefused = errors.New("this step cannot be stopped safely; wait for it to finish")

func newSession() *Session { return &Session{changed: make(chan struct{})} }
func (s *Session) emitLocked(kind string, data any) {
	s.appendLocked(event{Type: kind, Data: data})
}
func (s *Session) appendLocked(e event) {
	s.seq++
	e.ID, e.OperationID = s.seq, s.opID
	s.events = append(s.events, e)
	if len(s.events) > 256 {
		s.events = append([]event(nil), s.events[len(s.events)-256:]...)
	}
	close(s.changed)
	s.changed = make(chan struct{})
}
func (s *Session) Progress(e installer.ProgressEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitLocked("progress", e)
}
func (s *Session) start(action string, args json.RawMessage) error {
	_, err := s.startWithID(action, args)
	return err
}

func (s *Session) startWithID(action string, args json.RawMessage) (uint64, error) {
	h, ok := handlers[action]
	if !ok {
		return 0, errors.New("unknown action")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.cancel != nil {
		return 0, errors.New("operation unavailable or already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx, s.cancel = ctx, cancel
	s.done = make(chan struct{})
	s.events = nil
	s.candidates = nil
	s.opID++
	s.emitLocked("start", action)
	s.startEvent = s.events[0]
	go func() {
		result, err := runHandler(action, h, ctx, s, args)
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel()
		s.setCriticalLocked(false, "")
		var friendly userError
		if errors.As(err, &friendly) {
			s.appendLocked(event{Type: "error", Data: friendly.UserMessage(), Detail: err.Error(), Code: friendly.Code()})
		} else if err != nil {
			s.emitLocked("error", err.Error())
		} else {
			s.emitLocked("result", result)
		}
		s.ctx, s.cancel, s.pending = nil, nil, nil
		close(s.done)
	}()
	return s.opID, nil
}

// runHandler turns a panic in a handler into an error event, so one faulty
// operation cannot end the app while another step is still running.
func runHandler(action string, h Handler, ctx context.Context, s *Session, args json.RawMessage) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("tc002-gui: %s panicked: %v\n%s", action, r, debug.Stack())
			result, err = nil, fmt.Errorf("internal error in %s: %v", action, r)
		}
	}()
	return h(ctx, s, args)
}

// setCritical marks the start (on) or end of a step that must not be
// interrupted. While it is set, cancel requests are refused unless stopWord
// is not empty and the request carries it, and idle shutdown waits.
func (s *Session) setCritical(on bool, stopWord string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setCriticalLocked(on, stopWord)
}

func (s *Session) setCriticalLocked(on bool, stopWord string) {
	now := time.Now()
	switch {
	case on && !s.critical:
		s.criticalSince = now
	case !on && s.critical:
		s.criticalEnded = now
	}
	s.critical = on
	if !on {
		stopWord = ""
	}
	s.stopWord = stopWord
}

// Critical runs fn as a step that must not be interrupted. stopWord, when
// not empty, is the word a deliberate typed cancel must carry.
func (s *Session) Critical(stopWord string, fn func() error) error {
	s.setCritical(true, stopWord)
	defer s.setCritical(false, "")
	return fn()
}

// criticalState reports whether a critical step runs, when it started and
// when the last one ended.
func (s *Session) criticalState() (active bool, since, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.critical, s.criticalSince, s.criticalEnded
}

// requestCancel cancels the running operation, unless a critical step
// refuses it.
func (s *Session) requestCancel(word string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.critical && (s.stopWord == "" || word != s.stopWord) {
		return errCancelRefused
	}
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

func (s *Session) stop(closeSession bool) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if closeSession {
		s.closed = true
	}
	if s.cancel != nil {
		s.cancel()
	}
	return s.done
}
func (s *Session) ask(ctx context.Context, kind string, q any) (string, error) {
	s.mu.Lock()
	if s.ctx == nil || s.ctx.Err() != nil || s.pending != nil {
		s.mu.Unlock()
		return "", installer.ErrGuidedCancelled
	}
	op := s.ctx
	p := &prompt{strconv.FormatUint(s.seq+1, 10), kind, q, make(chan response, 1)}
	s.pending = p
	s.emitLocked("question", p)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.pending == p {
			s.pending = nil
		}
		s.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-op.Done():
		return "", op.Err()
	case v := <-p.answer:
		return v.value, v.err
	}
}
func (s *Session) answer(id, value string, back bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending
	if p == nil || p.ID != id || s.ctx.Err() != nil {
		return false
	}
	if back && p.Kind == "confirm" {
		return false
	}
	if q, ok := p.Question.(installer.Question); ok && !back {
		valid := false
		for _, option := range q.Options {
			if option.Value == value && !option.Disabled {
				valid = true
				break
			}
		}
		if !valid {
			return false
		}
	}
	s.pending = nil
	s.emitLocked("answered", p.ID)
	reply := response{value: value}
	if back {
		reply.err = installer.ErrGuidedBack
	}
	p.answer <- reply
	return true
}
func (s *Session) Ask(ctx context.Context, q installer.Question) (string, error) {
	return s.ask(ctx, "choice", q)
}
func (s *Session) AskText(ctx context.Context, q installer.TextQuestion) (installer.Secret, error) {
	v, err := s.ask(ctx, "text", q)
	return installer.NewSecret([]byte(v)), err
}

// confirmPrompt is a confirmation request with the modal copy for its kind.
type confirmPrompt struct {
	installer.ConfirmRequest
	Copy *ConfirmCopy
}

// Confirm asks the UI for consent. Only the explicit value "YES" approves.
func (s *Session) Confirm(q installer.ConfirmRequest) (bool, error) {
	v, err := s.ask(context.Background(), "confirm", confirmPrompt{q, copyFor(q.Kind)})
	return v == "YES", err
}
