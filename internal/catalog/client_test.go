package catalog

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/config"
	"lobster/internal/media"
)

const testKey = "fake-v3-key-0123456789"

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewWithBase(testKey, srv.URL, srv.Client()), srv
}

func TestDecodeListMapsRows(t *testing.T) {
	body := `{"results":[
		{"id":603,"title":"The Matrix","release_date":"1999-03-30","poster_path":"/m.jpg"},
		{"id":1399,"media_type":"tv","name":"Game of Thrones","first_air_date":"2011-04-17","poster_path":"/g.jpg"}]}`
	got, err := decodeList([]byte(body), media.Movie, func() string { return "https://img/t/p/" })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	m := got[0]
	if m.ID != "movie/603" || m.Title != "The Matrix" || m.Year != "1999" || m.Type != media.Movie || m.Poster != "https://img/t/p/w342/m.jpg" {
		t.Errorf("movie row = %+v", m)
	}
	g := got[1]
	if g.ID != "tv/1399" || g.Title != "Game of Thrones" || g.Year != "2011" || g.Type != media.TV {
		t.Errorf("tv row = %+v", g)
	}
}

func TestDecodeListEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"empty results", `{"results":[]}`, nil},
		{"missing poster and year", `{"results":[{"id":5,"title":"No Art"}]}`, []string{"movie/5"}},
		{"malformed year kept empty", `{"results":[{"id":5,"title":"X","release_date":"soon"}]}`, []string{"movie/5"}},
		{"person row dropped", `{"results":[{"id":1,"media_type":"person","name":"Someone"},{"id":2,"media_type":"movie","title":"Real"}]}`, []string{"movie/2"}},
		{"collection row dropped", `{"results":[{"id":1,"media_type":"collection","name":"Saga"}]}`, nil},
		{"multi tv uses tv id", `{"results":[{"id":9,"media_type":"tv","name":"Show"}]}`, []string{"tv/9"}},
		{"duplicate ids collapse", `{"results":[{"id":7,"title":"A"},{"id":7,"title":"A again"}]}`, []string{"movie/7"}},
		{"same id different type kept", `{"results":[{"id":7,"media_type":"movie","title":"A"},{"id":7,"media_type":"tv","name":"A"}]}`, []string{"movie/7", "tv/7"}},
		{"zero and negative ids dropped", `{"results":[{"id":0,"title":"Z"},{"id":-3,"title":"N"}]}`, nil},
		{"blank title dropped", `{"results":[{"id":4,"title":"  "}]}`, nil},
		{"wrong shaped row skipped", `{"results":["str",{"id":8,"title":"Ok"}]}`, []string{"movie/8"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeList([]byte(tc.body), media.Movie, nil)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			var ids []string
			for _, r := range got {
				ids = append(ids, r.ID)
			}
			if strings.Join(ids, ",") != strings.Join(tc.want, ",") {
				t.Errorf("ids = %v, want %v", ids, tc.want)
			}
			if tc.name == "malformed year kept empty" && len(got) == 1 && got[0].Year != "" {
				t.Errorf("year = %q, want it empty for a malformed release date", got[0].Year)
			}
			for _, r := range got {
				if r.Poster != "" && !strings.HasPrefix(r.Poster, "http") {
					t.Errorf("poster %q is not a URL", r.Poster)
				}
			}
		})
	}
}

func TestDecodeListMalformedJSON(t *testing.T) {
	for _, body := range []string{``, `not json`, `{"results":`, `[1,2]`, `{}`, `null`, `{"results":{}}`, `{"results":"x"}`, `{"results":null}`} {
		if _, err := decodeList([]byte(body), media.Movie, nil); err == nil {
			t.Errorf("decodeList(%q) = nil error, want error", body)
		}
	}
}

func paddedListing(size int) []byte {
	doc := `{"results":[{"id":603,"title":"The Matrix"}]}`
	return []byte(doc + strings.Repeat(" ", size-len(doc)))
}

func TestOversizedBodyIsAnError(t *testing.T) {
	for name, size := range map[string]int{"one byte over the limit": maxBody + 1, "well over the limit": maxBody + 4096} {
		t.Run(name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Write(paddedListing(size))
			})
			_, err := c.Trending(media.Movie)
			if err == nil || !strings.Contains(err.Error(), "TMDB response too large") {
				t.Fatalf("Trending() error = %v, want TMDB response too large", err)
			}
		})
	}
}

func TestBodyAtTheSizeLimitIsDecoded(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(paddedListing(maxBody))
	})
	got, err := c.Trending(media.Movie)
	if err != nil || len(got) != 1 || got[0].Title != "The Matrix" {
		t.Fatalf("Trending() = %+v, %v; want the one row of a body exactly at the limit", got, err)
	}
}

func TestEndpoints(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+"?"+r.URL.Query().Encode())
		mu.Unlock()
		io.WriteString(w, `{"results":[{"id":1,"media_type":"movie","title":"T","name":"T"}]}`)
	})
	calls := []struct {
		name string
		do   func() ([]media.SearchResult, error)
		want string
	}{
		{"trending movie", func() ([]media.SearchResult, error) { return c.Trending(media.Movie) }, "/trending/movie/week"},
		{"trending tv", func() ([]media.SearchResult, error) { return c.Trending(media.TV) }, "/trending/tv/week"},
		{"popular movie", func() ([]media.SearchResult, error) { return c.Popular(media.Movie) }, "/movie/popular"},
		{"popular tv", func() ([]media.SearchResult, error) { return c.Popular(media.TV) }, "/tv/popular"},
		{"recent movie", func() ([]media.SearchResult, error) { return c.Recent(media.Movie) }, "/movie/now_playing"},
		{"recent tv", func() ([]media.SearchResult, error) { return c.Recent(media.TV) }, "/tv/on_the_air"},
		{"search", func() ([]media.SearchResult, error) { return c.Search("matrix") }, "/search/multi"},
		{"anime", func() ([]media.SearchResult, error) { return c.Anime() }, "/discover/tv"},
	}
	for _, tc := range calls {
		mu.Lock()
		paths = nil
		mu.Unlock()
		got, err := tc.do()
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: got %v, %v", tc.name, got, err)
		}
		mu.Lock()
		seen := append([]string(nil), paths...)
		mu.Unlock()
		var hit string
		for _, p := range seen {
			if strings.HasPrefix(p, tc.want+"?") {
				hit = p
			}
		}
		if hit == "" {
			t.Errorf("%s: no request to %s, saw %v", tc.name, tc.want, seen)
		}
		if tc.name == "anime" && (!strings.Contains(hit, "with_genres=16") || !strings.Contains(hit, "with_original_language=ja")) {
			t.Errorf("anime query = %s", hit)
		}
		if tc.name == "search" && !strings.Contains(hit, "query=matrix") {
			t.Errorf("search query = %s", hit)
		}
	}
}

func TestStatusErrors(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, ErrKeyRejected},
		{http.StatusTooManyRequests, ErrRateLimited},
	}
	for _, tc := range cases {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		})
		_, err := c.Trending(media.Movie)
		if !errors.Is(err, tc.want) {
			t.Errorf("status %d: err = %v, want %v", tc.status, err, tc.want)
		}
	}
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	_, err := c.Trending(media.Movie)
	if err == nil || errors.Is(err, ErrKeyRejected) || errors.Is(err, ErrRateLimited) {
		t.Errorf("500: err = %v, want a plain error", err)
	}
}

func TestTimeoutIsAnError(t *testing.T) {
	c, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, `{"results":[{"id":1,"title":"T"}]}`)
	})
	hc := *srv.Client()
	hc.Timeout = 50 * time.Millisecond
	c.http = &hc
	if _, err := c.Trending(media.Movie); err == nil {
		t.Fatal("timeout returned no error")
	}
}

func TestErrorsNeverCarryTheKey(t *testing.T) {
	c, srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	srv.Close()
	_, err := c.Trending(media.Movie)
	if err == nil {
		t.Fatal("want connection error")
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error leaks key: %v", err)
	}
}

func TestResponsesAreCached(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		io.WriteString(w, `{"results":[{"id":1,"title":"T"}]}`)
	})
	c.Trending(media.Movie)
	c.Trending(media.Movie)
	if n.Load() != 1 {
		t.Errorf("requests = %d, want 1 (cached)", n.Load())
	}
	c.now = func() time.Time { return time.Now().Add(cacheTTL + time.Second) }
	c.Trending(media.Movie)
	if n.Load() != 2 {
		t.Errorf("requests after ttl = %d, want 2", n.Load())
	}
}

func TestFailuresAreNotCached(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, `{"results":[{"id":1,"title":"T"}]}`)
	})
	if _, err := c.Trending(media.Movie); err == nil {
		t.Fatal("first call should fail")
	}
	if got, err := c.Trending(media.Movie); err != nil || len(got) != 1 {
		t.Fatalf("second call = %v, %v", got, err)
	}
}

func TestDetailsUseExternalIDs(t *testing.T) {
	queries := make(chan string, 1)
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Path + "?" + r.URL.RawQuery
		io.WriteString(w, `{"id":603,"overview":"A hacker.","vote_average":8.2,"runtime":136,"release_date":"1999-03-30",
			"genres":[{"name":"Action"},{"name":"Sci-Fi"}],"production_countries":[{"name":"United States of America"}],
			"external_ids":{"imdb_id":"tt0133093"}}`)
	})
	d, err := c.Details("movie/603")
	if err != nil {
		t.Fatal(err)
	}
	query := <-queries
	if !strings.HasPrefix(query, "/movie/603?") || !strings.Contains(query, "append_to_response=external_ids") {
		t.Errorf("request = %s", query)
	}
	if d.Description != "A hacker." || d.Rating != "8.2" || d.Duration != "136 min" || d.Released != "1999-03-30" ||
		len(d.Genre) != 2 || d.Country != "United States of America" || d.IMDbID != "tt0133093" {
		t.Errorf("detail = %+v", d)
	}
}

func TestDetailsRefuseAndNeverCacheAResponseForAnotherTitle(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			io.WriteString(w, `{"id":604,"overview":"Another film.","release_date":"2003-05-15"}`)
			return
		}
		io.WriteString(w, `{"id":603,"overview":"A hacker.","release_date":"1999-03-30"}`)
	})
	if d, err := c.Details("movie/603"); err == nil {
		t.Fatalf("Details(movie/603) = %+v, nil; the response was for TMDB id 604", d)
	}
	d, err := c.Details("movie/603")
	if err != nil || d.Year != "1999" || calls.Load() != 2 {
		t.Fatalf("second Details = %+v, %v after %d calls; want 1999 fetched afresh", d, err, calls.Load())
	}
}

func TestDetailsRejectBadIDs(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request expected for a malformed id")
	})
	for _, id := range []string{"", "movie/", "movie/abc", "person/1", "movie/1/../2", "tv/-4", "flixhq-slug-123", "movie/free-the-exorcist-hd-75043", "movie/999999999999999999999999"} {
		if _, err := c.Details(id); err == nil {
			t.Errorf("Details(%q) = nil error", id)
		}
	}
}

func TestSeasonEpisodes(t *testing.T) {
	paths := make(chan string, 1)
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		io.WriteString(w, `{"episodes":[{"episode_number":1,"name":"Pilot"},{"episode_number":0,"name":"bad"},{"episode_number":2,"name":""}]}`)
	})
	eps, err := c.Season("tv/1399", 2)
	if err != nil {
		t.Fatal(err)
	}
	if path := <-paths; path != "/tv/1399/season/2" {
		t.Errorf("path = %s", path)
	}
	if len(eps) != 2 || eps[0].Number != 1 || eps[0].Title != "Pilot" || eps[1].Number != 2 {
		t.Errorf("episodes = %+v", eps)
	}
	if _, err := c.Season("movie/603", 1); err == nil {
		t.Error("Season on a movie id should error")
	}
	if _, err := c.Season("tv/1399", 0); err == nil {
		t.Error("Season 0 should error")
	}
}

func TestImageBaseFromConfiguration(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/configuration" {
			io.WriteString(w, `{"images":{"secure_base_url":"https://img.example/t/p/"}}`)
			return
		}
		io.WriteString(w, `{"results":[{"id":1,"title":"T","poster_path":"/p.jpg"}]}`)
	})
	got, err := c.Trending(media.Movie)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Poster != "https://img.example/t/p/w342/p.jpg" {
		t.Errorf("poster = %q", got[0].Poster)
	}
}

func TestImageBaseFallsBackWhenConfigurationFails(t *testing.T) {
	for _, cfgBody := range []string{
		`{"images":{"secure_base_url":"http://insecure/"}}`, `junk`, `{}`,
		`{"images":{"secure_base_url":"https://image.tmdb.org/t/p/#x"}}`,
		`{"images":{"secure_base_url":"https://img.example/t/p/?a=b"}}`,
		`{"images":{"secure_base_url":"https:///t/p/"}}`,
		`{"images":{"secure_base_url":"https://img.example/t/p/#"}}`,
		`{"images":{"secure_base_url":"https://img.example/t/p/?"}}`,
	} {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/configuration" {
				io.WriteString(w, cfgBody)
				return
			}
			io.WriteString(w, `{"results":[{"id":1,"title":"T","poster_path":"/p.jpg"}]}`)
		})
		got, err := c.Trending(media.Movie)
		if err != nil {
			t.Fatal(err)
		}
		if got[0].Poster != "https://image.tmdb.org/t/p/w342/p.jpg" {
			t.Errorf("config %q: poster = %q", cfgBody, got[0].Poster)
		}
	}
}

func TestTruncatedResponseIsNotCachedAndTheNextCallRecovers(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			io.WriteString(w, `{"results":[{"id":603,"tit`)
			return
		}
		io.WriteString(w, `{"results":[{"id":603,"title":"The Matrix","release_date":"1999-03-30"}]}`)
	})

	if _, err := c.Trending(media.Movie); err == nil {
		t.Fatal("truncated JSON decoded without error")
	}
	got, err := c.Trending(media.Movie)
	if err != nil || len(got) != 1 || got[0].ID != "movie/603" {
		t.Fatalf("retry = %v, %v; want the valid body, not the cached truncated one", got, err)
	}
}

func TestDecodeListMarksRowsAsFromTheCatalogue(t *testing.T) {
	got, err := decodeList([]byte(`{"results":[{"id":5,"title":"A"}]}`), media.Movie, nil)
	if err != nil || len(got) != 1 || !got[0].FromCatalogue {
		t.Fatalf("decodeList = %+v, %v; want one row with FromCatalogue", got, err)
	}
}

func TestMultiSearchRowsAreMarkedAsFromTheCatalogue(t *testing.T) {
	got, err := decodeRows([]byte(`{"results":[{"id":7,"media_type":"tv","name":"B"}]}`), media.Movie, true, nil)
	if err != nil || len(got) != 1 || !got[0].FromCatalogue {
		t.Fatalf("decodeRows = %+v, %v; want one row with FromCatalogue", got, err)
	}
}

func TestCacheDropsExpiredEntriesOnWrite(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[]}`)
	})
	c.Trending(media.Movie)
	c.now = func() time.Time { return time.Now().Add(cacheTTL + time.Second) }
	c.Trending(media.TV)
	if len(c.cache) != 1 {
		t.Errorf("cache holds %d entries after expiry, want 1", len(c.cache))
	}
}

func TestCacheIsBoundedAndKeepsFreshHits(t *testing.T) {
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		io.WriteString(w, `{"results":[]}`)
	})
	for i := 0; i < maxCacheEntries+20; i++ {
		if _, err := c.get("/search/tv", url.Values{"query": {strconv.Itoa(i)}}, nil); err != nil {
			t.Fatalf("fill request %d: %v", i, err)
		}
	}
	if n.Load() != maxCacheEntries+20 {
		t.Fatalf("server saw %d requests, want %d", n.Load(), maxCacheEntries+20)
	}
	if len(c.cache) > maxCacheEntries {
		t.Fatalf("cache holds %d entries, limit %d", len(c.cache), maxCacheEntries)
	}
	before := n.Load()
	last := maxCacheEntries + 19
	if _, err := c.get("/search/tv", url.Values{"query": {strconv.Itoa(last)}}, nil); err != nil {
		t.Fatalf("repeat request: %v", err)
	}
	if n.Load() != before {
		t.Error("most recent entry was evicted; fresh hit should be served from cache")
	}
}

func TestResponseWithoutAListEnvelopeIsNotCached(t *testing.T) {
	for name, bad := range map[string]string{
		"missing results": `{"status_message":"maintenance"}`,
		"results object":  `{"results":{"id":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					io.WriteString(w, bad)
					return
				}
				io.WriteString(w, `{"results":[{"id":603,"title":"The Matrix","release_date":"1999-03-30"}]}`)
			})
			if _, err := c.Trending(media.Movie); err == nil {
				t.Fatal("response without a list envelope decoded without error")
			}
			got, err := c.Trending(media.Movie)
			if err != nil || len(got) != 1 {
				t.Fatalf("retry = %v, %v; want the valid body, not the cached bad one", got, err)
			}
		})
	}
}

func TestMalformedDetailAndSeasonBodiesAreNotCached(t *testing.T) {
	cases := []struct {
		name string
		bad  string
		good string
		do   func(c *Client) error
	}{
		{"details", `{"overview":17}`, `{"id":603,"overview":"ok"}`, func(c *Client) error { _, err := c.Details("movie/603"); return err }},
		{"season", `{"episodes":"unavailable"}`, `{"episodes":[{"episode_number":1,"name":"Pilot"}]}`, func(c *Client) error { _, err := c.Season("tv/1399", 1); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					io.WriteString(w, tc.bad)
					return
				}
				io.WriteString(w, tc.good)
			})
			if err := tc.do(c); err == nil {
				t.Fatal("malformed body decoded without error")
			}
			if err := tc.do(c); err != nil {
				t.Fatalf("retry = %v; want the corrected body, not the cached bad one", err)
			}
		})
	}
}

func TestRedirectLoopStopsAtTenHops(t *testing.T) {
	var hits atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
	})
	if _, err := c.Trending(media.Movie); !errors.Is(err, errTooManyRedirects) {
		t.Fatalf("err = %v, want errTooManyRedirects", err)
	}
	if n := hits.Load(); n != 10 {
		t.Fatalf("server saw %d requests, want 10", n)
	}
}

func TestTMDBErrorAndEmptyBodiesAreNotCached(t *testing.T) {
	cases := []struct {
		name string
		bad  string
		good string
		do   func(c *Client) error
	}{
		{"list null", `{"results":null}`, `{"results":[{"id":603,"title":"M"}]}`, func(c *Client) error { _, err := c.Trending(media.Movie); return err }},
		{"details empty", `{}`, `{"id":603,"overview":"ok"}`, func(c *Client) error { _, err := c.Details("movie/603"); return err }},
		{"details error object", `{"status_code":34,"status_message":"The resource you requested could not be found.","success":false}`, `{"id":603,"overview":"ok"}`, func(c *Client) error { _, err := c.Details("movie/603"); return err }},
		{"season empty", `{}`, `{"episodes":[{"episode_number":1,"name":"Pilot"}]}`, func(c *Client) error { _, err := c.Season("tv/1399", 1); return err }},
		{"season error object", `{"status_code":34,"status_message":"not found"}`, `{"episodes":[{"episode_number":1,"name":"Pilot"}]}`, func(c *Client) error { _, err := c.Season("tv/1399", 1); return err }},
		{"season null episodes", `{"episodes":null}`, `{"episodes":[{"episode_number":1,"name":"Pilot"}]}`, func(c *Client) error { _, err := c.Season("tv/1399", 1); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					io.WriteString(w, tc.bad)
					return
				}
				io.WriteString(w, tc.good)
			})
			if err := tc.do(c); err == nil {
				t.Fatal("body decoded without error")
			}
			if err := tc.do(c); err != nil {
				t.Fatalf("retry = %v; want the corrected body, not a cached bad one", err)
			}
		})
	}
}

func TestEmptyButWellFormedBodiesAreValidAndCached(t *testing.T) {
	cases := map[string]struct {
		body string
		do   func(c *Client) error
	}{
		"empty list":     {`{"results":[]}`, func(c *Client) error { _, err := c.Trending(media.Movie); return err }},
		"unaired season": {`{"episodes":[]}`, func(c *Client) error { _, err := c.Season("tv/1399", 3); return err }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.WriteString(w, tc.body)
			})
			for i := 0; i < 2; i++ {
				if err := tc.do(c); err != nil {
					t.Fatalf("call %d = %v, want no error for a well-formed empty body", i+1, err)
				}
			}
			if n := calls.Load(); n != 1 {
				t.Fatalf("server saw %d requests, want 1 (the empty body is cached)", n)
			}
		})
	}
}

func TestSeasonRejectsAResponseForAnotherSeasonOrShow(t *testing.T) {
	var body atomic.Value
	var calls atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, body.Load().(string))
	})
	for name, bad := range map[string]string{
		"season":         `{"season_number":3,"episodes":[{"episode_number":1,"name":"x","season_number":3,"show_id":1399}]}`,
		"episode season": `{"episodes":[{"episode_number":1,"name":"x","season_number":3,"show_id":1399}]}`,
		"show":           `{"season_number":2,"episodes":[{"episode_number":1,"name":"x","season_number":2,"show_id":7}]}`,
	} {
		body.Store(bad)
		if _, err := c.Season("tv/1399", 2); err == nil {
			t.Errorf("%s mismatch accepted", name)
		}
	}
	body.Store(`{"season_number":2,"episodes":[{"episode_number":1,"name":"Pilot","season_number":2,"show_id":1399}]}`)
	eps, err := c.Season("tv/1399", 2)
	if err != nil || len(eps) != 1 {
		t.Fatalf("corrected response = %v, %v; want it served after the mismatches", eps, err)
	}
	body.Store(`{"season_number":2,"episodes":[]}`)
	c2, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body.Load().(string)) })
	if _, err := c2.Season("tv/1399", 2); err != nil {
		t.Errorf("correctly identified empty season rejected: %v", err)
	}
}

func TestAnEarlierFetchDoesNotOverwriteALaterStartedOne(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		i := n.Add(1)
		started <- struct{}{}
		if i == 1 {
			<-release
			io.WriteString(w, `{"id":1,"first_air_date":"2013-01-15"}`)
			return
		}
		io.WriteString(w, `{"id":1,"first_air_date":"2020-01-15"}`)
	})
	var once sync.Once
	releaseOnce := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseOnce)
	done := make(chan struct{})
	var firstYear string
	go func() {
		if d, err := c.Details("tv/1"); err == nil {
			firstYear = d.Year
		}
		close(done)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("the earlier Details returned before its request reached the server")
	case <-time.After(5 * time.Second):
		t.Fatal("the earlier Details request never reached the server")
	}
	c.mu.Lock()
	c.cache = map[string]cacheEntry{}
	c.mu.Unlock()
	if d, err := c.Details("tv/1"); err != nil || d.Year != "2020" {
		t.Fatalf("later Details = %+v, %v", d, err)
	}
	releaseOnce()
	<-done
	if firstYear != "2020" {
		t.Fatalf("the earlier fetch returned year %q, want the newer cached 2020 it was superseded by", firstYear)
	}
	if d, err := c.Details("tv/1"); err != nil || d.Year != "2020" {
		t.Fatalf("Details after the earlier fetch finished = %+v, %v; want the later 2020 kept", d, err)
	}
}

func TestAnEarlierFetchDoesNotEvictTheLaterOneUnderCapacityPressure(t *testing.T) {
	var c *Client
	const key = "/search/tv?query=a"
	c, _ = newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		// While this fetch is in flight a later-started one for the same key
		// completes, and the cache fills up with other entries.
		c.mu.Lock()
		old := time.Now().Add(-time.Minute)
		c.cache[key] = cacheEntry{body: []byte(`{"results":[1]}`), at: old, start: 99}
		for i := 0; i < maxCacheEntries-1; i++ {
			c.cache["k"+strconv.Itoa(i)] = cacheEntry{body: []byte("{}"), at: time.Now(), start: 99}
		}
		c.mu.Unlock()
		io.WriteString(w, `{"results":[]}`)
	})
	if _, err := c.get("/search/tv", url.Values{"query": {"a"}}, nil); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.cache[key]; !ok || e.start != 99 {
		t.Fatalf("entry = %+v, %v; want the later fetch's answer kept", e, ok)
	}
}

func TestAnEarlierFetchKeepsTheLaterAnswerThroughCapacityPressure(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var n atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/2") {
			io.WriteString(w, `{"id":2,"first_air_date":"2000-01-15"}`)
			return
		}
		i := n.Add(1)
		started <- struct{}{}
		if i == 1 {
			<-release
			io.WriteString(w, `{"id":1,"first_air_date":"2013-01-15"}`)
			return
		}
		io.WriteString(w, `{"id":1,"first_air_date":"2020-01-15"}`)
	})
	var once sync.Once
	releaseOnce := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseOnce)
	done := make(chan struct{})
	var firstYear string
	go func() {
		if d, err := c.Details("tv/1"); err == nil {
			firstYear = d.Year
		}
		close(done)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("the earlier Details returned before its request reached the server")
	case <-time.After(5 * time.Second):
		t.Fatal("the earlier Details request never reached the server")
	}
	if d, err := c.Details("tv/1"); err != nil || d.Year != "2020" {
		t.Fatalf("later Details = %+v, %v", d, err)
	}
	c.mu.Lock()
	for i := 0; i < maxCacheEntries; i++ {
		c.cache["k"+strconv.Itoa(i)] = cacheEntry{body: []byte("{}"), at: time.Now().Add(time.Minute), start: 1}
	}
	c.mu.Unlock()
	if _, err := c.Details("tv/2"); err != nil {
		t.Fatal(err)
	}
	releaseOnce()
	<-done
	if firstYear != "2020" {
		t.Fatalf("the earlier fetch returned year %q, want the later 2020 kept through eviction pressure", firstYear)
	}
}

func TestMultiSearchDropsRowsWithoutAMediaType(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[{"id":7,"name":"Someone"},{"id":603,"media_type":"movie","title":"The Matrix"}]}`)
	})
	got, err := c.Search("x")
	if err != nil || len(got) != 1 || got[0].ID != "movie/603" {
		t.Fatalf("Search = %+v, %v; want only movie/603", got, err)
	}
}

func TestYearIsTakenOnlyFromADigitYear(t *testing.T) {
	for in, want := range map[string]string{"2013-04-01": "2013", "+123-04-01": "", "-123-04-01": "", "0000-00-00": "", "soon": ""} {
		if got := year(in); got != want {
			t.Errorf("year(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckSeasonComparesShowIDsNumerically(t *testing.T) {
	body := []byte(`{"episodes":[{"show_id":1399,"episode_number":1}]}`)
	if err := checkSeason("01399", 1)(body); err != nil {
		t.Fatalf("checkSeason(01399) = %v, want the same show accepted", err)
	}
	if err := checkSeason("1400", 1)(body); err == nil {
		t.Fatal("checkSeason accepted another show")
	}
}

func TestKeyRejectedNamesBothKeySources(t *testing.T) {
	msg := ErrKeyRejected.Error()
	for _, want := range []string{"tmdb_api_key", config.TMDBKeyEnv} {
		if !strings.Contains(msg, want) {
			t.Errorf("ErrKeyRejected = %q, want it to name %s", msg, want)
		}
	}
}

func TestNewWithBaseSetsTheRequestTimeout(t *testing.T) {
	c := NewWithBase(testKey, "http://unused", &http.Client{})
	if c.http.Timeout != requestTimeout {
		t.Errorf("Timeout = %v, want %v", c.http.Timeout, requestTimeout)
	}
}

func TestSingleTypeListsGiveUntypedRowsTheirType(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"results":[{"id":1,"name":"T","title":"T"}]}`)
	})
	for name, tc := range map[string]struct {
		do     func() ([]media.SearchResult, error)
		wantID string
		want   media.MediaType
	}{
		"popular tv":    {func() ([]media.SearchResult, error) { return c.Popular(media.TV) }, "tv/1", media.TV},
		"recent tv":     {func() ([]media.SearchResult, error) { return c.Recent(media.TV) }, "tv/1", media.TV},
		"anime":         {c.Anime, "tv/1", media.TV},
		"popular movie": {func() ([]media.SearchResult, error) { return c.Popular(media.Movie) }, "movie/1", media.Movie},
	} {
		got, err := tc.do()
		if err != nil || len(got) != 1 || got[0].ID != tc.wantID || got[0].Type != tc.want {
			t.Errorf("%s = %+v, %v; want one row %s of type %v", name, got, err, tc.wantID, tc.want)
		}
	}
}
