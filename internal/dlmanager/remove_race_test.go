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

func waitFor(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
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
	return id, run(mgr, claimed)
}

func run(mgr *Manager, dl *store.Download) chan struct{} {
	finished := make(chan struct{})
	go func() {
		mgr.processDownload(dl)
		close(finished)
	}()
	return finished
}

func removeOnceStopped(t *testing.T, mgr *Manager, id int) <-chan error {
	t.Helper()
	mgr.mu.Lock()
	job := mgr.active[id]
	mgr.mu.Unlock()
	if job == nil {
		t.Fatalf("download %d has no running attempt", id)
	}
	removed := make(chan error, 1)
	go func() { removed <- mgr.Remove(id) }()
	waitUntil(t, "Remove to stop the attempt", job.stopped.Load)
	return removed
}

func TestRemoveWaitsForTheRunningWorkerToStop(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("OLD"))
	mgr.ctx = context.Background()
	gate := blockResolver(mgr, srv.URL)
	out := filepath.Join(dir, "Movie.mkv")
	id, finished := startClaimed(t, mgr, out)
	<-gate.entered

	removed := removeOnceStopped(t, mgr, id)
	select {
	case err := <-removed:
		t.Fatalf("Remove returned %v while the worker was still running", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(gate.release)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	waitFor(t, finished, "the worker after Remove returned")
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
	waitFor(t, finished, "the worker")
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	requireNoFile(t, out)
}

type twoAttempts struct {
	firstEntered chan struct{}
	release      chan struct{}
	later        atomic.Int32
}

func resolveTwice(mgr *Manager, url string) *twoAttempts {
	r := &twoAttempts{firstEntered: make(chan struct{}), release: make(chan struct{})}
	var calls atomic.Int32
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		if calls.Add(1) == 1 {
			close(r.firstEntered)
			<-r.release
		} else {
			r.later.Add(1)
		}
		return &StreamResult{URL: url, StreamType: "http"}, nil
	})
	return r
}

func pauseResumeAndClaim(t *testing.T, mgr *Manager, id int) *store.Download {
	t.Helper()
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
	return again
}

func TestASecondAttemptWaitsForTheCancelledOneToStop(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("NEW"))
	mgr.ctx = context.Background()
	gate := resolveTwice(mgr, srv.URL)
	out := filepath.Join(dir, "Movie.mkv")
	id, firstDone := startClaimed(t, mgr, out)
	<-gate.firstEntered

	secondDone := run(mgr, pauseResumeAndClaim(t, mgr, id))
	time.Sleep(50 * time.Millisecond)
	if gate.later.Load() != 0 {
		t.Fatal("second attempt started while the cancelled one was still running")
	}
	close(gate.release)
	waitFor(t, firstDone, "the first attempt")
	waitFor(t, secondDone, "the second attempt")
	if got, _ := os.ReadFile(out); string(got) != "NEW" {
		t.Fatalf("output = %q, want the second attempt's download", got)
	}
}

func TestPauseStopsAnAttemptWaitingForTheLastOne(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("NEW"))
	mgr.ctx = context.Background()
	gate := resolveTwice(mgr, srv.URL)
	out := filepath.Join(dir, "Movie.mkv")
	id, firstDone := startClaimed(t, mgr, out)
	<-gate.firstEntered

	secondDone := run(mgr, pauseResumeAndClaim(t, mgr, id))
	time.Sleep(50 * time.Millisecond)
	if err := mgr.Pause(id); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	waitFor(t, firstDone, "the first attempt")
	waitFor(t, secondDone, "the second attempt")

	if n := gate.later.Load(); n != 0 {
		t.Fatalf("paused attempt resolved its stream %d time(s)", n)
	}
	requireStatus(t, mgr, id, "paused")
}

func TestRemoveWaitsForTheAttemptThatFollowedAStoppedOne(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("NEW"))
	mgr.ctx = context.Background()
	first, second := blockingResolve{make(chan struct{}), make(chan struct{})}, blockingResolve{make(chan struct{}), make(chan struct{})}
	var calls atomic.Int32
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		gate := first
		if calls.Add(1) > 1 {
			gate = second
		}
		close(gate.entered)
		<-gate.release
		return &StreamResult{URL: srv.URL, StreamType: "http"}, nil
	})
	out := filepath.Join(dir, "Movie.mkv")
	id, firstDone := startClaimed(t, mgr, out)
	<-first.entered
	secondDone := run(mgr, pauseResumeAndClaim(t, mgr, id))
	close(first.release)
	waitFor(t, firstDone, "the first attempt")
	waitFor(t, second.entered, "the second attempt to start")

	removed := removeOnceStopped(t, mgr, id)
	select {
	case err := <-removed:
		t.Fatalf("Remove returned %v while the second attempt was still running", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(second.release)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	waitFor(t, secondDone, "the second attempt")
	if _, err := mgr.Store().GetDownload(id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row after Remove: %v, want ErrNotFound", err)
	}
}
