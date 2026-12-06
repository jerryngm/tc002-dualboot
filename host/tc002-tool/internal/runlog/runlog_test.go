package runlog

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fixedClock() func() time.Time {
	t := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Second); return t }
}

func TestSanitizeDropsAndRedacts(t *testing.T) {
	r := New(Options{Now: fixedClock()})
	rec := r.Add(Record{
		Component: "setup", Step: "resolve /Users/jerry/backup", Outcome: OutcomeInfo,
		Values:    map[string]string{"usbApps": "awtrix+atomicstack", "usbDefault": "awtrix", "usbApp": "awtrix", "host": "10.0.0.2", "toolbox": "10.0.0.2", "mode": "a b"},
		Status:    map[string]Observation{"mcu": Observed, "ssid": Observed, "module": "weird"},
		Artifacts: []Artifact{{Name: "nshbox", Tag: "v0.9.1", SHA256: "not-a-digest"}},
	})
	if rec.Step != "[redacted]" {
		t.Fatalf("step %q", rec.Step)
	}
	for _, k := range []string{"host", "usbApp"} {
		if _, ok := rec.Values[k]; ok {
			t.Fatalf("non-allowlisted key %s kept", k)
		}
	}
	if rec.Values["toolbox"] != "[redacted]" || rec.Values["mode"] != "[redacted]" || rec.Values["usbApps"] != "awtrix+atomicstack" ||
		rec.Values["usbDefault"] != "awtrix" {
		t.Fatalf("values %v", rec.Values)
	}
	if _, ok := rec.Status["ssid"]; ok || rec.Status["module"] != Unavailable || rec.Status["mcu"] != Observed {
		t.Fatalf("status %v", rec.Status)
	}
	if rec.Artifacts[0].SHA256 != "[redacted]" {
		t.Fatal("bad digest kept")
	}
	b, _ := json.Marshal(rec)
	for _, bad := range []string{"10.0.0.2", "/Users", "ssid"} {
		if bytes.Contains(b, []byte(bad)) {
			t.Fatalf("record leaks %q: %s", bad, b)
		}
	}
}

func TestStepOutcomesAndReasons(t *testing.T) {
	sentinel := errors.New("my domain error")
	RegisterClassifier(func(err error) (Reason, bool) {
		if errors.Is(err, sentinel) {
			return ReasonDigestMismatch, true
		}
		return "", false
	})
	r := New(Options{Now: fixedClock()})
	r.Step("awtrix", "usb", "resolve")(nil, Artifact{Name: "zip", Tag: "v1.3.0", Size: 1, SHA256: strings.Repeat("a", 64)})
	r.Step("nshbox", "usb", "resolve")(fmt.Errorf("wrap: %w (from 10.0.0.2)", sentinel))
	r.Step("setup", "host", "prompt")(context.Canceled)
	r.Step("setup", "host", "x")(errors.New("raw /private/path"))
	recs := r.Records()
	if len(recs) != 8 {
		t.Fatalf("got %d records", len(recs))
	}
	if recs[1].Outcome != OutcomeOK || recs[1].DurationMS <= 0 || recs[1].LastOK != "awtrix/resolve" {
		t.Fatalf("ok record %+v", recs[1])
	}
	if recs[3].Reason != ReasonDigestMismatch || recs[3].Outcome != OutcomeFailed || recs[3].LastOK != "awtrix/resolve" {
		t.Fatalf("failed record %+v", recs[3])
	}
	if recs[5].Outcome != OutcomeCancelled || recs[5].Reason != ReasonCancelled {
		t.Fatalf("cancel record %+v", recs[5])
	}
	if recs[7].Reason != ReasonUnknown {
		t.Fatalf("unknown record %+v", recs[7])
	}
	var buf bytes.Buffer
	if _, err := r.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "10.0.0.2") || strings.Contains(buf.String(), "/private") {
		t.Fatal("error text leaked into export")
	}
}

func TestBoundedTimeline(t *testing.T) {
	r := New(Options{Capacity: 3, Now: fixedClock()})
	for i := 0; i < 5; i++ {
		r.Add(Record{Component: "c", Step: "s", Outcome: OutcomeInfo})
	}
	recs := r.Records()
	if len(recs) != 3 || recs[0].Seq != 3 || r.Dropped() != 2 {
		t.Fatalf("len=%d first=%d dropped=%d", len(recs), recs[0].Seq, r.Dropped())
	}
}

func TestStreamToWritesEarlyAndLaterRecordsPrivately(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.jsonl")
	r := New(Options{Now: fixedClock(), ToolVersion: "test"})
	r.Add(Record{Component: "setup", Step: "start", Outcome: OutcomeInfo})
	if err := r.StreamTo(path); err != nil {
		t.Fatal(err)
	}
	r.Add(Record{Component: "setup", Step: "resolve", Outcome: OutcomeOK})
	// Partial log is readable before Close (interrupted process).
	lines := readLines(t, path)
	if len(lines) != 2 {
		t.Fatalf("want 2 flushed lines, got %d", len(lines))
	}
	var rec Record
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil || rec.Schema != Schema || rec.ToolVersion != "test" {
		t.Fatalf("rec %+v err %v", rec, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode().Perm())
		}
	}
}

func TestStreamToRefusesExistingAndUnwritable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "exists.jsonl")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Options{})
	if err := r.StreamTo(path); !errors.Is(err, ErrPathOccupied) {
		t.Fatalf("want ErrPathOccupied, got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "keep" {
		t.Fatal("existing file modified")
	}
	if err := r.StreamTo(filepath.Join(dir, "missing", "x.jsonl")); err == nil {
		t.Fatal("want error for missing directory")
	}
}

func TestSaveAs(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{Now: fixedClock()})
	r.Add(Record{Component: "setup", Step: "done", Outcome: OutcomeOK})
	path := filepath.Join(dir, "saved.jsonl")
	if err := r.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	if n := len(readLines(t, path)); n != 1 {
		t.Fatalf("lines %d", n)
	}
	if err := r.SaveAs(path); !errors.Is(err, ErrPathOccupied) {
		t.Fatalf("want ErrPathOccupied, got %v", err)
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		out = append(out, s.Text())
	}
	return out
}
