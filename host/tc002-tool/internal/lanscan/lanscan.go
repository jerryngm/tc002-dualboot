// Package lanscan finds hosts on the local IPv4 networks that accept TCP
// connections on one port. The setup tools use it to find a TC002 whose
// DHCP lease changed across a restart: they scan for ADB (port 5555) and
// let the caller check each responder's identity.
//
// Only private (RFC 1918) networks of up, non-loopback interfaces are
// scanned, and at most the /24 around this computer's own address.
package lanscan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Defaults for Scanner.
const (
	DefaultPort        = 5555
	DefaultTimeout     = 400 * time.Millisecond
	DefaultConcurrency = 64
	// maxPrefixBits is the widest network scanned around a host address.
	maxPrefixBits = 24
)

// Network is one local network to scan: the prefix and this computer's own
// address in it, which the scan skips.
type Network struct {
	Prefix netip.Prefix
	Self   netip.Addr
}

// Scanner dials Port on every host of the local networks.
type Scanner struct {
	Port        int
	Timeout     time.Duration // per connection attempt
	Concurrency int
	// Dial and Networks default to net.Dialer and LocalNetworks; tests
	// replace them.
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	Networks func() ([]Network, error)
}

// Scan scans the local networks for ADB on port 5555 with the defaults.
func Scan(ctx context.Context) ([]string, error) {
	return Scanner{}.Scan(ctx)
}

// Scan returns host:port for every host that accepted a connection, in
// address order. It returns ctx.Err() when cancelled.
func (s Scanner) Scan(ctx context.Context) ([]string, error) {
	networks := s.Networks
	if networks == nil {
		networks = LocalNetworks
	}
	nets, err := networks()
	if err != nil {
		return nil, err
	}
	var hosts []netip.Addr
	for _, n := range nets {
		hosts = append(hosts, Hosts(n.Prefix, n.Self)...)
	}
	slices.SortFunc(hosts, func(a, b netip.Addr) int { return a.Compare(b) })
	hosts = slices.Compact(hosts)
	return s.ScanHosts(ctx, hosts)
}

// ScanHosts dials Port on each host with bounded concurrency and returns
// the responders as host:port in the order of hosts.
func (s Scanner) ScanHosts(ctx context.Context, hosts []netip.Addr) ([]string, error) {
	port := s.Port
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	workers := s.Concurrency
	if workers <= 0 {
		workers = DefaultConcurrency
	}
	dial := s.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	open := make([]bool, len(hosts))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(workers, len(hosts)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				dctx, cancel := context.WithTimeout(ctx, timeout)
				conn, err := dial(dctx, "tcp", net.JoinHostPort(hosts[i].String(), strconv.Itoa(port)))
				cancel()
				if err == nil {
					_ = conn.Close()
					open[i] = true
				}
			}
		}()
	}
feed:
	for i := range hosts {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var found []string
	for i, ok := range open {
		if ok {
			found = append(found, net.JoinHostPort(hosts[i].String(), strconv.Itoa(port)))
		}
	}
	return found, nil
}

// ErrNoNetwork reports that this computer has no private IPv4 network.
var ErrNoNetwork = errors.New("lanscan: no private IPv4 network on this computer")

// LocalNetworks returns the networks to scan for the up, non-loopback
// interfaces of this computer.
func LocalNetworks() ([]Network, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var prefixes []netip.Prefix
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			ones, bits := ipNet.Mask.Size()
			if bits == 0 {
				continue
			}
			ip = ip.Unmap()
			if ip.Is4() && bits == 128 {
				ones -= 96
			}
			prefixes = append(prefixes, netip.PrefixFrom(ip, ones))
		}
	}
	nets := Networks(prefixes)
	if len(nets) == 0 {
		return nil, ErrNoNetwork
	}
	return nets, nil
}

// Networks turns interface addresses (host address plus mask length) into
// the networks to scan: private IPv4 only, at most the /24 around the host
// address, each network once.
func Networks(ifaceAddrs []netip.Prefix) []Network {
	var out []Network
	for _, p := range ifaceAddrs {
		self := p.Addr().Unmap()
		if !p.IsValid() || !self.Is4() || !self.IsPrivate() || self.IsLoopback() {
			continue
		}
		bits := max(p.Bits(), maxPrefixBits)
		prefix := netip.PrefixFrom(self, bits).Masked()
		if slices.ContainsFunc(out, func(n Network) bool { return n.Prefix == prefix }) {
			continue
		}
		out = append(out, Network{Prefix: prefix, Self: self})
	}
	return out
}

// Hosts lists the host addresses of p except self. The network and
// broadcast addresses are skipped for prefixes of /30 and wider.
func Hosts(p netip.Prefix, self netip.Addr) []netip.Addr {
	p = p.Masked()
	if !p.IsValid() || !p.Addr().Is4() || p.Bits() < maxPrefixBits {
		return nil
	}
	first := p.Addr()
	size := 1 << (32 - p.Bits())
	var out []netip.Addr
	a := first
	for i := range size {
		skip := a == self || (size >= 4 && (i == 0 || i == size-1))
		if !skip {
			out = append(out, a)
		}
		a = a.Next()
	}
	return out
}

// Every limits scan to one run per interval: calls in between return no
// addresses. The first call scans. Safe for concurrent use.
func Every(interval time.Duration, scan func(context.Context) ([]string, error)) func(context.Context) ([]string, error) {
	var mu sync.Mutex
	var last time.Time
	return func(ctx context.Context) ([]string, error) {
		mu.Lock()
		if !last.IsZero() && time.Since(last) < interval {
			mu.Unlock()
			return nil, nil
		}
		last = time.Now()
		mu.Unlock()
		return scan(ctx)
	}
}
