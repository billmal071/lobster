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
	if _, err := os.Stat(StagingDir(out)); !os.IsNotExist(err) {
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
	partsDir := StagingDir(out)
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

	if _, err := os.Stat(partsDir); !os.IsNotExist(err) {
		t.Errorf("staging directory left behind after resume: stat err = %v", err)
	}
}

func TestHLSDownloadKeepsForeignFilesInStagingDirectory(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "Heat (1995).mkv")
	partsDir := StagingDir(out)
	foreign := filepath.Join(partsDir, "Season 01", "S01E01 - Pilot.mkv")
	if err := os.MkdirAll(filepath.Dir(foreign), 0o755); err != nil {
		t.Fatalf("creating foreign directory: %v", err)
	}
	if err := os.WriteFile(foreign, []byte("pilot"), 0o644); err != nil {
		t.Fatalf("writing foreign file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "concat.txt"), []byte("file 'seg_00000.ts'\n"), 0o644); err != nil {
		t.Fatalf("writing leftover concat.txt: %v", err)
	}
	segmentNamedDir := filepath.Join(partsDir, "seg_00009.ts")
	if err := os.Mkdir(segmentNamedDir, 0o755); err != nil {
		t.Fatalf("creating foreign directory named like a segment: %v", err)
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Fatalf("output not written: info = %v, err = %v", info, err)
	}
	if got, err := os.ReadFile(foreign); err != nil || string(got) != "pilot" {
		t.Errorf("foreign file not preserved: content = %q, err = %v", got, err)
	}
	if info, err := os.Stat(segmentNamedDir); err != nil || !info.IsDir() {
		t.Errorf("foreign directory named like a segment not preserved: err = %v", err)
	}
	for _, own := range []string{"seg_00000.ts", "seg_00001.ts", "seg_00002.ts", "concat.txt"} {
		if _, err := os.Stat(filepath.Join(partsDir, own)); !os.IsNotExist(err) {
			t.Errorf("engine file %s left in staging directory: stat err = %v", own, err)
		}
	}
}

func TestHLSDownloadKeepsForeignDirectoryNamedConcatTxt(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	foreignDir := filepath.Join(StagingDir(out), "concat.txt")
	if err := os.MkdirAll(foreignDir, 0o755); err != nil {
		t.Fatalf("creating foreign directory: %v", err)
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	if info, err := os.Stat(foreignDir); err != nil || !info.IsDir() {
		t.Errorf("foreign directory named concat.txt not preserved: err = %v", err)
	}
}

func TestHLSDownloadRemovesSegmentsLeftByALongerPlaylist(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	partsDir := StagingDir(out)
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	for _, stale := range []string{"seg_00004.ts", "seg_123456.ts"} {
		if err := os.WriteFile(filepath.Join(partsDir, stale), []byte("stale"), 0o644); err != nil {
			t.Fatalf("writing %s: %v", stale, err)
		}
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	if _, err := os.Stat(partsDir); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(partsDir)
		t.Errorf("staging directory left behind with %d entries: stat err = %v", len(entries), err)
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
	partsDir := StagingDir(out)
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

func TestHLSDownloadLeavesALegacyStagingDirectoryUntouched(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "Heat (1995).mkv")
	legacy := out + ".parts"
	kept := map[string]string{
		filepath.Join(legacy, "seg_00000.ts"):                    "legacy segment",
		filepath.Join(legacy, "concat.txt"):                      "legacy list",
		filepath.Join(legacy, "Season 01", "S01E01 - Pilot.mkv"): "pilot",
	}
	for path, content := range kept {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	for path, content := range kept {
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("%s: content = %q, err = %v, want %q", path, got, err, content)
		}
	}
	if _, err := os.Stat(StagingDir(out)); !os.IsNotExist(err) {
		t.Errorf("staging directory left behind: stat err = %v", err)
	}
}

func TestHLSResumeFetchesAgainSegmentsRecordedDoneButMissingFromStaging(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")

	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()
	id, err := s.InsertDownload(&store.Download{
		Title: "Test", MediaTitle: "Test", MediaType: "movie", OutputPath: out,
		StreamURL: srv.URL + "/playlist.m3u8", StreamType: "hls", Status: "downloading",
	})
	if err != nil {
		t.Fatalf("inserting download: %v", err)
	}
	segs := make([]store.Segment, 5)
	for i := range segs {
		segs[i] = store.Segment{Idx: i, URL: fmt.Sprintf("%s/seg_%05d.ts", srv.URL, i)}
	}
	if err := s.InsertSegments(id, segs); err != nil {
		t.Fatalf("inserting segments: %v", err)
	}
	for _, idx := range []int{0, 1} {
		if err := s.MarkSegmentDone(id, idx); err != nil {
			t.Fatalf("marking segment %d done: %v", idx, err)
		}
	}
	legacy := out + ".parts"
	if err := os.Mkdir(legacy, 0o755); err != nil {
		t.Fatalf("creating legacy staging directory: %v", err)
	}
	for _, name := range []string{"seg_00000.ts", "seg_00001.ts"} {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte("legacy"), 0o644); err != nil {
			t.Fatalf("writing legacy %s: %v", name, err)
		}
	}

	var fetched int32
	client := &http.Client{Transport: &countingRoundTripper{inner: srv.Client().Transport, fetched: &fetched}}
	var lastDone int64
	e := &HLSEngine{Client: client, Store: s, RetryDelay: 1 * time.Millisecond}
	err = e.ResumeWithID(context.Background(), id, srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		atomic.StoreInt64(&lastDone, done)
	})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}

	if got := atomic.LoadInt32(&fetched); got != 6 {
		t.Errorf("requests made: got %d, want 6 (1 playlist + 5 segments)", got)
	}
	if got := atomic.LoadInt64(&lastDone); got != 5 {
		t.Errorf("last progress report: got %d segments done, want 5", got)
	}
	wantSize := int64(5 * len("FAKE_TS_SEGMENT_DATA_1234567890"))
	if info, err := os.Stat(out); err != nil || info.Size() != wantSize {
		t.Errorf("output: info = %v, err = %v, want %d bytes", info, err, wantSize)
	}
	for _, name := range []string{"seg_00000.ts", "seg_00001.ts"} {
		if got, err := os.ReadFile(filepath.Join(legacy, name)); err != nil || string(got) != "legacy" {
			t.Errorf("legacy %s: content = %q, err = %v", name, got, err)
		}
	}
}

func TestStagedEntriesAreKeptWhenTheDirectoryIsNotTheOneChecked(t *testing.T) {
	checkedDir, swappedIn := t.TempDir(), t.TempDir()
	checked, err := os.Lstat(checkedDir)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	segment := filepath.Join(swappedIn, "seg_00000.ts")
	if err := os.WriteFile(segment, []byte("other"), 0o644); err != nil {
		t.Fatalf("writing segment: %v", err)
	}

	var logged []string
	e := &HLSEngine{Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }}
	if e.removeStagedEntries(swappedIn, checked) {
		t.Error("reported the directory as cleaned")
	}

	if got, err := os.ReadFile(segment); err != nil || string(got) != "other" {
		t.Errorf("segment in the other directory: content = %q, err = %v", got, err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "replaced during cleanup") {
		t.Errorf("logged %q, want one line saying the directory was replaced", logged)
	}
}

func TestHLSSegmentCutShortLeavesNoFileInStaging(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:10.0,\nseg_00000.ts\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/seg_00000.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("only part of the body"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download of a segment cut short succeeded")
	}

	entries, err := os.ReadDir(StagingDir(out))
	if err != nil {
		t.Fatalf("reading staging directory: %v", err)
	}
	for _, entry := range entries {
		t.Errorf("staging directory holds %s after the failed segment", entry.Name())
	}
}

func TestHLSDownloadRemovesTemporarySegmentFilesLeftByAnEarlierRun(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	partsDir := StagingDir(out)
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "seg_00001.ts.123456.tmp"), []byte("partial"), 0o644); err != nil {
		t.Fatalf("writing leftover temporary file: %v", err)
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	if _, err := os.Stat(partsDir); !os.IsNotExist(err) {
		t.Errorf("staging directory left behind: stat err = %v", err)
	}
}

func TestHLSDownloadRemovesAConcatListLeftByAnEarlierRun(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	partsDir := StagingDir(out)
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "concat-123456.txt"), []byte("file 'seg_00000.ts'\n"), 0o644); err != nil {
		t.Fatalf("writing leftover concat list: %v", err)
	}

	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	if _, err := os.Stat(partsDir); !os.IsNotExist(err) {
		t.Errorf("staging directory left behind: stat err = %v", err)
	}
}
