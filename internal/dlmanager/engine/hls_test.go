package engine

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/dlmanager/store"
)

func TestParseM3U8(t *testing.T) {
	playlist := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-TARGETDURATION:10
#EXTINF:10.0,
seg_000.ts
#EXTINF:10.0,
seg_001.ts
#EXTINF:10.0,
seg_002.ts
#EXT-X-ENDLIST`

	urls, isMaster := parseM3U8(playlist, "https://cdn.example.com/stream/playlist.m3u8")
	if isMaster {
		t.Error("should not be master playlist")
	}
	if len(urls) != 3 {
		t.Fatalf("segment count: got %d, want 3", len(urls))
	}
	if !strings.HasSuffix(urls[0], "/stream/seg_000.ts") {
		t.Errorf("segment 0 URL: %s", urls[0])
	}
	if !strings.HasSuffix(urls[2], "/stream/seg_002.ts") {
		t.Errorf("segment 2 URL: %s", urls[2])
	}
}

func TestParseM3U8Master(t *testing.T) {
	master := `#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360
360p/playlist.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=1400000,RESOLUTION=1280x720
720p/playlist.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=2800000,RESOLUTION=1920x1080
1080p/playlist.m3u8`

	urls, isMaster := parseM3U8(master, "https://cdn.example.com/master.m3u8")
	if !isMaster {
		t.Error("should be master playlist")
	}
	if len(urls) != 3 {
		t.Fatalf("variant count: got %d, want 3", len(urls))
	}
	// Last should be highest bandwidth.
	if !strings.Contains(urls[2], "1080p") {
		t.Errorf("last variant should be 1080p: %s", urls[2])
	}
}

func TestParseM3U8AbsoluteURLs(t *testing.T) {
	playlist := `#EXTM3U
#EXTINF:10.0,
https://other-cdn.example.com/seg_000.ts
#EXTINF:10.0,
https://other-cdn.example.com/seg_001.ts
#EXT-X-ENDLIST`

	urls, _ := parseM3U8(playlist, "https://cdn.example.com/playlist.m3u8")
	if len(urls) != 2 {
		t.Fatalf("count: got %d, want 2", len(urls))
	}
	if urls[0] != "https://other-cdn.example.com/seg_000.ts" {
		t.Errorf("absolute URL not preserved: %s", urls[0])
	}
}

func makeHLSServer(t *testing.T, numSegments int) *httptest.Server {
	t.Helper()
	segData := []byte("FAKE_TS_SEGMENT_DATA_1234567890") // 30 bytes

	mux := http.NewServeMux()

	// Build media playlist.
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n")
	for i := 0; i < numSegments; i++ {
		playlist.WriteString(fmt.Sprintf("#EXTINF:10.0,\nseg_%05d.ts\n", i))
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")

	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Write([]byte(playlist.String()))
	})

	for i := 0; i < numSegments; i++ {
		idx := i
		mux.HandleFunc(fmt.Sprintf("/seg_%05d.ts", idx), func(w http.ResponseWriter, r *http.Request) {
			w.Write(segData)
		})
	}

	return httptest.NewServer(mux)
}

func TestHLSDownload(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	// Output file should exist.
	info, err := os.Stat(out)
	if err != nil {
		t.Fatalf("output missing: %v", err)
	}
	if info.Size() == 0 {
		t.Error("output file is empty")
	}

	// Parts dir should be cleaned up.
	if _, err := os.Stat(out + ".parts"); !os.IsNotExist(err) {
		t.Error("parts directory not cleaned up")
	}
}

func TestHLSResume(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")

	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()

	// Insert a download record.
	dl := &store.Download{
		Title:      "Test",
		MediaTitle: "Test",
		MediaType:  "movie",
		OutputPath: out,
		StreamURL:  srv.URL + "/playlist.m3u8",
		StreamType: "hls",
		Status:     "downloading",
	}
	id, _ := s.InsertDownload(dl)

	// Insert segments and mark first 2 as done.
	segs := make([]store.Segment, 5)
	for i := 0; i < 5; i++ {
		segs[i] = store.Segment{Idx: i, URL: fmt.Sprintf("%s/seg_%05d.ts", srv.URL, i)}
	}
	s.InsertSegments(id, segs)
	s.MarkSegmentDone(id, 0)
	s.MarkSegmentDone(id, 1)

	// Pre-create the first 2 segment files.
	partsDir := out + ".parts"
	os.MkdirAll(partsDir, 0755)
	os.WriteFile(filepath.Join(partsDir, "seg_00000.ts"), []byte("FAKE_TS_SEGMENT_DATA_1234567890"), 0644)
	os.WriteFile(filepath.Join(partsDir, "seg_00001.ts"), []byte("FAKE_TS_SEGMENT_DATA_1234567890"), 0644)

	// Track which segments are actually downloaded.
	var fetched int32
	origClient := srv.Client()
	countingTransport := &countingRoundTripper{
		inner:   origClient.Transport,
		fetched: &fetched,
	}
	countClient := &http.Client{Transport: countingTransport}

	e := &HLSEngine{Client: countClient, Store: s, RetryDelay: 1 * time.Millisecond}
	err = e.ResumeWithID(context.Background(), id, srv.URL+"/playlist.m3u8", out, Headers{}, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}

	// Should have fetched playlist + 3 remaining segments = 4 requests (not 5 segments).
	got := atomic.LoadInt32(&fetched)
	// The playlist fetch counts as 1, plus 3 segment fetches.
	if got != 4 {
		t.Errorf("requests made: got %d, want 4 (1 playlist + 3 segments)", got)
	}
}

type countingRoundTripper struct {
	inner   http.RoundTripper
	fetched *int32
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	atomic.AddInt32(c.fetched, 1)
	if c.inner != nil {
		return c.inner.RoundTrip(req)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestHLSSegmentProgress(t *testing.T) {
	srv := makeHLSServer(t, 4)
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")

	var progressCalls int32
	var lastDone int64

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		atomic.AddInt32(&progressCalls, 1)
		if total != 4 {
			t.Errorf("total: got %d, want 4", total)
		}
		if done < atomic.LoadInt64(&lastDone) {
			t.Errorf("progress went backwards: %d < %d", done, lastDone)
		}
		atomic.StoreInt64(&lastDone, done)
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	if atomic.LoadInt32(&progressCalls) != 4 {
		t.Errorf("progress calls: got %d, want 4", atomic.LoadInt32(&progressCalls))
	}
}

func TestHLSCancel(t *testing.T) {
	// Create a server where segment 2 blocks forever.
	segData := []byte("FAKE_TS_SEGMENT_DATA_1234567890")
	blocked := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:10.0,\nseg_00000.ts\n#EXTINF:10.0,\nseg_00001.ts\n#EXTINF:10.0,\nseg_00002.ts\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/seg_00000.ts", func(w http.ResponseWriter, r *http.Request) { w.Write(segData) })
	mux.HandleFunc("/seg_00001.ts", func(w http.ResponseWriter, r *http.Request) { w.Write(segData) })
	mux.HandleFunc("/seg_00002.ts", func(w http.ResponseWriter, r *http.Request) {
		close(blocked)
		<-r.Context().Done() // Block until cancelled.
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-blocked
		cancel()
	}()

	// Use 1 worker so segments download sequentially (seg 0, 1 complete before seg 2 blocks).
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, SegmentWorkers: 1}
	err := e.Download(ctx, srv.URL+"/playlist.m3u8", out, Headers{}, nil)
	if err == nil {
		t.Fatal("expected error from cancellation")
	}

	// Parts dir should exist with 2 completed segments.
	partsDir := out + ".parts"
	entries, _ := os.ReadDir(partsDir)
	// Should have at least seg_00000.ts and seg_00001.ts.
	tsCount := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".ts") {
			tsCount++
		}
	}
	if tsCount < 2 {
		t.Errorf("expected at least 2 segment files, got %d", tsCount)
	}
}

func TestHLSMasterPlaylist(t *testing.T) {
	segData := []byte("FAKE_TS_SEGMENT_DATA_1234567890")

	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\n360p/playlist.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2800000\n1080p/playlist.m3u8\n")
	})
	mux.HandleFunc("/1080p/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:10.0,\nseg_00000.ts\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/1080p/seg_00000.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Write(segData)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	err := e.Download(context.Background(), srv.URL+"/master.m3u8", out, Headers{}, nil)
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	info, _ := os.Stat(out)
	if info.Size() == 0 {
		t.Error("output is empty")
	}
}

// TestHLSProgressMonotonicUnderContention pins down the ordering guarantee the
// download UI relies on: reported progress never goes backwards.
//
// The engine samples the completed-segment counter and delivers the callback
// under a mutex. If the counter is read outside that mutex, a worker that
// counted later can win the lock first, and the worker that counted earlier
// then reports a smaller number — a progress bar that jumps backwards and a
// negative speed reading.
//
// Forcing that interleaving takes contention of a specific shape: the callback
// must be slow enough that workers park on the mutex, but hold it for well
// under the 1ms after which Go's mutex switches to fair, FIFO handoff. The busy
// wait below keeps it in barging mode, where a freshly arriving worker can CAS
// past a parked one. With the counter read outside the lock this observes
// inversions on every run; a sleep long enough to trip starvation mode observes
// none, which is why this is a busy wait and not a sleep.
func TestHLSProgressMonotonicUnderContention(t *testing.T) {
	const totalSegs = 300

	srv := makeHLSServer(t, totalSegs)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")

	var mu sync.Mutex
	var last int64
	var calls int

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, SegmentWorkers: 3}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		// Hold the engine's progress lock long enough to make workers queue.
		for start := time.Now(); time.Since(start) < 50*time.Microsecond; {
		}

		mu.Lock()
		defer mu.Unlock()

		calls++
		if total != totalSegs {
			t.Errorf("total: got %d, want %d", total, totalSegs)
		}
		if done < last {
			t.Errorf("progress went backwards: %d < %d", done, last)
		}
		last = done
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != totalSegs {
		t.Errorf("progress calls: got %d, want %d", calls, totalSegs)
	}
	if last != totalSegs {
		t.Errorf("final progress: got %d, want %d", last, totalSegs)
	}
}

func TestHLSDownloadSendsStreamUserAgentOnPlaylistAndSegments(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/p.m3u8", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["playlist"] = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\ns0.ts\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/s0.ts", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["segment"] = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Write([]byte("seg"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	out := filepath.Join(t.TempDir(), "o.mkv")
	_ = e.Download(context.Background(), srv.URL+"/p.m3u8", out, Headers{UserAgent: "CdnOnly/9"}, nil)
	mu.Lock()
	defer mu.Unlock()
	if seen["playlist"] != "CdnOnly/9" || seen["segment"] != "CdnOnly/9" {
		t.Fatalf("user agents = %v, want the stream's on both", seen)
	}
}

func TestHLSDownloadSendsRefererAndOriginOnPlaylistAndSegments(t *testing.T) {
	var mu sync.Mutex
	denied := map[string]int{}
	gate := func(w http.ResponseWriter, r *http.Request, what string) bool {
		if r.Header.Get("Referer") == "https://vidrock.to/" && r.Header.Get("Origin") == "https://vidrock.to" {
			return true
		}
		mu.Lock()
		denied[what]++
		mu.Unlock()
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/p.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if gate(w, r, "playlist") {
			w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\ns0.ts\n#EXTINF:10.0,\ns1.ts\n#EXT-X-ENDLIST\n"))
		}
	})
	mux.HandleFunc("/s0.ts", func(w http.ResponseWriter, r *http.Request) {
		if gate(w, r, "segment") {
			w.Write([]byte("seg0"))
		}
	})
	mux.HandleFunc("/s1.ts", func(w http.ResponseWriter, r *http.Request) {
		if gate(w, r, "segment") {
			w.Write([]byte("seg1"))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	out := filepath.Join(t.TempDir(), "o.mkv")
	err := e.Download(context.Background(), srv.URL+"/p.m3u8", out, Headers{Referer: "https://vidrock.to/", Origin: "https://vidrock.to"}, nil)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || len(denied) != 0 {
		t.Fatalf("err %v, denied %v: playlist and every segment need both Referer and Origin", err, denied)
	}
}

func TestHTTPDownloadSendsNoOriginWhenTheStreamNamesNone(t *testing.T) {
	var origin []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin = r.Header.Values("Origin")
		w.Write([]byte("data"))
	}))
	defer srv.Close()

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.Download(context.Background(), srv.URL, filepath.Join(t.TempDir(), "o.mkv"), Headers{Referer: "https://ref/"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(origin) != 0 {
		t.Fatalf("Origin = %v, want no header", origin)
	}
}

func TestHLSDownloadResolvesPlaylistURIsAgainstTheURLAfterRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/watch/abc", http.RedirectHandler("/assets/master.m3u8", http.StatusFound))
	mux.HandleFunc("/assets/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv/720\n"))
	})
	mux.Handle("/assets/v/720", http.RedirectHandler("/media/720/index.m3u8", http.StatusFound))
	mux.HandleFunc("/media/720/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXTINF:10.0,\ns0.ts\n#EXTINF:10.0,\n/root/s1.ts\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/media/720/s0.ts", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("seg0")) })
	mux.HandleFunc("/root/s1.ts", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("seg1")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	out := filepath.Join(t.TempDir(), "o.mkv")
	if err := e.Download(context.Background(), srv.URL+"/watch/abc", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "seg0seg1" {
		t.Fatalf("output = %q, want seg0seg1", got)
	}
}

func TestParseM3U8IgnoresALeadingBOM(t *testing.T) {
	for _, body := range []string{"\ufeff#EXTM3U\n#EXTINF:5,\ns0.ts\n", "\ufeff\n#EXTM3U\n#EXTINF:5,\ns0.ts\n"} {
		urls, isMaster := parseM3U8(body, "https://cdn.example.com/p/a")
		if isMaster || len(urls) != 1 || urls[0] != "https://cdn.example.com/p/s0.ts" {
			t.Errorf("parseM3U8(%q) = %v, master %v; want only s0.ts", body, urls, isMaster)
		}
	}
}

func TestHLSDownloadRefusesAMasterWhoseAudioIsASeparateRendition(t *testing.T) {
	const (
		separate = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="English",URI="audio.m3u8"` + "\n"
		muxed    = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="Original",DEFAULT=YES` + "\n"
		subs     = `#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="a",NAME="English",URI="subs.m3u8"` + "\n"
		withA    = `#EXT-X-STREAM-INF:BANDWIDTH=2,AUDIO="a"` + "\nvideo.m3u8\n"
		plain    = "#EXT-X-STREAM-INF:BANDWIDTH=3\nvideo.m3u8\n"
	)
	for _, tc := range []struct {
		name, master string
		refuse       bool
	}{
		{"every rendition separate", separate + withA, true},
		{"declared after the variant", withA + separate, true},
		{"one rendition muxed into the video", separate + muxed + withA, false},
		{"muxed rendition declared first", muxed + separate + withA, false},
		{"attribute text inside a quoted name", `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="English,URI=",DEFAULT=YES` + "\n" + withA, false},
		{"variant names no audio group", separate + plain, false},
		{"only an unused variant names the group", separate + withA + plain, false},
		{"group is not declared", withA, false},
		{"group of subtitles", subs + withA, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/master", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "#EXTM3U\n"+tc.master) })
			mux.HandleFunc("/video.m3u8", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "#EXTM3U\n#EXTINF:5,\ns0.ts\n") })
			mux.HandleFunc("/s0.ts", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "video") })
			srv := httptest.NewServer(mux)
			defer srv.Close()

			out := filepath.Join(t.TempDir(), "o.mkv")
			e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
			err := e.Download(context.Background(), srv.URL+"/master", out, Headers{}, nil)
			_, statErr := os.Stat(out)
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), "separate audio") || !os.IsNotExist(statErr) {
					t.Fatalf("err = %v, output stat = %v; want a separate-audio refusal and no file", err, statErr)
				}
				return
			}
			if err != nil || statErr != nil {
				t.Fatalf("err = %v, output stat = %v; want a completed download", err, statErr)
			}
		})
	}
}

func servePaths(t *testing.T, bodies map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHLSDownloadRefusesAnEncryptedPlaylist(t *testing.T) {
	const aes = `#EXT-X-KEY:METHOD=AES-128,URI="key.bin",IV=0x0` + "\n"
	const none = "#EXT-X-KEY:METHOD=NONE\n"
	const s0, s1 = "#EXTINF:5,\ns0.ts\n", "#EXTINF:5,\ns1.ts\n"
	const (
		clear = iota
		useFFmpeg
		unsupported
	)
	key := func(attrs string) string { return "#EXTM3U\n#EXT-X-KEY:" + attrs + "\n" + s0 + s1 }
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"AES-128", "#EXTM3U\n" + aes + s0 + s1, useFFmpeg},
		{"AES-128 identity key format", key(`METHOD=AES-128,URI="k",KEYFORMAT="identity"`), useFFmpeg},
		{"METHOD not first", key(`URI="k?METHOD=NONE",METHOD=AES-128`), useFFmpeg},
		{"CRLF line endings", strings.ReplaceAll("#EXTM3U\n"+aes+s0+s1, "\n", "\r\n"), useFFmpeg},
		{"key tag right after a BOM", "\ufeff" + aes + "#EXTM3U\n" + s0 + s1, useFFmpeg},
		{"clear lead then encrypted", "#EXTM3U\n" + none + s0 + aes + s1, useFFmpeg},
		{"encrypted then clear", "#EXTM3U\n" + aes + s0 + none + s1, useFFmpeg},
		{"key line over 64 KiB", "#EXTM3U\n" + s0 + `#EXT-X-KEY:METHOD=AES-128,URI="data:,` + strings.Repeat("A", 70_000) + "\"\n" + s1, useFFmpeg},
		{"SAMPLE-AES", key(`METHOD=SAMPLE-AES,URI="skd://k"`), unsupported},
		{"SAMPLE-AES-CTR", key(`METHOD=SAMPLE-AES-CTR,URI="k"`), unsupported},
		{"AES-128 with a DRM key format", key(`METHOD=AES-128,URI="k",KEYFORMAT="com.microsoft.playready"`), unsupported},
		{"AES-128 and a DRM key", "#EXTM3U\n" + aes + `#EXT-X-KEY:METHOD=SAMPLE-AES,URI="k"` + "\n" + s0 + s1, unsupported},
		{"no METHOD", key(`URI="key.bin"`), unsupported},
		{"empty key tag", key(""), unsupported},
		{"METHOD twice, NONE last", key(`METHOD=AES-128,URI="k",METHOD=NONE`), unsupported},
		{"METHOD twice, NONE first", key(`METHOD=NONE,METHOD=AES-128,URI="k"`), unsupported},
		{"METHOD inside an unterminated quote", key(`URI="k,METHOD=NONE`), unsupported},
		{"unterminated quote after METHOD=NONE", key(`METHOD=NONE,URI="k`), unsupported},
		{"METHOD=NONE", "#EXTM3U\n" + none + s0 + s1, clear},
		{"METHOD=NONE with CRLF", strings.ReplaceAll("#EXTM3U\n"+none+s0+s1, "\n", "\r\n"), clear},
		{"METHOD=NONE twice", "#EXTM3U\n" + none + s0 + none + s1, clear},
		{"METHOD=NONE with spaces", key(" METHOD = NONE , URI=\"\""), clear},
		{"METHOD=NONE with a trailing comma", key("METHOD=NONE,"), clear},
		{"lower-case none", key("METHOD=none"), clear},
		{"another tag that starts the same", "#EXTM3U\n#EXT-X-KEYFRAMES:METHOD=AES-128\n" + s0 + s1, clear},
	} {
		for _, entry := range []string{"/media", "/master"} {
			t.Run(tc.name+entry, func(t *testing.T) {
				srv := servePaths(t, map[string]string{
					"/master": "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nmedia\n",
					"/media":  tc.body, "/s0.ts": "seg0", "/s1.ts": "seg1",
				})
				got, exists, err := downloadHLSFrom(t, srv, entry)
				if tc.want == clear {
					if err != nil || got != "seg0seg1" {
						t.Fatalf("err = %v, output = %q; want seg0seg1", err, got)
					}
					return
				}
				if err == nil || exists || !strings.Contains(err.Error(), "encrypt") {
					t.Fatalf("err = %v, output = %q; want an encryption refusal and no file", err, got)
				}
				if suggests := strings.Contains(err.Error(), "play it") && strings.Contains(err.Error(), "-d"); suggests != (tc.want == useFFmpeg) {
					t.Fatalf("err = %v; suggests play and -d: %v, want %v", err, suggests, tc.want == useFFmpeg)
				}
			})
		}
	}
}

func downloadHLSFrom(t *testing.T, srv *httptest.Server, path string) (output string, exists bool, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := filepath.Join(t.TempDir(), "o.mkv")
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	err = e.Download(ctx, srv.URL+path, out, Headers{}, nil)
	got, readErr := os.ReadFile(out)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return string(got), readErr == nil, err
}

func TestHLSDownloadRefusesAPlaylistItCannotAssemble(t *testing.T) {
	const s0, s1 = "#EXTINF:5,\ns0.ts\n", "#EXTINF:5,\ns1.ts\n"
	for _, tc := range []struct{ name, body, refusal string }{
		{"init section", "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n" + s0 + s1, "play it"},
		{"init section after a segment", "#EXTM3U\n" + s0 + "#EXT-X-MAP:URI=\"init.mp4\"\n" + s1, "play it"},
		{"byte ranges of one file", "#EXTM3U\n#EXT-X-BYTERANGE:4@0\n" + s0 + "#EXT-X-BYTERANGE:4@4\n" + s0, "play it"},
		{"byte range without an offset", "#EXTM3U\n#EXT-X-BYTERANGE:4@0\n" + s0 + "#EXT-X-BYTERANGE:4\n" + s0, "play it"},
		{"byte range and the whole of one file", "#EXTM3U\n" + s0 + "#EXT-X-BYTERANGE:4@0\n" + s0, "play it"},
		{"one byte range past the start", "#EXTM3U\n#EXT-X-BYTERANGE:4@4\n" + s0 + s1, "play it"},
		{"malformed byte range", "#EXTM3U\n#EXT-X-BYTERANGE:4@x\n" + s0 + s1, "play it"},
		{"byte range from the start of each file", "#EXTM3U\n#EXT-X-BYTERANGE:4@0\n" + s0 + "#EXT-X-BYTERANGE: 4 @ 0\n" + s1, ""},
		{"byte range without an offset on separate files", "#EXTM3U\n#EXT-X-BYTERANGE:4\n" + s0 + "#EXT-X-BYTERANGE:4\n" + s1, ""},
		{"a file listed twice whole", "#EXTM3U\n" + s0 + s1 + s0, ""},
		{"no header", s0 + s1, "not an HLS playlist"},
		{"HTML page", "<html>\ns0.ts\n</html>\n", "not an HLS playlist"},
		{"header after a segment", s0 + "#EXTM3U\n" + s1, "not an HLS playlist"},
		{"empty body", "", "not an HLS playlist"},
		{"header after a BOM and a blank line", "\ufeff\r\n#EXTM3U\r\n" + s0 + s1, ""},
		{"header after another tag", "#EXT-X-VERSION:3\n#EXTM3U\n" + s0 + s1, ""},
		{"header with attributes", "#EXTM3U url-tvg=\"\"\n" + s0 + s1, ""},
	} {
		for _, entry := range []string{"/media", "/master"} {
			t.Run(tc.name+entry, func(t *testing.T) {
				srv := servePaths(t, map[string]string{
					"/master": "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nmedia\n",
					"/media":  tc.body, "/s0.ts": "seg0", "/s1.ts": "seg1",
					"/<html>": "x", "/</html>": "x", "/html%3E": "x",
				})
				got, exists, err := downloadHLSFrom(t, srv, entry)
				if tc.refusal == "" {
					if err != nil || !strings.HasPrefix(got, "seg0seg1") {
						t.Fatalf("err = %v, output = %q; want seg0seg1", err, got)
					}
					return
				}
				if err == nil || exists || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("err = %v, output = %q; want a refusal with %q and no file", err, got, tc.refusal)
				}
			})
		}
	}
}

func TestHLSDownloadRefusesAPlaylistOverTheSizeLimit(t *testing.T) {
	const head, tail = "#EXTM3U\n#EXTINF:5,\ns0.ts\n#", "\n#EXTINF:5,\ns1.ts\n"
	for _, tc := range []struct {
		name string
		size int
		ok   bool
	}{{"at the limit", maxPlaylistBytes, true}, {"one byte over", maxPlaylistBytes + 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			body := head + strings.Repeat("x", tc.size-len(head)-len(tail)) + tail
			srv := servePaths(t, map[string]string{"/media": body, "/s0.ts": "seg0", "/s1.ts": "seg1"})
			got, exists, err := downloadHLSFrom(t, srv, "/media")
			if tc.ok {
				if err != nil || got != "seg0seg1" {
					t.Fatalf("err = %v, output = %q; want seg0seg1", err, got)
				}
				return
			}
			if err == nil || exists || !strings.Contains(err.Error(), "larger than") {
				t.Fatalf("err = %v, output = %q; want a size refusal and no file", err, got)
			}
		})
	}
}

func TestHLSDownloadBoundsNestedMasterPlaylists(t *testing.T) {
	to := func(uri string) string { return "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n" + uri + "\n" }
	bodies := map[string]string{
		"/self": to("self"), "/a": to("b"), "/b": to("a"),
		"/m0": "#EXTM3U\n#EXTINF:5,\ns0.ts\n", "/s0.ts": "seg0",
	}
	for i := 1; i <= maxMasterDepth+1; i++ {
		bodies[fmt.Sprintf("/m%d", i)] = to(fmt.Sprintf("m%d", i-1))
	}
	srv := servePaths(t, bodies)
	for _, tc := range []struct {
		path string
		ok   bool
	}{{"/self", false}, {"/a", false}, {fmt.Sprintf("/m%d", maxMasterDepth), true}, {fmt.Sprintf("/m%d", maxMasterDepth+1), false}} {
		t.Run(tc.path, func(t *testing.T) {
			got, exists, err := downloadHLSFrom(t, srv, tc.path)
			if tc.ok {
				if err != nil || got != "seg0" {
					t.Fatalf("err = %v, output = %q; want seg0", err, got)
				}
				return
			}
			if err == nil || exists || !strings.Contains(err.Error(), "nested") {
				t.Fatalf("err = %v, output = %q; want a nesting refusal and no file", err, got)
			}
		})
	}
}

func TestHLSDownloadPicksTheVariantWithTheHighestBandwidth(t *testing.T) {
	variant := func(attrs, name string) string { return "#EXT-X-STREAM-INF:" + attrs + "\n" + name + "\n" }
	for _, tc := range []struct{ name, master, want string }{
		{"highest first", variant("BANDWIDTH=2800000", "a") + variant("BANDWIDTH=800000", "b"), "a"},
		{"highest in the middle", variant("BANDWIDTH=1", "a") + variant("BANDWIDTH=3", "b") + variant("BANDWIDTH=2", "c"), "b"},
		{"highest last", variant("BANDWIDTH=1", "a") + variant("BANDWIDTH=3", "b"), "b"},
		{"compared as numbers", variant("BANDWIDTH=1000000", "a") + variant("BANDWIDTH=900000", "b"), "a"},
		{"AVERAGE-BANDWIDTH is not BANDWIDTH", variant("AVERAGE-BANDWIDTH=1,BANDWIDTH=9", "a") + variant("AVERAGE-BANDWIDTH=99,BANDWIDTH=2", "b"), "a"},
		{"BANDWIDTH inside a quoted value", variant("BANDWIDTH=5", "a") + variant(`BANDWIDTH=2,NAME="x,BANDWIDTH=9"`, "b"), "a"},
		{"equal keeps the last", variant("BANDWIDTH=5", "a") + variant("BANDWIDTH=5", "b"), "b"},
		{"none advertised keeps the last", variant("RESOLUTION=1x1", "a") + variant("RESOLUTION=2x2", "b"), "b"},
		{"missing ranks below any", variant("BANDWIDTH=1", "a") + variant("RESOLUTION=2x2", "b"), "a"},
		{"spaces around the value", variant("BANDWIDTH= 9 ,RESOLUTION=1x1", "a") + variant("BANDWIDTH=2", "b"), "a"},
		{"spaces around the name", variant("RESOLUTION=1x1, BANDWIDTH = 9", "a") + variant("BANDWIDTH=2", "b"), "a"},
		{"malformed ranks below any", variant("BANDWIDTH=1", "a") + variant("BANDWIDTH=9x", "b"), "a"},
		{"negative ranks below any", variant("BANDWIDTH=1", "a") + variant("BANDWIDTH=-9", "b"), "a"},
		{"overflow ranks below any", variant("BANDWIDTH=1", "a") + variant("BANDWIDTH=99999999999999999999999", "b"), "a"},
		{"comment and blank line before the URI", "#EXT-X-STREAM-INF:BANDWIDTH=9\n\n# 1080p\na\n" + variant("BANDWIDTH=2", "b"), "a"},
		{"tag without a URI", "#EXT-X-STREAM-INF:BANDWIDTH=9\n" + variant("BANDWIDTH=2", "a") + variant("BANDWIDTH=1", "b"), "a"},
		{"URI without a tag", variant("BANDWIDTH=2", "a") + "b\n", "a"},
		{"I-frame playlist", variant("BANDWIDTH=2", "a") + `#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=9,URI="b"` + "\n", "a"},
		{"CRLF line endings", strings.ReplaceAll(variant("BANDWIDTH=9", "a")+variant("BANDWIDTH=2", "b"), "\n", "\r\n"), "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := map[string]string{"/master": "#EXTM3U\n" + tc.master}
			for _, v := range []string{"a", "b", "c"} {
				bodies["/"+v] = "#EXTM3U\n#EXTINF:5,\n" + v + ".ts\n"
				bodies["/"+v+".ts"] = v
			}
			srv := servePaths(t, bodies)
			out := filepath.Join(t.TempDir(), "o.mkv")
			e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
			err := e.Download(context.Background(), srv.URL+"/master", out, Headers{}, nil)
			got, _ := os.ReadFile(out)
			if err != nil || string(got) != tc.want {
				t.Fatalf("err = %v, downloaded variant %q, want %q", err, got, tc.want)
			}
		})
	}
}

func TestHLSDownloadChecksSeparateAudioOnTheVariantItPicks(t *testing.T) {
	const media = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="English",URI="audio"` + "\n"
	srv := servePaths(t, map[string]string{
		"/master": "#EXTM3U\n" + media + `#EXT-X-STREAM-INF:BANDWIDTH=9,AUDIO="a"` + "\nv\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv\n",
		"/v":      "#EXTM3U\n#EXTINF:5,\ns.ts\n", "/s.ts": "video",
	})
	out := filepath.Join(t.TempDir(), "o.mkv")
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	err := e.Download(context.Background(), srv.URL+"/master", out, Headers{}, nil)
	if err == nil || !strings.Contains(err.Error(), "separate audio") {
		t.Fatalf("err = %v, want a separate-audio refusal", err)
	}
}

func TestHLSDownloadFailsOnAMasterWithoutAUsableVariant(t *testing.T) {
	srv := servePaths(t, map[string]string{"/master": "#EXTM3U\ns.ts\n#EXT-X-STREAM-INF:BANDWIDTH=9\n", "/s.ts": "x"})
	out := filepath.Join(t.TempDir(), "o.mkv")
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	err := e.Download(context.Background(), srv.URL+"/master", out, Headers{}, nil)
	if _, statErr := os.Stat(out); err == nil || !os.IsNotExist(statErr) {
		t.Fatalf("err = %v, output stat = %v; want a failure and no file", err, statErr)
	}
}

func TestHLSDownloadFailsWhenAPlaylistStatusIsNot2xx(t *testing.T) {
	const media = "#EXTM3U\n#EXTINF:5,\nseg.ts\n"
	for _, tc := range []struct {
		name           string
		master, status int
		body           string
		fail           bool
	}{
		{"media 200", 200, 200, media, false},
		{"media 203", 200, 203, media, false},
		{"media 300", 200, 300, media, true},
		{"media 403", 200, 403, media, true},
		{"media 404 with an HTML page", 200, 404, "<html>\n<h1>Not found</h1>\n</html>\n", true},
		{"media 503", 200, 503, media, true},
		{"master 403", 403, 200, media, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/master":
					w.WriteHeader(tc.master)
					fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nmedia\n")
				case "/media":
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				default:
					fmt.Fprint(w, "seg")
				}
			}))
			defer srv.Close()
			out := filepath.Join(t.TempDir(), "o.mkv")
			e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
			err := e.Download(context.Background(), srv.URL+"/master", out, Headers{}, nil)
			_, statErr := os.Stat(out)
			if !tc.fail {
				if err != nil || statErr != nil {
					t.Fatalf("err = %v, output stat = %v; want a completed download", err, statErr)
				}
				return
			}
			want := fmt.Sprintf("playlist status %d", max(tc.master, tc.status))
			if err == nil || !strings.Contains(err.Error(), want) || !os.IsNotExist(statErr) {
				t.Fatalf("err = %v, output stat = %v; want %q and no file", err, statErr, want)
			}
		})
	}
}

type playlistServer struct {
	mu      sync.Mutex
	bodies  map[string]string
	fetched map[string]int
}

func (p *playlistServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fetched[r.RequestURI]++
	body, ok := p.bodies[r.RequestURI]
	if !ok {
		http.NotFound(w, r)
		return
	}
	fmt.Fprint(w, body)
}

func (p *playlistServer) serve(bodies map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bodies, p.fetched = bodies, map[string]int{}
}

func TestHLSResumeNeverJoinsTwoVariants(t *testing.T) {
	master := func(lines ...string) string { return "#EXTM3U\n" + strings.Join(lines, "\n") + "\n" }
	media := func(uris ...string) string {
		return "#EXTM3U\n#EXTINF:5,\n" + strings.Join(uris, "\n#EXTINF:5,\n") + "\n"
	}
	const lo, hi = "#EXT-X-STREAM-INF:BANDWIDTH=1", "#EXT-X-STREAM-INF:BANDWIDTH=9"
	const same = "#EXT-X-STREAM-INF:BANDWIDTH=5"
	for _, tc := range []struct {
		name          string
		first, second map[string]string
		secondURL     string
		want          string
		keeps         bool
		fetches       int
	}{
		{
			name:   "nothing changed",
			first:  map[string]string{"/m": master(hi, "v"), "/v": media("0.ts", "1.ts"), "/0.ts": "A0"},
			second: map[string]string{"/m": master(hi, "v"), "/v": media("0.ts", "1.ts"), "/0.ts": "A0", "/1.ts": "A1"},
			want:   "A0A1", keeps: true, fetches: 1,
		},
		{
			name:   "new token on the variant and its segments",
			first:  map[string]string{"/m": master(hi, "v?t=1"), "/v?t=1": media("0.ts?t=1", "1.ts?t=1"), "/0.ts?t=1": "A0"},
			second: map[string]string{"/m": master(hi, "v?t=2"), "/v?t=2": media("0.ts?t=2", "1.ts?t=2"), "/0.ts?t=2": "A0", "/1.ts?t=2": "A1"},
			want:   "A0A1", keeps: true, fetches: 2,
		},
		{
			name:   "new token on segments that share a path",
			first:  map[string]string{"/m": master(hi, "v"), "/v": media("ts?u=0&t=1", "ts?u=1&t=1"), "/ts?u=0&t=1": "A0"},
			second: map[string]string{"/m": master(hi, "v"), "/v": media("ts?u=0&t=2", "ts?u=1&t=2"), "/ts?u=0&t=2": "A0", "/ts?u=1&t=2": "A1"},
			want:   "A0A1", keeps: true, fetches: 2,
		},
		{
			name:   "segments moved to another host",
			first:  map[string]string{"/m": master(hi, "v"), "/v": media("0.ts", "1.ts"), "/0.ts": "A0"},
			second: map[string]string{"/m": master(hi, "v"), "/v": media("OTHER/0.ts", "OTHER/1.ts"), "/0.ts": "A0", "/1.ts": "A1"},
			want:   "A0A1", keeps: true, fetches: 2,
		},
		{
			name:   "media playlist without a master, new token",
			first:  map[string]string{"/m": media("0.ts?t=1", "1.ts?t=1"), "/0.ts?t=1": "A0"},
			second: map[string]string{"/m": media("0.ts?t=2", "1.ts?t=2"), "/0.ts?t=2": "A0", "/1.ts?t=2": "A1"},
			want:   "A0A1", keeps: true, fetches: 2,
		},
		{
			name:  "a higher variant that differs only in the query",
			first: map[string]string{"/m": master(lo, "v?u=lo"), "/v?u=lo": media("ts?u=lo0", "ts?u=lo1"), "/ts?u=lo0": "L0"},
			second: map[string]string{"/m": master(hi, "v?u=hi", lo, "v?u=lo"), "/v?u=hi": media("ts?u=hi0", "ts?u=hi1"),
				"/ts?u=hi0": "H0", "/ts?u=hi1": "H1"},
			want: "H0H1", fetches: 2,
		},
		{
			name: "two variants told apart by nothing but the query, now in another order",
			first: map[string]string{"/m": master(same, "v?u=hi", same, "v?u=lo"), "/v?u=lo": media("ts?u=lo0", "ts?u=lo1"),
				"/ts?u=lo0": "L0"},
			second: map[string]string{"/m": master(same, "v?u=lo", same, "v?u=hi"), "/v?u=hi": media("ts?u=hi0", "ts?u=hi1"),
				"/ts?u=hi0": "H0", "/ts?u=hi1": "H1"},
			want: "H0H1", fetches: 2,
		},
		{
			name:  "a higher variant on another host",
			first: map[string]string{"/m": master(lo, "v"), "/v": media("0.ts", "1.ts"), "/0.ts": "L0"},
			second: map[string]string{"/m": master(hi, "OTHER/v"), "/v": media("0.ts?hi", "1.ts?hi"),
				"/0.ts?hi": "H0", "/1.ts?hi": "H1"},
			want: "H0H1", fetches: 2,
		},
		{
			name:      "another stream with the same paths",
			first:     map[string]string{"/m": master(hi, "v"), "/v": media("ts?u=a0", "ts?u=a1"), "/ts?u=a0": "A0"},
			second:    map[string]string{"/m?id=2": master(hi, "v"), "/v": media("ts?u=b0", "ts?u=b1"), "/ts?u=b0": "B0", "/ts?u=b1": "B1"},
			secondURL: "/m?id=2",
			want:      "B0B1", fetches: 2,
		},
		{
			name:  "another variant at the same path with the same attributes",
			first: map[string]string{"/m": master(hi, "v?u=A"), "/v?u=A": media("0.ts?u=A", "1.ts?u=A"), "/0.ts?u=A": "A0"},
			second: map[string]string{"/m": master(hi, "v?u=B"), "/v?u=B": media("0.ts?u=B", "1.ts?u=B"),
				"/0.ts?u=B": "B0", "/1.ts?u=B": "B1"},
			want: "B0B1", fetches: 3,
		},
		{
			name:  "another variant whose first segment starts the same but is longer",
			first: map[string]string{"/m": master(hi, "v?u=A"), "/v?u=A": media("0.ts?u=A", "1.ts?u=A"), "/0.ts?u=A": "A0"},
			second: map[string]string{"/m": master(hi, "v?u=B"), "/v?u=B": media("0.ts?u=B", "1.ts?u=B"),
				"/0.ts?u=B": "A0B", "/1.ts?u=B": "B1"},
			want: "A0BB1", fetches: 3,
		},
		{
			name:   "other segment paths",
			first:  map[string]string{"/m": master(hi, "v"), "/v": media("0.ts", "1.ts"), "/0.ts": "A0"},
			second: map[string]string{"/m": master(hi, "v"), "/v": media("x0.ts", "x1.ts"), "/x0.ts": "X0", "/x1.ts": "X1"},
			want:   "X0X1", fetches: 2,
		},
		{
			name:   "fewer segments",
			first:  map[string]string{"/m": master(hi, "v"), "/v": media("ts?0", "ts?1", "ts?2"), "/ts?0": "A0"},
			second: map[string]string{"/m": master(hi, "v"), "/v": media("ts?x", "ts?y"), "/ts?x": "X", "/ts?y": "Y"},
			want:   "XY", fetches: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &playlistServer{}
			srv, other := httptest.NewServer(h), httptest.NewServer(h)
			defer srv.Close()
			defer other.Close()
			s, id := storeWithDownload(t)
			out := filepath.Join(t.TempDir(), "o.mkv")
			e := &HLSEngine{Client: http.DefaultClient, Store: s, RetryDelay: time.Millisecond, MaxRetries: 1, SegmentWorkers: 1}

			h.serve(tc.first)
			if err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil); err == nil {
				t.Fatal("the first run completed, want it to stop after segment 0")
			}
			if _, done, err := s.CountSegments(id); err != nil || done != 1 {
				t.Fatalf("segments done after the first run = %d (%v), want 1", done, err)
			}

			for k, v := range tc.second {
				tc.second[k] = strings.ReplaceAll(v, "OTHER", other.URL)
			}
			h.serve(tc.second)
			if tc.secondURL == "" {
				tc.secondURL = "/m"
			}
			var first, last int64
			err := e.ResumeWithID(context.Background(), id, srv.URL+tc.secondURL, out, Headers{}, func(done, _ int64) {
				if first == 0 {
					first = done
				}
				last = done
			})
			got, _ := os.ReadFile(out)
			if err != nil || string(got) != tc.want || last != 2 {
				t.Fatalf("err = %v, output = %q, progress %d; want %q and 2", err, got, last, tc.want)
			}
			if total, done, err := s.CountSegments(id); err != nil || total != 2 || done != 2 {
				t.Fatalf("recorded segments = %d of %d done (%v), want 2 of 2", done, total, err)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			segmentFetches := 0
			for uri, n := range h.fetched {
				if !strings.HasPrefix(uri, "/m") && !strings.HasPrefix(uri, "/v") {
					segmentFetches += n
				}
			}
			if kept := first == 2; kept != tc.keeps || segmentFetches != tc.fetches {
				t.Fatalf("kept segment 0: %v with %d segment requests, want %v with %d", kept, segmentFetches, tc.keeps, tc.fetches)
			}
		})
	}
}

func TestHLSResumeChecksASavedSegmentWhenURLsChanged(t *testing.T) {
	playlist := func(token string) string {
		return fmt.Sprintf("#EXTM3U\n#EXTINF:5,\n0.ts?%[1]s\n#EXTINF:5,\n1.ts?%[1]s\n#EXTINF:5,\n2.ts?%[1]s\n", token)
	}
	first := map[string]string{"/m": playlist("a"), "/0.ts?a": "intro,", "/1.ts?a": "A1,"}
	for _, tc := range []struct {
		name     string
		second   map[string]string
		lose     bool
		want     string
		wantDone int
	}{
		{"only the shared intro is equal", map[string]string{"/m": playlist("b"), "/0.ts?b": "intro,", "/1.ts?b": "B1,", "/2.ts?b": "B2"}, false, "intro,B1,B2", 3},
		{"the saved file is gone", map[string]string{"/m": playlist("b"), "/0.ts?b": "intro,", "/1.ts?b": "A1,", "/2.ts?b": "A2"}, true, "intro,A1,A2", 3},
		{"the check cannot be fetched", map[string]string{"/m": playlist("b"), "/0.ts?b": "intro,", "/2.ts?b": "A2"}, false, "", 2},
		{"a later segment fails after the check", map[string]string{"/m": playlist("b"), "/0.ts?b": "intro,", "/1.ts?b": "A1,"}, false, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &playlistServer{}
			srv := httptest.NewServer(h)
			defer srv.Close()
			s, id := storeWithDownload(t)
			out := filepath.Join(t.TempDir(), "o.mkv")
			e := &HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond, MaxRetries: 1, SegmentWorkers: 1}
			h.serve(first)
			if err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil); err == nil {
				t.Fatal("the first run completed, want it to stop after segment 1")
			}
			if tc.lose {
				if err := os.Remove(filepath.Join(out+".parts", "seg_00001.ts")); err != nil {
					t.Fatal(err)
				}
			}
			h.serve(tc.second)
			err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil)
			got, readErr := os.ReadFile(out)
			if tc.want == "" {
				if err == nil || !os.IsNotExist(readErr) {
					t.Fatalf("err = %v, output = %q (%v); want a failure and no file", err, got, readErr)
				}
				if _, err := os.Stat(filepath.Join(out+".parts", "check.ts")); !os.IsNotExist(err) {
					t.Fatalf("check.ts left in the parts directory (%v)", err)
				}
			} else if err != nil || string(got) != tc.want {
				t.Fatalf("err = %v, output = %q; want %q", err, got, tc.want)
			}
			if _, done, err := s.CountSegments(id); err != nil || done != tc.wantDone {
				t.Fatalf("segments done = %d (%v), want %d", done, err, tc.wantDone)
			}
		})
	}
}

func TestHLSResumeChecksASegmentSavedByAnEarlierResumeUnderOtherURLs(t *testing.T) {
	playlist := func(token string) string {
		return fmt.Sprintf("#EXTM3U\n#EXTINF:5,\n0.ts?%[1]s\n#EXTINF:5,\n1.ts?%[1]s\n#EXTINF:5,\n2.ts?%[1]s\n", token)
	}
	h := &playlistServer{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	s, id := storeWithDownload(t)
	out := filepath.Join(t.TempDir(), "o.mkv")
	e := &HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond, MaxRetries: 1, SegmentWorkers: 1}
	for i, bodies := range []map[string]string{
		{"/m": playlist("a"), "/0.ts?a": "intro,"},
		{"/m": playlist("b"), "/0.ts?b": "intro,", "/1.ts?b": "B1,"},
	} {
		h.serve(bodies)
		if err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil); err == nil {
			t.Fatal("the run completed, want it to stop at a missing segment")
		}
		if _, done, err := s.CountSegments(id); err != nil || done != i+1 {
			t.Fatalf("segments done = %d (%v), want %d", done, err, i+1)
		}
	}
	h.serve(map[string]string{"/m": playlist("a"), "/0.ts?a": "intro,", "/1.ts?a": "A1,", "/2.ts?a": "A2"})
	err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil)
	if got, _ := os.ReadFile(out); err != nil || string(got) != "intro,A1,A2" {
		t.Fatalf("err = %v, output = %q; want intro,A1,A2", err, got)
	}
}

func TestSameContentComparesWholeFiles(t *testing.T) {
	chunk := strings.Repeat("x", 64<<10)
	for _, tc := range []struct {
		name, a, b string
		want       bool
	}{
		{"both empty", "", "", true},
		{"one empty", "", "x", false},
		{"exactly one chunk", chunk, chunk, true},
		{"longer than one chunk", chunk + "a", chunk + "a", true},
		{"differs after the first chunk", chunk + "a", chunk + "b", false},
		{"first one is longer", chunk + "a", chunk, false},
		{"second one is longer", chunk, chunk + "a", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			for name, body := range map[string]string{a: tc.a, b: tc.b} {
				if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := sameContent(a, b); err != nil || got != tc.want {
				t.Fatalf("sameContent = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestHLSResumeStopsWhenPendingSegmentURLsCannotBeRecorded(t *testing.T) {
	playlist := func(token string) string {
		return fmt.Sprintf("#EXTM3U\n#EXTINF:5,\n0.ts?%[1]s\n#EXTINF:5,\n1.ts?%[1]s\n", token)
	}
	dbPath := filepath.Join(t.TempDir(), "downloads.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.InsertDownload(&store.Download{Title: "T", MediaTitle: "T", MediaType: "movie", StreamType: "hls", Status: "downloading"})
	if err != nil {
		t.Fatal(err)
	}
	h := &playlistServer{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "o.mkv")
	e := &HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond, MaxRetries: 1, SegmentWorkers: 1}

	h.serve(map[string]string{"/m": playlist("a"), "/0.ts?a": "A0"})
	if err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil); err == nil {
		t.Fatal("the first run completed, want it to stop after segment 0")
	}
	if _, done, err := s.CountSegments(id); err != nil || done != 1 {
		t.Fatalf("segments done after the first run = %d (%v), want 1", done, err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TRIGGER refuse_url BEFORE UPDATE OF url ON segments BEGIN SELECT RAISE(ABORT, 'url write refused'); END`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}

	h.serve(map[string]string{"/m": playlist("b"), "/0.ts?b": "A0", "/1.ts?b": "A1"})
	err = e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil)
	if got, readErr := os.ReadFile(out); err == nil || !strings.Contains(err.Error(), "url write refused") || !os.IsNotExist(readErr) {
		t.Fatalf("err = %v, output = %q (%v); want the refused write and no file", err, got, readErr)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.fetched["/1.ts?b"]; n != 0 {
		t.Fatalf("segment 1 was requested %d times after the failed write, want 0", n)
	}
}

func storeWithDownload(t *testing.T) (*store.Store, int) {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id, err := s.InsertDownload(&store.Download{Title: "T", MediaTitle: "T", MediaType: "movie", StreamType: "hls", Status: "downloading"})
	if err != nil {
		t.Fatal(err)
	}
	return s, id
}

func TestHLSResumeOfADownloadFromBeforeVariantsWereRecorded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded []string
		want     string
	}{
		{"same URLs", []string{"/ts?u=hi0", "/ts?u=hi1"}, "saved,hi1"},
		{"the other variant", []string{"/ts?u=lo0", "/ts?u=lo1"}, "hi0,hi1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &playlistServer{}
			h.serve(map[string]string{
				"/m":        "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=9\nv?u=hi\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv?u=lo\n",
				"/v?u=hi":   "#EXTM3U\n#EXTINF:5,\nts?u=hi0\n#EXTINF:5,\nts?u=hi1\n",
				"/ts?u=hi0": "hi0,", "/ts?u=hi1": "hi1",
			})
			srv := httptest.NewServer(h)
			defer srv.Close()
			s, id := storeWithDownload(t)
			var segs []store.Segment
			for i, p := range tc.recorded {
				segs = append(segs, store.Segment{Idx: i, URL: srv.URL + p})
			}
			if err := s.InsertSegments(id, segs); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkSegmentDone(id, 0); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "o.mkv")
			if err := os.MkdirAll(out+".parts", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out+".parts", "seg_00000.ts"), []byte("saved,"), 0o644); err != nil {
				t.Fatal(err)
			}
			e := &HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond, MaxRetries: 1}
			err := e.ResumeWithID(context.Background(), id, srv.URL+"/m", out, Headers{}, nil)
			if got, _ := os.ReadFile(out); err != nil || string(got) != tc.want {
				t.Fatalf("err = %v, output = %q; want %q", err, got, tc.want)
			}
		})
	}
}
