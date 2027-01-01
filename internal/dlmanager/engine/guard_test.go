package engine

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
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/httputil"
)

func TestHLSDownloadWithThePublicClientRefusesLoopbackSegments(t *testing.T) {
	var secretHits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		_, _ = io.WriteString(w, "secret")
	}))
	defer secret.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nseg0.ts\n")
		case "/redirect.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nmoved.ts\n")
		case "/direct.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXTINF:4,\n%s/x.ts\n", secret.URL)
		case "/moved.ts":
			http.Redirect(w, r, secret.URL+"/x.ts", http.StatusFound)
		case "/seg0.ts":
			_, _ = io.WriteString(w, "tsdata")
		}
	}))
	defer public.Close()
	_, port, _ := net.SplitHostPort(public.Listener.Addr().String())

	client := httputil.PublicGuard{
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
	e := &HLSEngine{Client: client, RetryDelay: time.Millisecond, MaxRetries: 1}
	base := "http://cdn.test:" + port

	out := filepath.Join(t.TempDir(), "ok.mp4")
	if err := e.Download(context.Background(), base+"/ok.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("public stream: %v", err)
	}
	if got, _ := os.ReadFile(out); string(got) != "tsdata" {
		t.Fatalf("public stream saved %q", got)
	}
	for _, name := range []string{"redirect", "direct"} {
		out := filepath.Join(t.TempDir(), name+".mp4")
		if err := e.Download(context.Background(), base+"/"+name+".m3u8", out, Headers{}, nil); err == nil {
			t.Errorf("%s: a loopback segment was downloaded", name)
		}
	}
	if n := secretHits.Load(); n != 0 {
		t.Fatalf("loopback server reached %d times", n)
	}
}
