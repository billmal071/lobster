//go:build unix

package engine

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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"lobster/internal/safefile"
	"lobster/internal/safefile/devfdtest"
)

func TestHTTPResumeRestartsHardLinkedPartFromZero(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv := rangeServer(data)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, out+".part"); err != nil {
		t.Fatal(err)
	}

	var last int64
	progress := func(done, _ int64) { last = done }
	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, progress); err != nil {
		t.Fatalf("resume of a hard-linked .part = %v, want a restart", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("output = %q, want %q", got, data)
	}
	if last != int64(len(data)) {
		t.Fatalf("last progress = %d, want %d", last, len(data))
	}
	assertVictimIntact(t, victim)
}

func TestHTTPResumeOfAHardLinkedPartSucceedsAfterAFailedFirstRequest(t *testing.T) {
	data := []byte("0123456789abcdef")
	var calls atomic.Int32
	var rangeSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			rangeSeen.Store(true)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if rh := r.Header.Get("Range"); rh != "" {
			var start int64
			fmt.Sscanf(rh, "bytes=%d-", &start)
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[start:])
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Link(victim, out+".part"); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 3}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatalf("resume = %v, want success after the first request failed", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("output = %q, want %q", got, data)
	}
	if rangeSeen.Load() {
		t.Fatal("a request sent Range though the hard-linked .part was restarted empty")
	}
	assertVictimIntact(t, victim)
}

func installFakeFFmpeg(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	argsFile := filepath.Join(bin, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_ARGS\"\n" +
		"f1= f2= last=\nfor a; do f1=$f2; f2=$last; last=$a; done\n" +
		"[ \"$f1 $f2\" = \"-f matroska\" ] || { echo \"Unable to choose an output format for '$last'\" >&2; exit 1; }\n" +
		"printf muxed > \"$last\"\n" +
		"if [ -n \"$FAKE_KEEP\" ]; then cp -p \"$7\" \"$FAKE_KEEP\"; fi\n" +
		"if [ -n \"$FAKE_SWAP\" ]; then rm -f \"$FAKE_SWAP\"; ln -s \"$FAKE_VICTIM\" \"$FAKE_SWAP\"; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_ARGS", argsFile)
	t.Setenv("FAKE_SWAP", "")
	t.Setenv("FAKE_KEEP", "")
	t.Setenv("FAKE_VICTIM", "")
	return argsFile
}

func TestHLSMuxWritesThroughTheHandleItCreated(t *testing.T) {
	devfdtest.Require(t)
	argsFile := installFakeFFmpeg(t)
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	out := filepath.Join(dir, "out.mkv")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "muxed" {
		t.Fatalf("output = %q", got)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "/dev/fd/") {
		t.Fatalf("ffmpeg output argument = %q, want a /dev/fd path", last)
	}
	for _, a := range lines {
		if a == out {
			t.Fatalf("ffmpeg was given the output by name:\n%s", args)
		}
	}
}

func TestHLSMuxRefusesSymlinkAtOutput(t *testing.T) {
	installFakeFFmpeg(t)
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out)

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("mux succeeded through a symlinked output")
	}
	assertVictimIntact(t, victim)
}

func TestHLSMuxRefusesSymlinkedConcatList(t *testing.T) {
	installFakeFFmpeg(t)
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(StagingDir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(StagingDir(out), "concat.txt"))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("mux succeeded through a symlinked concat list")
	}
	assertVictimIntact(t, victim)
}

func TestHLSMuxFailureLeavesNoOutput(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("mux succeeded with a failing ffmpeg")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("failed mux left %s behind: %v", out, err)
	}
	assertNoStage(t, filepath.Dir(out))
}

func TestHLSMuxWritesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	installFakeFFmpeg(t)
	dir := t.TempDir()
	partsDir := filepath.Join(dir, "out.mkv.parts")
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "seg_00000.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.mkv")
	old := syscall.Umask(0o277)
	t.Cleanup(func() { syscall.Umask(old) })

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(context.Background(), partsDir, out, 1); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Fatalf("mode = %o, want the umask's 0400", got)
	}
}

func TestHLSMuxReplacesASymlinkSwappedInAtTheOutputWhileFFmpegRan(t *testing.T) {
	installFakeFFmpeg(t)
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	t.Setenv("FAKE_SWAP", out)
	t.Setenv("FAKE_VICTIM", victim)

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	assertVictimIntact(t, victim)
	assertOutput(t, out, "muxed")
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", filepath.Base(path), got, want)
	}
}

func TestHTTPDownloadKeepsPartPermissionsUnderAGroupWritableUmask(t *testing.T) {
	srv := rangeServer([]byte("0123456789"))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	t.Cleanup(setUmask(0o002))

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	assertPerm(t, out, 0o644)
}

func TestHLSMuxKeepsConcatListPermissionsUnderAGroupWritableUmask(t *testing.T) {
	installFakeFFmpeg(t)
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	kept := filepath.Join(dir, "concat-copy")
	t.Setenv("FAKE_KEEP", kept)
	out := filepath.Join(dir, "out.mkv")
	t.Cleanup(setUmask(0o002))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1, SubtitleURL: "sub.srt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	assertPerm(t, kept, 0o644)
	assertPerm(t, out, 0o664)
}

func TestHTTPDownloadKeepsAPrivateOutputPrivate(t *testing.T) {
	srv := rangeServer([]byte("0123456789"))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setUmask(0o022))

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, out, "0123456789")
	assertPerm(t, out, 0o600)
}

func muxInputs(t *testing.T) (partsDir, out string) {
	t.Helper()
	dir := t.TempDir()
	partsDir = filepath.Join(dir, "out.mkv.parts")
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "seg_00000.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(dir, "out.mkv")
	if err := os.WriteFile(out, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	return partsDir, out
}

func assertPrevious(t *testing.T, out string) {
	t.Helper()
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the previous output is gone: %v", err)
	}
	if string(got) != "previous" {
		t.Fatalf("output = %q, want the previous download", got)
	}
}

func replaceFFmpeg(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestHLSMuxKeepsThePreviousOutputWhenFFmpegCannotStart(t *testing.T) {
	replaceFFmpeg(t, "#!/nonexistent/interp\n")
	partsDir, out := muxInputs(t)

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(context.Background(), partsDir, out, 1); err == nil {
		t.Fatal("mux succeeded with an ffmpeg that cannot start")
	}
	assertPrevious(t, out)
}

func TestHLSMuxKeepsThePreviousOutputWhenCancelled(t *testing.T) {
	installFakeFFmpeg(t)
	partsDir, out := muxInputs(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(ctx, partsDir, out, 1); err == nil {
		t.Fatal("mux succeeded under a cancelled context")
	}
	assertPrevious(t, out)
}

func TestHLSMuxKeepsThePreviousOutputWhenFFmpegFailsMidRun(t *testing.T) {
	replaceFFmpeg(t, "#!/bin/sh\nfor a; do last=$a; done\nprintf half > \"$last\"\nexit 1\n")
	partsDir, out := muxInputs(t)

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(context.Background(), partsDir, out, 1); err == nil {
		t.Fatal("mux succeeded though ffmpeg exited non-zero")
	}
	assertPrevious(t, out)
}

func assertNoStage(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".stage") {
			t.Fatalf("stage file %s left behind", e.Name())
		}
	}
}

func TestHLSMuxReplacesThePreviousOutputAndKeepsItPrivate(t *testing.T) {
	installFakeFFmpeg(t)
	partsDir, out := muxInputs(t)
	t.Cleanup(setUmask(0o022))

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(context.Background(), partsDir, out, 1); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, out, "muxed")
	assertPerm(t, out, 0o600)
	assertNoStage(t, filepath.Dir(out))
}

func TestHLSDirectConcatReplacesThePreviousOutputAndKeepsItPrivate(t *testing.T) {
	partsDir, out := muxInputs(t)
	t.Cleanup(setUmask(0o022))

	e := &HLSEngine{}
	if err := e.concatDirect(context.Background(), partsDir, out, 1); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, out, "ts")
	assertPerm(t, out, 0o600)
	assertNoStage(t, filepath.Dir(out))
}

func TestHLSDirectConcatKeepsThePreviousOutputWhenASegmentIsMissing(t *testing.T) {
	partsDir, out := muxInputs(t)

	e := &HLSEngine{}
	if err := e.concatDirect(context.Background(), partsDir, out, 2); err == nil {
		t.Fatal("concat succeeded though segment 1 is missing")
	}
	assertPrevious(t, out)
	assertNoStage(t, filepath.Dir(out))
}

func TestHLSSegmentCutOffMidBodyLeavesNoSegmentFile(t *testing.T) {
	srv, _ := cutOffServer(t, []byte("0123456789abcdef"), 4, 1)
	dir := t.TempDir()
	segPath := filepath.Join(dir, "seg_00000.ts")

	e := &HLSEngine{Client: srv.Client()}
	if err := e.doSegmentDownload(context.Background(), srv.URL, segPath, Headers{}); err == nil {
		t.Fatal("segment download succeeded though its body was cut off")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a cut-off segment left %d entries behind, first %s", len(entries), entries[0].Name())
	}

	if err := e.doSegmentDownload(context.Background(), srv.URL, segPath, Headers{}); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, segPath, "0123456789abcdef")
}

func TestHLSDirectConcatKeepsThePreviousOutputWhenCancelled(t *testing.T) {
	partsDir, out := muxInputs(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	e := &HLSEngine{}
	if err := e.concatDirect(ctx, partsDir, out, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("concat under a cancelled context = %v, want context.Canceled", err)
	}
	assertPrevious(t, out)
	assertNoStage(t, filepath.Dir(out))
}

// overlapServer holds each request until release is closed, after reporting
// it on arrived, and then has late answer it; held counts the requests.
type overlapServer struct {
	*httptest.Server
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
	held    atomic.Int32
}

func (o *overlapServer) letGo() { o.once.Do(func() { close(o.release) }) }

func newOverlapServer(t *testing.T, late func(n int32, w http.ResponseWriter, r *http.Request)) *overlapServer {
	t.Helper()
	o := &overlapServer{arrived: make(chan struct{}, 8), release: make(chan struct{})}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := o.held.Add(1)
		o.arrived <- struct{}{}
		<-o.release
		late(n, w, r)
	}))
	t.Cleanup(func() {
		o.letGo()
		o.Close()
	})
	return o
}

// publishWhileAnotherWorkerHoldsThePart starts a Resume that opens the .part
// and waits on its request, publishes full through the same .part as a worker
// that takes no output lock would, then lets the request be answered. It
// returns the first worker's error.
func publishWhileAnotherWorkerHoldsThePart(t *testing.T, o *overlapServer, out string, full []byte) error {
	t.Helper()
	if err := os.WriteFile(out+".part", []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &HTTPEngine{Client: o.Client(), RetryDelay: time.Millisecond, MaxRetries: 3}
	done := make(chan error, 1)
	go func() { done <- e.Resume(context.Background(), o.URL, out, Headers{}, nil) }()
	select {
	case <-o.arrived:
	case err := <-done:
		t.Fatalf("the worker returned %v before its request reached the server", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the worker's request did not reach the server")
	}
	other, _, err := safefile.Resume(out, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Truncate(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.File().Write(full); err != nil {
		t.Fatal(err)
	}
	if err := other.Commit(); err != nil {
		t.Fatal(err)
	}
	o.letGo()
	return <-done
}

func assertPublishedFileUntouched(t *testing.T, out string, full []byte, err error) {
	t.Helper()
	if !errors.Is(err, safefile.ErrChanged) {
		t.Errorf("the worker that held the part returned %v, want ErrChanged", err)
	}
	if err != nil && strings.Contains(err.Error(), "attempts") {
		t.Errorf("error = %v, want it returned without retrying", err)
	}
	got, readErr := os.ReadFile(out)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("published file has %d bytes %q..., want its %d bytes untouched", len(got), got[:min(len(got), 20)], len(full))
	}
}

func TestHTTPWorkerDoesNotTruncateAFileAnotherWorkerPublished(t *testing.T) {
	full := bytes.Repeat([]byte("v"), 8000)
	o := newOverlapServer(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("short"))
	})
	out := filepath.Join(t.TempDir(), "out.mkv")

	err := publishWhileAnotherWorkerHoldsThePart(t, o, out, full)

	assertPublishedFileUntouched(t, out, full, err)
	if n := o.held.Load(); n != 1 {
		t.Fatalf("%d requests from the worker that held the part, want 1", n)
	}
}

func TestHTTPWorkerDoesNotAppendToAFileAnotherWorkerPublished(t *testing.T) {
	full := bytes.Repeat([]byte("v"), 8000)
	o := newOverlapServer(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 10-13/14")
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("tail"))
	})
	out := filepath.Join(t.TempDir(), "out.mkv")

	err := publishWhileAnotherWorkerHoldsThePart(t, o, out, full)

	assertPublishedFileUntouched(t, out, full, err)
	if n := o.held.Load(); n != 1 {
		t.Fatalf("%d requests from the worker that held the part, want 1", n)
	}
}

func TestHTTPWorkerDoesNotRetryIntoAFileAnotherWorkerPublished(t *testing.T) {
	full := bytes.Repeat([]byte("v"), 8000)
	o := newOverlapServer(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("tail"))
	})
	out := filepath.Join(t.TempDir(), "out.mkv")

	err := publishWhileAnotherWorkerHoldsThePart(t, o, out, full)

	assertPublishedFileUntouched(t, out, full, err)
	if n := o.held.Load(); n != 1 {
		t.Fatalf("%d requests from the worker that held the part, want 1: the retry must not ask for more of a file that is published", n)
	}
}

func TestHTTPWorkerLeavesTheModeOfAFileAnotherWorkerPublished(t *testing.T) {
	full := bytes.Repeat([]byte("v"), 8000)
	o := newOverlapServer(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("short"))
	})
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out, []byte("old"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o400); err != nil {
		t.Fatal(err)
	}

	err := publishWhileAnotherWorkerHoldsThePart(t, o, out, full)

	fi, statErr := os.Stat(out)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Fatalf("published file mode = %o, want the 400 it was published with", got)
	}
	assertPublishedFileUntouched(t, out, full, err)
}

func TestHTTPResumePublishesAWriteOnlyPartAtItsOwnMode(t *testing.T) {
	data := []byte("0123456789abcdef")
	srv := rangeServer(data)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", data[:10], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out+".part", 0o200); err != nil {
		t.Fatal(err)
	}

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o200 {
		t.Fatalf("mode = %o, want the 200 the part had", got)
	}
	if err := os.Chmod(out, 0o600); err != nil {
		t.Fatal(err)
	}
	assertOutput(t, out, string(data))
}

// A mux command that writes its output and exits with success while a child
// of it keeps the output pipe open until the release file appears.
const muxThatExitsBeforeItsOutputCloses = `#!/bin/sh
for a; do out=$a; done
printf muxed > "$out"
(
	while kill -0 $$ 2>/dev/null; do sleep 0.01; done
	: > "$FAKE_EXITED"
	while [ ! -e "$FAKE_RELEASE" ]; do sleep 0.01; done
) &
exit 0
`

func TestHLSMuxKeepsThePreviousOutputWhenCancelledAfterFFmpegSucceeded(t *testing.T) {
	replaceFFmpeg(t, muxThatExitsBeforeItsOutputCloses)
	marks := t.TempDir()
	exited, release := filepath.Join(marks, "exited"), filepath.Join(marks, "release")
	t.Setenv("FAKE_EXITED", exited)
	t.Setenv("FAKE_RELEASE", release)
	partsDir, out := muxInputs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sawExit := make(chan bool, 1)
	go func() {
		seen := false
		for deadline := time.Now().Add(10 * time.Second); !seen && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			_, err := os.Stat(exited)
			seen = err == nil
		}
		sawExit <- seen
		cancel()
		os.WriteFile(release, nil, 0o644)
	}()

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	err := e.muxWithFFmpeg(ctx, partsDir, out, 1)
	if !<-sawExit {
		t.Fatal("the mux command was not seen to exit before the cancel")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mux = %v, want the cancellation", err)
	}
	assertPrevious(t, out)
	entries, readErr := os.ReadDir(filepath.Dir(out))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 2 {
		t.Fatalf("directory holds %d entries, want only the output and its parts directory", len(entries))
	}
}

func TestHLSMuxStopsWhenCancelledThoughAChildOfFFmpegHoldsItsOutput(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	replaceFFmpeg(t, "#!/bin/sh\nsleep 12 &\n: > \"$FAKE_STARTED\"\nwait\n")
	t.Setenv("FAKE_STARTED", started)
	partsDir, out := muxInputs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelled := make(chan time.Time, 1)
	go func() {
		defer cancel()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				cancelled <- time.Now()
				return
			}
		}
	}()

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(ctx, partsDir, out, 1); err == nil {
		t.Fatal("mux succeeded though it was cancelled")
	}
	select {
	case at := <-cancelled:
		if took := time.Since(at); took > lockWait/2 {
			t.Errorf("mux held on for %v after the cancel, a resume waits %v", took, lockWait)
		}
	case <-time.After(time.Second):
		t.Fatal("the mux command was not seen to start before the mux returned")
	}
	assertPrevious(t, out)
	assertNoStage(t, filepath.Dir(out))
}

func TestHLSMuxWaitsForAChildThatWritesTheVideoAfterItsWrapperExited(t *testing.T) {
	replaceFFmpeg(t, "#!/bin/sh\nfor a; do last=$a; done\n(sleep 3; printf muxed > \"$last\") &\nexit 0\n")
	partsDir, out := muxInputs(t)

	e := &HLSEngine{SubtitleURL: "sub.srt"}
	if err := e.muxWithFFmpeg(context.Background(), partsDir, out, 1); err != nil {
		t.Fatalf("mux = %v, want it to wait for the video", err)
	}
	assertOutput(t, out, "muxed")
	assertNoStage(t, filepath.Dir(out))
}
