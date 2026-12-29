package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	publicDialTimeout      = 30 * time.Second
	publicFallbackDelay    = 300 * time.Millisecond
	publicMaxParallelDials = 2
	publicAttemptTimeout   = 5 * time.Second
)

type publicOnlyDialer struct {
	resolver interface {
		LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	}
	dial        func(ctx context.Context, network, addr string) (net.Conn, error)
	proxyFor    func(*http.Request) (*url.URL, error)
	dialTimeout time.Duration
	// attemptTimeout cancels an in-flight dial that has run this long, but only if an address is still waiting to start; zero means no per-attempt bound.
	attemptTimeout time.Duration
	onLoopPass     func()
}

func newPublicOnlyDialer() *publicOnlyDialer {
	d := &net.Dialer{KeepAlive: 30 * time.Second}
	return &publicOnlyDialer{
		resolver:       net.DefaultResolver,
		dial:           d.DialContext,
		proxyFor:       http.ProxyFromEnvironment,
		dialTimeout:    publicDialTimeout,
		attemptTimeout: publicAttemptTimeout,
	}
}

type publicOnlyTransport struct {
	guard   *publicOnlyDialer
	direct  *http.Transport
	proxied *http.Transport
}

func (t *publicOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	pu, err := t.guard.proxyFor(req)
	if err != nil {
		return nil, err
	}
	if pu == nil {
		return t.direct.RoundTrip(req)
	}
	host, err := asciiHost(req.URL.Hostname())
	if err != nil {
		return nil, err
	}
	if _, err := t.guard.publicIPs(req.Context(), host); err != nil {
		return nil, err
	}
	if host != req.URL.Hostname() {
		req = req.Clone(req.Context())
		req.URL.Host = joinHostPort(host, req.URL.Port())
		req.Host = req.URL.Host
	}
	return t.proxied.RoundTrip(req)
}

func asciiHost(host string) (string, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			return idna.Lookup.ToASCII(host)
		}
	}
	return host, nil
}

func (g *publicOnlyDialer) transport(newTransport func() *http.Transport) *publicOnlyTransport {
	direct := newTransport()
	direct.Proxy = nil
	direct.DialContext = g.dialContext
	proxied := newTransport()
	proxied.Proxy = func(req *http.Request) (*url.URL, error) {
		pu, err := g.proxyFor(req)
		if err == nil && pu == nil {
			err = errors.New("livetv: no proxy for a request routed to the proxy transport")
		}
		return pu, err
	}
	proxied.DialContext = g.dial
	return &publicOnlyTransport{guard: g, direct: direct, proxied: proxied}
}

func (g *publicOnlyDialer) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := g.publicIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	ips = interleaveFamilies(ips)
	ctx, cancel := context.WithTimeout(ctx, g.dialTimeout)
	defer cancel()

	type result struct {
		idx  int
		conn net.Conn
		err  error
	}
	type attempt struct {
		cancel context.CancelFunc
		due    time.Time
	}
	active := map[int]*attempt{}
	results := make(chan result, len(ips))
	next, pending := 0, 0
	var staggerDue time.Time
	startNext := func() {
		idx, addr := next, net.JoinHostPort(ips[next].String(), port)
		next++
		pending++
		attemptCtx, cancelAttempt := context.WithCancel(ctx)
		now := time.Now()
		staggerDue = now.Add(publicFallbackDelay)
		a := &attempt{cancel: cancelAttempt}
		if g.attemptTimeout > 0 {
			a.due = now.Add(g.attemptTimeout)
		}
		active[idx] = a
		go func() {
			conn, err := g.dial(attemptCtx, network, addr)
			results <- result{idx, conn, err}
		}()
	}

	// Dialing is first-TCP-success, like Go's default dialer: a later address
	// that connects first and then fails HTTP or TLS is not retried on the
	// other address, and the TLS 1.2 retry may reach a different one.
	startNext()
	var firstErr error
	firstErrIdx := len(ips)
	for pending > 0 {
		if g.onLoopPass != nil {
			g.onLoopPass()
		}
		var stagger, expire <-chan time.Time
		var staggerTimer, expireTimer *time.Timer
		stopTimers := func() {
			if staggerTimer != nil {
				staggerTimer.Stop()
			}
			if expireTimer != nil {
				expireTimer.Stop()
			}
		}
		if next < len(ips) && pending < publicMaxParallelDials {
			staggerTimer = time.NewTimer(time.Until(staggerDue))
			stagger = staggerTimer.C
		}
		oldest := -1
		for idx, a := range active {
			if !a.due.IsZero() && (oldest < 0 || a.due.Before(active[oldest].due)) {
				oldest = idx
			}
		}
		if oldest >= 0 {
			expireTimer = time.NewTimer(time.Until(active[oldest].due))
			expire = expireTimer.C
		}
		select {
		case r := <-results:
			pending--
			if a := active[r.idx]; a != nil {
				a.cancel()
				delete(active, r.idx)
			}
			if r.err == nil {
				stopTimers()
				go func(pending int) {
					for ; pending > 0; pending-- {
						if late := <-results; late.conn != nil {
							late.conn.Close()
						}
					}
				}(pending)
				return r.conn, nil
			}
			if r.idx < firstErrIdx {
				firstErr, firstErrIdx = r.err, r.idx
			}
			if next < len(ips) && ctx.Err() == nil {
				startNext()
			}
		case <-stagger:
			if pending < publicMaxParallelDials {
				startNext()
			}
		case <-expire:
			a := active[oldest]
			a.due = time.Time{}
			if next < len(ips) && pending < publicMaxParallelDials && !time.Now().Before(staggerDue) {
				startNext()
			}
			if next < len(ips) {
				a.cancel()
			}
		}
		stopTimers()
	}
	return nil, firstErr
}

func (g *publicOnlyDialer) publicIPs(ctx context.Context, host string) ([]net.IP, error) {
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		addrs, err := g.resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("livetv: %s has no addresses", host)
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("livetv: %s resolves to non-public address %s", host, ip)
		}
	}
	return ips, nil
}

var nonPublicNets = []struct {
	prefix       netip.Prefix
	embeddedV4At int
}{
	{prefix: netip.MustParsePrefix("0.0.0.0/8")},
	{prefix: netip.MustParsePrefix("10.0.0.0/8")},
	{prefix: netip.MustParsePrefix("100.64.0.0/10")},
	{prefix: netip.MustParsePrefix("127.0.0.0/8")},
	{prefix: netip.MustParsePrefix("169.254.0.0/16")},
	{prefix: netip.MustParsePrefix("172.16.0.0/12")},
	{prefix: netip.MustParsePrefix("192.0.0.0/24")},
	{prefix: netip.MustParsePrefix("192.0.2.0/24")},
	{prefix: netip.MustParsePrefix("192.88.99.0/24")},
	{prefix: netip.MustParsePrefix("192.168.0.0/16")},
	{prefix: netip.MustParsePrefix("198.18.0.0/15")},
	{prefix: netip.MustParsePrefix("198.51.100.0/24")},
	{prefix: netip.MustParsePrefix("203.0.113.0/24")},
	{prefix: netip.MustParsePrefix("224.0.0.0/4")},
	{prefix: netip.MustParsePrefix("240.0.0.0/4")},
	{prefix: netip.MustParsePrefix("::/128")},
	{prefix: netip.MustParsePrefix("::1/128")},
	{prefix: netip.MustParsePrefix("64:ff9b::/96"), embeddedV4At: 12},
	{prefix: netip.MustParsePrefix("64:ff9b:1::/48")},
	{prefix: netip.MustParsePrefix("100::/64")},
	{prefix: netip.MustParsePrefix("100:0:0:1::/64")},
	{prefix: netip.MustParsePrefix("2001:2::/48")},
	{prefix: netip.MustParsePrefix("2001:10::/28")},
	{prefix: netip.MustParsePrefix("2001:db8::/32")},
	{prefix: netip.MustParsePrefix("2002::/16"), embeddedV4At: 2},
	{prefix: netip.MustParsePrefix("3fff::/20")},
	{prefix: netip.MustParsePrefix("5f00::/16")},
	{prefix: netip.MustParsePrefix("fc00::/7")},
	{prefix: netip.MustParsePrefix("fe80::/10")},
	{prefix: netip.MustParsePrefix("fec0::/10")},
	{prefix: netip.MustParsePrefix("ff00::/8")},
}

func isPublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return ok && isPublicAddr(addr.Unmap())
}

func isPublicAddr(addr netip.Addr) bool {
	for _, n := range nonPublicNets {
		if !n.prefix.Contains(addr) {
			continue
		}
		if n.embeddedV4At == 0 {
			return false
		}
		b := addr.As16()
		return isPublicAddr(netip.AddrFrom4([4]byte(b[n.embeddedV4At : n.embeddedV4At+4])))
	}
	return true
}

// interleaveFamilies keeps the first address, then alternates the other
// family and the first address's family, each in DNS order, so a stalled run
// of one family cannot occupy every dial slot ahead of the other. IPv4-mapped
// IPv6 addresses count as IPv4. A single-family list comes back unchanged.
func interleaveFamilies(ips []net.IP) []net.IP {
	if len(ips) < 3 {
		return ips
	}
	firstIsV4 := ips[0].To4() != nil
	var same, other []net.IP
	for _, ip := range ips {
		if (ip.To4() != nil) == firstIsV4 {
			same = append(same, ip)
		} else {
			other = append(other, ip)
		}
	}
	if len(other) == 0 {
		return ips
	}
	out := make([]net.IP, 0, len(ips))
	for i := 0; i < len(same) || i < len(other); i++ {
		if i < len(same) {
			out = append(out, same[i])
		}
		if i < len(other) {
			out = append(out, other[i])
		}
	}
	return out
}
