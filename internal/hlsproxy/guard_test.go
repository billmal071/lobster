package hlsproxy

import (
	"context"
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
	"lobster/internal/media"
)

func localClient() Option { return WithClient(&http.Client{}) }

func publicTestClient(public *httptest.Server) *http.Client {
	return httputil.PublicGuard{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "cdn.test" {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
			return net.DefaultResolver.LookupNetIP(context.Background(), "ip", host)
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, public.Listener.Addr().String())
		},
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
	}.Client()
}

func TestProxyRefusesALoopbackUpstreamByDefault(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "secret")
	}))
	defer upstream.Close()

	wrapped, cleanup, err := Wrap(&media.Stream{URL: upstream.URL + "/m.m3u8", Deobfuscate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	resp, err := http.Get(wrapped.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || hits.Load() != 0 {
		t.Fatalf("status %d body %q upstream hits %d; a loopback upstream must not be fetched", resp.StatusCode, body, hits.Load())
	}
}

func TestProxyRefusesLoopbackReachedByRedirectOrPlaylistURI(t *testing.T) {
	var secretHits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		_, _ = io.WriteString(w, "secret")
	}))
	defer secret.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect.ts":
			http.Redirect(w, r, secret.URL+"/x.ts", http.StatusFound)
		case "/m.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:4,\n%s/child.ts\n#EXTINF:4,\nok.ts\n", secret.URL)
		case "/ok.ts":
			_, _ = io.WriteString(w, "tsdata")
		}
	}))
	defer public.Close()
	_, port, _ := net.SplitHostPort(public.Listener.Addr().String())
	base := "http://cdn.test:" + port

	p, err := New("", "", WithClient(publicTestClient(public)))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	if status, body := proxyGet(t, p, base+"/redirect.ts"); status != http.StatusBadGateway {
		t.Errorf("redirect to loopback: status %d body %q, want 502", status, body)
	}
	status, playlist := proxyGet(t, p, base+"/m.m3u8")
	if status != http.StatusOK {
		t.Fatalf("public playlist: status %d", status)
	}
	var children []string
	for _, line := range strings.Split(playlist, "\n") {
		if strings.HasPrefix(line, "http://") {
			children = append(children, line)
		}
	}
	if len(children) != 2 {
		t.Fatalf("playlist %q, want two proxied children", playlist)
	}
	for i, want := range []int{http.StatusBadGateway, http.StatusOK} {
		resp, err := http.Get(children[i])
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("child %d: status %d body %q, want %d", i, resp.StatusCode, body, want)
		}
	}
	if n := secretHits.Load(); n != 0 {
		t.Fatalf("loopback server reached %d times", n)
	}
}
