package engine

import (
	"context"
	"errors"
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

	"lobster/internal/safefile"
)

func plantSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func plantVictim(t *testing.T, dir string) string {
	t.Helper()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	return victim
}

func assertVictimIntact(t *testing.T, victim string) {
	t.Helper()
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("victim = %q, the download wrote through a link", got)
	}
}

func rangeServer(data []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rh := r.Header.Get("Range"); rh != "" {
			var start int64
			fmt.Sscanf(rh, "bytes=%d-", &start)
			if start > int64(len(data)) {
				start = int64(len(data))
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", int64(len(data))-start))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[start:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Write(data)
	}))
}

func assertOutput(t *testing.T, out, want string) {
	t.Helper()
	fi, err := os.Lstat(out)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file: %v", filepath.Base(out), fi.Mode())
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestHTTPDownloadDiscardsASymlinkedPartAndLeavesItsTarget(t *testing.T) {
	srv := rangeServer([]byte("0123456789"))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out+".part")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("download over a symlinked .part = %v, want a fresh start", err)
	}
	assertVictimIntact(t, victim)
	assertOutput(t, out, "0123456789")
}

func TestHTTPResumeDiscardsASymlinkedPartAndLeavesItsTarget(t *testing.T) {
	srv := rangeServer([]byte("0123456789abcdef"))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out+".part")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("resume over a symlinked .part = %v, want a fresh start", err)
	}
	assertVictimIntact(t, victim)
	assertOutput(t, out, "0123456789abcdef")
}

func TestHTTPDownloadStartsOverAPartLeftByAnEarlierDownload(t *testing.T) {
	var ranges atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			ranges.Add(1)
		}
		w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", []byte("stale and longer than the file"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if n := ranges.Load(); n != 0 {
		t.Fatalf("%d requests asked for a range, want a download from the start", n)
	}
	assertOutput(t, out, "0123456789")
}

func cutOffServer(t *testing.T, data []byte, cut int, failures int32) (*httptest.Server, func() []string) {
	t.Helper()
	var calls atomic.Int32
	var mu sync.Mutex
	var ranges []string
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ranges...)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rh := r.Header.Get("Range")
		mu.Lock()
		ranges = append(ranges, rh)
		mu.Unlock()
		var start int
		if rh != "" {
			fmt.Sscanf(rh, "bytes=%d-", &start)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)-start))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		}
		if calls.Add(1) <= failures {
			w.Write(data[start : start+cut])
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		w.Write(data[start:])
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func TestHTTPRetryAsksForTheBytesAlreadyInThePart(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv, ranges := cutOffServer(t, data, 4, 1)
	out := filepath.Join(t.TempDir(), "out.mkv")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ranges(), ","); got != ",bytes=4-" {
		t.Fatalf("Range headers = %q, want none then bytes=4-", got)
	}
	assertOutput(t, out, string(data))
}

func TestHTTPFailedDownloadKeepsThePartAndThePreviousOutput(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv, ranges := cutOffServer(t, data, 4, 2)
	dir := t.TempDir()
	out := filepath.Join(dir, "out.mkv")
	if err := os.WriteFile(out, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded though every response was cut off")
	}
	assertOutput(t, out, "previous")
	assertOutput(t, out+".part", "01234567")

	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if all := ranges(); all[len(all)-1] != "bytes=8-" {
		got := all[len(all)-1]
		t.Fatalf("Range on the next run = %q, want bytes=8-", got)
	}
	assertOutput(t, out, string(data))
	if _, err := os.Lstat(out + ".part"); !os.IsNotExist(err) {
		t.Fatalf(".part left behind after success: %v", err)
	}
}

func TestHLSRefusesSymlinkedPartsDir(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victimDir := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victimDir, StagingDir(out))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked staging directory")
	}
	entries, err := os.ReadDir(victimDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the download wrote %d entries into the link's target", len(entries))
	}
}

func TestHLSRefusesSymlinkedSegment(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(StagingDir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(StagingDir(out), "seg_00000.ts"))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked segment")
	}
	assertVictimIntact(t, victim)
}

func TestHLSRefusesSymlinkAtOutput(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out)

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked output")
	}
	assertVictimIntact(t, victim)
}

func TestHTTPRefusesSymlinkAtOutputBeforeAnyRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out)

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 3}
	err := e.Download(context.Background(), srv.URL, out, Headers{}, nil)
	if !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("server saw %d requests, want none", n)
	}
	assertVictimIntact(t, victim)
	if fi, err := os.Lstat(out); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link at the output was removed or replaced: %v", err)
	}
}

func TestHTTPDownloadUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	srv := rangeServer([]byte("0123456789"))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	restore := setUmask(0o277)
	defer restore()

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "0123456789" {
		t.Fatalf("output = %q", got)
	}
}

func TestHLSDirectConcatRefusesSymlinkedSegment(t *testing.T) {
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	partsDir := filepath.Join(dir, "out.mkv.parts")
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(partsDir, "seg_00000.ts"))
	out := filepath.Join(dir, "out.mkv")

	e := &HLSEngine{}
	err := e.concatDirect(context.Background(), partsDir, out, 1)
	if !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if got, _ := os.ReadFile(out); strings.Contains(string(got), "keep me") {
		t.Fatalf("output holds the link target's content: %q", got)
	}
}

func TestHLSSegmentRefusalIsNotRetried(t *testing.T) {
	var seg0 atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXTINF:10.0,\nseg_00000.ts\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/seg_00000.ts", func(w http.ResponseWriter, r *http.Request) {
		seg0.Add(1)
		w.Write([]byte("ts"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(StagingDir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(StagingDir(out), "seg_00000.ts"))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 3}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil)
	if !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("err = %v, want ErrNotRegular", err)
	}
	if n := seg0.Load(); n != 1 {
		t.Fatalf("segment fetched %d times, want 1: a refusal was retried", n)
	}
	assertVictimIntact(t, victim)
}

func TestHTTPDownloadKeepsAPartUntilTheServerAcceptsTheRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", []byte("bytes of an earlier run"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("Download succeeded against a server that only answers 503")
	}
	got, err := os.ReadFile(out + ".part")
	if err != nil || string(got) != "bytes of an earlier run" {
		t.Fatalf(".part = %q, %v, want it untouched until a response is accepted", got, err)
	}
}

func TestHTTPDownloadRetriesFromTheBytesOfItsOwnAcceptedResponse(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv, ranges := cutOffServer(t, data, 4, 1)
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", []byte("stale and longer than the file"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 3}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := ranges(); len(got) != 2 || got[0] != "" || got[1] != "bytes=4-" {
		t.Fatalf("ranges = %q, want a fresh request then one from byte 4", got)
	}
	assertOutput(t, out, string(data))
}

func TestHTTPDownloadRefusesPartialContentItDidNotAskFor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("tail"))
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", []byte("bytes of an earlier run"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("Download appended a partial response to bytes of an earlier run")
	}
	got, err := os.ReadFile(out + ".part")
	if err != nil || string(got) != "bytes of an earlier run" {
		t.Fatalf(".part = %q, %v, want it untouched", got, err)
	}
}

func partialContentServer(t *testing.T, contentRange, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentRange != "" {
			w.Header().Set("Content-Range", contentRange)
		}
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPResumeRefusesPartialContentWhenItSentNoRange(t *testing.T) {
	srv := partialContentServer(t, "", "tail")
	out := filepath.Join(t.TempDir(), "out.mkv")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("Resume published a partial response to a request for the whole file")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("output exists after the refusal: %v", err)
	}
	if got, err := os.ReadFile(out + ".part"); err != nil || len(got) != 0 {
		t.Fatalf(".part = %q, %v, want it empty", got, err)
	}
}

func TestHTTPResumeRefusesPartialContentFromAnotherOffset(t *testing.T) {
	for _, contentRange := range []string{"bytes 0-3/14", "bytes 4-7/14", "bytes */14", "items 10-13/14", "10-13/14"} {
		srv := partialContentServer(t, contentRange, "tail")
		out := filepath.Join(t.TempDir(), "out.mkv")
		if err := os.WriteFile(out+".part", []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
		e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
		if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
			t.Fatalf("Resume appended a response for %q to 10 bytes", contentRange)
		}
		if got, err := os.ReadFile(out + ".part"); err != nil || string(got) != "0123456789" {
			t.Fatalf("Content-Range %q: .part = %q, %v, want it untouched", contentRange, got, err)
		}
	}
}

func TestHTTPResumeAppendsPartialContentFromItsOffset(t *testing.T) {
	for _, contentRange := range []string{"bytes 10-13/14", "bytes 10-13/*", "Bytes 10-13/14", ""} {
		srv := partialContentServer(t, contentRange, "tail")
		out := filepath.Join(t.TempDir(), "out.mkv")
		if err := os.WriteFile(out+".part", []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
		e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
		if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
			t.Fatalf("Content-Range %q: %v", contentRange, err)
		}
		assertOutput(t, out, "0123456789tail")
	}
}

func TestHTTPRetryWritesAtTheOffsetItAsksForWhenThePartGrewMeanwhile(t *testing.T) {
	data := []byte("0123456789abcdefghijklmnopqrstuvwxyzABCD")
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", data[:10], 0o644); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var appendErr, secondRange atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			f, err := os.OpenFile(out+".part", os.O_WRONLY|os.O_APPEND, 0)
			if err == nil {
				_, err = f.Write(data[10:30])
				f.Close()
			}
			if err != nil {
				appendErr.Store(err)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		secondRange.Store(r.Header.Get("Range"))
		var start int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[start:])
	}))
	defer srv.Close()

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil)
	if stored := appendErr.Load(); stored != nil {
		t.Fatal(stored)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := secondRange.Load(); got != "bytes=30-" {
		t.Fatalf("retry asked for %q, want the bytes after the end of the part", got)
	}
	assertOutput(t, out, string(data))
}

func TestHTTPResumeRefusesAMalformedContentRange(t *testing.T) {
	for _, contentRange := range []string{
		"bytes 10-x/14", "bytes 10-13", "bytes 10-/14", "bytes 10-13/x", "bytes 10-13/",
		"bytes 10-5/14", "bytes 10-13/12", "bytes 10-13/13", "bytes -13/14", "bytes x-13/14",
	} {
		srv := partialContentServer(t, contentRange, "tail")
		out := filepath.Join(t.TempDir(), "out.mkv")
		if err := os.WriteFile(out+".part", []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
		e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
		if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
			t.Fatalf("Resume accepted Content-Range %q", contentRange)
		}
		if got, err := os.ReadFile(out + ".part"); err != nil || string(got) != "0123456789" {
			t.Fatalf("Content-Range %q: .part = %q, %v, want it untouched", contentRange, got, err)
		}
	}
}

func TestHTTPResumeDoesNotPublishFewerBytesThanTheDeclaredTotal(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	var ranges []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		var start int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
		end := start + 4
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[start : end+1])
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", data[:5], 0o644); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 2}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("Resume published a file shorter than the total the server declared")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("output exists: %v", err)
	}
	if got, err := os.ReadFile(out + ".part"); err != nil || string(got) != string(data[:15]) {
		t.Fatalf(".part = %q, %v, want the 15 bytes received so far", got, err)
	}
	mu.Lock()
	seen := append([]string(nil), ranges...)
	mu.Unlock()
	if len(seen) != 2 || seen[0] != "bytes=5-" || seen[1] != "bytes=10-" {
		t.Fatalf("ranges = %q, want the retry to continue from the new size", seen)
	}

	e.MaxRetries = 1
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("the request that reaches the total: %v", err)
	}
	assertOutput(t, out, string(data))
}

func TestHTTPDownloadIsDoneWhenOnlyTheFinalModeCouldNotBeSet(t *testing.T) {
	srv := partialContentServer(t, "bytes 10-13/14", "tail")
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := commitPart
	commitPart = func(s *safefile.Stage) error {
		if err := prev(s); err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", out, safefile.ErrModeNotFinal)
	}
	t.Cleanup(func() { commitPart = prev })

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("Resume = %v, want a published file reported as done", err)
	}
	assertOutput(t, out, "0123456789tail")
}

func TestHTTPDownloadCancelledAtItsLastProgressReportKeepsThePreviousOutput(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv := rangeServer(data)
	defer srv.Close()
	dir := t.TempDir()
	out := filepath.Join(dir, "out.mkv")
	if err := os.WriteFile(out, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	progress := func(done, _ int64) {
		if done == int64(len(data)) {
			cancel()
		}
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(ctx, srv.URL, out, Headers{}, progress); !errors.Is(err, context.Canceled) {
		t.Fatalf("Download = %v, want the cancellation", err)
	}
	assertOutput(t, out, "previous")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, want only the previous output", len(entries))
	}
}
