package lanscan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"
)

func prefixes(t *testing.T, ss ...string) []netip.Prefix {
	t.Helper()
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestNetworksKeepsPrivateIPv4UpToSlash24(t *testing.T) {
	got := Networks(prefixes(t,
		"192.168.1.146/24", // home network
		"10.20.30.40/8",    // wider than /24: only the host's /24
		"172.16.5.9/28",    // narrower: scanned as is
		"192.168.1.20/24",  // same network on a second interface
		"8.8.8.8/24",       // public
		"100.64.1.1/24",    // carrier-grade NAT, not RFC 1918
		"127.0.0.1/8",      // loopback
		"169.254.3.3/16",   // link-local
		"fd00::1/64",       // IPv6
	))
	want := []Network{
		{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParseAddr("192.168.1.146")},
		{netip.MustParsePrefix("10.20.30.0/24"), netip.MustParseAddr("10.20.30.40")},
		{netip.MustParsePrefix("172.16.5.0/28"), netip.MustParseAddr("172.16.5.9")},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("networks %v, want %v", got, want)
	}
}

func TestHostsSkipsSelfNetworkAndBroadcast(t *testing.T) {
	hosts := Hosts(netip.MustParsePrefix("192.168.1.0/24"), netip.MustParseAddr("192.168.1.146"))
	if len(hosts) != 253 {
		t.Fatalf("%d hosts, want 253", len(hosts))
	}
	if hosts[0] != netip.MustParseAddr("192.168.1.1") || hosts[len(hosts)-1] != netip.MustParseAddr("192.168.1.254") {
		t.Fatalf("range %v..%v", hosts[0], hosts[len(hosts)-1])
	}
	if slices.Contains(hosts, netip.MustParseAddr("192.168.1.146")) {
		t.Fatal("own address scanned")
	}
	if got := Hosts(netip.MustParsePrefix("10.0.0.8/30"), netip.MustParseAddr("10.0.0.9")); !slices.Equal(got, []netip.Addr{netip.MustParseAddr("10.0.0.10")}) {
		t.Fatalf("/30 hosts %v", got)
	}
	if got := Hosts(netip.MustParsePrefix("10.0.0.8/31"), netip.MustParseAddr("10.0.0.8")); !slices.Equal(got, []netip.Addr{netip.MustParseAddr("10.0.0.9")}) {
		t.Fatalf("/31 hosts %v", got)
	}
	if got := Hosts(netip.MustParsePrefix("10.0.0.0/16"), netip.Addr{}); got != nil {
		t.Fatalf("a /16 must not be expanded, got %d hosts", len(got))
	}
}

func TestScanHostsFindsLocalListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	// A closed port on the same host must not be reported.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	closed.Close()

	s := Scanner{Port: port, Timeout: time.Second, Concurrency: 2}
	got, err := s.ScanHosts(context.Background(), []netip.Addr{netip.MustParseAddr("127.0.0.1")})
	if err != nil || !slices.Equal(got, []string{"127.0.0.1:" + strconv.Itoa(port)}) {
		t.Fatalf("scan %v %v", got, err)
	}
	s.Port = closedPort
	if got, err := s.ScanHosts(context.Background(), []netip.Addr{netip.MustParseAddr("127.0.0.1")}); err != nil || len(got) != 0 {
		t.Fatalf("closed port scan %v %v", got, err)
	}
}

func TestScanUsesNetworksAndBoundsConcurrency(t *testing.T) {
	var active, peak int
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	s := Scanner{
		Port: 5555, Concurrency: 4, Timeout: time.Second,
		Networks: func() ([]Network, error) {
			return []Network{{netip.MustParsePrefix("192.168.7.0/24"), netip.MustParseAddr("192.168.7.10")}}, nil
		},
		Dial: func(ctx context.Context, _, addr string) (net.Conn, error) {
			<-gate
			active++
			peak = max(peak, active)
			gate <- struct{}{}
			time.Sleep(time.Millisecond)
			<-gate
			active--
			gate <- struct{}{}
			if addr == "192.168.7.151:5555" {
				c1, c2 := net.Pipe()
				c2.Close()
				return c1, nil
			}
			return nil, errors.New("refused")
		},
	}
	got, err := s.Scan(context.Background())
	if err != nil || !slices.Equal(got, []string{"192.168.7.151:5555"}) {
		t.Fatalf("scan %v %v", got, err)
	}
	if peak > 4 || peak == 0 {
		t.Fatalf("peak concurrency %d, want 1..4", peak)
	}
}

func TestScanStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	s := Scanner{
		Concurrency: 1,
		Networks: func() ([]Network, error) {
			return []Network{{netip.MustParsePrefix("10.1.1.0/24"), netip.MustParseAddr("10.1.1.1")}}, nil
		},
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-gate
			calls++
			if calls == 3 {
				cancel()
			}
			gate <- struct{}{}
			return nil, errors.New("refused")
		},
	}
	if _, err := s.Scan(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if calls > 5 {
		t.Fatalf("%d dials after cancel", calls)
	}
}

func TestEveryThrottlesScans(t *testing.T) {
	runs := 0
	scan := Every(time.Hour, func(context.Context) ([]string, error) {
		runs++
		return []string{"192.168.1.151:5555"}, nil
	})
	first, _ := scan(context.Background())
	second, _ := scan(context.Background())
	if runs != 1 || len(first) != 1 || second != nil {
		t.Fatalf("runs=%d first=%v second=%v", runs, first, second)
	}
}
