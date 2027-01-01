package hlsproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func proxyGet(t *testing.T, p *Proxy, upstream string) (int, string) {
	t.Helper()
	resp, err := http.Get(p.PlaylistURL(upstream))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestProxyAnswersBadGatewayForANon2xxUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/denied.ts":
			http.Error(w, "denied", http.StatusForbidden)
		case "/missing.m3u8":
			http.Error(w, "#EXTM3U\n", http.StatusNotFound)
		case "/moved.ts":
			http.Redirect(w, r, "/gone.ts", http.StatusFound)
		case "/gone.ts":
			http.Error(w, "gone", http.StatusGone)
		case "/ok.ts":
			_, _ = w.Write([]byte("tsdata"))
		}
	}))
	defer upstream.Close()

	p, err := New("", "", localClient())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	for _, path := range []string{"/denied.ts", "/missing.m3u8", "/moved.ts"} {
		status, body := proxyGet(t, p, upstream.URL+path)
		if status != http.StatusBadGateway {
			t.Errorf("%s: status %d body %q, want 502", path, status, body)
		}
	}
	if status, body := proxyGet(t, p, upstream.URL+"/ok.ts"); status != http.StatusOK || body != "tsdata" {
		t.Errorf("2xx upstream: status %d body %q, want 200 tsdata", status, body)
	}
}
