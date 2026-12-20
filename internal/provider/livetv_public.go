package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const publicDialTimeout = 30 * time.Second

type publicOnlyDialer struct {
	resolver interface {
		LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	}
	dial        func(ctx context.Context, network, addr string) (net.Conn, error)
	proxyFor    func(*http.Request) (*url.URL, error)
	dialTimeout time.Duration
}

func newPublicOnlyDialer() *publicOnlyDialer {
	d := &net.Dialer{KeepAlive: 30 * time.Second}
	return &publicOnlyDialer{
		resolver:    net.DefaultResolver,
		dial:        d.DialContext,
		proxyFor:    http.ProxyFromEnvironment,
		dialTimeout: publicDialTimeout,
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
	deadline := time.Now().Add(g.dialTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	var lastErr error
	for i, ip := range ips {
		attempt, cancel := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(ips)-i))
		conn, err := g.dial(attempt, network, net.JoinHostPort(ip.String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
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

var cgnatNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func isPublicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || cgnatNet.Contains(ip))
}
