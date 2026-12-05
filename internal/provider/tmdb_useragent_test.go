package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetUserAgentUsesPlainAgentForTMDBOnly(t *testing.T) {
	const browser = "Mozilla/5.0 (X11; Linux x86_64; rv:109.0) Gecko/20100101 Firefox/121.0"
	cases := []struct {
		url  string
		want string
	}{
		{"https://www.themoviedb.org/search/multi?query=x", tmdbUserAgent},
		{"https://themoviedb.org/tv/1", tmdbUserAgent},
		{"https://api.themoviedb.org/3/search/multi", tmdbUserAgent},
		{"https://image.tmdb.org/t/p/w500/a.jpg", browser},
		{"https://notthemoviedb.org/x", browser},
		{"https://themoviedb.org.evil.example/x", browser},
		{"https://flixhq.ws/series/x", browser},
	}
	for _, c := range cases {
		req, err := http.NewRequest(http.MethodGet, c.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		setUserAgent(req, browser)
		if got := req.Header.Get("User-Agent"); got != c.want {
			t.Errorf("%s: User-Agent = %q, want %q", c.url, got, c.want)
		}
	}
	if strings.Contains(tmdbUserAgent, "Mozilla") {
		t.Errorf("tmdbUserAgent %q looks like a browser; TMDB answers those with 403", tmdbUserAgent)
	}
}

func TestPosterScrapeSendsTMDBUserAgentToTMDBBase(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()
	old := tmdbBaseURL
	tmdbBaseURL = srv.URL
	defer func() { tmdbBaseURL = old }()

	if _, err := scrapeTMDBPosterSearch(srv.URL + "/search/multi?query=x"); err != nil {
		t.Fatal(err)
	}
	if got != tmdbUserAgent {
		t.Errorf("User-Agent sent to the TMDB base = %q, want %q", got, tmdbUserAgent)
	}
}
