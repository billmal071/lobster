package provider

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"lobster/internal/httputil"
)

const publicTestPlaylist = "#EXTM3U\n#EXTINF:-1,Public\nhttp://example.invalid/1.m3u8\n"

func TestNewLiveTVWithConfiguredRefusesUnconfiguredLoopbackPlaylist(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	defer srv.Close()
	src := srv.URL + "/list.m3u"

	p := NewLiveTVWithConfigured([]string{src}, nil)
	if err := p.LoadContext(context.Background()); err == nil {
		t.Fatalf("LoadContext loaded catalog playlist %s on loopback, want it refused", src)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("loopback server got %d requests, want 0", n)
	}
}

func TestNewLiveTVWithConfiguredFetchesConfiguredLoopbackPlaylist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	defer srv.Close()
	src := srv.URL + "/list.m3u"

	p := NewLiveTVWithConfigured([]string{src}, []string{src})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("LoadContext on a configured LAN playlist: %v", err)
	}
	if got := len(p.AllChannels()); got != 1 {
		t.Fatalf("channels = %d, want 1", got)
	}
}

type fakeResolver map[string][]string

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errors.New("no such host " + host)
	}
	var out []net.IPAddr
	for _, s := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out, nil
}

type recordingDialer struct {
	target string
	mu     sync.Mutex
	addrs  []string
}

func (d *recordingDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, addr)
	d.mu.Unlock()
	var nd net.Dialer
	return nd.DialContext(ctx, network, d.target)
}

func (d *recordingDialer) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

func newGuardedTestClient(t *testing.T, h http.Handler, res fakeResolver, proxy func(*http.Request) (*url.URL, error)) (*http.Client, *recordingDialer) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	d := &recordingDialer{target: srv.Listener.Addr().String()}
	if proxy == nil {
		proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	g := &publicOnlyDialer{resolver: res, dial: d.dial, proxyFor: proxy, dialTimeout: publicDialTimeout}
	return liveTVHTTPClient(tls.VersionTLS13, g), d
}

var guardTestResolver = fakeResolver{
	"pub.example":      {"93.184.216.34"},
	"pub6.example":     {"2606:2800:220:1:248:1893:25c8:1946"},
	"loop.example":     {"127.0.0.1"},
	"loop6.example":    {"::1"},
	"mapped.example":   {"::ffff:127.0.0.1"},
	"ten.example":      {"10.0.0.5"},
	"oneseven.example": {"172.16.3.4"},
	"lan.example":      {"192.168.1.10"},
	"ula.example":      {"fd00::1"},
	"meta.example":     {"169.254.169.254"},
	"ll6.example":      {"fe80::1"},
	"cgnat.example":    {"100.64.0.1"},
	"zero.example":     {"0.0.0.0"},
	"zero6.example":    {"::"},
	"mixed.example":    {"93.184.216.34", "10.0.0.5"},
	"proxy.example":    {"127.0.0.1"},
}

func TestLiveTVPublicOnlyClientRefusesNonPublicAddresses(t *testing.T) {
	for _, host := range []string{
		"loop.example", "loop6.example", "mapped.example",
		"ten.example", "oneseven.example", "lan.example", "ula.example",
		"meta.example", "ll6.example", "cgnat.example",
		"zero.example", "zero6.example", "mixed.example",
		"127.0.0.1", "[::1]", "10.1.2.3", "169.254.169.254",
	} {
		c, d := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(publicTestPlaylist))
		}), guardTestResolver, nil)
		resp, err := c.Get("http://" + host + "/list.m3u")
		if err == nil {
			resp.Body.Close()
			t.Errorf("GET %s succeeded, want it refused", host)
			continue
		}
		if got := d.dialed(); len(got) != 0 {
			t.Errorf("GET %s dialed %v, want no dial", host, got)
		}
	}
}

func TestLiveTVPublicOnlyClientFetchesPublicHosts(t *testing.T) {
	for _, tc := range []struct{ host, dialed string }{
		{"pub.example", "93.184.216.34:80"},
		{"pub6.example", "[2606:2800:220:1:248:1893:25c8:1946]:80"},
		{"93.184.216.34", "93.184.216.34:80"},
	} {
		c, d := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(publicTestPlaylist))
		}), guardTestResolver, nil)
		resp, err := c.Get("http://" + tc.host + "/list.m3u")
		if err != nil {
			t.Errorf("GET %s: %v", tc.host, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", tc.host, resp.StatusCode)
		}
		if got := d.dialed(); len(got) != 1 || got[0] != tc.dialed {
			t.Errorf("GET %s dialed %v, want [%s]", tc.host, got, tc.dialed)
		}
	}
}

func TestLiveTVPublicOnlyClientRefusesRedirectToPrivateHost(t *testing.T) {
	c, d := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "pub.example" {
			http.Redirect(w, r, "http://lan.example/list.m3u", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(publicTestPlaylist))
	}), guardTestResolver, nil)
	resp, err := c.Get("http://pub.example/list.m3u")
	if err == nil {
		resp.Body.Close()
		t.Fatal("redirect to lan.example was followed, want it refused")
	}
	if got := d.dialed(); len(got) != 1 || got[0] != "93.184.216.34:80" {
		t.Fatalf("dialed %v, want only the public host", got)
	}
}

func TestLiveTVPublicOnlyClientChecksTargetBehindEnvProxy(t *testing.T) {
	proxyURL, _ := url.Parse("http://proxy.example:3128")
	proxy := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	})

	c, d := newGuardedTestClient(t, h, guardTestResolver, proxy)
	resp, err := c.Get("http://pub.example/list.m3u")
	if err != nil {
		t.Fatalf("GET via proxy: %v", err)
	}
	resp.Body.Close()
	if got := d.dialed(); len(got) != 1 || got[0] != "proxy.example:3128" {
		t.Fatalf("dialed %v, want the proxy", got)
	}

	c, d = newGuardedTestClient(t, h, guardTestResolver, proxy)
	resp, err = c.Get("http://lan.example/list.m3u")
	if err == nil {
		resp.Body.Close()
		t.Fatal("GET lan.example via proxy succeeded, want it refused")
	}
	if !strings.Contains(err.Error(), "lan.example") {
		t.Errorf("error %q does not name the refused host", err)
	}
	if got := d.dialed(); len(got) != 0 {
		t.Fatalf("dialed %v, want no dial", got)
	}
}

func TestLiveTVPublicOnlyClientRefusesDirectRequestToAProxyItUsedBefore(t *testing.T) {
	proxyURL, _ := url.Parse("http://proxy.example:3128")
	proxy := func(r *http.Request) (*url.URL, error) {
		if r.URL.Hostname() == "proxy.example" {
			return nil, nil
		}
		return proxyURL, nil
	}
	c, d := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}), guardTestResolver, proxy)
	resp, err := c.Get("http://pub.example/list.m3u")
	if err != nil {
		t.Fatalf("GET via proxy: %v", err)
	}
	resp.Body.Close()

	resp, err = c.Get("http://proxy.example:3128/list.m3u")
	if err == nil {
		resp.Body.Close()
		t.Fatal("direct GET to the loopback proxy address succeeded, want it refused")
	}
	if got := d.dialed(); len(got) != 1 {
		t.Fatalf("dialed %v, want only the proxied request's dial", got)
	}
}

func TestLiveTVPublicOnlyClientMovesPastAStalledAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var nd net.Dialer
		return nd.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: 400 * time.Millisecond,
	}
	c := liveTVHTTPClient(tls.VersionTLS13, g)
	c.Timeout = 2 * time.Second
	resp, err := c.Get("http://two.example/list.m3u")
	if err != nil {
		t.Fatalf("GET with a stalled first address: %v", err)
	}
	resp.Body.Close()
}

func TestPublicOnlyDialGivesTheSecondAddressATurnWithinTheCallerBudget(t *testing.T) {
	var second atomic.Bool
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		second.Store(true)
		c1, c2 := net.Pipe()
		t.Cleanup(func() { c1.Close(); c2.Close() })
		return c1, nil
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	budget := LiveLoadBudget / 30
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	start := time.Now()
	conn, err := g.dialContext(ctx, "tcp", "two.example:80")
	if err != nil {
		t.Fatalf("dial with a black-holed first address and a %v budget: %v (second dialed: %v)", budget, err, second.Load())
	}
	conn.Close()
	if took := time.Since(start); took >= budget {
		t.Fatalf("dial took %v, want under the %v budget", took, budget)
	}
}

func TestLiveTVPublicOnlyClientReachesTheSecondAddressWithinTheRequestBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var nd net.Dialer
		return nd.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://two.example/list.m3u", nil)
	resp, err := liveTVHTTPClient(tls.VersionTLS13, g).Do(req)
	if err != nil {
		t.Fatalf("GET with a black-holed first address and a 2s request budget: %v", err)
	}
	resp.Body.Close()
}

func TestPublicOnlyDialDoesNotCancelTheFirstAddressWhenTheNextOneStarts(t *testing.T) {
	first, _ := net.Pipe()
	t.Cleanup(func() { first.Close() })
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			select {
			case <-time.After(3 * publicFallbackDelay):
				return first, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	conn, err := g.dialContext(context.Background(), "tcp", "two.example:80")
	if err != nil {
		t.Fatalf("dial with a slow first address and a black-holed second: %v", err)
	}
	if conn != first {
		t.Fatalf("dial returned %v, want the first address's connection", conn)
	}
}

func TestPublicOnlyDialReportsTheFirstAddressErrorWhenEveryAddressFails(t *testing.T) {
	refused := errors.New("connection refused")
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			return nil, refused
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicFallbackDelay,
	}
	_, err := g.dialContext(context.Background(), "tcp", "two.example:80")
	if !errors.Is(err, refused) {
		t.Fatalf("dial error = %v, want the first address's %q", err, refused)
	}
}

func TestPublicOnlyDialClosesTheConnectionsThatLoseTheRace(t *testing.T) {
	type pipe struct{ local, remote net.Conn }
	var mu sync.Mutex
	var pipes []pipe
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		delay := 2 * publicFallbackDelay
		if strings.HasPrefix(addr, "93.") {
			delay = publicFallbackDelay / 2
		}
		time.Sleep(delay)
		local, remote := net.Pipe()
		mu.Lock()
		pipes = append(pipes, pipe{local, remote})
		mu.Unlock()
		return local, nil
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	conn, err := g.dialContext(context.Background(), "tcp", "two.example:80")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	time.Sleep(4 * publicFallbackDelay)
	mu.Lock()
	defer mu.Unlock()
	if len(pipes) != 2 {
		t.Fatalf("dialed %d addresses, want both", len(pipes))
	}
	for _, p := range pipes {
		if p.local == conn {
			continue
		}
		_ = p.remote.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := p.remote.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("losing connection read = %v, want EOF from a closed connection", err)
		}
	}
}

func TestLiveTVPublicOnlyClientChecksAUnicodeHostBehindEnvProxy(t *testing.T) {
	proxyURL, _ := url.Parse("http://proxy.example:3128")
	proxy := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	})
	res := fakeResolver{
		"xn--bcher-kva.example":  {"93.184.216.34"},
		"xn--priv-epa.example":   {"10.0.0.5"},
		"xn--tsh.example":        {"93.184.216.34"},
		"xn---bcher-4ya.example": {"93.184.216.34"},
	}

	c, d := newGuardedTestClient(t, h, res, proxy)
	resp, err := c.Get("http://bücher.example/list.m3u")
	if err != nil {
		t.Fatalf("GET a public Unicode host via proxy: %v", err)
	}
	resp.Body.Close()
	if got := d.dialed(); len(got) != 1 || got[0] != "proxy.example:3128" {
		t.Fatalf("dialed %v, want the proxy", got)
	}

	for _, host := range []string{"privé.example", "⒈.example", "-bücher.example"} {
		c, d := newGuardedTestClient(t, h, res, proxy)
		resp, err := c.Get("http://" + host + "/list.m3u")
		if err == nil {
			resp.Body.Close()
			t.Errorf("GET %s via proxy succeeded, want it refused", host)
			continue
		}
		if got := d.dialed(); len(got) != 0 {
			t.Errorf("GET %s dialed %v, want no dial", host, got)
		}
	}
}

func TestNewLiveTVWithConfiguredMatchesSchemeAndHostCaseInsensitively(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	src := fmt.Sprintf("http://localhost:%d/list.m3u", port)

	for _, configured := range []string{
		fmt.Sprintf("HTTP://localhost:%d/list.m3u", port),
		fmt.Sprintf("http://LocalHost:%d/list.m3u", port),
		fmt.Sprintf("Http://LOCALHOST:%d/list.m3u", port),
	} {
		p := NewLiveTVWithConfigured([]string{src}, []string{configured})
		if err := p.LoadContext(context.Background()); err != nil {
			t.Fatalf("configured %s, source %s: %v", configured, src, err)
		}
	}
}

func TestNewLiveTVWithConfiguredFetchesAnUpperCaseSchemeOverHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	defer srv.Close()
	src := "HTTP://" + strings.TrimPrefix(srv.URL, "http://") + "/list.m3u"

	p := NewLiveTVWithConfigured([]string{src}, []string{src})
	if err := p.LoadContext(context.Background()); err != nil {
		t.Fatalf("LoadContext on configured %s: %v", src, err)
	}
}

func TestNewLiveTVWithConfiguredKeepsPathCaseInTheSourceIdentity(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(publicTestPlaylist))
	}))
	defer srv.Close()

	p := NewLiveTVWithConfigured([]string{srv.URL + "/list.m3u"}, []string{srv.URL + "/LIST.m3u"})
	if err := p.LoadContext(context.Background()); err == nil {
		t.Fatal("LoadContext fetched an unconfigured loopback path, want it refused")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("loopback server got %d requests, want 0", n)
	}
}

func TestIsPublicIPRefusesEverySpecialPurposeRange(t *testing.T) {
	for _, tc := range []struct {
		addr   string
		public bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"93.184.216.34", true},
		{"2606:4700:4700::1111", true},
		{"0.1.2.3", false},
		{"0.0.0.0", false},
		{"10.0.0.1", false},
		{"100.64.0.1", false},
		{"100.127.255.255", false},
		{"100.128.0.0", true},
		{"127.0.0.1", false},
		{"169.254.169.254", false},
		{"172.16.0.1", false},
		{"172.32.0.0", true},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"192.88.99.1", false},
		{"192.168.1.1", false},
		{"198.17.255.255", true},
		{"198.18.0.0", false},
		{"198.18.0.1", false},
		{"198.19.255.255", false},
		{"198.20.0.0", true},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"::ffff:8.8.8.8", true},
		{"::ffff:127.0.0.1", false},
		{"::ffff:198.18.0.1", false},
		{"64:ff9b::808:808", true},
		{"64:ff9b::a00:1", false},
		{"64:ff9b::c612:1", false},
		{"64:ff9b:1::1", false},
		{"100::1", false},
		{"100:0:0:1::1", false},
		{"2001:2::1", false},
		{"2001:db8::1", false},
		{"2001:10::1", false},
		{"2002:808:808::1", true},
		{"2002:a00:1::1", false},
		{"2002:7f00:1::1", false},
		{"2002:c0a8:101::1", false},
		{"2002:808:a00:1::1", true},
		{"2002:a00:808:808::1", false},
		{"64:ff9b::c0a8:101", false},
		{"64:ff9b::101:101", true},
		{"3fff::1", false},
		{"5f00::1", false},
		{"fc00::1", false},
		{"fd00::1", false},
		{"fe80::1", false},
		{"fec0::1", false},
		{"ff02::1", false},
	} {
		ip := net.ParseIP(tc.addr)
		if ip == nil {
			t.Fatalf("bad test address %q", tc.addr)
		}
		if got := isPublicIP(ip); got != tc.public {
			t.Errorf("isPublicIP(%s) = %v, want %v", tc.addr, got, tc.public)
		}
	}
}

func TestIsPublicIPAcceptsTheNeighboursOfEverySpecialPurposeRange(t *testing.T) {
	for _, addr := range []string{
		"1.0.0.0",
		"9.255.255.255",
		"11.0.0.0",
		"100.63.255.255",
		"126.255.255.255",
		"128.0.0.0",
		"169.253.255.255",
		"169.255.0.0",
		"172.15.255.255",
		"191.255.255.255",
		"192.0.1.1",
		"192.0.1.255",
		"192.0.3.0",
		"192.88.98.255",
		"192.88.100.0",
		"192.167.255.255",
		"192.169.0.0",
		"198.51.99.255",
		"198.51.101.1",
		"203.0.112.255",
		"203.0.114.1",
		"223.255.255.255",
		"64:ff9a:ffff:ffff:ffff:ffff:ffff:ffff",
		"64:ff9b::1:0:0",
		"64:ff9b:0:ffff:ffff:ffff:ffff:ffff",
		"64:ff9b:2::1",
		"ff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"100:0:0:2::1",
		"2001:1::1",
		"2001:3::1",
		"2001:20::1",
		"2001:4860:4860::8888",
		"2001:db7:ffff:ffff:ffff:ffff:ffff:ffff",
		"2001:db9::1",
		"2001:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"2003::1",
		"3ffe:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"3fff:1000::1",
		"5eff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"5f01::1",
		"fbff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fe00::1",
		"fe7f:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
	} {
		ip := net.ParseIP(addr)
		if ip == nil {
			t.Fatalf("bad test address %q", addr)
		}
		if !isPublicIP(ip) {
			t.Errorf("isPublicIP(%s) = false, want true", addr)
		}
	}
}

func TestPublicOnlyDialReportsTheEarliestAddressErrorWhenALaterOneFailsFirst(t *testing.T) {
	firstErr := errors.New("first address: connection reset")
	secondErr := errors.New("second address: connection refused")
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			time.Sleep(3 * publicFallbackDelay)
			return nil, firstErr
		}
		return nil, secondErr
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"two.example": {"2606:2800:220:1:248:1893:25c8:1946", "93.184.216.34"}},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	_, err := g.dialContext(context.Background(), "tcp", "two.example:80")
	if !errors.Is(err, firstErr) {
		t.Fatalf("dial error = %v, want the first address's %q", err, firstErr)
	}
}

func TestPublicOnlyDialKeepsAtMostTwoDialsInFlightAndStillReachesALaterAddress(t *testing.T) {
	var addrs []string
	for i := 1; i <= 50; i++ {
		addrs = append(addrs, fmt.Sprintf("93.184.216.%d", i))
	}
	var inFlight, peak atomic.Int32
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if addr == "93.184.216.1:80" || addr == "93.184.216.2:80" {
			select {
			case <-time.After(4 * publicFallbackDelay):
				return nil, errors.New("refused")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		c, _ := net.Pipe()
		t.Cleanup(func() { c.Close() })
		return c, nil
	}
	g := &publicOnlyDialer{
		resolver:    fakeResolver{"many.example": addrs},
		dial:        dial,
		proxyFor:    func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout: publicDialTimeout,
	}
	conn, err := g.dialContext(context.Background(), "tcp", "many.example:80")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if conn == nil {
		t.Fatal("dial returned no connection although later addresses succeed")
	}
	if got := peak.Load(); got > 2 {
		t.Fatalf("peak in-flight dials = %d, want <= 2", got)
	}
}

func TestPublicOnlyDialReachesALaterAddressWhenBothInFlightDialsStall(t *testing.T) {
	var addrs []string
	for i := 1; i <= 50; i++ {
		addrs = append(addrs, fmt.Sprintf("93.184.216.%d", i))
	}
	var inFlight, peak atomic.Int32
	var winner atomic.Value
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if addr == "93.184.216.1:80" || addr == "93.184.216.2:80" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		winner.Store(addr)
		c, _ := net.Pipe()
		t.Cleanup(func() { c.Close() })
		return c, nil
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"stall.example": addrs},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    5 * time.Second,
		attemptTimeout: 800 * time.Millisecond,
	}
	start := time.Now()
	conn, err := g.dialContext(context.Background(), "tcp", "stall.example:80")
	if err != nil {
		t.Fatalf("dial with two stalled addresses ahead of a working one: %v", err)
	}
	if conn == nil || winner.Load() == "93.184.216.1:80" || winner.Load() == "93.184.216.2:80" {
		t.Fatalf("connected via %v, want a later address", winner.Load())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v, want well under the %v overall deadline", d, g.dialTimeout)
	}
	if got := peak.Load(); got != 2 {
		t.Fatalf("peak in-flight dials = %d, want exactly 2: both stalled dials overlap and the cap holds", got)
	}
}

func TestInterleaveFamiliesAlternatesAfterTheFirstAddressAndKeepsDNSOrder(t *testing.T) {
	ips := func(ss ...string) []net.IP {
		var out []net.IP
		for _, s := range ss {
			out = append(out, net.ParseIP(s))
		}
		return out
	}
	str := func(in []net.IP) []string {
		var out []string
		for _, ip := range in {
			out = append(out, ip.String())
		}
		return out
	}
	cases := []struct {
		name     string
		in, want []string
	}{
		{"single family keeps order", []string{"93.184.216.3", "93.184.216.1", "93.184.216.2"}, []string{"93.184.216.3", "93.184.216.1", "93.184.216.2"}},
		{"v6 first", []string{"2606:2800::1", "2606:2800::2", "2606:2800::3", "93.184.216.1", "93.184.216.2"},
			[]string{"2606:2800::1", "93.184.216.1", "2606:2800::2", "93.184.216.2", "2606:2800::3"}},
		{"v4 first", []string{"93.184.216.1", "93.184.216.2", "2606:2800::1"},
			[]string{"93.184.216.1", "2606:2800::1", "93.184.216.2"}},
		{"v4-mapped v6 counts as v4", []string{"2606:2800::1", "2606:2800::2", "::ffff:93.184.216.1"},
			[]string{"2606:2800::1", "93.184.216.1", "2606:2800::2"}},
		{"single address", []string{"93.184.216.1"}, []string{"93.184.216.1"}},
	}
	for _, tc := range cases {
		if got := str(interleaveFamilies(ips(tc.in...))); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPublicOnlyDialReachesTheOtherFamilyBeforeAThirdStalledAddress(t *testing.T) {
	var inFlight, peak atomic.Int32
	var winner atomic.Value
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if strings.HasPrefix(addr, "[2606:") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		winner.Store(addr)
		c, _ := net.Pipe()
		t.Cleanup(func() { c.Close() })
		return c, nil
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"dual.example": {"2606:2800::1", "2606:2800::2", "2606:2800::3", "93.184.216.1"}},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    10 * time.Second,
		attemptTimeout: 3 * time.Second,
	}
	start := time.Now()
	conn, err := g.dialContext(context.Background(), "tcp", "dual.example:80")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if conn == nil || winner.Load() != "93.184.216.1:80" {
		t.Fatalf("connected via %v, want the IPv4 address", winner.Load())
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("took %v, want the IPv4 address tried after one stagger, not after the IPv6 attempts time out", d)
	}
	if got := peak.Load(); got > 2 {
		t.Fatalf("peak in-flight dials = %d, want <= 2", got)
	}
}

func TestPublicOnlyDialLetsTheLastAddressUseTheWholeDeadline(t *testing.T) {
	const attempt = 100 * time.Millisecond
	conn, _ := net.Pipe()
	t.Cleanup(func() { conn.Close() })
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "93.184.216.1:80" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		select {
		case <-time.After(3 * attempt):
			return conn, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"last.example": {"93.184.216.1", "93.184.216.2"}},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    5 * time.Second,
		attemptTimeout: attempt,
	}
	got, err := g.dialContext(context.Background(), "tcp", "last.example:80")
	if err != nil {
		t.Fatalf("the last address connecting after %v was cut off: %v", 3*attempt, err)
	}
	if got != conn {
		t.Fatal("dial returned a different connection than the last address's")
	}
}

func TestPublicOnlyDialDoesNotCutAnAttemptWhenNoAddressIsLeftToStart(t *testing.T) {
	const attempt = 500 * time.Millisecond
	conn, _ := net.Pipe()
	t.Cleanup(func() { conn.Close() })
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "93.184.216.1:80" {
			return nil, errors.New("refused")
		}
		select {
		case <-time.After(800 * time.Millisecond):
			return conn, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"slow.example": {"93.184.216.1", "93.184.216.2", "93.184.216.3"}},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    5 * time.Second,
		attemptTimeout: attempt,
	}
	got, err := g.dialContext(context.Background(), "tcp", "slow.example:80")
	if err != nil {
		t.Fatalf("the first address was cut off although the other two had already failed: %v", err)
	}
	if got != conn {
		t.Fatal("dial returned a different connection than the first address's")
	}
}

func TestPublicOnlyDialStartsADueAddressBeforeCuttingTheAttemptThatIsDueAtTheSameInstant(t *testing.T) {
	conn, _ := net.Pipe()
	t.Cleanup(func() { conn.Close() })
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "93.184.216.1:80" {
			select {
			case <-time.After(publicFallbackDelay + 100*time.Millisecond):
				return conn, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"tie.example": {"93.184.216.1", "93.184.216.2"}},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    5 * time.Second,
		attemptTimeout: publicFallbackDelay,
	}
	got, err := g.dialContext(context.Background(), "tcp", "tie.example:80")
	if err != nil {
		t.Fatalf("the first address was cut at the instant the last address was due to start: %v", err)
	}
	if got != conn {
		t.Fatal("dial returned a different connection than the first address's")
	}
}

func TestPublicOnlyDialDoesNotSpinWhileBothDialSlotsAreOccupied(t *testing.T) {
	var passes atomic.Int64
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	g := &publicOnlyDialer{
		resolver:       fakeResolver{"spin.example": {"93.184.216.1", "93.184.216.2", "93.184.216.3"}},
		dial:           dial,
		proxyFor:       func(*http.Request) (*url.URL, error) { return nil, nil },
		dialTimeout:    1200 * time.Millisecond,
		attemptTimeout: 1500 * time.Millisecond,
		onLoopPass:     func() { passes.Add(1) },
	}
	_, _ = g.dialContext(context.Background(), "tcp", "spin.example:80")
	if n := passes.Load(); n > 50 {
		t.Fatalf("dial loop ran %d passes while two stalled dials held both slots, want a handful", n)
	}
}

func TestLiveSourceKeyFollowsTheHostTheTransportDials(t *testing.T) {
	asciiHostOf := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		h, err := httputil.ASCIIHost(u.Hostname())
		if err != nil {
			t.Fatalf("asciiHost(%q): %v", u.Hostname(), err)
		}
		return strings.ToLower(h)
	}
	pairs := [][2]string{
		{"https://İ.example/list.m3u", "https://i.example/list.m3u"},
		{"https://straße.example/list.m3u", "https://strasse.example/list.m3u"},
		{"https://ｅxample.com/list.m3u", "https://example.com/list.m3u"},
		{"https://MÜNCHEN.example/list.m3u", "https://münchen.example/list.m3u"},
		{"https://LAN.example:8080/list.m3u", "https://lan.example:8080/list.m3u"},
		{"https://lan.example./list.m3u", "https://lan.example/list.m3u"},
	}
	for _, p := range pairs {
		same := asciiHostOf(p[0]) == asciiHostOf(p[1])
		if got := LiveSourceKey(p[0]) == LiveSourceKey(p[1]); got != same {
			t.Errorf("LiveSourceKey(%q) == LiveSourceKey(%q) is %v, but the hosts the transport dials are equal: %v", p[0], p[1], got, same)
		}
	}
	if LiveSourceKey("https://LAN.example/List.M3U?A=b") != "https://lan.example/List.M3U?A=b" {
		t.Errorf("ASCII host key changed: %q", LiveSourceKey("https://LAN.example/List.M3U?A=b"))
	}
	if a, b := LiveSourceKey("https://lan.example/a.m3u"), LiveSourceKey("https://lan.example/A.m3u"); a == b {
		t.Error("path case must stay part of the key")
	}
}

func TestLiveSourceKeyKeepsThePortOfANonASCIIHost(t *testing.T) {
	if a, b := LiveSourceKey("https://İ.example:8080/l.m3u"), LiveSourceKey("https://İ.example:9090/l.m3u"); a == b {
		t.Fatalf("different ports share the key %q", a)
	}
	if got, want := LiveSourceKey("https://MÜNCHEN.example:8080/l.m3u"), LiveSourceKey("https://münchen.example:8080/l.m3u"); got != want {
		t.Fatalf("keys %q and %q differ for the same host and port", got, want)
	}
}

func TestLiveSourceKeyEqualityImpliesTheSameTransmittedHost(t *testing.T) {
	received := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Host
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}}
	p := &LiveTV{}
	hostFor := func(src string) string {
		if _, err := p.httpGet(context.Background(), client, src); err != nil {
			t.Fatalf("httpGet(%q): %v", src, err)
		}
		return <-received
	}
	pairs := []struct {
		a, b string
		same bool
	}{
		{"http://ｅxample.com/list.m3u", "http://example.com/list.m3u", true},
		{"http://MÜNCHEN.example/list.m3u", "http://münchen.example/list.m3u", true},
		{"http://İ.example/list.m3u", "http://i.example/list.m3u", false},
		{"http://LAN.example/list.m3u", "http://lan.example/list.m3u", true},
	}
	for _, c := range pairs {
		sameKey := LiveSourceKey(c.a) == LiveSourceKey(c.b)
		if sameKey != c.same {
			t.Errorf("key equality of %q and %q = %v, want %v", c.a, c.b, sameKey, c.same)
		}
		ha, hb := hostFor(c.a), hostFor(c.b)
		if sameKey && !strings.EqualFold(ha, hb) {
			t.Errorf("%q and %q share a key but send Host %q and %q", c.a, c.b, ha, hb)
		}
		if !c.same && strings.EqualFold(ha, hb) {
			t.Errorf("%q and %q are distinct hosts but both send Host %q", c.a, c.b, ha)
		}
	}
}

func TestLiveSourceKeyKeepsTheCaseOfAnIPv6Zone(t *testing.T) {
	a, b := "http://[fe80::1%25ethA]/x.m3u", "http://[fe80::1%25etha]/x.m3u"
	if LiveSourceKey(a) == LiveSourceKey(b) {
		t.Fatalf("zones ethA and etha share the key %q", LiveSourceKey(a))
	}
	if LiveSourceKey("http://[FE80::1%25ethA]/x.m3u") != LiveSourceKey(a) {
		t.Fatal("the address part must still fold case")
	}
	p := NewLiveTVWithConfigured([]string{a}, []string{a})
	if p.configured[LiveSourceKey(b)] {
		t.Fatal("a source differing only in zone case counts as configured, so it would skip the public-address check")
	}
}

func TestProxiedRequestsCarryTheHostThatWasChecked(t *testing.T) {
	type seen struct{ target, host string }
	cases := []struct {
		name       string
		url        string
		wantTarget string
		wantHost   string
	}{
		{"fullwidth host", "http://ｅxample.com/list.m3u", "http://example.com/list.m3u", "example.com"},
		{"ported fullwidth host", "http://ｅxample.com:8080/list.m3u?a=B", "http://example.com:8080/list.m3u?a=B", "example.com:8080"},
		{"ascii host unchanged", "http://pub.example/list.m3u", "http://pub.example/list.m3u", "pub.example"},
		{"upper-case ascii host unchanged", "http://PUB.example:81/List.m3u", "http://PUB.example:81/List.m3u", "PUB.example:81"},
		{"ipv6 literal unchanged", "http://[2606:2800:220:1:248:1893:25c8:1946]/l.m3u", "http://[2606:2800:220:1:248:1893:25c8:1946]/l.m3u", "[2606:2800:220:1:248:1893:25c8:1946]"},
	}
	res := fakeResolver{
		"example.com": {"93.184.216.34"},
		"pub.example": {"93.184.216.34"},
		"PUB.example": {"93.184.216.34"},
	}
	proxy := func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.example:3128") }
	for _, tc := range cases {
		var got []seen
		var mu sync.Mutex
		c, _ := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, seen{r.RequestURI, r.Host})
			mu.Unlock()
			_, _ = w.Write([]byte(publicTestPlaylist))
		}), res, proxy)
		resp, err := c.Get(tc.url)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		resp.Body.Close()
		if len(got) != 1 || got[0].target != tc.wantTarget || got[0].host != tc.wantHost {
			t.Errorf("%s: proxy saw %+v, want target %q host %q", tc.name, got, tc.wantTarget, tc.wantHost)
		}
	}
}

func TestProxiedRedirectToANonASCIIHostCarriesTheCheckedHost(t *testing.T) {
	var targets []string
	var mu sync.Mutex
	c, _ := newGuardedTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targets = append(targets, r.RequestURI)
		mu.Unlock()
		if strings.Contains(r.RequestURI, "pub.example") {
			http.Redirect(w, r, "http://ｅxample.com/b.m3u", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(publicTestPlaylist))
	}), fakeResolver{"example.com": {"93.184.216.34"}, "pub.example": {"93.184.216.34"}},
		func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.example:3128") })
	resp, err := c.Get("http://pub.example/a.m3u")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	want := []string{"http://pub.example/a.m3u", "http://example.com/b.m3u"}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("proxy saw %v, want %v", targets, want)
	}
}

func TestNewPublicOnlyDialerReachesAThirdAddressWithinTheLoadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer conn.Close()
		defer peer.Close()
		g := newPublicOnlyDialer()
		g.resolver = fakeResolver{"three.example": {"93.184.216.1", "93.184.216.2", "93.184.216.3"}}
		g.proxyFor = func(*http.Request) (*url.URL, error) { return nil, nil }
		g.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "93.184.216.3:80" && ctx.Err() == nil {
				return conn, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithTimeout(context.Background(), LiveLoadBudget)
		defer cancel()
		got, err := g.dialContext(ctx, "tcp", "three.example:80")
		if err != nil {
			t.Fatalf("two stalled addresses used up the %v load budget: %v", LiveLoadBudget, err)
		}
		if got != conn {
			t.Fatal("dial returned a different connection than the third address's")
		}
		synctest.Wait()
	})
}

type zonedResolver string

func (zone zonedResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP(host[:len(host)-len(".example")]), Zone: string(zone)}}, nil
}

func TestPublicOnlyGuardRefusesZonedLocalAddresses(t *testing.T) {
	refuse := func(name string, g *publicOnlyDialer, host string) {
		t.Helper()
		if ips, err := g.publicIPs(context.Background(), host); err == nil {
			t.Errorf("%s %s: accepted as %v", name, host, ips)
		}
		conn, err := g.dialContext(context.Background(), "tcp", net.JoinHostPort(host, "80"))
		if err == nil {
			conn.Close()
			t.Errorf("%s %s: dialed", name, host)
		}
	}
	dialer := func() (*publicOnlyDialer, *recordingDialer) {
		d := &recordingDialer{target: "127.0.0.1:1"}
		return &publicOnlyDialer{resolver: net.DefaultResolver, dial: d.dial, dialTimeout: publicDialTimeout}, d
	}
	for _, addr := range []string{"::1", "fe80::1", "fc00::1", "ff02::1", "64:ff9b::7f00:1"} {
		literal, d := dialer()
		refuse("literal", literal, addr+"%eth0")
		if got := d.dialed(); len(got) != 0 {
			t.Errorf("literal %s dialed %v", addr, got)
		}
		resolved, d := dialer()
		resolved.resolver = zonedResolver("eth0")
		refuse("resolved", resolved, addr+".example")
		if got := d.dialed(); len(got) != 0 {
			t.Errorf("resolved %s dialed %v", addr, got)
		}
	}
}

func TestPublicOnlyClientRefusesOtherSpellingsOfALocalAddressBehindEnvProxy(t *testing.T) {
	proxyURL, _ := url.Parse("http://proxy.example:3128")
	proxy := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(publicTestPlaylist))
	})
	res := fakeResolver{}
	hosts := []string{"0177.0.0.1", "127.1", "2130706433", "0x7f000001", "127.0.0.1.", "①②⑦.1"}
	for _, host := range hosts {
		res[host] = []string{"93.184.216.34"}
	}
	for _, host := range append(hosts, "[::127.0.0.1]", "[::ffff:0:127.0.0.1]") {
		c, d := newGuardedTestClient(t, h, res, proxy)
		if resp, err := c.Get("http://" + host + "/list.m3u"); err == nil {
			resp.Body.Close()
			t.Errorf("GET %s via proxy succeeded, want it refused", host)
		}
		if got := d.dialed(); len(got) != 0 {
			t.Errorf("GET %s dialed %v, want no dial", host, got)
		}
	}
}
