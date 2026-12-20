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

const (
	publicDialTimeout   = 30 * time.Second
	publicFallbackDelay = 300 * time.Millisecond
)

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
	ctx, cancel := context.WithTimeout(ctx, g.dialTimeout)
	defer cancel()

	type result struct {
		conn net.Conn
		err  error
	}
	results := make(chan result, len(ips))
	next, pending := 0, 0
	startNext := func() {
		addr := net.JoinHostPort(ips[next].String(), port)
		next++
		pending++
		go func() {
			conn, err := g.dial(ctx, network, addr)
			results <- result{conn, err}
		}()
	}

	startNext()
	var firstErr error
	for pending > 0 {
		var stagger <-chan time.Time
		var timer *time.Timer
		if next < len(ips) {
			timer = time.NewTimer(publicFallbackDelay)
			stagger = timer.C
		}
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				if timer != nil {
					timer.Stop()
				}
				go func(pending int) {
					for ; pending > 0; pending-- {
						if late := <-results; late.conn != nil {
							late.conn.Close()
						}
					}
				}(pending)
				return r.conn, nil
			}
			if firstErr == nil {
				firstErr = r.err
			}
			if next < len(ips) && ctx.Err() == nil {
				startNext()
			}
		case <-stagger:
			startNext()
		}
		if timer != nil {
			timer.Stop()
		}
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

var cgnatNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func isPublicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || cgnatNet.Contains(ip))
}
