package dlmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
	"lobster/internal/safefile"
)

const renditionSegments = 4

type renditionServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func (s *renditionServer) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func newRenditionServer(t *testing.T) *renditionServer {
	t.Helper()
	s := &renditionServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.URL.Path)
		s.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch {
		case name == "low/2":
			http.Error(w, "gone", http.StatusNotFound)
		case strings.HasSuffix(name, "/video"):
			body := bytes.Repeat([]byte(name[:1]), 64)
			http.ServeContent(w, r, "video", time.Time{}, bytes.NewReader(body))
		case strings.HasSuffix(name, "/playlist"):
			fmt.Fprintln(w, "#EXTM3U")
			for i := range renditionSegments {
				fmt.Fprintf(w, "#EXTINF:1,\n%d\n", i)
			}
		default:
			fmt.Fprintf(w, "[%s]", name)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func newRetryManager(t *testing.T, srv *renditionServer) *Manager {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return managerOn(s, srv)
}

func managerOn(s *store.Store, srv *renditionServer) *Manager {
	mgr := New(s,
		&engine.HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond},
		&engine.HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond, SegmentWorkers: 1}, 1, 0)
	mgr.SetPollRate(5 * time.Millisecond)
	return mgr
}

func start(t *testing.T, mgr *Manager) {
	t.Helper()
	mgr.Start(context.Background())
	t.Cleanup(mgr.Stop)
}

func waitStatus(t *testing.T, s *store.Store, id int, want string) {
	t.Helper()
	var last *store.Download
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		d, err := s.GetDownload(id)
		if err != nil {
			t.Fatal(err)
		}
		if last = d; d.Status == want {
			return
		}
	}
	t.Fatalf("status %q (error %q), want %q", last.Status, last.Error, want)
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s holds %q, want %q", filepath.Base(path), got, want)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s is still there (err %v)", path, err)
	}
}

func insertWithParts(t *testing.T, s *store.Store, srv *renditionServer, out, status, streamType string) int {
	t.Helper()
	d := &store.Download{
		Title: "Film", MediaTitle: "Film", MediaType: "movie", OutputPath: out, Status: status,
		StreamURL: srv.URL + "/low/playlist", StreamType: streamType,
	}
	if streamType == "http" {
		d.StreamURL, d.DoneBytes = srv.URL+"/low/video", 16
	}
	id, err := s.InsertDownload(d)
	if err != nil {
		t.Fatal(err)
	}
	if streamType == "http" {
		if err := os.WriteFile(out+".part", bytes.Repeat([]byte("l"), 16), 0o644); err != nil {
			t.Fatal(err)
		}
		return id
	}
	segs := make([]store.Segment, renditionSegments)
	for i := range segs {
		segs[i] = store.Segment{Idx: i, URL: fmt.Sprintf("%s/low/%d", srv.URL, i)}
	}
	if err := s.InsertSegments(id, segs); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out+".parts", 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if err := s.MarkSegmentDone(id, i); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out+".parts", fmt.Sprintf("seg_%05d.ts", i)), fmt.Appendf(nil, "[low/%d]", i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdateProgress(id, 0, 2); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRetryOfAnHLSDownloadHoldsOnlyTheRenditionItResolvedTo(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	rendition := "low"
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		defer func() { rendition = "high" }()
		return &StreamResult{URL: srv.URL + "/" + rendition + "/playlist", StreamType: "hls"}, nil
	})
	out := filepath.Join(t.TempDir(), "film.mkv")
	start(t, mgr)
	id, err := mgr.Queue(&store.Download{Title: "Film", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr.Store(), id, "failed")

	if err := mgr.Retry(id); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr.Store(), id, "completed")
	assertFile(t, out, "[high/0][high/1][high/2][high/3]")
}

func TestRetryOfAnHTTPDownloadHoldsOnlyTheSourceItResolvedTo(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		return &StreamResult{URL: srv.URL + "/high/video", StreamType: "http"}, nil
	})
	out := filepath.Join(t.TempDir(), "film.mkv")
	id := insertWithParts(t, mgr.Store(), srv, out, "failed", "http")
	start(t, mgr)

	if err := mgr.Retry(id); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr.Store(), id, "completed")
	assertFile(t, out, strings.Repeat("h", 64))
}

func TestResumeKeepsTheSavedSegments(t *testing.T) {
	for name, status := range map[string]string{"after a pause": "paused", "after a restart that found it downloading": "downloading"} {
		t.Run(name, func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			out := filepath.Join(t.TempDir(), "film.mkv")
			id := insertWithParts(t, mgr.Store(), srv, out, status, "hls")
			if err := mgr.Store().UpdateStreamInfo(id, srv.URL+"/high/playlist", "hls", "", "", ""); err != nil {
				t.Fatal(err)
			}
			mgr.stallTimeout = -time.Hour
			start(t, mgr)
			waitStatus(t, mgr.Store(), id, "paused")

			if err := mgr.Resume(id); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr.Store(), id, "completed")
			if got := fmt.Sprint(srv.requested()); got != "[/high/playlist /high/2 /high/3]" {
				t.Errorf("requested %s, want only the playlist and the segments not saved", got)
			}
		})
	}
}

func TestRetryClearsEveryFieldOfTheOldStream(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	out := filepath.Join(t.TempDir(), "film.mkv")
	id := insertWithParts(t, mgr.Store(), srv, out, "failed", "hls")
	if err := mgr.Store().UpdateStreamInfo(id, srv.URL+"/low/playlist", "hls", "https://old.example/", "Old/1", "https://old.example"); err != nil {
		t.Fatal(err)
	}

	if err := mgr.Retry(id); err != nil {
		t.Fatal(err)
	}
	d, err := mgr.Store().GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	got := engine.Headers{Referer: d.Referer, UserAgent: d.UserAgent, Origin: d.Origin}
	if d.StreamURL != "" || d.StreamType != "" || got != (engine.Headers{}) {
		t.Errorf("after the retry the row keeps stream %q, type %q, headers %+v; want none", d.StreamURL, d.StreamType, got)
	}
}

func TestRetryOfAnOutputWhoseNameLeavesNoRoomForAPartsDirectory(t *testing.T) {
	for _, length := range []int{249, 250} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			out := filepath.Join(t.TempDir(), strings.Repeat("f", length-len(".mkv"))+".mkv")
			id := insertWithParts(t, mgr.Store(), srv, out, "failed", "http")

			if err := mgr.Retry(id); err != nil {
				t.Fatal(err)
			}
			waitStatus(t, mgr.Store(), id, "queued")
			assertGone(t, out+".part")
		})
	}
}

func TestRetryRemovesOnlyItsOwnPartsFromDisk(t *testing.T) {
	for _, streamType := range []string{"http", "hls"} {
		t.Run(streamType, func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			dir := t.TempDir()
			out, other := filepath.Join(dir, "film.mkv"), filepath.Join(dir, "other.mkv")
			id := insertWithParts(t, mgr.Store(), srv, out, "failed", streamType)
			otherID := insertWithParts(t, mgr.Store(), srv, other, "paused", "hls")
			if err := os.WriteFile(out, []byte("finished earlier"), 0o644); err != nil {
				t.Fatal(err)
			}

			if err := mgr.Retry(id); err != nil {
				t.Fatal(err)
			}
			assertGone(t, out+".part")
			assertGone(t, out+".parts")
			assertFile(t, out, "finished earlier")
			assertFile(t, filepath.Join(other+".parts", "seg_00001.ts"), "[low/1]")
			if _, done, err := mgr.Store().CountSegments(otherID); err != nil || done != 2 {
				t.Errorf("the other download has %d saved segments (err %v), want 2", done, err)
			}
			d, err := mgr.Store().GetDownload(id)
			if err != nil {
				t.Fatal(err)
			}
			total, _, err := mgr.Store().CountSegments(id)
			if err != nil {
				t.Fatal(err)
			}
			if d.Status != "queued" || d.StreamURL != "" || d.DoneBytes != 0 || d.DoneSegments != 0 || d.TotalSegments != 0 || total != 0 {
				t.Errorf("retried row %+v with %d segment rows, want it queued with no stream and no progress", d, total)
			}
		})
	}
}

func TestRetryIsRefusedWhileAnUnfinishedDownloadHasTheSameOutput(t *testing.T) {
	for _, status := range []string{"paused", "queued", "downloading"} {
		for _, spelling := range []string{"/film.mkv", "/./film.mkv", "//film.mkv"} {
			t.Run(status+spelling, func(t *testing.T) {
				srv := newRenditionServer(t)
				mgr := newRetryManager(t, srv)
				dir := t.TempDir()
				id := insertWithParts(t, mgr.Store(), srv, dir+"/film.mkv", "failed", "hls")
				insertWithParts(t, mgr.Store(), srv, dir+spelling, status, "hls")

				if err := mgr.Retry(id); !errors.Is(err, ErrOutputShared) {
					t.Errorf("err %v, want ErrOutputShared", err)
				}
				assertFile(t, filepath.Join(dir, "film.mkv.parts", "seg_00001.ts"), "[low/1]")
				if d, err := mgr.Store().GetDownload(id); err != nil || d.Status != "failed" || d.DoneSegments != 2 {
					t.Errorf("row %+v (err %v), want it unchanged", d, err)
				}
			})
		}
	}
}

func sameFileNames(t *testing.T, a, b string) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, a), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, b))
	return err == nil
}

func TestRetryJudgesAnotherSpellingOfTheOutputAsTheFilesystemDoes(t *testing.T) {
	for name, names := range map[string][2]string{
		"letter case":         {"Film.mkv", "film.mkv"},
		"unicode composition": {"Caf\u00e9.mkv", "Cafe\u0301.mkv"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			dir := t.TempDir()
			id := insertWithParts(t, mgr.Store(), srv, filepath.Join(dir, names[0]), "failed", "hls")
			insertWithParts(t, mgr.Store(), srv, filepath.Join(dir, names[1]), "paused", "hls")

			err := mgr.Retry(id)
			if sameFileNames(t, names[0], names[1]) {
				if !errors.Is(err, ErrOutputShared) {
					t.Errorf("err %v, want ErrOutputShared: both names are one file here", err)
				}
			} else if err != nil {
				t.Errorf("err %v, want none: the names are two files here", err)
			}
			assertFile(t, filepath.Join(dir, names[1]+".parts", "seg_00001.ts"), "[low/1]")
		})
	}
}

func TestRetryIsRefusedWhenTheOtherDownloadReachesTheOutputThroughALinkedDirectory(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	dir := t.TempDir()
	shows, linked := filepath.Join(dir, "shows"), filepath.Join(dir, "linked")
	if err := os.Mkdir(shows, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shows, linked); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	id := insertWithParts(t, mgr.Store(), srv, filepath.Join(shows, "film.mkv"), "failed", "hls")
	insertWithParts(t, mgr.Store(), srv, filepath.Join(linked, "film.mkv"), "paused", "hls")

	if err := mgr.Retry(id); !errors.Is(err, ErrOutputShared) {
		t.Errorf("err %v, want ErrOutputShared", err)
	}
	assertFile(t, filepath.Join(linked, "film.mkv.parts", "seg_00001.ts"), "[low/1]")
}

func TestRetryIsRefusedWhenAnotherOutputCannotBeCompared(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	dir := t.TempDir()
	out := filepath.Join(dir, "film.mkv")
	id := insertWithParts(t, mgr.Store(), srv, out, "failed", "hls")
	if _, err := mgr.Store().InsertDownload(&store.Download{Title: "Odd", MediaType: "movie", Status: "paused", OutputPath: filepath.Join(dir, "odd\x00name")}); err != nil {
		t.Fatal(err)
	}

	if err := mgr.Retry(id); err == nil {
		t.Error("retry was accepted")
	}
	assertFile(t, filepath.Join(out+".parts", "seg_00001.ts"), "[low/1]")
}

func TestRetryOfADownloadThatHasNotFailedDoesNotWaitForTheOutput(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	out := filepath.Join(t.TempDir(), "film.mkv")
	id := insertWithParts(t, mgr.Store(), srv, out, "downloading", "hls")
	lock, err := safefile.LockOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()

	retried := make(chan error, 1)
	go func() { retried <- mgr.Retry(id) }()
	select {
	case err := <-retried:
		if !errors.Is(err, store.ErrNotFailed) {
			t.Errorf("err %v, want ErrNotFailed", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("retry waited for the output of a running download")
	}
}

func TestRetryIsAcceptedWhenTheOtherDownloadOfTheOutputIsOver(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			out := filepath.Join(t.TempDir(), "film.mkv")
			id := insertWithParts(t, mgr.Store(), srv, out, "failed", "hls")
			insertWithParts(t, mgr.Store(), srv, out, status, "hls")

			if err := mgr.Retry(id); err != nil {
				t.Fatal(err)
			}
			assertGone(t, out+".parts")
		})
	}
}

func TestRetryRefusesADownloadThatHasNotFailed(t *testing.T) {
	for _, status := range []string{"queued", "downloading", "paused", "completed"} {
		t.Run(status, func(t *testing.T) {
			srv := newRenditionServer(t)
			mgr := newRetryManager(t, srv)
			out := filepath.Join(t.TempDir(), "film.mkv")
			id := insertWithParts(t, mgr.Store(), srv, out, status, "hls")

			if err := mgr.Retry(id); !errors.Is(err, store.ErrNotFailed) {
				t.Errorf("err %v, want ErrNotFailed", err)
			}
			assertFile(t, filepath.Join(out+".parts", "seg_00001.ts"), "[low/1]")
			if _, done, err := mgr.Store().CountSegments(id); err != nil || done != 2 {
				t.Errorf("%d saved segments (err %v), want 2", done, err)
			}
			if d, err := mgr.Store().GetDownload(id); err != nil || d.Status != status || d.StreamURL == "" {
				t.Errorf("row %+v (err %v), want it unchanged", d, err)
			}
		})
	}
}

type lateReportEngine struct {
	started, release chan struct{}
	resumed          chan bool
}

func (e *lateReportEngine) Type() string { return "http" }

func (e *lateReportEngine) Download(ctx context.Context, _, outputPath string, _ engine.Headers, progress engine.ProgressFunc) error {
	select {
	case <-e.started:
		e.resumed <- false
		return nil
	default:
	}
	lock, err := safefile.LockOutput(outputPath)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	close(e.started)
	<-ctx.Done()
	<-e.release
	progress(16, 64)
	return ctx.Err()
}

func (e *lateReportEngine) Resume(context.Context, string, string, engine.Headers, engine.ProgressFunc) error {
	e.resumed <- true
	return nil
}

func TestRetryStartsOverThoughTheCancelledWorkerStillReportedProgress(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	eng := &lateReportEngine{started: make(chan struct{}), release: make(chan struct{}), resumed: make(chan bool, 1)}
	mgr := New(s, eng, nil, 1, 0)
	mgr.SetPollRate(5 * time.Millisecond)
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		return &StreamResult{URL: "x", StreamType: "http"}, nil
	})
	start(t, mgr)
	id, err := mgr.Queue(&store.Download{Title: "Film", MediaType: "movie", OutputPath: filepath.Join(t.TempDir(), "film.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	<-eng.started
	if err := mgr.Cancel(id); err != nil {
		t.Fatal(err)
	}
	retried := make(chan error, 1)
	go func() { retried <- mgr.Retry(id) }()
	select {
	case err := <-retried:
		close(eng.release)
		t.Fatalf("retry returned (%v) while the cancelled worker was still running", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(eng.release)
	if err := <-retried; err != nil {
		t.Fatal(err)
	}
	select {
	case resumed := <-eng.resumed:
		if resumed {
			t.Error("the retry resumed from the cancelled attempt's bytes")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the retry did not start")
	}
}

func TestConcurrentRetriesQueueTheDownloadOnce(t *testing.T) {
	srv := newRenditionServer(t)
	mgr := newRetryManager(t, srv)
	out := filepath.Join(t.TempDir(), "film.mkv")
	id := insertWithParts(t, mgr.Store(), srv, out, "failed", "hls")

	const callers = 8
	errs := make(chan error, callers)
	for range callers {
		go func() { errs <- mgr.Retry(id) }()
	}
	accepted := 0
	for range callers {
		if <-errs == nil {
			accepted++
		}
	}
	if accepted != 1 {
		t.Errorf("%d retries were accepted, want 1", accepted)
	}
}
