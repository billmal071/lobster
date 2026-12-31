package tbcpl

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const listCap = 1 << 20

const altJSON = `{"categories":[{"id":"movies","name":"M","sites":[
	{"name":"Alt","url":"https://alt.example/","enabled":true,"status":"trusted"}]}]}`

func serve(t *testing.T, contentType, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func notFound(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		http.Error(w, "<!DOCTYPE html><html>404</html>", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) printf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func hasSite(cat *Catalog, url string) bool {
	for _, s := range cat.Sites {
		if s.URL == url {
			return true
		}
	}
	return false
}

func writeAgedCache(t *testing.T, body string, age time.Duration) string {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	if err := os.WriteFile(cache, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(cache, when, when); err != nil {
		t.Fatal(err)
	}
	return cache
}

func TestLoadNeverCachesAnHTMLBodyServedWith200(t *testing.T) {
	useBases(t, serve(t, "text/plain", "<!DOCTYPE html><html><body>moved</body></html>"))
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if len(cat.Sites) == 0 {
		t.Fatal("embedded snapshot not used after an HTML body")
	}
	if _, err := os.Stat(cache); err == nil {
		t.Fatal("an HTML body was written to the cache")
	}
}

func TestLoadNeverCachesAResponseLabelledHTML(t *testing.T) {
	useBases(t, serve(t, "text/html; charset=utf-8", altJSON))
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if hasSite(cat, "https://alt.example/") {
		t.Fatal("a text/html response was used as the list")
	}
	if _, err := os.Stat(cache); err == nil {
		t.Fatal("a text/html response was written to the cache")
	}
}

func TestLoadNeverCachesHTMLWithAnUnparseableContentType(t *testing.T) {
	useBases(t, serve(t, "text/html; charset=utf-8; charset=ascii", altJSON))
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if hasSite(cat, "https://alt.example/") {
		t.Fatal("a text/html response with duplicate parameters was used as the list")
	}
	if _, err := os.Stat(cache); err == nil {
		t.Fatal("a text/html response with duplicate parameters was written to the cache")
	}
}

func TestIsHTMLContentType(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"application/json", false},
		{"application/json; charset=utf-8; charset=ascii", false},
		{"text/plain; charset=utf-8", false},
		{"application/octet-stream", false},
		{"text/html", true},
		{"Text/HTML; Charset=UTF-8", true},
		{"text/html; charset=utf-8; charset=ascii", true},
		{" text/html ;charset", true},
		{"application/xhtml+xml", true},
		{"APPLICATION/XHTML+XML; charset=utf-8; charset=utf-8", true},
	}
	for _, tc := range cases {
		if got := isHTMLContentType(tc.header); got != tc.want {
			t.Errorf("isHTMLContentType(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestLoadUsesStaleCacheWithinAgeCapWhenAllBasesFail(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, altJSON, 10*24*time.Hour)
	var warn recorder
	cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("stale cache within the cap not used: %+v", cat.Sites)
	}
	if len(warn.lines) != 0 {
		t.Fatalf("unexpected warning for a cache inside the cap: %q", warn.lines)
	}
}

func TestLoadPrefersSnapshotOverCacheBeyondAgeCapAndWarns(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, altJSON, 40*24*time.Hour)
	var warn recorder
	cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
	if hasSite(cat, "https://alt.example/") {
		t.Fatal("cache older than the cap was used")
	}
	if len(cat.Sites) == 0 {
		t.Fatal("embedded snapshot not used")
	}
	if len(warn.lines) != 1 {
		t.Fatalf("want exactly one warning, got %q", warn.lines)
	}
	if !strings.HasPrefix(warn.lines[0], "TBCPL list is 40 days old; refresh failed: ") || !strings.Contains(warn.lines[0], "http 404") {
		t.Fatalf("warning = %q", warn.lines[0])
	}
}

func TestLoadRewritesStaleCacheOnSuccess(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("cache not rewritten: %q", got)
	}
}

func TestLoadRejectsOversizedBody(t *testing.T) {
	big := `{"categories":[{"id":"movies","name":"M","sites":[{"name":"Big","url":"https://big.example/","enabled":true,"status":"trusted"}]}]}` +
		strings.Repeat(" ", listCap)
	useBases(t, serve(t, "", big))
	cache := writeAgedCache(t, altJSON, 2*time.Hour)
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if hasSite(cat, "https://big.example/") || !hasSite(cat, "https://alt.example/") {
		t.Fatalf("oversized body not rejected for the stale cache: %+v", cat.Sites)
	}
}

func TestLoadAcceptsBodyAtTheSizeCap(t *testing.T) {
	body := `{"categories":[{"id":"movies","name":"M","sites":[{"name":"Big","url":"https://big.example/","enabled":true,"status":"trusted"}]}]}`
	body += strings.Repeat(" ", listCap-len(body))
	useBases(t, serve(t, "", body))
	cat := NewClient(filepath.Join(t.TempDir(), "c.json"), time.Hour, nil, nil).Load(context.Background(), "")
	if !hasSite(cat, "https://big.example/") {
		t.Fatalf("a %d-byte list was refused", len(body))
	}
}

func TestLoadWarningNamesMalformedJSONAsTheReason(t *testing.T) {
	useBases(t, serve(t, "", `{"categories":[{"id":`))
	cache := writeAgedCache(t, altJSON, 31*24*time.Hour)
	var warn recorder
	NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
	if len(warn.lines) != 1 || !strings.Contains(warn.lines[0], "unexpected end of JSON input") {
		t.Fatalf("warnings = %q", warn.lines)
	}
}

func TestLoadRefusesListWithNoSites(t *testing.T) {
	for _, body := range []string{`{"categories":[]}`, `{}`, `null`, `{"categories":[{"id":"movies","sites":[]}]}`} {
		t.Run(body, func(t *testing.T) {
			useBases(t, serve(t, "", body))
			cache := writeAgedCache(t, altJSON, 2*time.Hour)
			var warn recorder
			cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
			if !hasSite(cat, "https://alt.example/") {
				t.Fatalf("empty list accepted over the stale cache: %+v", cat.Sites)
			}
			if cat.DroppedCache != nil || len(warn.lines) != 0 {
				t.Fatalf("DroppedCache = %+v, warnings = %q; want neither while a usable cache stands in", cat.DroppedCache, warn.lines)
			}
		})
	}
}

func TestLoadNeverCachesListWithNoSites(t *testing.T) {
	useBases(t, serve(t, "", `{"categories":[]}`))
	cache := writeAgedCache(t, altJSON, 2*time.Hour)
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("empty list overwrote the cache: %q", got)
	}
}

func TestParseDropsDuplicateSitesWithinACategory(t *testing.T) {
	c, err := Parse([]byte(`{"categories":[
		{"id":"movies","sites":[
			{"name":"A","url":"https://a.example/","enabled":true,"status":"trusted"},
			{"name":"A again","url":"https://a.example/","enabled":true,"status":"trusted"}]},
		{"id":"anime","sites":[
			{"name":"A","url":"https://a.example/","enabled":true,"status":"trusted"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ByCategory("movies")) != 1 || c.ByCategory("movies")[0].Name != "A" {
		t.Fatalf("movies = %+v, want the first entry only", c.ByCategory("movies"))
	}
	if len(c.ByCategory("anime")) != 1 {
		t.Fatalf("the same URL in another category was dropped: %+v", c.Sites)
	}
}

func TestParseDropsADuplicateSiteSpelledWithJSONEscapes(t *testing.T) {
	c, err := Parse([]byte(`{"categories":[{"id":"livetv","sites":[
		{"name":"Plain","url":"https://a.example/x.m3u","enabled":true,"status":"trusted"},
		{"name":"Escaped slashes","url":"https:\/\/a.example/x.m3u","enabled":true,"status":"trusted"},
		{"name":"Escaped letter","url":"https://\u0061.example/x.m3u","enabled":true,"status":"trusted"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sites) != 1 || c.Sites[0].Name != "Plain" || c.Sites[0].URL != "https://a.example/x.m3u" {
		t.Fatalf("sites = %+v, want the first spelling of the one URL only", c.Sites)
	}
}

func TestLoadMergedRejectsBadRegionCodes(t *testing.T) {
	for _, region := range []string{
		"../x", "../../links", "INDIA/../x", "INDIA?x=1", "INDIA#x", "IN DIA", "india",
		"INDİA", "日本", strings.Repeat("A", 33), "%2e%2e",
	} {
		t.Run(region, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.RequestURI())
				mu.Unlock()
				w.Write([]byte(sampleJSON))
			}))
			t.Cleanup(srv.Close)
			useBases(t, srv.URL)
			var warn recorder
			cat := NewClient(filepath.Join(t.TempDir(), "c.json"), time.Hour, nil, warn.printf).LoadMerged(context.Background(), region)
			mu.Lock()
			defer mu.Unlock()
			if len(paths) != 1 || paths[0] != "/links.json" {
				t.Fatalf("requests = %q, want only the global list", paths)
			}
			if len(cat.Sites) != 4 {
				t.Fatalf("global list not returned: %+v", cat.Sites)
			}
			if len(warn.lines) != 1 || !strings.Contains(warn.lines[0], "tbcpl_region") {
				t.Fatalf("warnings = %q, want one naming tbcpl_region", warn.lines)
			}
		})
	}
}

func TestLoadMergedAcceptsLongestValidRegionCode(t *testing.T) {
	code := strings.Repeat("A", 32)
	mux := http.NewServeMux()
	mux.HandleFunc("/links.json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sampleJSON)) })
	mux.HandleFunc("/Region-Links/links."+code+".json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(altJSON)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	useBases(t, srv.URL)
	cat := NewClient(filepath.Join(t.TempDir(), "c.json"), time.Hour, nil, nil).LoadMerged(context.Background(), code)
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("valid region code not fetched: %+v", cat.Sites)
	}
}

func TestDefaultBasesAreTBCPLOnly(t *testing.T) {
	if len(bases) != 1 || bases[0] != "https://tbcpl.lol" {
		t.Fatalf("bases = %q, want only https://tbcpl.lol", bases)
	}
}

func TestLoadWarningNamesHTMLBodyAsTheReason(t *testing.T) {
	page := serve(t, "text/plain", "\n  <!DOCTYPE html><html></html>")
	useBases(t, page)
	cache := writeAgedCache(t, altJSON, 31*24*time.Hour)
	var warn recorder
	NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
	if len(warn.lines) != 1 || !strings.Contains(warn.lines[0], "got an HTML page, not a JSON list") {
		t.Fatalf("warnings = %q", warn.lines)
	}
}

func stalling(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestLoadSpendsAtMostOneTimeoutAcrossStallingBases(t *testing.T) {
	useBases(t, stalling(t), stalling(t))
	cl := NewClient(filepath.Join(t.TempDir(), "none.json"), time.Hour, nil, nil)
	const timeout = 400 * time.Millisecond
	cl.http.Timeout = timeout
	start := time.Now()
	cat := cl.Load(context.Background(), "")
	if elapsed := time.Since(start); elapsed > timeout+timeout/2 {
		t.Fatalf("Load took %v with two stalling bases, want at most about one %v timeout", elapsed, timeout)
	}
	if len(cat.Sites) == 0 {
		t.Fatal("embedded snapshot not used after the timeout")
	}
}

func TestLoadStopsWhenTheCallerCancels(t *testing.T) {
	useBases(t, stalling(t))
	cl := NewClient(filepath.Join(t.TempDir(), "none.json"), time.Hour, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	cl.Load(ctx, "")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Load took %v after the caller's 200ms deadline", elapsed)
	}
}

func TestLoadRecordsTheDroppedOverAgeCache(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, altJSON, 31*24*time.Hour)
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if cat.DroppedCache == nil {
		t.Fatal("DroppedCache not set after an over-age cache was set aside")
	}
	if cat.DroppedCache.AgeDays != 31 || cat.DroppedCache.NoSites || !strings.Contains(cat.DroppedCache.Err, "http 404") {
		t.Fatalf("DroppedCache = %+v, want 31 days and the 404", *cat.DroppedCache)
	}
}

func TestLoadLeavesDroppedCacheUnsetWithoutAnOverAgeCache(t *testing.T) {
	cases := map[string]func(t *testing.T) *Catalog{
		"fresh cache": func(t *testing.T) *Catalog {
			useBases(t, notFound(t))
			cache := writeAgedCache(t, altJSON, time.Minute)
			return NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
		},
		"stale cache inside the cap": func(t *testing.T) *Catalog {
			useBases(t, notFound(t))
			cache := writeAgedCache(t, altJSON, 10*24*time.Hour)
			return NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
		},
		"no cache at all": func(t *testing.T) *Catalog {
			useBases(t, notFound(t))
			return NewClient(filepath.Join(t.TempDir(), "none.json"), time.Hour, nil, nil).Load(context.Background(), "")
		},
	}
	for name, load := range cases {
		t.Run(name, func(t *testing.T) {
			if cat := load(t); cat.DroppedCache != nil {
				t.Fatalf("DroppedCache = %+v, want nil", *cat.DroppedCache)
			}
		})
	}
}

func TestLoadMergedKeepsTheDroppedCacheRecord(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Region-Links/links.US.json" {
			w.Write([]byte(altJSON))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	useBases(t, srv.URL)
	cache := writeAgedCache(t, sampleJSON, 31*24*time.Hour)
	cat := NewClient(cache, time.Hour, nil, nil).LoadMerged(context.Background(), "US")
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("region overlay missing: %+v", cat.Sites)
	}
	if cat.DroppedCache == nil || cat.DroppedCache.AgeDays != 31 {
		t.Fatalf("DroppedCache = %+v, want the 31-day record carried through the merge", cat.DroppedCache)
	}
}

type rewriteOnRead struct {
	fs.File
	rewrite func()
}

func (f *rewriteOnRead) Read(p []byte) (int, error) {
	if f.rewrite != nil {
		f.rewrite()
	}
	return f.File.Read(p)
}

func rewriteCacheOnRead(t *testing.T, cl *Client, armed func() bool, rewrites int, age func(n int) time.Duration) {
	t.Helper()
	n := 0
	cl.openCache = func(name string) (fs.File, error) {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		once := false
		return &rewriteOnRead{File: f, rewrite: func() {
			if once || !armed() || n >= rewrites {
				return
			}
			once = true
			n++
			if err := os.WriteFile(name, []byte(altJSON), 0o644); err != nil {
				t.Error(err)
			}
			when := time.Now().Add(-age(n))
			if err := os.Chtimes(name, when, when); err != nil {
				t.Error(err)
			}
		}}, nil
	}
}

func TestLoadAgesTheCacheFromTheBytesItRead(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, sampleJSON, 40*24*time.Hour)
	var warn recorder
	fetchFailed := false
	logf := func(format string, _ ...any) {
		if strings.HasPrefix(format, "tbcpl: fetch failed") {
			fetchFailed = true
		}
	}
	cl := NewClient(cache, time.Hour, logf, warn.printf)
	rewriteCacheOnRead(t, cl, func() bool { return fetchFailed }, 1, func(int) time.Duration { return 2 * time.Hour })
	cat := cl.Load(context.Background(), "")
	if !hasSite(cat, "https://alt.example/") || cat.DroppedCache != nil {
		t.Fatalf("a cache rewritten during the read was aged by the old file: alt site %v, dropped %+v", hasSite(cat, "https://alt.example/"), cat.DroppedCache)
	}
	if len(warn.lines) != 0 {
		t.Fatalf("unexpected warning: %q", warn.lines)
	}
}

func TestLoadRefusesACacheThatKeepsChangingWhileRead(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, sampleJSON, 40*24*time.Hour)
	var warn recorder
	cl := NewClient(cache, time.Hour, nil, warn.printf)
	rewriteCacheOnRead(t, cl, func() bool { return true }, 1000, func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour })
	cat := cl.Load(context.Background(), "")
	if hasSite(cat, "https://alt.example/") || cat.DroppedCache != nil || len(cat.Sites) == 0 {
		t.Fatalf("want the snapshot for a cache that never reads consistently: alt site %v, %d sites, dropped %+v", hasSite(cat, "https://alt.example/"), len(cat.Sites), cat.DroppedCache)
	}
	if len(warn.lines) != 0 {
		t.Fatalf("unexpected warning: %q", warn.lines)
	}
}

func TestLoadReportsACachedListWithNoSitesAsDropped(t *testing.T) {
	ages := map[string]struct {
		age  time.Duration
		days int
	}{
		"one minute old": {time.Minute, 0},
		"31 days old":    {31 * 24 * time.Hour, 31},
	}
	for name, tc := range ages {
		t.Run(name, func(t *testing.T) {
			useBases(t, notFound(t))
			cache := writeAgedCache(t, `{"categories":[]}`, tc.age)
			var warn recorder
			cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
			if len(cat.Sites) == 0 {
				t.Fatal("embedded snapshot not used")
			}
			if cat.DroppedCache == nil {
				t.Fatal("DroppedCache not set after a cache naming no sites was set aside")
			}
			if cat.DroppedCache.AgeDays != tc.days || !cat.DroppedCache.NoSites || !strings.Contains(cat.DroppedCache.Err, "http 404") {
				t.Fatalf("DroppedCache = %+v, want NoSites, %d days and the 404", *cat.DroppedCache, tc.days)
			}
			if len(warn.lines) != 1 {
				t.Fatalf("want exactly one warning, got %q", warn.lines)
			}
			if !strings.HasPrefix(warn.lines[0], "TBCPL cache names no sites; refresh failed: ") || !strings.Contains(warn.lines[0], "http 404") {
				t.Fatalf("warning = %q", warn.lines[0])
			}
		})
	}
}

func TestLoadLeavesDroppedCacheUnsetForAnUnparseableCache(t *testing.T) {
	useBases(t, notFound(t))
	cache := writeAgedCache(t, `{"categories":`, time.Minute)
	var warn recorder
	cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
	if cat.DroppedCache != nil || len(warn.lines) != 0 {
		t.Fatalf("DroppedCache = %+v, warnings = %q; want neither for a cache that is not a list", cat.DroppedCache, warn.lines)
	}
	if len(cat.Sites) == 0 {
		t.Fatal("embedded snapshot not used")
	}
}

func TestLoadWarnsWhenTheRefreshedListNamesNoSitesAndNoCacheStandsIn(t *testing.T) {
	caches := map[string]func(t *testing.T) string{
		"no cache":          func(t *testing.T) string { return filepath.Join(t.TempDir(), "none.json") },
		"unparseable cache": func(t *testing.T) string { return writeAgedCache(t, `{"categories":`, time.Minute) },
	}
	for _, body := range []string{`{"categories":[]}`, `{}`, `null`, `{"categories":[{"id":"movies","sites":[]}]}`} {
		for name, cache := range caches {
			t.Run(name+" "+body, func(t *testing.T) {
				useBases(t, serve(t, "", body), notFound(t))
				var warn recorder
				cat := NewClient(cache(t), time.Hour, nil, warn.printf).Load(context.Background(), "")
				if len(cat.Sites) == 0 {
					t.Fatal("embedded snapshot not used")
				}
				d := cat.DroppedCache
				if d == nil || !d.NoSites || d.AgeDays != 0 || !strings.Contains(d.Err, "list names no sites") {
					t.Fatalf("DroppedCache = %+v, want NoSites, 0 days and the empty-list error", d)
				}
				if len(warn.lines) != 1 {
					t.Fatalf("want exactly one warning, got %q", warn.lines)
				}
				if !strings.HasPrefix(warn.lines[0], "TBCPL refresh failed: ") || !strings.Contains(warn.lines[0], "list names no sites") ||
					!strings.HasSuffix(warn.lines[0], "; no cached list, using the built-in list") {
					t.Fatalf("warning = %q", warn.lines[0])
				}
			})
		}
	}
}

func TestLoadStaysSilentWithNoCacheWhenTheRefreshFailsAnotherWay(t *testing.T) {
	bodies := map[string]string{"malformed JSON": `{"categories":`, "HTML page": "<html></html>"}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			useBases(t, serve(t, "", body))
			var warn recorder
			cache := filepath.Join(t.TempDir(), "none.json")
			cat := NewClient(cache, time.Hour, nil, warn.printf).Load(context.Background(), "")
			if cat.DroppedCache != nil || len(warn.lines) != 0 {
				t.Fatalf("DroppedCache = %+v, warnings = %q; want neither", cat.DroppedCache, warn.lines)
			}
		})
	}
}

func TestLoadMergedDoesNotWarnForARegionListThatNamesNoSites(t *testing.T) {
	serveLists(t, sampleJSON, `{"categories":[]}`)
	var warn recorder
	cache := filepath.Join(t.TempDir(), "c.json")
	cat := NewClient(cache, time.Hour, nil, warn.printf).LoadMerged(context.Background(), "US")
	if cat.DroppedCache != nil || len(warn.lines) != 0 {
		t.Fatalf("DroppedCache = %+v, warnings = %q; want neither", cat.DroppedCache, warn.lines)
	}
}
