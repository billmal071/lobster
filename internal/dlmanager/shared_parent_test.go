package dlmanager

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

func managerOn(t *testing.T, client *http.Client) *Manager {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return New(s, &engine.HTTPEngine{Client: client, RetryDelay: time.Millisecond, MaxRetries: 1}, &engine.HLSEngine{Client: client, Store: s}, 1, 0)
}

func queued(t *testing.T, mgr *Manager, url, out string) *store.Download {
	t.Helper()
	id, err := mgr.Queue(&store.Download{Title: filepath.Base(out), MediaTitle: "M", MediaType: "movie", StreamURL: url, StreamType: "http", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	d, err := mgr.Store().GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTwoQueuesSharingAnOutputFolderNeverShareAPartial(t *testing.T) {
	dir := t.TempDir()
	bPrefix := bytes.Repeat([]byte("B"), 1000)
	shortB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		w.Write(bPrefix)
	}))
	defer shortB.Close()
	aData := bytes.Repeat([]byte("a"), 4096)
	fullA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
		if start > 0 {
			w.Header().Set("Content-Length", fmt.Sprint(len(aData)-start))
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write(aData[start:])
	}))
	defer fullA.Close()

	queueB := managerOn(t, shortB.Client())
	b := queued(t, queueB, shortB.URL, filepath.Join(dir, "B.mp4"))
	if err := queueB.downloadHTTP(context.Background(), b); err == nil {
		t.Fatal("expected the short body to fail")
	}

	queueA := managerOn(t, fullA.Client())
	a := queued(t, queueA, fullA.URL, filepath.Join(dir, "A.mp4"))
	if a.ID != b.ID {
		t.Fatalf("ids %d and %d; the test needs both queues to use the same id", a.ID, b.ID)
	}
	a.DoneBytes = 1000
	if err := queueA.downloadHTTP(context.Background(), a); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(a.OutputPath)
	if !bytes.Equal(got, aData) {
		t.Fatalf("A.mp4 starts %q, want only A's bytes", got[:8])
	}
	var bKept bool
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if data, _ := os.ReadFile(p); bytes.Equal(data, bPrefix) {
				bKept = true
			}
		}
		return nil
	})
	if !bKept {
		t.Fatal("B's partial was consumed or deleted by A's download")
	}
}
