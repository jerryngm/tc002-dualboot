package gui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"tc002-tool/internal/adb"
	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
)

// clockMovesTo routes engine dials to mock at its first address until the
// clock restarts and at newAddr afterwards. LAN scans find nothing, so only
// an address the user enters can lead to the clock.
func clockMovesTo(t *testing.T, mock *installertest.MockTransport, newAddr string) {
	t.Helper()
	previousConfig, previousScan := configureInstaller, lanScan
	lanScan = func(context.Context) ([]string, error) { return nil, nil }
	configureInstaller = func(cfg *installer.Config) {
		first := adb.NormalizeAddr(cfg.Addr)
		cfg.Dial = func(_ context.Context, addr string) (installer.Transport, error) {
			addr = adb.NormalizeAddr(addr)
			if (addr == first && !mock.Rebooted) || (addr == newAddr && mock.Rebooted) {
				return mock, nil
			}
			return nil, errors.New("dial tcp: connect: no route to host")
		}
		cfg.LoadAssets = installertest.FakeAssets
		cfg.RebootWait = time.Millisecond
		cfg.ReconnectPoll = time.Millisecond
		cfg.ReconnectTimeout = 5 * time.Second
		cfg.RediscoverAfter = time.Millisecond
	}
	t.Cleanup(func() { configureInstaller, lanScan = previousConfig, previousScan })
}

func TestManualCandidateLeadsToMovedClock(t *testing.T) {
	isolateHome(t)
	mock := installertest.NewMockTransport()
	clockMovesTo(t, mock, "192.168.1.151:5555")
	srv, request := authedServer(t)

	if w := request("POST", "/api/candidate", `{"addr":"192.168.1.151"}`); w.Code != 409 {
		t.Fatalf("candidate without an operation: %d %s", w.Code, w.Body)
	}
	offered := false
	var moved []string
	out := runOperationOn(t, srv.session, "device.install", map[string]any{"addr": "192.168.1.146"}, approve, func(_ *Session, e event) {
		ev, ok := e.Data.(installer.ProgressEvent)
		if e.Type != "progress" || !ok || ev.Step != "reconnect" {
			return
		}
		if ev.Addr != "" {
			moved = append(moved, ev.Addr)
		}
		if offered {
			return
		}
		offered = true
		for _, bad := range []string{`{"addr":"192.168.1"}`, `{"addr":"255.255.255.255"}`, `{"addr":""}`} {
			if w := request("POST", "/api/candidate", bad); w.Code != 400 || !strings.Contains(w.Body.String(), "IP address") {
				t.Errorf("bad candidate %s: %d %s", bad, w.Code, w.Body)
			}
		}
		if w := request("POST", "/api/candidate", `{"addr":"192.168.1.151"}`); w.Code != 200 {
			t.Errorf("candidate refused: %d %s", w.Code, w.Body)
		}
	})
	if out.err != nil {
		t.Fatalf("install: %v (%s)", out.err.Data, out.err.Detail)
	}
	view, ok := out.result.(installView)
	if !ok || view.NewAddr != "192.168.1.151:5555" || view.Final == nil || view.Final.State != "installed" {
		t.Fatalf("result %#v", out.result)
	}
	if len(moved) != 1 || moved[0] != "192.168.1.151:5555" {
		t.Fatalf("moved events %v", moved)
	}
	if got := srv.session.candidateList(); len(got) != 1 || got[0] != "192.168.1.151:5555" {
		t.Fatalf("candidates %v", got)
	}
	// A new operation starts without the previous candidates.
	if err := srv.session.start("device.backups", nil); err != nil {
		t.Fatal(err)
	}
	if got := srv.session.candidateList(); len(got) != 0 {
		t.Fatalf("candidates kept across operations: %v", got)
	}
	<-srv.session.stop(false)
}

func TestRediscoverOffersEnteredAddressesBeforeScan(t *testing.T) {
	previous := lanScan
	t.Cleanup(func() { lanScan = previous })
	scans := 0
	lanScan = func(context.Context) ([]string, error) { scans++; return []string{"10.0.0.7:5555"}, nil }
	s := newSession()
	s.cancel = func() {}
	for _, a := range []string{"10.0.0.9:5555", "10.0.0.9:5555"} {
		if err := s.addCandidate(a); err != nil {
			t.Fatal(err)
		}
	}
	find := rediscover(s)
	got, err := find(context.Background())
	if err != nil || strings.Join(got, ",") != "10.0.0.9:5555,10.0.0.7:5555" {
		t.Fatalf("candidates %v %v", got, err)
	}
	// Scans are spaced out; entered addresses are offered every time.
	got, _ = find(context.Background())
	if scans != 1 || strings.Join(got, ",") != "10.0.0.9:5555" {
		t.Fatalf("scans=%d candidates %v", scans, got)
	}
}
