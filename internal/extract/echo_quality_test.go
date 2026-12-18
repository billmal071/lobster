package extract

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func pageServer(t *testing.T, html string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, html)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVidWishDoesNotClaimTheRequestedQuality(t *testing.T) {
	srv := pageServer(t, `jwplayer().setup({sources:[{"file":"https://cdn.example/master.m3u8"}]})`)
	st, err := (&VidWishExtractor{client: srv.Client()}).Extract(srv.URL+"/e/x", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if st.Quality != "" {
		t.Fatalf("Quality = %q, want empty: the page names no resolution", st.Quality)
	}
}

func TestNetuDoesNotClaimTheRequestedQuality(t *testing.T) {
	srv := pageServer(t, `<script>var src = "https://cdn.example/hls/master.m3u8";</script>`)
	st, err := (&NetuExtractor{client: srv.Client()}).Extract(srv.URL+"/e/x", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if st.Quality != "" {
		t.Fatalf("Quality = %q, want empty: the page names no resolution", st.Quality)
	}
}
