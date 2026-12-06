// Package runlog records a sanitized installer timeline for "Save debug log".
//
// Records are built only from allowlisted, typed fields. There is deliberately
// no free-form message field: installer event messages and raw errors can carry
// IP addresses, local backup paths, device IDs or ADB output, so they are never
// copied in. Failures are reduced to a typed Reason by Classify.
//
// A Recorder keeps a bounded in-memory timeline (for a GUI "Save debug log"
// button after completion, failure or cancellation) and can optionally stream
// every record to a private, newly created file so an interrupted process
// leaves a usable partial log (unattended --debug-log PATH).
package runlog

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sync"
	"time"
)

// Schema is the JSON Lines schema identifier written in every record.
const Schema = "tc002-debug-log/1"

// DefaultCapacity bounds the in-memory timeline.
const DefaultCapacity = 2000

// Outcome is the result of a step.
type Outcome string

const (
	OutcomeStarted   Outcome = "started"
	OutcomeOK        Outcome = "ok"
	OutcomeFailed    Outcome = "failed"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeSkipped   Outcome = "skipped"
	OutcomeInfo      Outcome = "info"
)

// Reason is a typed failure cause. Distinct reasons keep download failure,
// package rejection and loss of host contact distinguishable.
type Reason string

const (
	ReasonNone              Reason = ""
	ReasonCancelled         Reason = "cancelled"
	ReasonDeclined          Reason = "declined"
	ReasonInvalidSelection  Reason = "invalid_selection"
	ReasonNetwork           Reason = "network"
	ReasonDownloadFailed    Reason = "download_failed"
	ReasonDigestMismatch    Reason = "digest_mismatch"
	ReasonUnsupportedFormat Reason = "unsupported_format"
	ReasonDraftPrerelease   Reason = "draft_or_prerelease"
	ReasonPackageRejected   Reason = "package_rejected"
	ReasonDeviceUnreachable Reason = "device_unreachable"
	ReasonDeviceState       Reason = "device_state"
	ReasonVolume            Reason = "volume"
	ReasonNotImplemented    Reason = "not_implemented"
	ReasonUnknown           Reason = "unknown"
)

// Observation marks whether a device-side value was actually observed.
type Observation string

const (
	Observed    Observation = "observed"
	Unobserved  Observation = "unobserved"
	Unavailable Observation = "unavailable"
)

// Artifact is the allowlisted identity of a verified package.
type Artifact struct {
	Name   string `json:"name"`
	Tag    string `json:"tag"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Record is one JSON Lines entry. Every field is typed and allowlisted.
type Record struct {
	Schema      string                 `json:"schema"`
	Seq         int                    `json:"seq"`
	Time        time.Time              `json:"time"`
	ToolVersion string                 `json:"toolVersion,omitempty"`
	Component   string                 `json:"component"`        // e.g. "setup", "awtrix", "nshbox", "usb", "internal"
	Target      string                 `json:"target,omitempty"` // "usb" | "internal" | "mcu" | "host"
	Step        string                 `json:"step"`             // stable identifier, e.g. "resolve", "preview", "prompt"
	Outcome     Outcome                `json:"outcome"`
	DurationMS  int64                  `json:"durationMs,omitempty"`
	Reason      Reason                 `json:"reason,omitempty"`
	Artifacts   []Artifact             `json:"artifacts,omitempty"`
	Values      map[string]string      `json:"values,omitempty"` // allowlisted keys only, see AllowedValueKeys
	Status      map[string]Observation `json:"status,omitempty"`
	LastOK      string                 `json:"lastCompleted,omitempty"`
}

// AllowedValueKeys lists the only keys accepted in Record.Values. Values must
// also pass the safe-token check, so free text cannot slip through.
var AllowedValueKeys = map[string]bool{
	"usbApps": true, "usbDefault": true, "internalApp": true, "toolbox": true, "mcuUpdate": true,
	"experimental": true, "mode": true, "reviewed": true, "downloadBytes": true,
	"os": true, "arch": true, "hookState": true, "hookVersion": true,
	"choice": true, "question": true, "wifi": true,
}

// AllowedStatusKeys lists device observations that may be recorded.
var AllowedStatusKeys = map[string]bool{
	"module": true, "mcu": true, "connectivity": true, "usbVolume": true, "device": true,
}

var safeToken = regexp.MustCompile(`^[A-Za-z0-9._+-]{0,64}$`)
var ipLike = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}$`)
var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Recorder collects records. It is safe for concurrent use.
type Recorder struct {
	mu          sync.Mutex
	now         func() time.Time
	cap         int
	records     []Record
	dropped     int
	seq         int
	toolVersion string
	lastOK      string
	file        *os.File
	w           *bufio.Writer
	fileErr     error
}

// Options configures a Recorder.
type Options struct {
	ToolVersion string
	Capacity    int
	Now         func() time.Time
}

// New returns an in-memory recorder.
func New(opts Options) *Recorder {
	if opts.Capacity <= 0 {
		opts.Capacity = DefaultCapacity
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Recorder{now: opts.Now, cap: opts.Capacity, toolVersion: opts.ToolVersion}
}

// ErrPathOccupied is returned when the debug log path already exists.
var ErrPathOccupied = errors.New("debug log path already exists")

// StreamTo creates path as a new private file (0600, must not exist) and
// writes every existing and future record to it. Call it at startup, before
// release resolution or the first connection, so an unwritable or occupied
// path is reported before any mutation.
func (r *Recorder) StreamTo(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: choose a new file name", ErrPathOccupied)
		}
		return fmt.Errorf("cannot create debug log: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file != nil {
		f.Close()
		os.Remove(path)
		return errors.New("debug log is already streaming")
	}
	r.file = f
	r.w = bufio.NewWriter(f)
	for _, rec := range r.records {
		r.writeLocked(rec)
	}
	return r.fileErr
}

// Add appends a sanitized record and returns it. Disallowed values are
// replaced with "[redacted]" rather than dropped, so the timeline shows that
// something was withheld.
func (r *Recorder) Add(rec Record) Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	rec.Schema = Schema
	rec.Seq = r.seq
	rec.Time = r.now().UTC()
	rec.ToolVersion = r.toolVersion
	rec = sanitize(rec)
	if rec.Outcome == OutcomeOK {
		r.lastOK = rec.Component + "/" + rec.Step
	}
	rec.LastOK = r.lastOK
	if len(r.records) >= r.cap {
		copy(r.records, r.records[1:])
		r.records = r.records[:len(r.records)-1]
		r.dropped++
	}
	r.records = append(r.records, rec)
	if r.file != nil {
		r.writeLocked(rec)
	}
	return rec
}

func (r *Recorder) writeLocked(rec Record) {
	if r.fileErr != nil {
		return
	}
	b, err := json.Marshal(rec)
	if err == nil {
		b = append(b, '\n')
		_, err = r.w.Write(b)
	}
	if err == nil {
		err = r.w.Flush()
	}
	if err == nil {
		err = r.file.Sync()
	}
	if err != nil {
		r.fileErr = fmt.Errorf("debug log write failed: %w", err)
	}
}

// Step records a started step and returns a function that records its end.
// Pass the step error (nil for success) to the returned function.
func (r *Recorder) Step(component, target, step string) func(err error, artifacts ...Artifact) {
	start := r.now()
	r.Add(Record{Component: component, Target: target, Step: step, Outcome: OutcomeStarted})
	return func(err error, artifacts ...Artifact) {
		rec := Record{Component: component, Target: target, Step: step,
			DurationMS: r.now().Sub(start).Milliseconds(), Artifacts: artifacts}
		switch reason := Classify(err); {
		case err == nil:
			rec.Outcome = OutcomeOK
		case reason == ReasonCancelled || reason == ReasonDeclined:
			rec.Outcome, rec.Reason = OutcomeCancelled, reason
		default:
			rec.Outcome, rec.Reason = OutcomeFailed, reason
		}
		r.Add(rec)
	}
}

// Records returns a copy of the in-memory timeline.
func (r *Recorder) Records() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Record(nil), r.records...)
}

// Dropped reports how many early records fell out of the bounded timeline.
func (r *Recorder) Dropped() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

// WriteTo writes the in-memory timeline as JSON Lines.
func (r *Recorder) WriteTo(w io.Writer) (int64, error) {
	recs := r.Records()
	cw := &countWriter{w: w}
	enc := json.NewEncoder(cw)
	for _, rec := range recs {
		if err := enc.Encode(rec); err != nil {
			return cw.n, err
		}
	}
	return cw.n, nil
}

// SaveAs exports the in-memory timeline to a new private file. This backs the
// GUI/CLI "Save debug log" action; it never overwrites an existing file and
// needs no device connection. An export error is separate from the
// installation result.
func (r *Recorder) SaveAs(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: choose a new file name", ErrPathOccupied)
		}
		return err
	}
	_, werr := r.WriteTo(f)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr != nil {
		os.Remove(path)
		return werr
	}
	return cerr
}

// Close flushes and closes the streaming file, returning any write error seen.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return r.fileErr
	}
	err := r.fileErr
	if cerr := r.file.Close(); err == nil && cerr != nil {
		err = cerr
	}
	r.file, r.w = nil, nil
	return err
}

// FileErr reports a streaming write failure without closing.
func (r *Recorder) FileErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fileErr
}

// Classifier maps a domain error to a reason. Packages register theirs so
// runlog stays free of installer imports.
type Classifier func(err error) (Reason, bool)

var (
	classMu     sync.RWMutex
	classifiers []Classifier
)

// RegisterClassifier adds a domain error classifier.
func RegisterClassifier(c Classifier) {
	classMu.Lock()
	defer classMu.Unlock()
	classifiers = append(classifiers, c)
}

// Classify reduces err to a typed Reason without retaining its text.
func Classify(err error) Reason {
	if err == nil {
		return ReasonNone
	}
	if errors.Is(err, context.Canceled) {
		return ReasonCancelled
	}
	classMu.RLock()
	defer classMu.RUnlock()
	for _, c := range classifiers {
		if r, ok := c(err); ok {
			return r
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ReasonNetwork
	}
	return ReasonUnknown
}

func sanitize(rec Record) Record {
	rec.Component = token(rec.Component)
	rec.Target = token(rec.Target)
	rec.Step = token(rec.Step)
	if rec.Values != nil {
		clean := make(map[string]string, len(rec.Values))
		for k, v := range rec.Values {
			if !AllowedValueKeys[k] {
				continue
			}
			clean[k] = token(v)
		}
		rec.Values = clean
	}
	if rec.Status != nil {
		clean := make(map[string]Observation, len(rec.Status))
		for k, v := range rec.Status {
			if !AllowedStatusKeys[k] {
				continue
			}
			switch v {
			case Observed, Unobserved, Unavailable:
				clean[k] = v
			default:
				clean[k] = Unavailable
			}
		}
		rec.Status = clean
	}
	for i := range rec.Artifacts {
		a := &rec.Artifacts[i]
		a.Name, a.Tag = token(a.Name), token(a.Tag)
		if !hexDigest.MatchString(a.SHA256) {
			a.SHA256 = "[redacted]"
		}
	}
	return rec
}

func token(s string) string {
	if safeToken.MatchString(s) && !ipLike.MatchString(s) {
		return s
	}
	return "[redacted]"
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
