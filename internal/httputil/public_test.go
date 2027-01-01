package httputil

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestBlockedAddr(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "10.0.0.5", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1", "100.64.0.9", "224.0.0.1", "ff02::1", "0.0.0.0", "::", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "fc00::1",
		"0.1.2.3", "192.0.0.1", "192.0.2.1", "198.18.0.1", "203.0.113.1", "240.0.0.1", "255.255.255.255", "fec0::1", "2001:db8::1", "64:ff9b::7f00:1", "2002:a00:1::1"} {
		if !BlockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("BlockedAddr(%s) = false", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "93.184.216.34", "2606:4700::1111", "100.128.0.1", "64:ff9b::808:808", "2002:808:808::1"} {
		if BlockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("BlockedAddr(%s) = true", s)
		}
	}
}

func TestCheckPublicHost(t *testing.T) {
	for _, raw := range []string{
		"http://localhost/x", "http://LOCALHOST:8080/x", "http://a.localhost/x", "http://127.0.0.1/x",
		"http://[::1]/x", "http://[fe80::1%25eth0]/x", "http://10.1.2.3/x", "http://[::ffff:127.0.0.1]/x", "http:///x",
	} {
		u, _ := url.Parse(raw)
		if err := CheckPublicHost(u); err == nil {
			t.Errorf("CheckPublicHost(%q) accepted a local host", raw)
		}
	}
	for _, raw := range []string{"http://cdn.example/x.ts", "https://8.8.8.8/x", "http://localhost.example/x"} {
		u, _ := url.Parse(raw)
		if err := CheckPublicHost(u); err != nil {
			t.Errorf("CheckPublicHost(%q) = %v", raw, err)
		}
	}
}

func redirectReq(t *testing.T, to string, via ...string) (*http.Request, []*http.Request) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, to, nil)
	var reqs []*http.Request
	for _, v := range via {
		r, _ := http.NewRequest(http.MethodGet, v, nil)
		reqs = append(reqs, r)
	}
	return req, reqs
}

func TestPublicRedirect(t *testing.T) {
	refused := []struct{ to, from string }{
		{"http://127.0.0.1:9/secret", "http://cdn.example/seg.ts"},
		{"http://localhost/secret", "http://cdn.example/seg.ts"},
		{"http://cdn.example/seg.ts", "https://cdn.example/seg.ts"},
		{"ftp://cdn.example/seg.ts", "http://cdn.example/seg.ts"},
		{"http://169.254.169.254/latest", "https://cdn.example/seg.ts"},
	}
	for _, c := range refused {
		req, via := redirectReq(t, c.to, c.from)
		if err := PublicRedirect(req, via); err == nil {
			t.Errorf("redirect %s -> %s was allowed", c.from, c.to)
		}
	}
	allowed := []struct{ to, from string }{
		{"https://cdn2.example/seg.ts", "http://cdn.example/seg.ts"},
		{"http://cdn2.example/seg.ts", "http://cdn.example/seg.ts"},
		{"https://cdn2.example/seg.ts", "https://cdn.example/seg.ts"},
	}
	for _, c := range allowed {
		req, via := redirectReq(t, c.to, c.from)
		if err := PublicRedirect(req, via); err != nil {
			t.Errorf("redirect %s -> %s refused: %v", c.from, c.to, err)
		}
	}
	req, via := redirectReq(t, "http://cdn.example/x", "http://a.example/1", "http://a.example/2", "http://a.example/3", "http://a.example/4", "http://a.example/5",
		"http://a.example/6", "http://a.example/7", "http://a.example/8", "http://a.example/9", "http://a.example/10")
	if err := PublicRedirect(req, via); err == nil {
		t.Error("an eleventh redirect was allowed")
	}
}

type fakeNet struct {
	mu     sync.Mutex
	dialed []string
}

func (f *fakeNet) guard(t *testing.T, hosts map[string]string, real string) PublicGuard {
	t.Helper()
	return PublicGuard{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			ip, ok := hosts[host]
			if !ok {
				return nil, fmt.Errorf("no such host %s", host)
			}
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			f.mu.Lock()
			f.dialed = append(f.dialed, addr)
			f.mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, network, real)
		},
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
	}
}

func TestPublicGuardClient(t *testing.T) {
	var secretHits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		_, _ = io.WriteString(w, "secret")
	}))
	defer secret.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, secret.URL+"/x", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "public")
	}))
	defer public.Close()
	_, port, _ := net.SplitHostPort(public.Listener.Addr().String())

	f := &fakeNet{}
	client := f.guard(t, map[string]string{"cdn.test": "93.184.216.34", "inside.test": "10.0.0.5"}, public.Listener.Addr().String()).Client()

	resp, err := client.Get("http://cdn.test:" + port + "/ok")
	if err != nil {
		t.Fatalf("public host refused: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "public" {
		t.Fatalf("body %q", body)
	}
	for _, target := range []string{
		"http://cdn.test:" + port + "/redirect",
		secret.URL + "/direct",
		"http://inside.test:" + port + "/x",
		"http://localhost:" + port + "/x",
	} {
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s was fetched", target)
		}
	}
	if n := secretHits.Load(); n != 0 {
		t.Fatalf("loopback server reached %d times", n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.dialed {
		if a != "93.184.216.34:"+port {
			t.Fatalf("dialled %s; only the public address may be dialled", a)
		}
	}
}

func TestNewPublicClientRefusesLoopback(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	for _, target := range []string{srv.URL, "http://localhost:" + port} {
		if resp, err := NewPublicClient().Get(target); err == nil {
			resp.Body.Close()
			t.Fatalf("%s was fetched", target)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("loopback server reached")
	}
}

func TestPublicGuardRefusesZonedAndMappedLocalAddresses(t *testing.T) {
	for _, ip := range []string{"2606:4700::1111%eth0", "::ffff:100.64.0.9"} {
		dialed := false
		g := PublicGuard{
			Lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(ip)}, nil },
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dialed = true
				return nil, fmt.Errorf("dial hook reached")
			},
		}
		if _, err := g.DialContext(context.Background(), "tcp", "cdn.test:80"); err == nil || dialed {
			t.Errorf("%s: err %v dialled %v, want a refusal before dialling", ip, err, dialed)
		}
	}
	u, _ := url.Parse("http://[2606:4700::1111%25eth0]/x")
	if err := CheckPublicHost(u); err == nil {
		t.Error("a zoned literal was accepted")
	}
}

func TestPublicGuardSendsProxiedRequestsToTheProxyUndialled(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	f := &fakeNet{}
	g := f.guard(t, map[string]string{"cdn.test": "93.184.216.34"}, "127.0.0.1:1")
	g.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }
	resp, err := g.Client().Get("http://cdn.test/seg.ts")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if proxied.Load() != 1 || len(f.dialed) != 0 {
		t.Fatalf("proxy hits %d, guarded dials %v; a proxied request goes to the proxy", proxied.Load(), f.dialed)
	}
}

func TestPublicGuardFailsWhenProxySelectionFails(t *testing.T) {
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer public.Close()
	f := &fakeNet{}
	g := f.guard(t, map[string]string{"cdn.test": "93.184.216.34"}, public.Listener.Addr().String())
	g.Proxy = func(*http.Request) (*url.URL, error) { return nil, fmt.Errorf("invalid proxy configuration") }
	if resp, err := g.Client().Get("http://cdn.test/seg.ts"); err == nil {
		resp.Body.Close()
		t.Fatal("a request whose proxy could not be chosen was sent directly")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.dialed) != 0 {
		t.Fatalf("dialled %v", f.dialed)
	}
}

func TestPublicGuardRefusesALocalTargetBeforeUsingTheProxy(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://inside.test/x", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	f := &fakeNet{}
	g := f.guard(t, map[string]string{
		"cdn.test":    "93.184.216.34",
		"inside.test": "10.0.0.5",
		"meta.test":   "169.254.169.254",
		"cgnat.test":  "100.64.0.9",
		"v6.test":     "::1",
		"mapped.test": "::ffff:127.0.0.1",
		"zoned.test":  "2606:4700::1111%eth0",
	}, "127.0.0.1:1")
	resolve := g.Lookup
	g.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		if host == "empty.test" {
			return nil, nil
		}
		if host == "mixed.test" {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.7")}, nil
		}
		return resolve(ctx, host)
	}
	g.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }
	client := g.Client()

	for _, target := range []string{
		"http://inside.test/x", "http://meta.test/latest", "http://cgnat.test/x", "http://v6.test/x",
		"http://mapped.test/x", "http://zoned.test/x", "http://empty.test/x", "http://mixed.test/x", "http://unresolvable.test/x", "http://10.0.0.5/x", "http://[::1]/x",
		"http://localhost/x", "https://192.168.1.1/x",
	} {
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s was sent to the proxy", target)
		}
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("proxy reached %d times for local targets", n)
	}

	resp, err := client.Get("http://cdn.test/ok")
	if err != nil {
		t.Fatalf("public target through the proxy: %v", err)
	}
	resp.Body.Close()
	if resp, err := client.Get("http://cdn.test/redirect"); err == nil {
		resp.Body.Close()
		t.Error("a redirect to a private name was followed through the proxy")
	}
	if n := proxied.Load(); n != 2 {
		t.Fatalf("proxy reached %d times, want 2 (the public fetch and the redirecting one)", n)
	}
}

const publicProxyChildEnv = "LOBSTER_PUBLIC_PROXY_CHILD_TARGETS"

func TestNewPublicClientRefusesPrivateTargetsBeforeTheEnvironmentProxy(t *testing.T) {
	if os.Getenv(publicProxyChildEnv) != "" {
		t.Skip("child process: see TestPublicProxyEnvChildFetch")
	}
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestPublicProxyEnvChildFetch$", "-test.v")
	cmd.Env = append(os.Environ(),
		publicProxyChildEnv+"=http://10.0.0.5/x http://169.254.169.254/latest http://100.64.0.9/x https://192.168.1.1/x",
		"HTTP_PROXY="+proxy.URL,
		"HTTPS_PROXY="+proxy.URL,
		"NO_PROXY=",
		"no_proxy=",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("the environment proxy was asked for a private target %d times", n)
	}
}

func TestPublicProxyEnvChildFetch(t *testing.T) {
	targets := os.Getenv(publicProxyChildEnv)
	if targets == "" {
		t.Skip("not the public-proxy child process")
	}
	client := NewPublicClient()
	for _, target := range strings.Fields(targets) {
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s was fetched", target)
		}
	}
}

type closeTracker struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeTracker) Close() error {
	c.closed.Store(true)
	return nil
}

func TestPublicGuardClosesTheBodyOfARefusedRequest(t *testing.T) {
	f := &fakeNet{}
	g := f.guard(t, map[string]string{"inside.test": "10.0.0.5"}, "127.0.0.1:1")
	g.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://proxy.test:8080") }
	failing := f.guard(t, nil, "127.0.0.1:1")
	failing.Proxy = func(*http.Request) (*url.URL, error) { return nil, fmt.Errorf("invalid proxy configuration") }
	for name, rt := range map[string]http.RoundTripper{"private target": g.Transport(), "proxy error": failing.Transport()} {
		body := &closeTracker{Reader: strings.NewReader("x")}
		req, _ := http.NewRequest(http.MethodPost, "http://inside.test/x", body)
		if resp, err := rt.RoundTrip(req); err == nil {
			resp.Body.Close()
			t.Fatalf("%s: request was sent", name)
		}
		if !body.closed.Load() {
			t.Errorf("%s: request body left open", name)
		}
	}
}

var zonedLocalAddrs = []string{"::1%lo", "fe80::1%eth0", "fc00::1%eth0", "ff02::1%eth0", "::%eth0", "64:ff9b::7f00:1%eth0", "2002:a00:1::1%eth0", "::ffff:127.0.0.1%eth0"}

func TestBlockedAddrIgnoresTheZone(t *testing.T) {
	for _, s := range zonedLocalAddrs {
		if !BlockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("BlockedAddr(%s) = false", s)
		}
	}
}

func TestBlockedAddrRefusesTheInvalidAddress(t *testing.T) {
	if !BlockedAddr(netip.Addr{}) {
		t.Error("BlockedAddr(netip.Addr{}) = false")
	}
}

func TestEveryPublicGuardPathRefusesZonedLocalAddresses(t *testing.T) {
	for _, s := range zonedLocalAddrs {
		literal := "http://[" + strings.Replace(s, "%", "%25", 1) + "]/x"
		u, err := url.Parse(literal)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckPublicHost(u); err == nil {
			t.Errorf("CheckPublicHost(%s) accepted it", literal)
		}
		req, via := redirectReq(t, literal, "http://cdn.example/seg.ts")
		if err := PublicRedirect(req, via); err == nil {
			t.Errorf("redirect to %s was allowed", literal)
		}
		if err := refuseBlocked("tcp6", "["+s+"]:80", nil); err == nil {
			t.Errorf("connect to %s was allowed", s)
		}

		dialed := false
		g := PublicGuard{
			Lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(s)}, nil },
			Dial: func(context.Context, string, string) (net.Conn, error) {
				dialed = true
				return nil, fmt.Errorf("dial hook reached")
			},
		}
		if _, err := g.DialContext(context.Background(), "tcp", "cdn.test:80"); err == nil || dialed {
			t.Errorf("resolved %s: err %v dialled %v, want a refusal before dialling", s, err, dialed)
		}
		named, _ := url.Parse("http://cdn.test/x")
		if err := g.checkResolvesPublic(context.Background(), named); err == nil {
			t.Errorf("a name resolving to %s was allowed through the proxy", s)
		}
	}
}

func TestPublicGuardSendsTheProxyTheHostItChecked(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hosts = append(hosts, r.URL.Host)
	}))
	defer proxy.Close()
	f := &fakeNet{}
	g := f.guard(t, map[string]string{
		"xn--bcher-kva.example": "93.184.216.34",
		"xn--priv-epa.example":  "10.0.0.5",
		"cdn.test":              "93.184.216.34",
	}, "127.0.0.1:1")
	g.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }
	client := g.Client()

	for target, want := range map[string]string{
		"http://bücher.example/x":         "xn--bcher-kva.example",
		"http://BÜCHER.example:8080/x":    "xn--bcher-kva.example:8080",
		"http://ｃｄｎ.test/x":               "cdn.test",
		"http://xn--bcher-kva.example/x":  "xn--bcher-kva.example",
		"http://[2606:4700::1111]/x":      "[2606:4700::1111]",
		"http://[2606:4700::1111]:8080/x": "[2606:4700::1111]:8080",
	} {
		hosts = nil
		resp, err := client.Get(target)
		if err != nil {
			t.Errorf("%s: %v", target, err)
			continue
		}
		resp.Body.Close()
		if len(hosts) != 1 || hosts[0] != want {
			t.Errorf("%s: the proxy was asked for %q, want %q", target, hosts, want)
		}
	}

	hosts = nil
	for _, target := range []string{
		"http://privé.example/x", "http://⒈.example/x", "http://-bücher.example/x",
		"http://①②⑦.⓪.⓪.①/x", "http://ｌｏｃａｌｈｏｓｔ/x", "http://127。0。0。1/x",
	} {
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s was sent to the proxy", target)
		}
	}
	if len(hosts) != 0 {
		t.Fatalf("proxy was asked for %q", hosts)
	}
}

func TestPublicGuardRefusesOtherSpellingsOfALocalAddressBeforeTheProxy(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1) }))
	defer proxy.Close()
	g := PublicGuard{
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Proxy: func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) },
	}
	client := g.Client()
	for _, host := range []string{
		"0177.0.0.1", "127.1", "2130706433", "0x7f000001", "0X7F.0.0.1", "0x7f.1", "127.0.0.1.", "127.0.0.0x", "localhost.", "a.localhost.",
		"[::127.0.0.1]", "[::ffff:0:127.0.0.1]",
	} {
		if resp, err := client.Get("http://" + host + "/x"); err == nil {
			resp.Body.Close()
			t.Errorf("%s was sent to the proxy", host)
		}
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("proxy reached %d times", n)
	}
	for _, host := range []string{"cdn.test", "cdn.test.", "1.cdn.test", "cdn.0xyz", "cdn.x1", "8.8.8.8", "0x7f.example"} {
		resp, err := client.Get("http://" + host + "/x")
		if err != nil {
			t.Errorf("%s: %v", host, err)
			continue
		}
		resp.Body.Close()
	}
}

func TestPublicGuardRefusesAMalformedIPv4HostOnADirectConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	f := &fakeNet{}
	hosts := map[string]string{"0177.0.0.1": "93.184.216.34", "127.1": "93.184.216.34", "xn--bcher-kva.example": "93.184.216.34"}
	client := f.guard(t, hosts, srv.Listener.Addr().String()).Client()
	for _, host := range []string{"0177.0.0.1", "127.1", "①②⑦.1"} {
		if resp, err := client.Get("http://" + host + "/x"); err == nil {
			resp.Body.Close()
			t.Errorf("%s was fetched", host)
		}
	}
	if len(f.dialed) != 0 {
		t.Fatalf("dialled %v", f.dialed)
	}
	resp, err := client.Get("http://bücher.example/x")
	if err != nil {
		t.Fatalf("public Unicode host: %v", err)
	}
	resp.Body.Close()
}

func TestPublicGuardNeverDialsDirectlyWhenTheProxyChoiceChanges(t *testing.T) {
	var reached atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	defer local.Close()
	_, port, _ := net.SplitHostPort(local.Listener.Addr().String())
	var calls atomic.Int32
	g := PublicGuard{
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Proxy: func(*http.Request) (*url.URL, error) {
			if calls.Add(1) == 1 {
				return url.Parse("http://127.0.0.1:1")
			}
			return nil, nil
		},
	}
	transport := g.Transport().(publicRouter)
	transport.proxied.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:"+port)
	}
	resp, err := (&http.Client{Transport: transport}).Get("http://cdn.test/x")
	if err == nil {
		resp.Body.Close()
	}
	if err == nil || reached.Load() != 0 {
		t.Fatalf("err %v, server reached %d times; want a refusal without a dial", err, reached.Load())
	}
}

func TestPublicGuardChoosesTheProxyForTheMappedHost(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer proxy.Close()
	f := &fakeNet{}
	g := f.guard(t, map[string]string{"xn--bcher-kva.example": "93.184.216.34"}, "127.0.0.1:1")
	var mu sync.Mutex
	var seen []string
	g.Proxy = func(req *http.Request) (*url.URL, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, req.URL.Host)
		return url.Parse(proxy.URL)
	}
	resp, err := g.Client().Get("http://bücher.example/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, host := range seen {
		if host != "xn--bcher-kva.example" {
			t.Errorf("proxy chosen for %q", host)
		}
	}
}
