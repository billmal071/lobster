package dlmanager

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

func TestQueueRefusesADestinationAnotherDownloadOwns(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	out := filepath.Join(dir, "Movie.mkv")
	first, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.Queue(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: out})
	var owned *store.DestinationOwnedError
	if !errors.As(err, &owned) || owned.OwnerID != first {
		t.Fatalf("second Queue = %v, want DestinationOwnedError naming #%d", err, first)
	}
}

func waitForStatus(t *testing.T, mgr *Manager, id int, status string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case p := <-mgr.Progress():
			if p.DownloadID == id && p.Status == status {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for #%d to be %s", id, status)
		}
	}
}

func TestRetriedHTTPDownloadResumesFromItsOwnStaging(t *testing.T) {
	data := make([]byte, 8*1024)
	rand.Read(data)
	var calls atomic.Int32
	var resumedFrom atomic.Value
	resumedFrom.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.Write(data[:1000])
			return
		}
		var start int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &start)
		resumedFrom.Store(r.Header.Get("Range"))
		w.Header().Set("Content-Length", fmt.Sprint(len(data)-start))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[start:])
	}))
	defer srv.Close()

	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mgr := New(s, &engine.HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1},
		&engine.HLSEngine{Client: srv.Client(), Store: s, RetryDelay: time.Millisecond}, 1, 0)
	mgr.SetPollRate(10 * time.Millisecond)
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		return &StreamResult{URL: srv.URL, StreamType: "http"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mgr.wg.Wait() }()
	mgr.Start(ctx)

	out := filepath.Join(t.TempDir(), "Movie.mkv")
	id, err := mgr.Queue(&store.Download{Title: "M", MediaTitle: "M", MediaType: "movie", StreamURL: srv.URL, StreamType: "http", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, mgr, id, "failed")
	if _, err := os.Stat(filepath.Join(engine.StagingDir(out, mgr.job(id)), "download.part")); err != nil {
		t.Fatalf("failed download left no partial in its staging: %v", err)
	}

	if err := s.UpdateProgress(id, 1000, 0); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Retry(id); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, mgr, id, "completed")
	if got := resumedFrom.Load().(string); got != "bytes=1000-" {
		t.Fatalf("retry Range = %q, want bytes=1000-", got)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, data) {
		t.Fatal("output does not match the stream")
	}
	if _, err := os.Stat(engine.StagingDir(out, mgr.job(id))); !os.IsNotExist(err) {
		t.Fatalf("staging left after completion: %v", err)
	}
}

func TestRemoveDeletesOnlyTheRemovedJobsStaging(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	out := filepath.Join(dir, "Movie.mkv")
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	other, err := mgr.Queue(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: filepath.Join(dir, "Other.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(engine.StagingDir(out, mgr.job(id)), "download.part")
	sibling := filepath.Join(engine.StagingDir(out, mgr.job(other)), "download.part")
	for _, p := range []string{mine, sibling} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("partial"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if err := mgr.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(engine.StagingDir(out, mgr.job(id))); !os.IsNotExist(err) {
		t.Fatalf("removed job's staging still exists (err %v)", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("other job's staging was touched: %v", err)
	}
}

func TestRemoveOfAJobWithNothingStagedSucceeds(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: filepath.Join(dir, "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("Remove = %v", err)
	}
	if list, _ := mgr.Store().ListDownloads(); len(list) != 0 {
		t.Fatalf("rows = %d, want the download removed", len(list))
	}
}

func TestRemoveKeepsTheDownloadWhenItsStagingCannotBeDeleted(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	mgr, _, dir := setupTestManager(t, nil)
	out := filepath.Join(dir, "Movie.mkv")
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	staged := engine.StagingDir(out, mgr.job(id))
	if err := os.MkdirAll(staged, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "download.part"), []byte("partial"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staged, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(staged, 0755) })

	if err := mgr.Remove(id); err == nil {
		t.Fatal("Remove succeeded while the staging folder could not be deleted")
	}
	if _, err := mgr.Store().GetDownload(id); err != nil {
		t.Fatalf("download gone before its staging was deleted: %v", err)
	}

	if err := os.Chmod(staged, 0755); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("staging still exists after the retried Remove (err %v)", err)
	}
}
