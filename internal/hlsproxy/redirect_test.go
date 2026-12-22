package hlsproxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"lobster/internal/httputil"
)

func multiHostClient(public *httptest.Server, hosts ...string) *http.Client {
	return httputil.PublicGuard{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			for _, h := range hosts {
				if host == h {
					return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
				}
			}
			return net.DefaultResolver.LookupNetIP(context.Background(), "ip", host)
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, _, _ := net.SplitHostPort(addr); host == "93.184.216.34" {
				addr = public.Listener.Addr().String()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
	}.Client()
}

func proxiedUpstreams(t *testing.T, playlist string) []string {
	t.Helper()
	var got []string
	for _, line := range strings.Split(playlist, "\n") {
		for _, raw := range strings.Split(line, `"`) {
			u, err := url.Parse(raw)
			if err != nil || u.Query().Get("u") == "" || !strings.HasPrefix(raw, "http://127.0.0.1") {
				continue
			}
			dec, err := base64.RawURLEncoding.DecodeString(u.Query().Get("u"))
			if err != nil {
				t.Fatalf("child %q: %v", raw, err)
			}
			got = append(got, string(dec))
		}
	}
	return got
}

func TestPlaylistChildrenResolveAgainstTheURLThatServedThePlaylist(t *testing.T) {
	const body = "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:4,\nseg.ts\n"
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		switch host + r.URL.Path {
		case "cdn.test/a/moved.m3u8":
			http.Redirect(w, r, "/b/m.m3u8", http.StatusFound)
		case "cdn.test/a/away.m3u8":
			_, port, _ := net.SplitHostPort(r.Host)
			http.Redirect(w, r, "http://cdn2.test:"+port+"/c/m.m3u8", http.StatusFound)
		case "cdn.test/a/plain.m3u8", "cdn.test/b/m.m3u8", "cdn2.test/c/m.m3u8":
			_, _ = io.WriteString(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer public.Close()
	_, port, _ := net.SplitHostPort(public.Listener.Addr().String())
	cdn, cdn2 := "http://cdn.test:"+port, "http://cdn2.test:"+port

	p, err := New("", "", WithClient(multiHostClient(public, "cdn.test", "cdn2.test")))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	for _, tc := range []struct {
		name, upstream, dir string
	}{
		{"redirect to another directory", cdn + "/a/moved.m3u8", cdn + "/b/"},
		{"redirect to another host", cdn + "/a/away.m3u8", cdn2 + "/c/"},
		{"no redirect", cdn + "/a/plain.m3u8", cdn + "/a/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, playlist := proxyGet(t, p, tc.upstream)
			if status != http.StatusOK {
				t.Fatalf("status %d body %q", status, playlist)
			}
			got := proxiedUpstreams(t, playlist)
			want := []string{tc.dir + "key.bin", tc.dir + "seg.ts"}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("children %q, want %q", got, want)
			}
		})
	}
}

func TestPlaylistRedirectToALoopbackHostIsRefused(t *testing.T) {
	var secretHits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nseg.ts\n")
	}))
	defer secret.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secret.URL+"/m.m3u8", http.StatusFound)
	}))
	defer public.Close()
	_, port, _ := net.SplitHostPort(public.Listener.Addr().String())

	p, err := New("", "", WithClient(multiHostClient(public, "cdn.test")))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	if status, body := proxyGet(t, p, "http://cdn.test:"+port+"/m.m3u8"); status != http.StatusBadGateway {
		t.Fatalf("status %d body %q, want 502", status, body)
	}
	if n := secretHits.Load(); n != 0 {
		t.Fatalf("loopback server reached %d times", n)
	}
}

type requestlessTransport string

func (body requestlessTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func TestPlaylistFromATransportThatOmitsTheRequestResolvesAgainstTheUpstream(t *testing.T) {
	transport := requestlessTransport("#EXTM3U\n#EXTINF:4,\nseg.ts\n")
	p, err := New("", "", WithClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	resp, err := http.Get(p.PlaylistURL("http://cdn.test/a/m.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if got, want := proxiedUpstreams(t, string(body)), []string{"http://cdn.test/a/seg.ts"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("children %q, want %q", got, want)
	}
}
