package provider

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"lobster/internal/media"
)

func vrSeal(t *testing.T, key []byte, plain string) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(iv, iv, []byte(plain), nil))
}

func vrKey(t *testing.T) []byte {
	t.Helper()
	key, err := hex.DecodeString(vidrockKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

type vrSrv struct {
	Name, Enc, Lang, Type string
}

func vrJSON(servers []vrSrv) string {
	parts := make([]string, 0, len(servers))
	for _, s := range servers {
		parts = append(parts, fmt.Sprintf(`%q:{"url":%q,"language":%q,"flag":"","type":%q}`, s.Name, s.Enc, s.Lang, s.Type))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

type vrHarness struct {
	v *Vidrock

	mu        sync.Mutex
	apiPaths  []string
	playlists map[string]int
	referers  []string
	bodies    map[string]string
	gated     bool
}

func (h *vrHarness) apiCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.apiPaths)
}

func (h *vrHarness) playlistHits(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.playlists[name]
}

// vrNew serves apiBody at /api/... and, under /p/<name>.m3u8, a valid
// playlist for every name in good; any other name answers 404.
func vrNew(t *testing.T, apiBody func(host string) string, good ...string) *vrHarness {
	t.Helper()
	h := &vrHarness{playlists: map[string]int{}, bodies: map[string]string{}}
	okNames := map[string]bool{}
	for _, g := range good {
		okNames[g] = true
	}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/"):
			h.apiPaths = append(h.apiPaths, r.URL.Path)
			fmt.Fprint(w, apiBody(srv.URL))
		case strings.HasPrefix(r.URL.Path, "/p/"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/p/"), ".m3u8")
			h.playlists[name]++
			h.referers = append(h.referers, r.Header.Get("Referer"))
			if h.gated && (r.Header.Get("Referer") != "https://vidrock.to/" || r.Header.Get("Origin") != "https://vidrock.to") {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if !okNames[name] {
				http.NotFound(w, r)
				return
			}
			if body, ok := h.bodies[name]; ok {
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttps://cdn.example/v.m3u8\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	h.v = NewVidrock()
	h.v.base = srv.URL
	h.v.client = srv.Client()
	h.v.allowLocal = true
	return h
}

func vrSealURL(t *testing.T, host, name string) string {
	return vrSeal(t, vrKey(t), host+"/p/"+name+".m3u8")
}

func TestVidrockKeyIsA32ByteHexConstant(t *testing.T) {
	key, err := hex.DecodeString(vidrockKeyHex)
	if err != nil || len(key) != 32 {
		t.Fatalf("vidrockKeyHex = %q: want 64 hex chars (32 bytes), got %d bytes, err %v", vidrockKeyHex, len(key), err)
	}
}

// Captured from https://vidrock.to/api/tv/219/1/1 (Orion) on 2026-11-16; it
// fails the moment the constant stops matching the site's bundle.
func TestVidrockKeyDecryptsACapturedSiteValue(t *testing.T) {
	const captured = "lo-sYTkz8aRbRBWd9QDTyTif54DDEXPKQXN4hRw7pKalbXGCnlDvrjW2CT_I95XBQlx4e0JGAV8DSFSqJzidbV6uHy-zSeCQIcw4ngt606eBNlgBglskKY_Bg95qw1t8pwiLPEVNpm3QpifFitDwKBHMxxL0N38QWWLHIkFa470xDf6AWNDAYiC8"
	got, err := vidrockDecrypt(captured)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	want := "https://stellarpathways.xyz/file2/YTFlZDVjMGU1YzQ4YjYxMmEzZDhlMTEzZWZlMjcxN2UxNzk0NTUzNDU2MTY4NzYz/master.m3u8"
	if got != want {
		t.Fatalf("decrypted = %q, want %q", got, want)
	}
}

func TestVidrockWatchResolvesATVEpisodeByTMDBID(t *testing.T) {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "Nova"},
			{Name: "Orion", Enc: vrSealURL(t, host, "orion"), Lang: "English", Type: "hls"},
		})
	}, "orion")
	stream, err := h.v.Watch("tv/219", "219:1:1", "Default", "1080")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if !strings.HasSuffix(stream.URL, "/p/orion.m3u8") || !strings.HasPrefix(stream.URL, "https://") {
		t.Fatalf("stream URL = %q", stream.URL)
	}
	if len(h.apiPaths) != 1 || h.apiPaths[0] != "/api/tv/219/1/1" {
		t.Fatalf("api paths = %v, want /api/tv/219/1/1", h.apiPaths)
	}
	if stream.Quality != "" {
		t.Fatalf("quality = %q, want empty: the playlist advertises no RESOLUTION, so the height is unknown", stream.Quality)
	}
}

func TestVidrockWatchResolvesAMovieByTMDBID(t *testing.T) {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{{Name: "Orion", Enc: vrSealURL(t, host, "m"), Lang: "English", Type: "hls"}})
	}, "m")
	if _, err := h.v.Watch("movie/603", "", "Default", "best"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if len(h.apiPaths) != 1 || h.apiPaths[0] != "/api/movie/603" {
		t.Fatalf("api paths = %v, want /api/movie/603", h.apiPaths)
	}
}

func TestVidrockWatchAllEmptyEntriesSaysNoStream(t *testing.T) {
	h := vrNew(t, func(string) string {
		return vrJSON([]vrSrv{{Name: "Nova"}, {Name: "Atlas"}})
	})
	_, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err == nil || err.Error() != "vidrock has no stream for this title" {
		t.Fatalf("err = %v, want exactly %q", err, "vidrock has no stream for this title")
	}
}

func TestVidrockWatchJSONNullSaysNoStream(t *testing.T) {
	h := vrNew(t, func(string) string { return "null" })
	_, err := h.v.Watch("movie/1", "", "Default", "1080")
	if err == nil || !strings.Contains(err.Error(), "vidrock has no stream for this title") {
		t.Fatalf("err = %v", err)
	}
}

func TestVidrockWatchMalformedJSONIsAnError(t *testing.T) {
	for _, body := range []string{"", "[]", "<html>blocked</html>", `{"Orion":`} {
		h := vrNew(t, func(string) string { return body })
		if _, err := h.v.Watch("movie/1", "", "Default", "1080"); err == nil {
			t.Errorf("body %q: want an error", body)
		}
	}
}

func TestVidrockWatchSkipsUndecodableEntries(t *testing.T) {
	short := base64.RawURLEncoding.EncodeToString(make([]byte, 27))
	otherKey := make([]byte, 32)
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: "!!!not base64!!!", Lang: "English", Type: "hls"},
			{Name: "B", Enc: short, Lang: "English", Type: "hls"},
			{Name: "C", Enc: vrSeal(t, otherKey, host+"/p/wrongkey.m3u8"), Lang: "English", Type: "hls"},
			{Name: "D", Enc: vrSealURL(t, host, "good"), Lang: "English", Type: "hls"},
		})
	}, "good", "wrongkey")
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if !strings.HasSuffix(stream.URL, "/p/good.m3u8") {
		t.Fatalf("stream URL = %q, want the one entry that decrypts", stream.URL)
	}
	if h.playlistHits("wrongkey") != 0 {
		t.Fatalf("an entry sealed with another key was used")
	}
}

func TestVidrockWatchEveryEntryUndecodableSaysNoStream(t *testing.T) {
	short := base64.RawURLEncoding.EncodeToString(make([]byte, 27))
	h := vrNew(t, func(string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: "!!!", Lang: "English", Type: "hls"},
			{Name: "B", Enc: short, Lang: "English", Type: "hls"},
		})
	})
	_, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err == nil || !strings.Contains(err.Error(), "vidrock has no stream for this title") {
		t.Fatalf("err = %v", err)
	}
}

func TestVidrockDecryptRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"empty":       "",
		"bad base64":  "%%%%",
		"too short":   base64.RawURLEncoding.EncodeToString(make([]byte, 27)),
		"tag only":    base64.RawURLEncoding.EncodeToString(make([]byte, 28)),
		"std padding": "AAAA====",
	}
	for name, in := range cases {
		if _, err := vidrockDecrypt(in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	sealed := vrSeal(t, vrKey(t), "https://x.example/a.m3u8")
	raw, _ := base64.RawURLEncoding.DecodeString(sealed)
	raw[len(raw)-1] ^= 1
	if _, err := vidrockDecrypt(base64.RawURLEncoding.EncodeToString(raw)); err == nil {
		t.Error("tampered tag: want an error")
	}
}

func TestVidrockCheckURLTable(t *testing.T) {
	v := NewVidrock()
	for _, u := range []string{
		"https://cdn.example/a.m3u8",
		"https://cdn.example:8443/f/master.m3u8?x=1",
	} {
		if err := v.checkURL(u); err != nil {
			t.Errorf("checkURL(%q) = %v, want accepted", u, err)
		}
	}
	for _, u := range []string{
		"http://cdn.example/a.m3u8",
		"ftp://cdn.example/a.m3u8",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https:///a.m3u8",
		"https://user:pw@cdn.example/a.m3u8",
		"//cdn.example/a.m3u8",
		"/a.m3u8",
		"",
		"https://127.0.0.1/a.m3u8",
		"https://localhost/a.m3u8",
		"https://foo.localhost/a.m3u8",
		"https://[::1]/a.m3u8",
		"https://10.0.0.5/a.m3u8",
		"https://192.168.1.1/a.m3u8",
		"https://169.254.169.254/a.m3u8",
		"https://0.0.0.0/a.m3u8",
	} {
		if err := v.checkURL(u); err == nil {
			t.Errorf("checkURL(%q) accepted", u)
		}
	}
}

func TestVidrockWatchNeverFetchesAnUnsafeURL(t *testing.T) {
	var plainHits int
	var mu sync.Mutex
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		plainHits++
		mu.Unlock()
		fmt.Fprint(w, "#EXTM3U\n")
	}))
	defer plain.Close()

	h := vrNew(t, func(host string) string {
		tlsHost := strings.TrimPrefix(host, "https://")
		return vrJSON([]vrSrv{
			{Name: "A", Enc: vrSeal(t, vrKey(t), plain.URL+"/p/a.m3u8"), Lang: "English", Type: "hls"},
			{Name: "B", Enc: vrSeal(t, vrKey(t), "https://user:pw@"+tlsHost+"/p/cred.m3u8"), Lang: "English", Type: "hls"},
			{Name: "C", Enc: vrSeal(t, vrKey(t), "https://"+tlsHost+"/p/loop.m3u8"), Lang: "English", Type: "hls"},
		})
	}, "cred", "loop")
	h.v.allowLocal = false
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("want an error when every URL is unsafe")
	}
	mu.Lock()
	defer mu.Unlock()
	if plainHits != 0 || h.playlistHits("cred") != 0 || h.playlistHits("loop") != 0 {
		t.Fatalf("unsafe URLs were fetched: http %d, credentials %d, loopback %d", plainHits, h.playlistHits("cred"), h.playlistHits("loop"))
	}
}

func TestVidrockWatchRefusesAnOversizedAPIBody(t *testing.T) {
	h := vrNew(t, func(string) string {
		return `{"Nova":{"url":"","language":"","flag":"","type":"` + strings.Repeat("a", vidrockMaxBody) + `"}}`
	})
	_, err := h.v.Watch("movie/1", "", "Default", "1080")
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want a too-large error", err)
	}
}

func TestVidrockWatchDeduplicatesServersSharingAURL(t *testing.T) {
	h := vrNew(t, func(host string) string {
		same := vrSealURL(t, host, "dup")
		return vrJSON([]vrSrv{
			{Name: "A", Enc: same, Lang: "English", Type: "hls"},
			{Name: "B", Enc: vrSealURL(t, host, "dup"), Lang: "English", Type: "hls"},
			{Name: "C", Enc: vrSealURL(t, host, "next"), Lang: "English", Type: "hls"},
		})
	}, "next")
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if h.playlistHits("dup") != 1 {
		t.Fatalf("duplicate playlist probed %d times, want once", h.playlistHits("dup"))
	}
	if !strings.HasSuffix(stream.URL, "/p/next.m3u8") {
		t.Fatalf("stream URL = %q", stream.URL)
	}
}

func TestVidrockWatchPrefersTheConfiguredAudioLanguage(t *testing.T) {
	body := func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: vrSealURL(t, host, "hindi"), Lang: "Hindi", Type: "hls"},
			{Name: "B", Enc: vrSealURL(t, host, "english"), Lang: "English", Type: "hls"},
		})
	}
	h := vrNew(t, body, "hindi", "english")
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/english.m3u8") {
		t.Fatalf("default: stream %v err %v, want english", stream, err)
	}
	h = vrNew(t, body, "hindi", "english")
	h.v.SetAudioLanguage("hindi")
	stream, err = h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/hindi.m3u8") {
		t.Fatalf("hindi: stream %v err %v, want hindi", stream, err)
	}
}

func TestVidrockWatchFallsBackToAnotherLanguageWhenThePreferredIsMissing(t *testing.T) {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{{Name: "A", Enc: vrSealURL(t, host, "hindi"), Lang: "Hindi", Type: "hls"}})
	}, "hindi")
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080"); err != nil {
		t.Fatalf("a dub is better than no stream: %v", err)
	}
}

func TestVidrockWatchPrefersHLSOverMP4InTheSameLanguage(t *testing.T) {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: vrSeal(t, vrKey(t), host+"/p/direct.mp4"), Lang: "English", Type: "mp4"},
			{Name: "B", Enc: vrSealURL(t, host, "hls"), Lang: "English", Type: "hls"},
		})
	}, "hls", "direct.mp4")
	h.bodies["hls"] = "#EXTM3U\n#EXTINF:4,\nseg.ts\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/hls.m3u8") {
		t.Fatalf("stream %v err %v, want the hls entry", stream, err)
	}
}

func TestVidrockWatchSkipsAServerWhosePlaylistDoesNotAnswer(t *testing.T) {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: vrSealURL(t, host, "dead"), Lang: "English", Type: "hls"},
			{Name: "B", Enc: vrSealURL(t, host, "alive"), Lang: "English", Type: "hls"},
		})
	}, "alive")
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/alive.m3u8") {
		t.Fatalf("stream %v err %v, want the second server", stream, err)
	}
	if h.playlistHits("dead") != 1 {
		t.Fatalf("dead playlist probed %d times", h.playlistHits("dead"))
	}
}

func TestVidrockWatchRejectsAPlaylistThatIsNotM3U8(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Fprint(w, vrJSON([]vrSrv{{Name: "A", Enc: vrSealURL(t, srv.URL, "x"), Lang: "English", Type: "hls"}}))
			return
		}
		fmt.Fprint(w, "<html>captcha</html>")
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("an HTML page was accepted as a playlist")
	}
}

func TestVidrockWatchSendsRefererAndOriginOnMasterAndVariantPlaylists(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "big") }, "big", "720p/index")
	h.bodies["big"] = vrMaster(1080, 720)
	h.gated = true
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil {
		t.Fatalf("Watch: %v (a CDN that 403s without Referer and Origin was not satisfied)", err)
	}
	if !strings.HasSuffix(stream.URL, "/p/720p/index.m3u8") {
		t.Fatalf("stream URL = %q, want the 720p variant, which is reached only if the variant probe also passes the gate", stream.URL)
	}
	if h.playlistHits("720p/index") != 1 {
		t.Fatalf("variant playlist hits = %d, want 1", h.playlistHits("720p/index"))
	}
	if stream.Referer != "https://vidrock.to/" || stream.Origin != "https://vidrock.to" {
		t.Fatalf("stream Referer %q Origin %q, want the pair the probe needed so the player sends them too", stream.Referer, stream.Origin)
	}
	if stream.OriginHeader() != stream.Origin {
		t.Fatalf("stream Origin %q does not survive media.NormalizeOrigin", stream.Origin)
	}
}

func TestVidrockWatchMarksANovaWinnerForDeobfuscation(t *testing.T) {
	for _, name := range []string{"Nova", "nova", " NOVA "} {
		h := vrNew(t, func(host string) string {
			return vrJSON([]vrSrv{
				{Name: name, Enc: vrSealURL(t, host, "nova"), Lang: "English", Type: "hls"},
				{Name: "Orion", Enc: vrSealURL(t, host, "orion"), Lang: "English", Type: "hls"},
			})
		}, "nova", "orion")
		h.bodies["nova"] = vrMaster(1080)
		h.bodies["orion"] = vrMaster(480)
		stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
		if err != nil || !strings.HasSuffix(stream.URL, "/p/nova.m3u8") {
			t.Fatalf("server %q: stream %v err %v, want the 1080p Nova server", name, stream, err)
		}
		if !stream.Deobfuscate {
			t.Fatalf("server %q: Deobfuscate = false; Nova's segments are fake-PNG wrapped and need the local proxy", name)
		}
		if stream.Origin != "https://vidrock.to" || stream.Referer != "https://vidrock.to/" {
			t.Fatalf("server %q: Referer %q Origin %q, want the pair the proxy must send upstream", name, stream.Referer, stream.Origin)
		}
	}
}

func TestVidrockWatchLeavesANonNovaWinnerUndeobfuscated(t *testing.T) {
	for _, name := range []string{"Orion", "Supernova", "Nova2"} {
		h := vrNew(t, func(host string) string {
			return vrJSON([]vrSrv{
				{Name: "Nova", Enc: vrSealURL(t, host, "nova"), Lang: "English", Type: "hls"},
				{Name: name, Enc: vrSealURL(t, host, "other"), Lang: "English", Type: "hls"},
			})
		}, "nova", "other")
		h.bodies["nova"] = vrMaster(480)
		h.bodies["other"] = vrMaster(1080)
		stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
		if err != nil || !strings.HasSuffix(stream.URL, "/p/other.m3u8") {
			t.Fatalf("server %q: stream %v err %v, want the 1080p server", name, stream, err)
		}
		if stream.Deobfuscate {
			t.Fatalf("server %q: Deobfuscate = true; only Nova wraps its segments, and the download queue refuses a Deobfuscate stream", name)
		}
	}
}

func TestVidrockWatchRefusesAPlaylistRedirectedToPlainHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n")
	}))
	defer plain.Close()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Fprint(w, vrJSON([]vrSrv{{Name: "A", Enc: vrSealURL(t, srv.URL, "r"), Lang: "English", Type: "hls"}}))
			return
		}
		http.Redirect(w, r, plain.URL+"/x.m3u8", http.StatusFound)
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("a redirect to http:// was followed")
	}
}

func TestVidrockWatchAPIErrorStatusIsAnError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("movie/1", "", "Default", "1080"); err == nil {
		t.Fatal("want an error for a 403")
	}
}

func TestVidrockWatchRejectsBadSeasonEpisodeAndIDsWithoutARequest(t *testing.T) {
	h := vrNew(t, func(string) string { return vrJSON(nil) })
	cases := []struct{ media, episode string }{
		{"tv/1", "1:0:1"},
		{"tv/1", "1:1:0"},
		{"tv/1", "1:-1:1"},
		{"tv/1", "1:1:-2"},
		{"tv/1", "1:x:1"},
		{"tv/1", "1:99999999999999999999:1"},
		{"tv/1", "garbage"},
		{"tv/abc", "abc:1:1"},
		{"movie/", ""},
		{"movie/../etc", ""},
		{"movie/1?x=1", ""},
	}
	for _, c := range cases {
		if _, err := h.v.Watch(c.media, c.episode, "Default", "1080"); err == nil {
			t.Errorf("Watch(%q,%q): want an error", c.media, c.episode)
		}
	}
	if n := h.apiCalls(); n != 0 {
		t.Fatalf("%d API requests for invalid input, want 0", n)
	}
}

func TestVidrockWatchEpisodeBeyondTheSeasonSaysNoStream(t *testing.T) {
	h := vrNew(t, func(string) string { return vrJSON([]vrSrv{{Name: "Nova"}}) })
	_, err := h.v.Watch("tv/219", "219:99:99", "Default", "1080")
	if err == nil || !strings.Contains(err.Error(), "vidrock has no stream for this title") {
		t.Fatalf("err = %v", err)
	}
}

func TestVidrockIsAStreamProviderThatCannotEnumerate(t *testing.T) {
	var p Provider = NewVidrock()
	if _, ok := p.(StreamProvider); !ok {
		t.Fatal("Vidrock must be a StreamProvider so the resolver reaches it through Watch")
	}
	if _, err := NewVidrock().GetSeasons("tv/1"); err == nil {
		t.Error("GetSeasons must not invent a season list")
	}
	if _, err := NewVidrock().GetEpisodes("tv/1", "1:1"); err == nil {
		t.Error("GetEpisodes must not invent an episode list")
	}
}

func TestVidrockSearchReturnsTMDBIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{"id":219,"name":"Kyle XY","media_type":"tv","first_air_date":"2006-06-26"},{"id":5,"name":"Someone","media_type":"person"}]}`)
	}))
	defer srv.Close()
	prev := tmdbBaseURL
	tmdbBaseURL = srv.URL
	defer func() { tmdbBaseURL = prev }()

	v := NewVidrock()
	v.allowLocal = true
	got, err := v.Search("kyle xy")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "tv/219" || got[0].Type != media.TV {
		t.Fatalf("results = %+v", got)
	}
}

func vrMaster(heights ...int) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, h := range heights {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d\n%dp/index.m3u8\n", h*3000, h*16/9, h, h)
	}
	return b.String()
}

func vrEnglish(t *testing.T, host string, names ...string) string {
	var servers []vrSrv
	for i, n := range names {
		servers = append(servers, vrSrv{Name: fmt.Sprintf("S%d", i), Enc: vrSealURL(t, host, n), Lang: "English", Type: "hls"})
	}
	return vrJSON(servers)
}

func TestVidrockWatchPicksTheHighestResolutionServer(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "low", "high", "mid") }, "low", "high", "mid")
	h.bodies["low"] = vrMaster(480)
	h.bodies["high"] = vrMaster(1080, 720)
	h.bodies["mid"] = vrMaster(720)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/high.m3u8") {
		t.Fatalf("stream %v err %v, want the 1080p server, not the first by name", stream, err)
	}
}

func TestVidrockWatchFallsBackInOrderWhenTheBestPlaylistFails(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "low", "high", "mid") }, "low", "mid")
	h.bodies["low"] = vrMaster(480)
	h.bodies["mid"] = vrMaster(720)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/mid.m3u8") {
		t.Fatalf("stream %v err %v, want the next best server that answers", stream, err)
	}
}

func TestVidrockWatchKeepsTheAPIOrderWhenPlaylistsAdvertiseNoResolution(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "a", "b") }, "a", "b")
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/a.m3u8") {
		t.Fatalf("stream %v err %v, want the first server when nothing can be ranked", stream, err)
	}
}

func TestVidrockWatchRanksMediaPlaylistsByTheHeightInTheirPath(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "x/480/index", "x/720/index") }, "x/480/index", "x/720/index")
	h.bodies["x/480/index"] = "#EXTM3U\n#EXTINF:5,\nseg.ts\n"
	h.bodies["x/720/index"] = "#EXTM3U\n#EXTINF:5,\nseg.ts\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.Contains(stream.URL, "/720/") {
		t.Fatalf("stream %v err %v, want the 720 media playlist over the 480 one", stream, err)
	}
}

func TestVidrockWatchLanguageBeatsResolutionOnlyWhenALanguageMatchExists(t *testing.T) {
	body := func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "A", Enc: vrSealURL(t, host, "hindi1080"), Lang: "Hindi", Type: "hls"},
			{Name: "B", Enc: vrSealURL(t, host, "tamil480"), Lang: "Tamil", Type: "hls"},
			{Name: "C", Enc: vrSealURL(t, host, "english480"), Lang: "English", Type: "hls"},
		})
	}
	h := vrNew(t, body, "hindi1080", "tamil480", "english480")
	h.bodies["hindi1080"], h.bodies["tamil480"], h.bodies["english480"] = vrMaster(1080), vrMaster(480), vrMaster(480)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/english480.m3u8") {
		t.Fatalf("stream %v err %v, want the English server despite its lower resolution", stream, err)
	}

	h = vrNew(t, body, "hindi1080", "tamil480")
	h.bodies["hindi1080"], h.bodies["tamil480"] = vrMaster(1080), vrMaster(480)
	stream, err = h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/hindi1080.m3u8") {
		t.Fatalf("stream %v err %v, want resolution to decide when no server matches the language", stream, err)
	}
}

func TestVidrockWatchHonoursTheQualitySetting(t *testing.T) {
	setup := func() *vrHarness {
		h := vrNew(t, func(host string) string { return vrEnglish(t, host, "small", "big") }, "small", "big", "720p/index")
		h.bodies["small"] = vrMaster(480)
		h.bodies["big"] = vrMaster(1080, 720, 480)
		return h
	}

	h := setup()
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(stream.URL, "/p/720p/index.m3u8") || !strings.Contains(stream.URL, "/p/") {
		t.Fatalf("quality 720 gave %q, want the 720p variant of the server that offers it, so mpv is not left to pick 1080p", stream.URL)
	}

	h = setup()
	stream, err = h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/big.m3u8") {
		t.Fatalf("quality 1080: stream %v err %v, want the master so the player keeps every rendition", stream, err)
	}

	h = setup()
	stream, err = h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/big.m3u8") {
		t.Fatalf("quality best: stream %v err %v", stream, err)
	}
}

func TestVidrockWatchWithAQualityBelowEverythingTakesTheLowestAvailable(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "a", "b") }, "a", "b")
	h.bodies["a"] = vrMaster(1080)
	h.bodies["b"] = vrMaster(720)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "480")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/b.m3u8") {
		t.Fatalf("stream %v err %v, want the closest rendition above a quality nothing meets", stream, err)
	}
}

func TestVidrockWatchLogsTheChoiceThroughTheInjectedLogger(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "low", "high") }, "low", "high")
	h.bodies["low"], h.bodies["high"] = vrMaster(480), vrMaster(1080)
	var lines []string
	var mu sync.Mutex
	h.v.SetLogger(func(f string, a ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	})
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "best"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "S1") || !strings.Contains(joined, "1080") {
		t.Fatalf("log lines %q do not name the chosen server and its height", joined)
	}
}

func TestVidrockWatchNeverSelectsAnUnsafeVariantURL(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m")
	h.bodies["m"] = "#EXTM3U\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1280x720\nhttp://127.0.0.1:1/private.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2,RESOLUTION=1920x1080\n1080p/index.m3u8\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/m.m3u8") {
		t.Fatalf("stream %v err %v, want the master, never the http:// variant", stream, err)
	}
}

func TestVidrockWatchProbesTheSelectedVariantAndTriesTheNextBest(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "480p/index")
	h.bodies["m"] = vrMaster(1080, 720, 480)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/480p/index.m3u8") {
		t.Fatalf("stream %v err %v, want the 480p variant once the 720p one answers 404", stream, err)
	}
}

func TestVidrockWatchFallsBackToTheMasterWhenNoVariantUnderTheCapAnswers(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m")
	h.bodies["m"] = vrMaster(1080, 720)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/m.m3u8") {
		t.Fatalf("stream %v err %v, want the master when the only variant under the cap is dead", stream, err)
	}
}

func TestVidrockWatchRejectsAVariantWhoseBodyIsNotAPlaylistAndTriesTheNextBest(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index", "480p/index")
	h.bodies["m"] = vrMaster(1080, 720, 480)
	h.bodies["720p/index"] = "<html><body>Just a moment...</body></html>"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/480p/index.m3u8") {
		t.Fatalf("stream %v err %v, want the 480p variant once the 720p one answers 200 with HTML", stream, err)
	}
}

func TestVidrockWatchFallsBackToTheMasterWhenEveryVariantBodyIsNotAPlaylist(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index", "480p/index")
	h.bodies["m"] = vrMaster(1080, 720, 480)
	h.bodies["720p/index"] = "<html>challenge</html>"
	h.bodies["480p/index"] = ""
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/m.m3u8") {
		t.Fatalf("stream %v err %v, want the master when no variant body is a playlist", stream, err)
	}
}

func TestVidrockWatchAcceptsAVariantPlaylistWithABOMAndLeadingWhitespace(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index")
	h.bodies["m"] = vrMaster(1080, 720)
	h.bodies["720p/index"] = "\ufeff\n#EXTM3U\n#EXTINF:4,\nseg.ts\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/720p/index.m3u8") {
		t.Fatalf("stream %v err %v, want the 720p variant", stream, err)
	}
}

type vrFlaky struct {
	rt    http.RoundTripper
	mu    sync.Mutex
	calls int
	fail  func(n int) error
}

func (f *vrFlaky) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		f.mu.Lock()
		f.calls++
		n := f.calls
		f.mu.Unlock()
		if err := f.fail(n); err != nil {
			return nil, err
		}
	}
	return f.rt.RoundTrip(r)
}

func (f *vrFlaky) apiCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type vrTimeoutErr struct{}

func (vrTimeoutErr) Error() string   { return "awaiting headers: timeout" }
func (vrTimeoutErr) Timeout() bool   { return true }
func (vrTimeoutErr) Temporary() bool { return true }

var _ net.Error = vrTimeoutErr{}

func vrFlakyHarness(t *testing.T, fail func(n int) error) (*vrHarness, *vrFlaky) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m")
	f := &vrFlaky{rt: h.v.client.Transport, fail: fail}
	h.v.client = &http.Client{Transport: f, Timeout: h.v.client.Timeout}
	return h, f
}

func TestVidrockWatchRetriesTheAPIOnceAfterATimeout(t *testing.T) {
	h, f := vrFlakyHarness(t, func(n int) error {
		if n == 1 {
			return vrTimeoutErr{}
		}
		return nil
	})
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/m.m3u8") {
		t.Fatalf("stream %v err %v, want a stream after one retry", stream, err)
	}
	if f.apiCalls() != 2 {
		t.Fatalf("api calls = %d, want 2", f.apiCalls())
	}
}

func TestVidrockWatchRetriesTheAPIOnATransientConnectionError(t *testing.T) {
	h, f := vrFlakyHarness(t, func(n int) error {
		if n == 1 {
			return io.ErrUnexpectedEOF
		}
		return nil
	})
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080"); err != nil {
		t.Fatalf("err %v, want success after one retry", err)
	}
	if f.apiCalls() != 2 {
		t.Fatalf("api calls = %d, want 2", f.apiCalls())
	}
}

func TestVidrockWatchRetriesTheAPIOnlyOnce(t *testing.T) {
	h, f := vrFlakyHarness(t, func(int) error { return vrTimeoutErr{} })
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("want an error when both attempts time out")
	}
	if f.apiCalls() != 2 {
		t.Fatalf("api calls = %d, want exactly 2", f.apiCalls())
	}
}

func TestVidrockWatchDoesNotRetryANonTransientAPIError(t *testing.T) {
	h, f := vrFlakyHarness(t, func(int) error { return errors.New("x509: certificate signed by unknown authority") })
	if _, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("want an error")
	}
	if f.apiCalls() != 1 {
		t.Fatalf("api calls = %d, want 1", f.apiCalls())
	}
}

func TestVidrockWatchDoesNotRetryAnAPIClientError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("movie/1", "", "Default", "1080"); err == nil || hits.Load() != 1 {
		t.Fatalf("err %v hits %d, want an error after a single request", err, hits.Load())
	}
}

func TestVidrockWatchDoesNotRetryARejectedAPIRedirect(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://example.invalid/api/x", http.StatusFound)
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil || hits.Load() != 1 {
		t.Fatalf("err %v hits %d, want an error after a single request", err, hits.Load())
	}
}

func TestVidrockAPIAttemptsFitInsideTheWatchBudget(t *testing.T) {
	if 2*vidrockAPITimeout+vidrockProbeTimeout > vidrockWatchBudget {
		t.Fatalf("two API attempts plus a probe exceed the watch budget")
	}
}

func TestVidrockWatchDoesNotFollowAnAPIRedirectToPlainHTTP(t *testing.T) {
	hits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, "{}")
	}))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/api/x", http.StatusFound)
	}))
	defer srv.Close()
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	if _, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
		t.Fatal("expected an error")
	}
	if hits != 0 {
		t.Fatalf("the API redirect to http:// was followed (%d hits)", hits)
	}
}

const vrSplitAudioMaster = "#EXTM3U\n" +
	"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"en\",URI=\"audio/en.m3u8\"\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=3240000,RESOLUTION=1920x1080,AUDIO=\"aud\"\n1080p/index.m3u8\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=2160000,RESOLUTION=1280x720,AUDIO=\"aud\"\n720p/index.m3u8\n"

func TestVidrockWatchKeepsTheMasterWhenTheCappedVariantNeedsASeparateAudioRendition(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "big") }, "big", "720p/index")
	h.bodies["big"] = vrSplitAudioMaster
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/big.m3u8") {
		t.Fatalf("stream %v err %v, want the master so the audio rendition is kept", stream, err)
	}
}

func TestVidrockWatchStillSelectsTheVariantWhenItsAudioGroupIsMuxed(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "big") }, "big", "720p/index")
	h.bodies["big"] = strings.Replace(vrSplitAudioMaster, ",URI=\"audio/en.m3u8\"", "", 1)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/720p/index.m3u8") {
		t.Fatalf("stream %v err %v, want the 720p variant", stream, err)
	}
}

func vrMP4Server(t *testing.T, contentType, body string) *Vidrock {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Fprint(w, vrJSON([]vrSrv{{Name: "A", Enc: vrSeal(t, vrKey(t), srv.URL+"/p/direct.mp4"), Lang: "English", Type: "mp4"}}))
			return
		}
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	return v
}

func TestVidrockWatchRejectsAnHTMLPageServedForAnMP4Entry(t *testing.T) {
	for name, tc := range map[string]struct{ ctype, body string }{
		"content type": {"text/html; charset=utf-8", "<html>challenge</html>"},
		"body only":    {"application/octet-stream", "\n <!DOCTYPE html><html>challenge</html>"},
	} {
		t.Run(name, func(t *testing.T) {
			v := vrMP4Server(t, tc.ctype, tc.body)
			if stream, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
				t.Fatalf("an HTML page was accepted as video: %v", stream)
			}
		})
	}
}

func TestVidrockWatchAcceptsAnMP4EntryServingVideo(t *testing.T) {
	for _, ctype := range []string{"video/mp4", "application/octet-stream"} {
		v := vrMP4Server(t, ctype, "\x00\x00\x00\x18ftypmp42")
		stream, err := v.Watch("tv/1", "1:1:1", "Default", "1080")
		if err != nil || !strings.HasSuffix(stream.URL, "/p/direct.mp4") {
			t.Fatalf("%s: stream %v err %v", ctype, stream, err)
		}
	}
}

func TestVidrockWatchSendsTheProbeUserAgentWithTheStream(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "big") }, "big")
	h.bodies["big"] = vrMaster(1080)
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "best")
	if err != nil || stream.UserAgent != vidrockUA {
		t.Fatalf("stream %+v err %v, want UserAgent %q", stream, err, vidrockUA)
	}
}

func TestVidrockWatchKeepsTheMasterWhenOnlySomeAudioEntriesInTheGroupHaveAURI(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "big") }, "big", "720p/index")
	h.bodies["big"] = "#EXTM3U\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"main\",DEFAULT=YES\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"en\",URI=\"audio/en.m3u8\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=3240000,RESOLUTION=1920x1080,AUDIO=\"aud\"\n1080p/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2160000,RESOLUTION=1280x720,AUDIO=\"aud\"\n720p/index.m3u8\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "720")
	if err != nil || !strings.HasSuffix(stream.URL, "/p/big.m3u8") {
		t.Fatalf("stream %v err %v, want the master", stream, err)
	}
}

func TestVidrockWatchRejectsAnErrorBodyServedForAnMP4Entry(t *testing.T) {
	for name, tc := range map[string]struct{ ctype, body string }{
		"json":                 {"application/json", `{"error":"blocked"}`},
		"json as octet-stream": {"application/octet-stream", ` {"error":"blocked"}`},
		"json array":           {"application/octet-stream", `[{"error":"blocked"}]`},
		"plain text":           {"text/plain", "Forbidden"},
	} {
		t.Run(name, func(t *testing.T) {
			v := vrMP4Server(t, tc.ctype, tc.body)
			if stream, err := v.Watch("tv/1", "1:1:1", "Default", "1080"); err == nil {
				t.Fatalf("an error body was accepted as video: %v", stream)
			}
		})
	}
}

func vrNovaOrionAtlas(t *testing.T) *vrHarness {
	h := vrNew(t, func(host string) string {
		return vrJSON([]vrSrv{
			{Name: "Atlas", Enc: vrSealURL(t, host, "atlas"), Lang: "English", Type: "hls"},
			{Name: "Orion", Enc: vrSealURL(t, host, "orion"), Lang: "English", Type: "hls"},
			{Name: "Nova", Enc: vrSealURL(t, host, "nova"), Lang: "English", Type: "hls"},
		})
	}, "atlas", "orion", "nova")
	h.bodies["nova"] = vrMaster(1080)
	h.bodies["orion"] = vrMaster(720)
	h.bodies["atlas"] = vrMaster(480)
	return h
}

func refuseDeobfuscate(s *media.Stream) error {
	if s.Deobfuscate {
		return errors.New("disguised segments")
	}
	return nil
}

func TestVidrockWatchAcceptingSkipsARefusedNovaForTheNextRankedServer(t *testing.T) {
	h := vrNovaOrionAtlas(t)
	stream, err := h.v.WatchAccepting("tv/1", "1:1:1", "Default", "best", refuseDeobfuscate)
	if err != nil || !strings.HasSuffix(stream.URL, "/p/orion.m3u8") || stream.Deobfuscate {
		t.Fatalf("stream %+v err %v, want the 720p Orion server once Nova is refused", stream, err)
	}
}

func TestVidrockWatchAcceptingWithNilAcceptTakesTheBestRankedServer(t *testing.T) {
	h := vrNovaOrionAtlas(t)
	stream, err := h.v.WatchAccepting("tv/1", "1:1:1", "Default", "best", nil)
	if err != nil || !strings.HasSuffix(stream.URL, "/p/nova.m3u8") || !stream.Deobfuscate {
		t.Fatalf("stream %+v err %v, want the 1080p Nova server", stream, err)
	}
}

func TestVidrockWatchAcceptingReturnsTheBestRankedRefusedStreamWhenNoneIsAccepted(t *testing.T) {
	h := vrNovaOrionAtlas(t)
	var offered []string
	stream, err := h.v.WatchAccepting("tv/1", "1:1:1", "Default", "best", func(s *media.Stream) error {
		offered = append(offered, s.URL[strings.LastIndex(s.URL, "/")+1:])
		return errors.New("refused")
	})
	if err != nil || !strings.HasSuffix(stream.URL, "/p/nova.m3u8") {
		t.Fatalf("stream %+v err %v, want the refused 1080p Nova stream back", stream, err)
	}
	if strings.Join(offered, ",") != "nova.m3u8,orion.m3u8,atlas.m3u8" {
		t.Fatalf("offered %v, want every server in rank order", offered)
	}
}

func TestVidrockWatchAcceptingWithNoCandidatesSaysNoStream(t *testing.T) {
	h := vrNew(t, func(string) string {
		return vrJSON([]vrSrv{{Name: "Nova"}, {Name: "Atlas"}})
	})
	_, err := h.v.WatchAccepting("tv/1", "1:1:1", "Default", "1080", refuseDeobfuscate)
	if err == nil || err.Error() != "vidrock has no stream for this title" {
		t.Fatalf("err = %v, want exactly %q", err, "vidrock has no stream for this title")
	}
}

func TestVidrockWatchReportsTheHeightThatPlays(t *testing.T) {
	cases := []struct {
		name, quality, body, want string
		variant                   bool
	}{
		{"request met by the top of the ladder", "1080", vrMaster(1080, 720, 480), "1080", false},
		{"request below the top plays its variant", "720", vrMaster(1080, 720, 480), "720", true},
		{"ladder tops out under the request", "1080", vrMaster(720, 480), "720", false},
		{"best plays the top", "best", vrMaster(1080, 720, 480), "1080", false},
		{"master kept for separate audio plays its top", "720", vrSplitAudioMaster, "1080", false},
		{"bandwidth-only ladder", "1080", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=9000\n720p/index.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n480p/index.m3u8\n", "", false},
		{"media playlist with no ladder", "1080", "#EXTM3U\n#EXTINF:5,\nseg.ts\n", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index", "480p/index")
			h.bodies["m"] = tc.body
			stream, err := h.v.Watch("tv/1", "1:1:1", "Default", tc.quality)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.HasSuffix(stream.URL, "p/index.m3u8"); got != tc.variant {
				t.Fatalf("stream URL %q: variant chosen = %v, want %v", stream.URL, got, tc.variant)
			}
			if stream.Quality != tc.want {
				t.Fatalf("Quality = %q, want %q", stream.Quality, tc.want)
			}
		})
	}
}

func TestVidrockWatchReportsNoHeightForAMediaPlaylistRankedByItsPath(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "x/720/index") }, "x/720/index")
	h.bodies["x/720/index"] = "#EXTM3U\n#EXTINF:5,\nseg.ts\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if stream.Quality != "" {
		t.Fatalf("Quality = %q, want empty: a height read from the URL path is a guess, not the stream's resolution", stream.Quality)
	}
}

func TestVidrockWatchReportsTheMastersAdvertisedTopWhenItPlaysTheMaster(t *testing.T) {
	const httpTop = "#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080\nhttp://cdn.example/1080p/index.m3u8\n"
	cases := []struct {
		name, quality, body, want string
	}{
		{"http top above an https 720", "1080", "#EXTM3U\n" + httpTop +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p/index.m3u8\n", "1080"},
		{"http top above an https 720, best", "best", "#EXTM3U\n" + httpTop +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p/index.m3u8\n", "1080"},
		{"http top above an https variant with no RESOLUTION", "1080", "#EXTM3U\n" + httpTop +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000\n720p/index.m3u8\n", "1080"},
		{"bandwidth-only ladder with an http top", "1080", "#EXTM3U\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=9000000\nhttp://cdn.example/top.m3u8\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000\n720p/index.m3u8\n", ""},
		{"every variant filtered", "1080", "#EXTM3U\n" + httpTop +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\nhttp://cdn.example/720p/index.m3u8\n", "1080"},
		{"single https variant", "1080", vrMaster(720), "720"},
		{"single http variant", "1080", "#EXTM3U\n" + httpTop, "1080"},
		{"duplicate heights, one filtered", "1080", "#EXTM3U\n" + httpTop +
			"#EXT-X-STREAM-INF:BANDWIDTH=8000000,RESOLUTION=1920x1080\n1080p/index.m3u8\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p/index.m3u8\n", "1080"},
		{"duplicate heights at the top", "1080", vrMaster(1080, 1080, 720), "1080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index", "1080p/index")
			h.bodies["m"] = tc.body
			stream, err := h.v.Watch("tv/1", "1:1:1", "Default", tc.quality)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(stream.URL, "/p/m.m3u8") {
				t.Fatalf("stream URL %q, want the master", stream.URL)
			}
			if stream.Quality != tc.want {
				t.Fatalf("Quality = %q, want %q", stream.Quality, tc.want)
			}
		})
	}
}

func TestVidrockWatchStillPlaysTheCappedHTTPSVariantUnderAnHTTPTop(t *testing.T) {
	h := vrNew(t, func(host string) string { return vrEnglish(t, host, "m") }, "m", "720p/index", "480p/index")
	h.bodies["m"] = "#EXTM3U\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080\nhttp://cdn.example/1080p/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p/index.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=854x480\n480p/index.m3u8\n"
	stream, err := h.v.Watch("tv/1", "1:1:1", "Default", "480")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(stream.URL, "/p/480p/index.m3u8") || stream.Quality != "480" {
		t.Fatalf("stream %q at %q, want the 480p variant at 480", stream.URL, stream.Quality)
	}
}
