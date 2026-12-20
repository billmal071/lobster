package dlmanager

import (
	"context"
	"database/sql"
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

func TestRemoveDuringAnOutcomeCommitWaitsForItAndDeletesTheRow(t *testing.T) {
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
	mgr.removeWait = 100 * time.Millisecond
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
	time.Sleep(50 * time.Millisecond)

	removed := make(chan error, 1)
	go func() { removed <- mgr.Remove(id) }()
	var removeErr error
	returned := false
	select {
	case removeErr = <-removed:
		returned = true
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if !returned {
		removeErr = <-removed
	}
	waitFor(t, done, "the attempt")

	if removeErr != nil {
		d, _ := s.GetDownload(id)
		t.Fatalf("Remove = %v; row afterwards = %+v", removeErr, d)
	}
	if _, err := s.GetDownload(id); err == nil {
		t.Fatal("Remove returned nil but the row is still there")
	}
}
