package dlmanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/dlmanager/store"
)

func requireNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		got, _ := os.ReadFile(path)
		t.Fatalf("%s exists with %q (err %v)", path, got, err)
	}
}

func TestRemoveOfAClaimedDownloadStopsItsWorkerFromWriting(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("OLD"))
	mgr.ctx = context.Background()
	out := filepath.Join(dir, "Movie.mkv")
	a, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", StreamURL: srv.URL, StreamType: "http", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil || claimed.ID != a {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}

	if err := mgr.Remove(a); err != nil {
		t.Fatal(err)
	}
	b := queueAt(t, mgr, "B", out)
	mgr.processDownload(claimed)

	requireNoFile(t, out)
	requireStatus(t, mgr, b, "queued")
}

type blockingResolve struct {
	entered chan struct{}
	release chan struct{}
}

func blockResolver(mgr *Manager, url string) blockingResolve {
	r := blockingResolve{entered: make(chan struct{}), release: make(chan struct{})}
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		close(r.entered)
		<-r.release
		return &StreamResult{URL: url, StreamType: "http"}, nil
	})
	return r
}

func startClaimed(t *testing.T, mgr *Manager, out string) (int, chan struct{}) {
	t.Helper()
	id := queueAt(t, mgr, "A", out)
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	finished := make(chan struct{})
	go func() {
		mgr.processDownload(claimed)
		close(finished)
	}()
	return id, finished
}

func TestRemoveWaitsForTheRunningWorkerToStop(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("OLD"))
	mgr.ctx = context.Background()
	gate := blockResolver(mgr, srv.URL)
	out := filepath.Join(dir, "Movie.mkv")
	id, finished := startClaimed(t, mgr, out)
	<-gate.entered

	removed := make(chan error, 1)
	go func() { removed <- mgr.Remove(id) }()
	select {
	case err := <-removed:
		t.Fatalf("Remove returned %v while the worker was still running", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(gate.release)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("worker still running after Remove returned")
	}
	requireNoFile(t, out)
	if _, err := mgr.Store().GetDownload(id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row after Remove: %v, want ErrNotFound", err)
	}
}

func TestRemoveKeepsTheDownloadWhenItsWorkerDoesNotStopInTime(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("OLD"))
	mgr.ctx = context.Background()
	mgr.removeWait = 10 * time.Millisecond
	gate := blockResolver(mgr, srv.URL)
	out := filepath.Join(dir, "Movie.mkv")
	id, finished := startClaimed(t, mgr, out)
	<-gate.entered

	if err := mgr.Remove(id); !errors.Is(err, ErrStillStopping) {
		t.Fatalf("Remove = %v, want ErrStillStopping", err)
	}
	if _, err := mgr.Store().GetDownload(id); err != nil {
		t.Fatalf("download gone while its worker still runs: %v", err)
	}
	if _, err := mgr.Queue(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: out}); !errors.Is(err, store.ErrDestinationOwned) {
		t.Fatalf("Queue while the old worker runs = %v, want ErrDestinationOwned", err)
	}

	close(gate.release)
	<-finished
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	requireNoFile(t, out)
}

func TestASecondAttemptWaitsForTheCancelledOneToStop(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("NEW"))
	mgr.ctx = context.Background()
	firstEntered, release, secondEntered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		if calls.Add(1) == 1 {
			close(firstEntered)
			<-release
		} else {
			close(secondEntered)
		}
		return &StreamResult{URL: srv.URL, StreamType: "http"}, nil
	})
	out := filepath.Join(dir, "Movie.mkv")
	id, firstDone := startClaimed(t, mgr, out)
	<-firstEntered

	if err := mgr.Pause(id); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Resume(id); err != nil {
		t.Fatal(err)
	}
	again, err := mgr.Store().ClaimNextQueued()
	if err != nil || again == nil {
		t.Fatalf("second claim = %+v, %v", again, err)
	}
	secondDone := make(chan struct{})
	go func() {
		mgr.processDownload(again)
		close(secondDone)
	}()

	select {
	case <-secondEntered:
		t.Fatal("second attempt started while the cancelled one was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-firstDone
	<-secondDone
	if got, _ := os.ReadFile(out); string(got) != "NEW" {
		t.Fatalf("output = %q, want the second attempt's download", got)
	}
}
