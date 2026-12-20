package dlmanager

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"lobster/internal/dlmanager/store"
)

func shutdownable(mgr *Manager) {
	mgr.ctx, mgr.cancel = context.WithCancel(context.Background())
}

func TestShutdownDuringResolutionLeavesTheDownloadPaused(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	shutdownable(mgr)
	gate := failingResolver(mgr)
	id, done := startClaimed(t, mgr, filepath.Join(dir, "Movie.mkv"))
	<-gate.entered
	mgr.cancel()
	close(gate.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "paused")
}

func TestShutdownDuringADownloadLeavesItPaused(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	shutdownable(mgr)
	eng := newGatedEngine(context.Canceled)
	mgr.httpEngine = eng
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: filepath.Join(dir, "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	done := run(mgr, claimed)
	waitFor(t, eng.entered, "the engine")
	mgr.cancel()
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "paused")
}

func TestShutdownAfterCancelLeavesTheDownloadCancelled(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	shutdownable(mgr)
	gate := failingResolver(mgr)
	id, done := startClaimed(t, mgr, filepath.Join(dir, "Movie.mkv"))
	<-gate.entered
	if err := mgr.Cancel(id); err != nil {
		t.Fatal(err)
	}
	mgr.cancel()
	close(gate.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "failed")
}

func TestARemovedClaimWhoseCheckHitsAStoreErrorDoesNotStart(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	mgr.ctx = context.Background()
	eng := newGatedEngine(nil)
	mgr.httpEngine = eng
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: filepath.Join(dir, "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := mgr.Remove(id); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Store().Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, run(mgr, claimed), "the attempt")
	select {
	case <-eng.entered:
		t.Fatal("a removed download reached the engine")
	default:
	}
}

func TestRemoveDoesNotReturnWhileAnOutcomeCommitIsInFlight(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "queue.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	eng := newGatedEngine(nil)
	mgr := New(s, eng, nil, 1, 0)
	mgr.ctx = context.Background()
	mgr.removeWait = 200 * time.Millisecond
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: filepath.Join(dir, "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNextQueued()
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	done := run(mgr, claimed)
	waitFor(t, eng.entered, "the engine")

	other, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	close(eng.release)
	time.Sleep(200 * time.Millisecond)

	removed := make(chan error, 1)
	go func() { removed <- mgr.Remove(id) }()
	select {
	case err := <-removed:
		conn.ExecContext(context.Background(), "ROLLBACK")
		<-done
		d, _ := s.GetDownload(id)
		t.Fatalf("Remove = %v while the outcome commit was in flight; the row then became %q", err, d.Status)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, done, "the attempt")
	err = <-removed
	if errors.Is(err, ErrStillStopping) {
		err = mgr.Remove(id)
	}
	if err != nil {
		t.Fatalf("Remove = %v", err)
	}
	requireDeleted(t, mgr, id)
}

func requireDeleted(t *testing.T, mgr *Manager, id int) {
	t.Helper()
	if _, err := mgr.Store().GetDownload(id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row after Remove: %v, want ErrNotFound", err)
	}
}

func startShutdownableGated(t *testing.T, result error) (*Manager, *gatedEngine, int, chan struct{}) {
	t.Helper()
	mgr, _, dir := setupTestManager(t, nil)
	shutdownable(mgr)
	eng := newGatedEngine(result)
	mgr.httpEngine = eng
	id, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: filepath.Join(dir, "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	done := run(mgr, claimed)
	waitFor(t, eng.entered, "the engine")
	return mgr, eng, id, done
}

func TestShutdownAfterTheEngineSucceededRecordsTheDownloadCompleted(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	mgr.cancel()
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "completed")
}

func TestShutdownAfterARemoveStoppedASucceededDownloadStillDeletesIt(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	mgr.mu.Lock()
	job := mgr.active[id]
	mgr.mu.Unlock()
	removed := make(chan error, 1)
	go func() { removed <- mgr.Remove(id) }()
	waitUntil(t, "Remove to stop the attempt", job.stopped.Load)
	mgr.cancel()
	close(eng.release)
	waitFor(t, done, "the attempt")
	if err := <-removed; err != nil {
		t.Fatalf("Remove = %v", err)
	}
	requireDeleted(t, mgr, id)
}

func timeOutRemove(t *testing.T, mgr *Manager, id int) {
	t.Helper()
	mgr.removeWait = 50 * time.Millisecond
	if err := mgr.Remove(id); !errors.Is(err, ErrStillStopping) {
		t.Fatalf("Remove = %v, want ErrStillStopping", err)
	}
}

func TestASucceededRunOfATimedOutRemoveDoesNotComplete(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	timeOutRemove(t, mgr, id)
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "downloading")
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	requireDeleted(t, mgr, id)
}

func TestASucceededRunOfARemoveThatTimedOutDuringShutdownIsParkedNotCompleted(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	mgr.cancel()
	timeOutRemove(t, mgr, id)
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "paused")
}

func TestAFailedRunOfATimedOutRemoveIsNotParkedWithoutAShutdown(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, context.Canceled)
	timeOutRemove(t, mgr, id)
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "downloading")
}

func TestShutdownWhileASecondAttemptWaitsForTheFirstLeavesTheDownloadPaused(t *testing.T) {
	mgr, eng, id, first := startShutdownableGated(t, nil)
	mgr.mu.Lock()
	firstJob := mgr.active[id]
	mgr.mu.Unlock()
	second := run(mgr, pauseResumeAndClaim(t, mgr, id))
	waitUntil(t, "the second attempt to register", func() bool {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.active[id] != firstJob
	})
	mgr.cancel()
	close(eng.release)
	waitFor(t, first, "the first attempt")
	waitFor(t, second, "the second attempt")
	requireStatus(t, mgr, id, "paused")
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
