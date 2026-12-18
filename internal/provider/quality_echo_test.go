package provider

import (
	"fmt"
	"net/http"
	"testing"
)

func TestVaPlayerWatchDoesNotClaimTheRequestedQuality(t *testing.T) {
	srv := vaplayerStub(t, []string{"http://a/1.m3u8"})
	defer srv.Close()

	st, err := NewVaPlayer().Watch("movie/1930", "", "Source 1", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if st.Quality != "" {
		t.Fatalf("Quality = %q, want empty: the API names no resolution", st.Quality)
	}
}

func TestTBCPLVidzeeWatchDoesNotClaimTheRequestedQuality(t *testing.T) {
	p, _, cleanup := newTestTBCPL(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/streams/movie/603":
			fmt.Fprint(w, `{"language":"Auto","url":"https://cdn.example.test/index.m3u8","headers":{}}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	})
	defer cleanup()

	st, err := p.Watch("movie/603", "", "DCloud", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if st.Quality != "" {
		t.Fatalf("Quality = %q, want empty: Vidzee returns one URL and no resolution", st.Quality)
	}
}

func TestVidNestReportsOnlyAResolutionTheBackendStates(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"sources", `{"sources":[{"url":"https://cdn.example/a.m3u8","quality":"1080p"}]}`, ""},
		{"streams", `{"streams":[{"url":"https://cdn.example/a.m3u8","quality":"1080p"}]}`, ""},
		{"downloads", `{"code":0,"data":{"downloads":[{"url":"https://cdn.example/480.mp4","resolution":480},{"url":"https://cdn.example/720.mp4","resolution":720}]}}`, "720"},
		{"downloads without resolution", `{"code":0,"data":{"downloads":[{"url":"https://cdn.example/a.mp4"}]}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := (&VidNest{}).parseBackendResponse([]byte(tc.body), vidnestBackend{Name: "x"})
			if err != nil {
				t.Fatal(err)
			}
			if st.Quality != tc.want {
				t.Fatalf("Quality = %q, want %q", st.Quality, tc.want)
			}
		})
	}
}
