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
	"testing"
	"time"

	"lobster/internal/safefile"
)

func setLockWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := lockWait
	t.Cleanup(func() { lockWait = old })
	lockWait = d
}

func eachEngine(t *testing.T, status int, run func(t *testing.T, download func(ctx context.Context, out string, progress ProgressFunc) error, requests *atomic.Int32)) {
	t.Helper()
	for _, kind := range []string{"http", "hls"} {
		t.Run(kind, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path == "/list.m3u8" {
					fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg.ts\n#EXT-X-ENDLIST\n")
					return
				}
				w.WriteHeader(status)
				fmt.Fprint(w, "video")
			}))
			t.Cleanup(srv.Close)
			var e Engine = &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
			url := srv.URL + "/video"
			if kind == "hls" {
				e = &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
				url = srv.URL + "/list.m3u8"
			}
			run(t, func(ctx context.Context, out string, progress ProgressFunc) error {
				return e.Resume(ctx, url, out, Headers{}, progress)
			}, &requests)
		})
	}
}

func holdOutput(t *testing.T, out string) *safefile.OutputLock {
	t.Helper()
	l, err := safefile.LockOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func assertOutputFree(t *testing.T, out string) {
	t.Helper()
	holdOutput(t, out).Unlock()
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".lock") {
			t.Errorf("%s is left behind", entry.Name())
		}
	}
}

func TestEnginesTouchNothingOfAnOutputAnotherDownloadHolds(t *testing.T) {
	eachEngine(t, http.StatusOK, func(t *testing.T, download func(context.Context, string, ProgressFunc) error, requests *atomic.Int32) {
		setLockWait(t, 20*time.Millisecond)
		out := filepath.Join(t.TempDir(), "out.mkv")
		defer holdOutput(t, out).Unlock()

		if err := download(context.Background(), out, nil); !errors.Is(err, safefile.ErrInUse) {
			t.Errorf("download = %v, want ErrInUse", err)
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("%d requests, want none", n)
		}
		entries, err := os.ReadDir(filepath.Dir(out))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Errorf("directory holds %v, want only the lock file", entries)
		}
	})
}

func TestEnginesWaitForADownloadThatIsStopping(t *testing.T) {
	eachEngine(t, http.StatusOK, func(t *testing.T, download func(context.Context, string, ProgressFunc) error, _ *atomic.Int32) {
		out := filepath.Join(t.TempDir(), "out.mkv")
		held := holdOutput(t, out)
		var released atomic.Bool
		time.AfterFunc(100*time.Millisecond, func() {
			released.Store(true)
			held.Unlock()
		})

		if err := download(context.Background(), out, nil); err != nil {
			t.Fatal(err)
		}
		if !released.Load() {
			t.Error("downloaded while the output was held")
		}
		assertOutput(t, out, "video")
		assertOutputFree(t, out)
	})
}

func TestEnginesStopWaitingForTheOutputWhenCancelled(t *testing.T) {
	eachEngine(t, http.StatusOK, func(t *testing.T, download func(context.Context, string, ProgressFunc) error, requests *atomic.Int32) {
		out := filepath.Join(t.TempDir(), "out.mkv")
		defer holdOutput(t, out).Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)

		if err := download(ctx, out, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("download = %v, want context.Canceled", err)
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("%d requests, want none", n)
		}
	})
}

func TestEnginesHoldTheOutputUntilTheVideoIsDownloaded(t *testing.T) {
	eachEngine(t, http.StatusOK, func(t *testing.T, download func(context.Context, string, ProgressFunc) error, _ *atomic.Int32) {
		out := filepath.Join(t.TempDir(), "out.mkv")
		reports := 0
		err := download(context.Background(), out, func(int64, int64) {
			reports++
			if l, err := safefile.LockOutput(out); !errors.Is(err, safefile.ErrInUse) {
				t.Errorf("lock during the download = %v, %v, want ErrInUse", l, err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if reports == 0 {
			t.Fatal("no progress was reported")
		}
		assertOutputFree(t, out)
	})
}

func TestEnginesReleaseTheOutputAfterAFailedDownload(t *testing.T) {
	eachEngine(t, http.StatusInternalServerError, func(t *testing.T, download func(context.Context, string, ProgressFunc) error, _ *atomic.Int32) {
		out := filepath.Join(t.TempDir(), "show", "out.mkv")
		if err := download(context.Background(), out, nil); err == nil {
			t.Fatal("download = nil, want the server's failure")
		}
		assertOutputFree(t, out)
	})
}

func TestHTTPSecondWriterDoesNotLeaveAHoleInTheFirstOnesFile(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 4096)
	half := len(data) / 2
	finishFirst := make(chan struct{})
	letFirstFinish := sync.OnceFunc(func() { close(finishFirst) })
	firstDone := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/first", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(data)-1, len(data)))
		w.Header().Set("Content-Length", fmt.Sprint(len(data)-half))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[half : half+1])
		w.(http.Flusher).Flush()
		<-finishFirst
		w.Write(data[half+1:])
	})
	mux.HandleFunc("/second", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Write(data[:1])
		w.(http.Flusher).Flush()
		<-firstDone
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer letFirstFinish()

	out := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(out+".part", data[:half], 0o644); err != nil {
		t.Fatal(err)
	}
	partSize := func() int64 {
		fi, err := os.Stat(out + ".part")
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	setLockWait(t, 20*time.Millisecond)
	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	first := make(chan error, 1)
	go func() {
		first <- e.Resume(context.Background(), srv.URL+"/first", out, Headers{}, nil)
		close(firstDone)
	}()
	waitFor("the first writer to append", func() bool { return partSize() > int64(half) })

	second := make(chan error, 1)
	go func() { second <- e.Download(context.Background(), srv.URL+"/second", out, Headers{}, nil) }()
	var secondErr error
	waitFor("the second writer to write or give up", func() bool {
		select {
		case secondErr = <-second:
			second <- secondErr
			return true
		default:
			return partSize() < int64(half)
		}
	})
	letFirstFinish()

	if err := <-first; err != nil {
		t.Fatalf("first writer = %v, want it to finish", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("first writer reported success with a corrupt file: %d of %d bytes, %d of them zero", len(got), len(data), bytes.Count(got, []byte{0}))
	}
	if err := <-second; !errors.Is(err, safefile.ErrInUse) {
		t.Errorf("second writer = %v, want ErrInUse", err)
	}
}
