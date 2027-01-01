package httputil

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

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
	{prefix: netip.MustParsePrefix("::/96")},
	{prefix: netip.MustParsePrefix("::ffff:0:0:0/96")},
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

func BlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return true
	}
	for _, n := range nonPublicNets {
		if !n.prefix.Contains(addr) {
			continue
		}
		if n.embeddedV4At == 0 {
			return true
		}
		b := addr.As16()
		return BlockedAddr(netip.AddrFrom4([4]byte(b[n.embeddedV4At : n.embeddedV4At+4])))
	}
	return false
}

func CheckPublicHost(u *url.URL) error {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("refusing URL %q with no host", u.Redacted())
	}
	if name := strings.TrimSuffix(host, "."); name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return fmt.Errorf("refusing local host %q", host)
	}
	if strings.Contains(host, "%") {
		return fmt.Errorf("refusing scoped host %q", host)
	}
	if MalformedIPv4(host) {
		return fmt.Errorf("refusing malformed IPv4 address %q", host)
	}
	if a, err := netip.ParseAddr(host); err == nil && BlockedAddr(a) {
		return fmt.Errorf("refusing local host %q", host)
	}
	return nil
}

func PublicRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	switch req.URL.Scheme {
	case "http", "https":
	default:
		return fmt.Errorf("refusing redirect to scheme %q", req.URL.Scheme)
	}
	if req.URL.Scheme == "http" {
		for _, prev := range via {
			if prev.URL.Scheme == "https" {
				return fmt.Errorf("refusing redirect from https to %s", req.URL.Redacted())
			}
		}
	}
	return CheckPublicHost(req.URL)
}

type PublicGuard struct {
	Lookup   func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	Proxy    func(*http.Request) (*url.URL, error)
	TLSRoots *x509.CertPool
}

func (g PublicGuard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if g.Lookup == nil && g.Dial == nil {
		return (&net.Dialer{Timeout: 10 * time.Second, Control: refuseBlocked}).DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := g.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	dial := g.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	var lastErr error = fmt.Errorf("no address for %q", host)
	for _, a := range addrs {
		if a.Zone() != "" || BlockedAddr(a) {
			lastErr = fmt.Errorf("refusing local host %q (%s)", host, a)
			continue
		}
		conn, err := dial(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (g PublicGuard) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if g.Lookup != nil {
		return g.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (g PublicGuard) checkResolvesPublic(ctx context.Context, u *url.URL) error {
	if err := CheckPublicHost(u); err != nil {
		return err
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	addrs, err := g.lookup(ctx, host)
	if err != nil {
		return fmt.Errorf("resolving %q before using the proxy: %w", host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("no address for %q", host)
	}
	for _, a := range addrs {
		if a.Zone() != "" || BlockedAddr(a) {
			return fmt.Errorf("refusing local host %q (%s)", host, a)
		}
	}
	return nil
}

func refuseBlocked(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if a := ap.Addr(); a.Zone() != "" || BlockedAddr(a) {
		return fmt.Errorf("refusing local address %s", a)
	}
	return nil
}

func (g PublicGuard) Transport() http.RoundTripper {
	proxy := g.Proxy
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: g.TLSRoots}
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	direct.DialContext = g.DialContext
	direct.TLSClientConfig = tlsConfig.Clone()
	proxied := http.DefaultTransport.(*http.Transport).Clone()
	proxied.Proxy = func(req *http.Request) (*url.URL, error) {
		u, err := proxy(req)
		if err == nil && u == nil {
			err = errors.New("no proxy for a request routed to the proxy transport")
		}
		return u, err
	}
	proxied.TLSClientConfig = tlsConfig.Clone()
	return publicRouter{direct: direct, proxied: proxied, proxy: proxy, guard: g}
}

type publicRouter struct {
	direct, proxied *http.Transport
	proxy           func(*http.Request) (*url.URL, error)
	guard           PublicGuard
}

func (r publicRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	ascii, err := WithASCIIHost(req)
	if err != nil {
		return nil, closeBody(req, err)
	}
	req = ascii
	u, err := r.proxy(req)
	if err != nil {
		return nil, closeBody(req, err)
	}
	if u == nil {
		if err := CheckPublicHost(req.URL); err != nil {
			return nil, closeBody(req, err)
		}
		return r.direct.RoundTrip(req)
	}
	if err := r.guard.checkResolvesPublic(req.Context(), req.URL); err != nil {
		return nil, closeBody(req, err)
	}
	return r.proxied.RoundTrip(req)
}

func closeBody(req *http.Request, err error) error {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return err
}

func (g PublicGuard) Client() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: g.Transport(), CheckRedirect: PublicRedirect}
}

func NewPublicClient() *http.Client {
	return PublicGuard{}.Client()
}
