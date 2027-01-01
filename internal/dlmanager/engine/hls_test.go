package engine

import (
	"context"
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
		plain    = "#EXT-X-STREAM-INF:BANDWIDTH=1\nvideo.m3u8\n"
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
