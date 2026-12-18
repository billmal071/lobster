package engine

import (
	"bytes"
	"context"
	"crypto/rand"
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

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func requireFile(t *testing.T, path, content string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if string(got) != content {
		t.Fatalf("%s = %q, want %q", path, got, content)
	}
}

func requireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still exists (err %v)", path, err)
	}
}

type hlsJob struct {
	store *store.Store
	id    int
	out   string
	url   string
}

func newHLSJob(t *testing.T, srvURL, out string, doneSegs ...int) hlsJob {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id, err := s.InsertDownload(&store.Download{Title: "T", MediaTitle: "T", MediaType: "movie", OutputPath: out, Status: "downloading"})
	if err != nil {
		t.Fatal(err)
	}
	if len(doneSegs) > 0 {
		segs := make([]store.Segment, 5)
		for i := range segs {
			segs[i] = store.Segment{Idx: i, URL: fmt.Sprintf("%s/seg_%05d.ts", srvURL, i)}
		}
		if err := s.InsertSegments(id, segs); err != nil {
			t.Fatal(err)
		}
		for _, i := range doneSegs {
			s.MarkSegmentDone(id, i)
		}
	}
	return hlsJob{store: s, id: id, out: out, url: srvURL + "/playlist.m3u8"}
}

func (j hlsJob) job() Job { return Job{Queue: j.store.InstanceID(), ID: j.id} }

func testJob(id int) Job { return Job{Queue: "00112233aabbccdd", ID: id} }

func countingClient(srv *httptest.Server, n *int32) *http.Client {
	return &http.Client{Transport: &countingRoundTripper{inner: srv.Client().Transport, fetched: n}}
}

func TestStagingDirIsPerJobBesideTheOutput(t *testing.T) {
	out := filepath.Join("lib", "Show", "Ep.mkv")
	if got, want := StagingDir(out, testJob(7)), filepath.Join("lib", "Show", ".lobster-staging", "00112233aabbccdd-7"); got != want {
		t.Fatalf("StagingDir = %q, want %q", got, want)
	}
	if StagingDir(out, testJob(7)) == StagingDir(out, testJob(8)) {
		t.Fatal("two jobs share a staging dir")
	}
	if StagingDir(out, testJob(7)) == StagingDir(out, Job{Queue: "ffeeddccbbaa9988", ID: 7}) {
		t.Fatal("the same id in two queues shares a staging dir")
	}
}

func TestRemoveStagingRefusesPathsOutsideJobStaging(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		filepath.Join(dir, "Movie.mkv.parts"),
		filepath.Join(dir, ".lobster-staging"),
		filepath.Join(dir, ".lobster-staging", "0"),
		filepath.Join(dir, ".lobster-staging", "7"),
		filepath.Join(dir, ".lobster-staging", "x"),
		filepath.Join(dir, ".lobster-staging", "00112233aabbccdd"),
		filepath.Join(dir, ".lobster-staging", "00112233aabbccdd-0"),
		filepath.Join(dir, ".lobster-staging", "00112233aabbccdd-07"),
		filepath.Join(dir, ".lobster-staging", "00112233AABBCCDD-7"),
		filepath.Join(dir, ".lobster-staging", "00112233aabbccd-7"),
		filepath.Join(dir, "other", "00112233aabbccdd-7"),
	} {
		writeFile(t, filepath.Join(p, "keep"), "user")
		if err := removeStaging(p); err == nil {
			t.Errorf("removeStaging(%q) succeeded", p)
		}
		requireFile(t, filepath.Join(p, "keep"), "user")
	}
}

func TestHLSJobCleanupRemovesOnlyItsOwnStaging(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	dir := t.TempDir()
	out := filepath.Join(dir, "Movie.mkv")
	job := newHLSJob(t, srv.URL, out)

	userParts := filepath.Join(out+".parts", "notes.txt")
	writeFile(t, userParts, "user")
	sibling := filepath.Join(StagingDir(filepath.Join(dir, "Other.mkv"), Job{Queue: job.store.InstanceID(), ID: job.id + 1}), "seg_00000.ts")
	writeFile(t, sibling, "other job")

	e := &HLSEngine{Client: srv.Client(), Store: job.store, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	requireMissing(t, StagingDir(out, job.job()))
	requireFile(t, userParts, "user")
	requireFile(t, sibling, "other job")
}

func TestHLSJobsWithDifferentOutputsStageIndependently(t *testing.T) {
	blocked := make(chan struct{})
	release := make(chan struct{})
	seg := []byte("SEG")
	mux := http.NewServeMux()
	mux.HandleFunc("/a.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg_a0.ts\n#EXTINF:1,\nseg_a1.ts\n")
	})
	mux.HandleFunc("/b.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg_b0.ts\n")
	})
	mux.HandleFunc("/seg_a0.ts", func(w http.ResponseWriter, r *http.Request) { w.Write(seg) })
	mux.HandleFunc("/seg_a1.ts", func(w http.ResponseWriter, r *http.Request) {
		close(blocked)
		<-release
		w.Write(seg)
	})
	mux.HandleFunc("/seg_b0.ts", func(w http.ResponseWriter, r *http.Request) { w.Write(seg) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	dir := t.TempDir()
	a := newHLSJob(t, srv.URL, filepath.Join(dir, "A.mkv"))
	bID := a.id + 1
	bOut := filepath.Join(dir, "B.mkv")
	if _, err := a.store.InsertDownload(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: bOut, Status: "downloading"}); err != nil {
		t.Fatal(err)
	}

	e := &HLSEngine{Client: srv.Client(), Store: a.store, RetryDelay: time.Millisecond, SegmentWorkers: 1}
	done := make(chan error, 1)
	go func() {
		done <- e.ResumeWithID(context.Background(), a.job(), srv.URL+"/a.m3u8", a.out, Headers{}, nil)
	}()
	<-blocked

	if err := e.ResumeWithID(context.Background(), Job{Queue: a.store.InstanceID(), ID: bID}, srv.URL+"/b.m3u8", bOut, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	requireFile(t, filepath.Join(StagingDir(a.out, a.job()), "seg_00000.ts"), "SEG")

	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	requireFile(t, a.out, "SEGSEG")
	requireFile(t, bOut, "SEG")
	requireMissing(t, StagingDir(a.out, a.job()))
	requireMissing(t, StagingDir(bOut, Job{Queue: a.store.InstanceID(), ID: bID}))
}

func TestHLSResumeOfTheSameJobReusesItsStaging(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	job := newHLSJob(t, srv.URL, out, 0, 1)
	writeFile(t, filepath.Join(StagingDir(out, job.job()), "seg_00000.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")
	writeFile(t, filepath.Join(StagingDir(out, job.job()), "seg_00001.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")

	var fetched int32
	e := &HLSEngine{Client: countingClient(srv, &fetched), Store: job.store, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&fetched); got != 4 {
		t.Fatalf("requests = %d, want 4 (playlist + 3 missing segments)", got)
	}
}

func TestHLSRecordedSegmentMissingFromStagingIsFetchedAgain(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	job := newHLSJob(t, srv.URL, out, 0, 1)

	var fetched int32
	e := &HLSEngine{Client: countingClient(srv, &fetched), Store: job.store, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err != nil {
		t.Fatalf("resume with segment files missing: %v", err)
	}
	if got := atomic.LoadInt32(&fetched); got != 6 {
		t.Fatalf("requests = %d, want 6 (playlist + all 5 segments)", got)
	}
}

func TestHLSStartedJobAdoptsItsLegacyPartsFolder(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	job := newHLSJob(t, srv.URL, out, 0, 1)
	writeFile(t, filepath.Join(out+".parts", "seg_00000.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")
	writeFile(t, filepath.Join(out+".parts", "seg_00001.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")

	var fetched int32
	e := &HLSEngine{Client: countingClient(srv, &fetched), Store: job.store, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&fetched); got != 4 {
		t.Fatalf("requests = %d, want 4 (legacy segments reused)", got)
	}
	requireMissing(t, out+".parts")
}

func TestHLSNewJobLeavesALegacyPartsFolderAlone(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	job := newHLSJob(t, srv.URL, out)
	legacy := filepath.Join(out+".parts", "seg_00000.ts")
	writeFile(t, legacy, "someone else's")

	e := &HLSEngine{Client: srv.Client(), Store: job.store, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	requireFile(t, legacy, "someone else's")
}

func TestHLSDownloadWithoutAJobNeverTouchesThePartsSibling(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	keep := filepath.Join(out+".parts", "keep")
	writeFile(t, keep, "user")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	requireFile(t, keep, "user")
}

type rangeLog struct {
	mu     sync.Mutex
	ranges []string
}

func (l *rangeLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ranges...)
}

func rangeServer(t *testing.T, data []byte, log *rangeLog) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Range")
		log.mu.Lock()
		log.ranges = append(log.ranges, h)
		log.mu.Unlock()
		if h != "" {
			var start int64
			fmt.Sscanf(h, "bytes=%d-", &start)
			w.Header().Set("Content-Length", fmt.Sprint(int64(len(data))-start))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[start:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Write(data)
	}))
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestHTTPJobResumesFromItsOwnStaging(t *testing.T) {
	data := randomBytes(64 * 1024)
	var log rangeLog
	srv := rangeServer(t, data, &log)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	writeFile(t, filepath.Join(StagingDir(out, testJob(3)), "download.part"), string(data[:1000]))

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.ResumeWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if ranges := log.get(); len(ranges) != 1 || ranges[0] != "bytes=1000-" {
		t.Fatalf("ranges = %q, want one request from byte 1000", ranges)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, data) {
		t.Fatal("output does not match the stream")
	}
	requireMissing(t, StagingDir(out, testJob(3)))
}

func TestHTTPJobLeavesOtherPartialsAlone(t *testing.T) {
	data := randomBytes(4096)
	var log rangeLog
	srv := rangeServer(t, data, &log)
	defer srv.Close()
	dir := t.TempDir()
	out := filepath.Join(dir, "Movie.mkv")
	otherJob := filepath.Join(StagingDir(out, testJob(4)), "download.part")
	writeFile(t, otherJob, "job 4 bytes")
	legacy := out + ".part"
	writeFile(t, legacy, "legacy bytes")

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.DownloadWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if ranges := log.get(); len(ranges) != 1 || ranges[0] != "" {
		t.Fatalf("ranges = %q, want one full request", ranges)
	}
	requireFile(t, otherJob, "job 4 bytes")
	requireFile(t, legacy, "legacy bytes")
	requireMissing(t, StagingDir(out, testJob(3)))
}

func TestHTTPJobAdoptsItsLegacyPartOnResume(t *testing.T) {
	data := randomBytes(64 * 1024)
	var log rangeLog
	srv := rangeServer(t, data, &log)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	writeFile(t, out+".part", string(data[:2000]))

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.ResumeWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if ranges := log.get(); len(ranges) != 1 || ranges[0] != "bytes=2000-" {
		t.Fatalf("ranges = %q, want the legacy partial resumed", ranges)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, data) {
		t.Fatal("output does not match the stream")
	}
	requireMissing(t, out+".part")
}

func TestHTTPJobFailureKeepsItsPartialForRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte(strings.Repeat("x", 10)))
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.DownloadWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("expected a short body to fail")
	}
	if _, err := os.Stat(filepath.Join(StagingDir(out, testJob(3)), "download.part")); err != nil {
		t.Fatalf("partial gone after failure: %v", err)
	}
	requireMissing(t, out)
}

func TestCleanupKeepsTheSharedStagingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".lobster-staging")
	job := filepath.Join(root, "00112233aabbccdd-3")
	writeFile(t, filepath.Join(job, "seg_00000.ts"), "x")
	if err := removeStaging(job); err != nil {
		t.Fatal(err)
	}
	requireMissing(t, job)
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Fatalf("staging root removed (err %v); a job creating its folder there at the same moment would fail", err)
	}
}

var invalidJobs = []Job{
	{Queue: "00112233aabbccdd", ID: 0},
	{Queue: "00112233aabbccdd", ID: -1},
	{Queue: "", ID: 3},
	{Queue: "00112233AABBCCDD", ID: 3},
	{Queue: "00112233aabbccd", ID: 3},
	{Queue: "00112233aabbccddee", ID: 3},
	{Queue: "../../../../tmpx", ID: 3},
	{Queue: "0011223-aabbccdd", ID: 3},
}

func TestHTTPResumeWithAnInvalidJobLeavesTheLegacyPartial(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	writeFile(t, out+".part", "legacy")
	e := &HTTPEngine{Client: http.DefaultClient}
	for _, job := range invalidJobs {
		if err := e.ResumeWithID(context.Background(), job, "http://127.0.0.1:0", out, Headers{}, nil); err == nil {
			t.Fatalf("ResumeWithID(%+v) succeeded", job)
		}
		if err := e.DownloadWithID(context.Background(), job, "http://127.0.0.1:0", out, Headers{}, nil); err == nil {
			t.Fatalf("DownloadWithID(%+v) succeeded", job)
		}
		requireFile(t, out+".part", "legacy")
	}
}

func TestHLSResumeWithAnInvalidJobIsRefused(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	e := &HLSEngine{Client: http.DefaultClient}
	for _, job := range invalidJobs {
		if err := e.ResumeWithID(context.Background(), job, "http://127.0.0.1:0", out, Headers{}, nil); err == nil {
			t.Fatalf("ResumeWithID(%+v) succeeded", job)
		}
	}
	requireMissing(t, filepath.Join(filepath.Dir(out), ".lobster-staging"))
}

func TestHLSDownloadWithoutAJobRemovesItsStagingOnFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", filepath.Join(dir, "Movie.mkv"), Headers{}, nil); err == nil {
		t.Fatal("expected the empty playlist to fail")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".lobster-staging", "tmp-*")); len(left) != 0 {
		t.Fatalf("staging left behind: %q", left)
	}
}

func TestHTTPCompletedDownloadSucceedsWhenStagingCleanupFails(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	data := randomBytes(4096)
	var log rangeLog
	srv := rangeServer(t, data, &log)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	locked := filepath.Join(StagingDir(out, testJob(3)), "locked")
	writeFile(t, filepath.Join(locked, "f"), "x")
	if err := os.Chmod(locked, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0755) })

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.DownloadWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("complete download reported as failed: %v", err)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, data) {
		t.Fatal("output does not match the stream")
	}
}

func TestHLSFailedSegmentLeavesNoFileToTrustOnResume(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg_00000.ts\n")
	})
	mux.HandleFunc("/seg_00000.ts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("short"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	job := newHLSJob(t, srv.URL, out)

	e := &HLSEngine{Client: srv.Client(), Store: job.store, RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.ResumeWithID(context.Background(), job.job(), job.url, out, Headers{}, nil); err == nil {
		t.Fatal("expected the short segment to fail")
	}
	requireMissing(t, segmentPath(StagingDir(out, job.job()), 0))
}

func TestHLSFailedSegmentLookupLeavesTheLegacyPartsForTheNextResume(t *testing.T) {
	srv := makeHLSServer(t, 5)
	defer srv.Close()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "queue.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	out := filepath.Join(dir, "Movie.mkv")
	id, err := s.InsertDownload(&store.Download{Title: "T", MediaTitle: "T", MediaType: "movie", OutputPath: out, Status: "downloading"})
	if err != nil {
		t.Fatal(err)
	}
	segs := make([]store.Segment, 5)
	for i := range segs {
		segs[i] = store.Segment{Idx: i, URL: fmt.Sprintf("%s/seg_%05d.ts", srv.URL, i)}
	}
	if err := s.InsertSegments(id, segs); err != nil {
		t.Fatal(err)
	}
	s.MarkSegmentDone(id, 0)
	s.MarkSegmentDone(id, 1)
	writeFile(t, filepath.Join(out+".parts", "seg_00000.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")
	writeFile(t, filepath.Join(out+".parts", "seg_00001.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("ALTER TABLE segments RENAME TO segments_offline"); err != nil {
		t.Fatal(err)
	}

	var fetched int32
	e := &HLSEngine{Client: countingClient(srv, &fetched), Store: s, RetryDelay: time.Millisecond}
	if err := e.ResumeWithID(context.Background(), Job{Queue: s.InstanceID(), ID: id}, srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("resume succeeded while its segments could not be read")
	}
	requireMissing(t, StagingDir(out, Job{Queue: s.InstanceID(), ID: id}))

	if _, err := raw.Exec("ALTER TABLE segments_offline RENAME TO segments"); err != nil {
		t.Fatal(err)
	}
	if err := e.ResumeWithID(context.Background(), Job{Queue: s.InstanceID(), ID: id}, srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&fetched); got != 4 {
		t.Fatalf("requests = %d, want 4 (playlist + 3 missing segments; legacy segments reused)", got)
	}
	requireMissing(t, out+".parts")
}

func TestRemoveJobStagingDeletesOnlyThatJobsFolder(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	writeFile(t, filepath.Join(StagingDir(out, testJob(4)), "seg_00000.ts"), "mine")
	sibling := filepath.Join(StagingDir(out, testJob(5)), "seg_00000.ts")
	writeFile(t, sibling, "other job")
	legacy := filepath.Join(out+".parts", "seg_00000.ts")
	writeFile(t, legacy, "legacy")

	if err := RemoveJobStaging(out, testJob(4)); err != nil {
		t.Fatal(err)
	}
	requireMissing(t, StagingDir(out, testJob(4)))
	requireFile(t, sibling, "other job")
	requireFile(t, legacy, "legacy")
}

func TestRemoveJobStagingWithNoFolderSucceeds(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	if err := RemoveJobStaging(out, testJob(4)); err != nil {
		t.Fatalf("RemoveJobStaging with nothing staged = %v", err)
	}
}

func TestRemoveJobStagingRefusesAnInvalidJob(t *testing.T) {
	out := filepath.Join(t.TempDir(), "a", "b", "c", "d", "Movie.mkv")
	for _, job := range invalidJobs {
		keep := filepath.Join(StagingDir(out, job), "keep")
		writeFile(t, keep, "user")
		if err := RemoveJobStaging(out, job); err == nil {
			t.Errorf("RemoveJobStaging(%+v) succeeded", job)
		}
		requireFile(t, keep, "user")
	}
}

func TestRemoveJobStagingLeavesTheSameIDFromAnotherQueue(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	mine := Job{Queue: "00112233aabbccdd", ID: 4}
	theirs := Job{Queue: "ffeeddccbbaa9988", ID: 4}
	writeFile(t, filepath.Join(StagingDir(out, mine), "download.part"), "mine")
	theirPart := filepath.Join(StagingDir(out, theirs), "download.part")
	writeFile(t, theirPart, "theirs")

	if err := RemoveJobStaging(out, mine); err != nil {
		t.Fatal(err)
	}
	requireMissing(t, StagingDir(out, mine))
	requireFile(t, theirPart, "theirs")
}

func TestHTTPJobIgnoresThePartialOfTheSameIDFromAnotherQueue(t *testing.T) {
	data := randomBytes(4096)
	var log rangeLog
	srv := rangeServer(t, data, &log)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "A.mkv")
	theirs := filepath.Join(StagingDir(filepath.Join(filepath.Dir(out), "B.mkv"), Job{Queue: "ffeeddccbbaa9988", ID: 3}), "download.part")
	writeFile(t, theirs, "BBBB")

	e := &HTTPEngine{Client: srv.Client()}
	if err := e.ResumeWithID(context.Background(), testJob(3), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if ranges := log.get(); len(ranges) != 1 || ranges[0] != "" {
		t.Fatalf("ranges = %q, want one full request", ranges)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, data) {
		t.Fatal("output does not match the stream")
	}
	requireFile(t, theirs, "BBBB")
}
