package hlsproxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"lobster/internal/media"
)

type origin map[string]http.HandlerFunc

func (o origin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h := o[r.URL.Path]; h != nil {
		h(w, r)
		return
	}
	http.NotFound(w, r)
}

func send(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}
}

func raw(response string, reset bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		_, _ = io.WriteString(conn, response)
		if c, ok := conn.(*tls.Conn); ok {
			conn = c.NetConn()
		}
		if reset {
			time.Sleep(50 * time.Millisecond)
			_ = conn.(*net.TCPConn).SetLinger(0)
		}
		_ = conn.Close()
	}
}

func relay(t *testing.T, stream media.Stream) (*media.Stream, *Download) {
	t.Helper()
	local, d, err := ForDownload(&stream, localClient())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return local, d
}

func start(t *testing.T, o origin) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(o)
	t.Cleanup(s.Close)
	return s
}

type answer struct {
	status int
	header http.Header
	body   string
	err    error
}

func fetch(t *testing.T, target string, headers ...string) answer {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return answer{resp.StatusCode, resp.Header, string(body), err}
}

func links(playlist string) []string {
	var out []string
	for _, line := range strings.Split(playlist, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

func wantMissing(t *testing.T, d *Download, finished bool, want error) {
	t.Helper()
	if got := d.Missing(finished); !errors.Is(got, want) || (got == nil) != (want == nil) {
		t.Fatalf("Missing(%v) = %v, want %v", finished, got, want)
	}
}

const video = "0123456789abcdefghij"

func TestDownloadPassesAFileAndItsRangesThrough(t *testing.T) {
	s := start(t, origin{"/a.mp4": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		send(video)(w, r)
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.mp4?sig=a%2Fb"})
	for _, tt := range []struct {
		rng, body, contentRange string
		status                  int
	}{
		{"", video, "", 200},
		{"bytes=0-", video, "bytes 0-19/20", 206},
		{"bytes=5-", video[5:], "bytes 5-19/20", 206},
		{"bytes=5-7", video[5:8], "bytes 5-7/20", 206},
		{"bytes=20-", "", "bytes */20", 416},
	} {
		got := fetch(t, local.URL, "Range", tt.rng)
		if got.status != tt.status || got.header.Get("Content-Range") != tt.contentRange || got.err != nil {
			t.Fatalf("%q: %d, %q, %v", tt.rng, got.status, got.header.Get("Content-Range"), got.err)
		}
		if tt.status != 416 && (got.body != tt.body || got.header.Get("Content-Length") != strconv.Itoa(len(tt.body)) || got.header.Get("Content-Type") != "video/mp4") {
			t.Fatalf("%q: body %q, headers %v", tt.rng, got.body, got.header)
		}
	}
	wantMissing(t, d, true, nil)
	wantMissing(t, d, false, nil)
}

func TestDownloadSendsWhatTheSourceRequires(t *testing.T) {
	var got http.Header
	record := func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		if r.URL.Path == "/a.m3u8" {
			http.SetCookie(w, &http.Cookie{Name: "pass", Value: "1", Path: "/"})
			send("#EXTM3U\n#EXTINF:1,\ns.ts\n")(w, r)
			return
		}
		send(video)(w, r)
	}
	s := start(t, origin{"/a.m3u8": record, "/s.ts": record})
	local, _ := relay(t, media.Stream{URL: s.URL + "/a.m3u8", Referer: "https://r.example/", UserAgent: "UA/1", Origin: "https://o.example"})
	if local.Referer != "https://r.example/" || local.UserAgent != "UA/1" {
		t.Fatalf("the relayed stream lost its headers: %+v", local)
	}
	playlist := fetch(t, local.URL, "User-Agent", "Lavf/1")
	check := func(ua string) {
		t.Helper()
		if got.Get("Referer") != "https://r.example/" || got.Get("User-Agent") != ua || got.Get("Origin") != "https://o.example" {
			t.Fatalf("upstream got %v", got)
		}
	}
	check("UA/1")
	if got.Get("Accept-Encoding") != "identity" {
		t.Fatalf("Accept-Encoding = %q: a packed body hides where it was cut", got.Get("Accept-Encoding"))
	}
	fetch(t, links(playlist.body)[0], "User-Agent", "Lavf/1")
	check("UA/1")
	if got.Get("Cookie") != "pass=1" {
		t.Fatalf("segment request carries cookie %q", got.Get("Cookie"))
	}

	local, _ = relay(t, media.Stream{URL: s.URL + "/s.ts"})
	fetch(t, local.URL, "User-Agent", "Lavf/1")
	if got.Get("User-Agent") != "Lavf/1" || got.Get("Referer") != "" || got.Get("Origin") != "" {
		t.Fatalf("upstream got %v, want ffmpeg's own User-Agent and nothing else", got)
	}
}

func TestDownloadNoticesACutFile(t *testing.T) {
	const head = "HTTP/1.1 200 OK\r\n"
	for name, tt := range map[string]struct {
		response string
		reset    bool
		want     error
	}{
		"with a length, whole":     {response: head + "Content-Length: 4\r\n\r\nabcd"},
		"with a length, closed":    {response: head + "Content-Length: 9\r\n\r\nabcd", want: ErrCut},
		"with a length, reset":     {response: head + "Content-Length: 9\r\n\r\nabcd", reset: true, want: ErrCut},
		"chunked, whole":           {response: head + "Transfer-Encoding: chunked\r\n\r\n4\r\nabcd\r\n0\r\n\r\n"},
		"chunked, closed":          {response: head + "Transfer-Encoding: chunked\r\n\r\n9\r\nabcd", want: ErrCut},
		"chunked, no last chunk":   {response: head + "Transfer-Encoding: chunked\r\n\r\n4\r\nabcd\r\n", want: ErrCut},
		"chunked, reset":           {response: head + "Transfer-Encoding: chunked\r\n\r\n9\r\nabcd", reset: true, want: ErrCut},
		"no length, closed":        {response: head + "Connection: close\r\n\r\nabcd"},
		"no length, reset":         {response: head + "Connection: close\r\n\r\nabcd", reset: true, want: ErrCut},
		"less than the total":      {response: "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-3/9\r\nContent-Length: 4\r\n\r\nabcd", want: ErrCut},
		"an unknown total":         {response: "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 0-3/*\r\nContent-Length: 4\r\n\r\nabcd"},
		"a malformed range":        {response: "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes x-3/9\r\nContent-Length: 4\r\n\r\nabcd"},
		"an error":                 {response: "HTTP/1.1 503 Busy\r\nContent-Length: 4\r\n\r\nbusy", want: ErrCut},
		"closed before the header": {response: "", want: ErrCut},
	} {
		for _, secure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, TLS %v", name, secure), func(t *testing.T) {
				s := httptest.NewUnstartedServer(origin{"/a.ts": raw(tt.response, tt.reset)})
				if secure {
					s.StartTLS()
				} else {
					s.Start()
				}
				defer s.Close()
				local, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
				d.proxy.client = s.Client()
				got := fetch(t, local.URL, "Range", "bytes=0-")
				if got.status < 300 && got.body != "abcd" {
					t.Fatalf("relayed %q", got.body)
				}
				wantMissing(t, d, true, tt.want)
				wantMissing(t, d, false, tt.want)
			})
		}
	}
}

func TestDownloadKeepsALossWhenALaterRequestCoversIt(t *testing.T) {
	cut := "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes 10-19/20\r\nContent-Length: 10\r\n\r\nabcd"
	for name, lose := range map[string]http.HandlerFunc{"cut": raw(cut, false), "refused": http.NotFound} {
		t.Run(name, func(t *testing.T) {
			n := 0
			s := start(t, origin{"/a.mp4": func(w http.ResponseWriter, r *http.Request) {
				if n++; n == 1 {
					lose(w, r)
					return
				}
				send(video)(w, r)
			}})
			local, d := relay(t, media.Stream{URL: s.URL + "/a.mp4"})
			fetch(t, local.URL, "Range", "bytes=10-")
			fetch(t, local.URL, "Range", "bytes=5-")
			wantMissing(t, d, true, ErrCut)
		})
	}
}

func TestDownloadKeepsACutSegmentLostWhenItIsFetchedAgain(t *testing.T) {
	n := 0
	s := start(t, origin{"/a.m3u8": send("#EXTM3U\n#EXTINF:1,\ns.ts\n"), "/s.ts": func(w http.ResponseWriter, r *http.Request) {
		switch n++; n {
		case 1:
			raw("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabcd", false)(w, r)
		case 2:
			http.NotFound(w, r)
		default:
			send(video)(w, r)
		}
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
	link := links(fetch(t, local.URL).body)[0]
	for range 3 {
		fetch(t, link)
	}
	wantMissing(t, d, true, ErrSegment)
}

func TestDownloadDoesNotCountWhatTheClientLeftUnread(t *testing.T) {
	done := make(chan struct{})
	s := start(t, origin{"/a.ts": func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		_, _ = io.WriteString(w, video)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
	resp, err := http.Get(local.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	<-done
	d.Close()
	wantMissing(t, d, true, nil)
}

const threeSegments = "#EXTM3U\n#EXTINF:1,\ns0.ts\n#EXTINF:1,\ns1.ts\n#EXTINF:1,\ns2.ts\n#EXT-X-ENDLIST\n"

func TestDownloadNoticesALostSegment(t *testing.T) {
	for name, tt := range map[string]struct {
		lose http.HandlerFunc
		want error
	}{
		"whole":         {send(video), nil},
		"missing":       {http.NotFound, ErrSegment},
		"cut":           {raw("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabcd", false), ErrSegment},
		"reset":         {raw("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabcd", true), ErrSegment},
		"empty":         {send(""), ErrSegment},
		"a web page":    {send("\r\n <!DocType HTML><p>blocked"), ErrSegment},
		"a page no DTD": {send("<html><p>blocked"), ErrSegment},
		"no length":     {raw("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\nabcd", false), nil},
	} {
		for _, disguised := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, disguised %v", name, disguised), func(t *testing.T) {
				s := start(t, origin{"/a.m3u8": send(threeSegments), "/s0.ts": send(video), "/s1.ts": tt.lose, "/s2.ts": send(video)})
				local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8", Deobfuscate: disguised})
				for _, link := range links(fetch(t, local.URL).body) {
					fetch(t, link)
				}
				wantMissing(t, d, true, tt.want)
				wantMissing(t, d, false, tt.want)
			})
		}
	}
}

func TestDownloadForgetsALostSegmentThatArrivesLater(t *testing.T) {
	n := 0
	s := start(t, origin{"/a.m3u8": send(threeSegments), "/s0.ts": send(video), "/s2.ts": send(video), "/s1.ts": func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			http.NotFound(w, r)
			return
		}
		send(video)(w, r)
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
	l := links(fetch(t, local.URL).body)
	fetch(t, l[1])
	wantMissing(t, d, true, ErrSegment)
	fetch(t, l[0])
	fetch(t, l[2])
	wantMissing(t, d, true, ErrSegment)
	fetch(t, l[1])
	wantMissing(t, d, true, nil)
}

func TestDownloadIgnoresLossesOnlyInAPlaylistFFmpegLeft(t *testing.T) {
	list := func(name string) http.HandlerFunc { return send(strings.ReplaceAll(threeSegments, "\ns", "\n"+name)) }
	o := origin{
		"/master.m3u8": send("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"g\",URI=\"b.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1,AUDIO=\"g\"\na.m3u8\n"),
		"/a.m3u8":      list("a"), "/b.m3u8": list("b"),
		"/a0.ts": send(video), "/a1.ts": send(video), "/a2.ts": send(video), "/b1.ts": send(video), "/b2.ts": send(video),
	}
	s := start(t, o)
	for name, tt := range map[string]struct {
		a, b          int
		finished      error
		failedPartWay error
	}{
		"b was left":           {3, 2, nil, ErrSegment},
		"both were read":       {3, 3, ErrSegment, ErrSegment},
		"neither was finished": {2, 2, ErrSegment, ErrSegment},
		"b was not touched":    {3, 0, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			local, d := relay(t, media.Stream{URL: s.URL + "/master.m3u8"})
			master := fetch(t, local.URL).body
			a := links(fetch(t, links(master)[0]).body)
			b := links(fetch(t, uriAttrRe.FindStringSubmatch(master)[1]).body)
			for _, link := range append(a[:tt.a:tt.a], b[:tt.b]...) {
				fetch(t, link)
			}
			wantMissing(t, d, true, tt.finished)
			wantMissing(t, d, false, tt.failedPartWay)
		})
	}
}

func TestDownloadCountsAKeyOrInitializationSegmentThatIsLost(t *testing.T) {
	for _, tag := range []string{"#EXT-X-KEY:METHOD=AES-128,URI=\"x\"", "#EXT-X-MAP:URI=\"x\""} {
		s := start(t, origin{"/a.m3u8": send("#EXTM3U\n" + tag + "\n#EXTINF:1,\ns.ts\n"), "/s.ts": send(video)})
		local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
		playlist := fetch(t, local.URL).body
		fetch(t, links(playlist)[0])
		wantMissing(t, d, true, nil)
		fetch(t, uriAttrRe.FindStringSubmatch(playlist)[1])
		wantMissing(t, d, true, ErrSegment)
		s.Config.Handler.(origin)["/x"] = send("0123456789abcdef")
		fetch(t, uriAttrRe.FindStringSubmatch(playlist)[1])
		wantMissing(t, d, true, nil)
	}
}

func TestDownloadRewritesAPlaylistFromWhereItWasFound(t *testing.T) {
	s := start(t, origin{
		"/go": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/deep/er/a.m3u8?t=1", http.StatusFound)
		},
		"/deep/er/a.m3u8": send("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"data:text/plain;base64,AAAA\"\n" +
			"#EXT-X-BYTERANGE:4@6\n#EXTINF:1,\n100%.m4s\n#EXTINF:1,\n../b.ts?x=%2F&y\n#EXTINF:1,\nplain\n"),
		"/deep/er/100%.m4s": send(video),
		"/deep/b.ts": func(w http.ResponseWriter, r *http.Request) {
			send(r.URL.RawQuery)(w, r)
		},
		"/deep/er/plain": send("none"),
	})
	local, d := relay(t, media.Stream{URL: s.URL + "/go"})
	got := fetch(t, local.URL)
	if !strings.Contains(got.body, "URI=\"data:text/plain;base64,AAAA\"") || !strings.Contains(got.body, "#EXT-X-BYTERANGE:4@6\n") {
		t.Fatalf("playlist = %s", got.body)
	}
	if got.header.Get("Content-Type") != "application/vnd.apple.mpegurl" {
		t.Fatalf("Content-Type = %q", got.header.Get("Content-Type"))
	}
	l := links(got.body)
	for i, want := range []struct{ ext, rng, body string }{{".m4s", "bytes=6-9", video[6:10]}, {".ts", "", "x=%2F&y"}, {".ts", "", "none"}} {
		u, err := url.Parse(l[i])
		if err != nil || !strings.HasSuffix(u.Path, want.ext) {
			t.Fatalf("link %d = %q, %v, want %s", i, l[i], err, want.ext)
		}
		if got := fetch(t, l[i], "Range", want.rng).body; got != want.body {
			t.Fatalf("segment %d = %q, want %q", i, got, want.body)
		}
	}
	wantMissing(t, d, true, nil)
}

func TestDownloadUnpacksAGzippedPlaylist(t *testing.T) {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = io.WriteString(w, threeSegments)
	_ = w.Close()
	for name, body := range map[string][]byte{"whole": z.Bytes(), "cut": z.Bytes()[:z.Len()-12]} {
		t.Run(name, func(t *testing.T) {
			s := start(t, origin{"/a.m3u8": func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write(body)
			}})
			local, _ := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
			got := fetch(t, local.URL, "Range", "bytes=0-")
			if name == "whole" && len(links(got.body)) != 3 {
				t.Fatalf("playlist = %q", got.body)
			}
			if name == "cut" && got.status != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502 for a cut playlist", got.status)
			}
		})
	}
}

func TestDownloadSendsFFmpegToADASHManifestItself(t *testing.T) {
	s := start(t, origin{"/watch": send("<?xml version=\"1.0\"?>\n<MPD xmlns=\"urn:mpeg:dash:schema:mpd:2011\"></MPD>")})
	local, d := relay(t, media.Stream{URL: s.URL + "/watch"})
	got := fetch(t, local.URL)
	if got.status != http.StatusTemporaryRedirect || got.header.Get("Location") != s.URL+"/watch" {
		t.Fatalf("%d to %q", got.status, got.header.Get("Location"))
	}
	wantMissing(t, d, true, nil)
}

func TestDownloadLeavesAloneWhatItCannotRelay(t *testing.T) {
	for _, u := range []string{"/tmp/a.mkv", "rtmp://h/a", "https://h/a/manifest.mpd?t=1", "https://h/a/MANIFEST.MPD"} {
		stream := &media.Stream{URL: u}
		local, d, err := ForDownload(stream)
		if err != nil || local != stream || d != nil {
			t.Fatalf("%s: %+v, %v, %v", u, local, d, err)
		}
		wantMissing(t, d, true, nil)
		d.Close()
	}
}

func TestProxyAnswersOnlyOnLoopbackAndUnderItsOwnPath(t *testing.T) {
	s := start(t, origin{"/a.ts": send(video)})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
	u, err := url.Parse(local.URL)
	if err != nil {
		t.Fatal(err)
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		t.Fatalf("listens on %s", u.Host)
	}
	token, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if b, err := hex.DecodeString(token); err != nil || len(b) < 16 {
		t.Fatalf("path %q holds no token of 16 bytes", u.Path)
	}
	for _, path := range []string{"/p", "/", "/" + strings.Repeat("0", len(token)) + "/p"} {
		if got := fetch(t, "http://"+u.Host+path+"?"+u.RawQuery); got.status != http.StatusNotFound {
			t.Fatalf("%s answered %d", path, got.status)
		}
	}
	other, _ := relay(t, media.Stream{URL: s.URL + "/a.ts"})
	if strings.Contains(other.URL, token) {
		t.Fatal("two relays share a token")
	}
	wantMissing(t, d, true, nil)
}

func TestDownloadHasNoTimeLimitAndNoSizeLimitForAFile(t *testing.T) {
	size := int64(maxBodyBytes) + 1<<20
	s := start(t, origin{"/a.ts": func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		_, _ = io.CopyN(w, zeros{}, size)
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
	if d.proxy.client.Timeout != 0 {
		t.Fatalf("the whole file has to arrive within %v", d.proxy.client.Timeout)
	}
	resp, err := http.Get(local.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if n, err := io.Copy(io.Discard, resp.Body); n != size || err != nil {
		t.Fatalf("relayed %d of %d bytes, %v", n, size, err)
	}
	wantMissing(t, d, true, nil)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestDownloadGivesUpOnASourceThatGoesSilent(t *testing.T) {
	silent := func(sent string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if sent != "" {
				_, _ = io.WriteString(w, sent)
				_ = http.NewResponseController(w).Flush()
			}
			<-r.Context().Done()
		}
	}
	for name, sent := range map[string]string{"before the header": "", "in the middle": video} {
		t.Run(name, func(t *testing.T) {
			s := start(t, origin{"/a.ts": silent(sent)})
			local, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
			d.stall = 50 * time.Millisecond
			if got := fetch(t, local.URL); sent != "" && (got.body != sent || got.err == nil) {
				t.Fatalf("relayed %q, %v", got.body, got.err)
			}
			wantMissing(t, d, true, errStalled)
			wantMissing(t, d, true, ErrCut)
		})
	}
}

func TestDownloadTellsSegmentsApartWhenALivePlaylistMoves(t *testing.T) {
	first := 7
	s := start(t, origin{
		"/a.m3u8": func(w http.ResponseWriter, r *http.Request) {
			send(fmt.Sprintf("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:1,\ns%d.ts\n#EXTINF:1,\ns%d.ts\n", first, first, first+1))(w, r)
		},
		"/s8.ts": send(video), "/s9.ts": send(video),
	})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
	for _, link := range links(fetch(t, local.URL).body) {
		fetch(t, link)
	}
	first = 8
	for _, link := range links(fetch(t, local.URL).body) {
		fetch(t, link)
	}
	wantMissing(t, d, true, ErrSegment)
}

func TestDownloadIgnoresAVariantWhosePlaylistIsGoneOnceAnotherIsSaved(t *testing.T) {
	s := start(t, origin{
		"/master.m3u8": send("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\ngone.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2\na.m3u8\n"),
		"/a.m3u8":      send("#EXTM3U\n#EXTINF:1,\ns.ts\n"),
		"/s.ts":        send(video),
	})
	local, d := relay(t, media.Stream{URL: s.URL + "/master.m3u8"})
	l := links(fetch(t, local.URL).body)
	fetch(t, l[0])
	wantMissing(t, d, true, ErrSegment)
	fetch(t, links(fetch(t, l[1]).body)[0])
	wantMissing(t, d, true, nil)
	wantMissing(t, d, false, ErrSegment)
}

func TestDownloadCountsALiveVariantThatMovedOnAsLeftBehind(t *testing.T) {
	segments := "#EXTINF:1,\ns0.ts\n"
	s := start(t, origin{
		"/a.m3u8": func(w http.ResponseWriter, r *http.Request) { send("#EXTM3U\n"+segments)(w, r) },
		"/b.m3u8": send("#EXTM3U\n#EXTINF:1,\nb.ts\n"),
		"/b.ts":   send(video),
		"/m.m3u8": send("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\na.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2\nb.m3u8\n"),
	})
	local, d := relay(t, media.Stream{URL: s.URL + "/m.m3u8"})
	variants := links(fetch(t, local.URL).body)
	fetch(t, links(fetch(t, variants[0]).body)[0])
	fetch(t, links(fetch(t, variants[1]).body)[0])
	wantMissing(t, d, true, ErrSegment)
	segments += "#EXTINF:1,\ns1.ts\n"
	fetch(t, variants[0])
	wantMissing(t, d, true, nil)
}

func TestDownloadDoesNotCountARequestTheClientGaveUpOn(t *testing.T) {
	asked := make(chan struct{})
	s := start(t, origin{"/a.ts": func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	}})
	_, d := relay(t, media.Stream{URL: s.URL + "/a.ts"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-asked
		cancel()
	}()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, d.proxy.PlaylistURL(s.URL+"/a.ts"), nil)
	d.handle(httptest.NewRecorder(), r)
	wantMissing(t, d, true, nil)
}

func TestDownloadReportsALivePlaylistThatCannotBeReloadedAsAPlaylist(t *testing.T) {
	n := 0
	s := start(t, origin{"/a.m3u8": func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 2 {
			http.NotFound(w, r)
			return
		}
		send("#EXTM3U\n#EXTINF:1,\ns0.ts\n#EXTINF:1,\ns1.ts\n")(w, r)
	}})
	local, d := relay(t, media.Stream{URL: s.URL + "/a.m3u8"})
	fetch(t, local.URL)
	fetch(t, local.URL)
	wantMissing(t, d, false, ErrSegment)
	fetch(t, local.URL)
	wantMissing(t, d, false, nil)
}

func TestParseURLTakesAPercentThatStartsNoEscapeLiterally(t *testing.T) {
	for in, want := range map[string]string{
		"/100%": "/100%", "/100%.ts": "/100%.ts", "/%%.ts": "/%%.ts", "/%a%.ts": "/%a%.ts",
		"/%a": "/%a", "/%zz%20x": "/%zz x", "/%2541%": "/%41%", "/%%41": "/%A",
	} {
		if u, err := parseURL("http://h" + in); err != nil || u.Path != want {
			t.Errorf("parseURL(%q) = %v, %v, want path %q", in, u, err, want)
		}
	}
}

func TestDownloadOfADisguisedStreamRefusesALocalAddress(t *testing.T) {
	s := start(t, origin{"/a.m3u8": send(threeSegments)})
	for disguised, want := range map[bool]int{true: http.StatusBadGateway, false: http.StatusOK} {
		local, d, err := ForDownload(&media.Stream{URL: s.URL + "/a.m3u8", Deobfuscate: disguised})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if got := fetch(t, local.URL); got.status != want {
			t.Fatalf("disguised %v: status %d, want %d", disguised, got.status, want)
		}
	}
}
