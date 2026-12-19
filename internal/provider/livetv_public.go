package provider

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type publicOnlyDialer struct {
	resolver interface {
		LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
	}
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	proxyFor func(*http.Request) (*url.URL, error)
	proxies  sync.Map
}

func newPublicOnlyDialer() *publicOnlyDialer {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &publicOnlyDialer{resolver: net.DefaultResolver, dial: d.DialContext, proxyFor: http.ProxyFromEnvironment}
}

func (g *publicOnlyDialer) proxy(req *http.Request) (*url.URL, error) {
	pu, err := g.proxyFor(req)
	if err != nil || pu == nil {
		return pu, err
	}
	if _, err := g.publicIPs(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
	g.proxies.Store(proxyDialAddr(pu), true)
	return pu, nil
}

func proxyDialAddr(pu *url.URL) string {
	if pu.Port() != "" {
		return pu.Host
	}
	port := "80"
	switch pu.Scheme {
	case "https":
		port = "443"
	case "socks5", "socks5h":
		port = "1080"
	}
	return net.JoinHostPort(pu.Hostname(), port)
}

func (g *publicOnlyDialer) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if _, ok := g.proxies.Load(addr); ok {
		return g.dial(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := g.publicIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := g.dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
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
