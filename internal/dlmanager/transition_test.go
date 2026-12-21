package dlmanager

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"lobster/internal/dlmanager/store"
)

func queueAt(t *testing.T, mgr *Manager, title, out string) int {
	t.Helper()
	id, err := mgr.Queue(&store.Download{Title: title, MediaTitle: title, MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func requireStatus(t *testing.T, mgr *Manager, id int, want string) {
	t.Helper()
	d, err := mgr.Store().GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != want {
		t.Fatalf("#%d status = %q, want %q", id, d.Status, want)
	}
}

func TestCancelThenRetryOfACompletedDownloadCannotRequeueAnOwnedDestination(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	out := filepath.Join(dir, "Movie.mkv")
	a := queueAt(t, mgr, "A", out)
	if err := mgr.Store().UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}
	b := queueAt(t, mgr, "B", out)

	mgr.Cancel(a)
	mgr.Retry(a)

	requireStatus(t, mgr, a, "completed")
	requireStatus(t, mgr, b, "queued")
}

func TestCancelOfACompletedDownloadLeavesItCompleted(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
	if err := mgr.Store().UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Cancel(a); !errors.Is(err, store.ErrNotActive) {
		t.Fatalf("Cancel of a completed download = %v, want ErrNotActive", err)
	}
	requireStatus(t, mgr, a, "completed")
}

func TestCancelOfAFailedDownloadKeepsItsError(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
	if err := mgr.Store().UpdateStatus(a, "failed", "network down"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Cancel(a); !errors.Is(err, store.ErrNotActive) {
		t.Fatalf("Cancel of a failed download = %v, want ErrNotActive", err)
	}
	d, _ := mgr.Store().GetDownload(a)
	if d.Error != "network down" {
		t.Fatalf("error = %q, want the original failure kept", d.Error)
	}
}

func TestCancelOfAnActiveDownloadMarksItFailed(t *testing.T) {
	for _, status := range []string{"queued", "downloading", "paused", "pending"} {
		t.Run(status, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
			if err := mgr.Store().UpdateStatus(a, status, ""); err != nil {
				t.Fatal(err)
			}
			if err := mgr.Cancel(a); err != nil {
				t.Fatal(err)
			}
			requireStatus(t, mgr, a, "failed")
		})
	}
}

func TestCancelOfAMissingDownloadFails(t *testing.T) {
	mgr, _, _ := setupTestManager(t, nil)
	if err := mgr.Cancel(42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Cancel(42) = %v, want ErrNotFound", err)
	}
}

func TestRetryOfAFailedDownloadWithAFreeDestinationRequeuesIt(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
	if err := mgr.Store().UpdateStreamInfo(a, "http://old", "http", "ref", "ua"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Store().UpdateStatus(a, "failed", "boom"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Retry(a); err != nil {
		t.Fatal(err)
	}
	d, _ := mgr.Store().GetDownload(a)
	if d.Status != "queued" || d.Error != "" || d.StreamURL != "" || d.StreamType != "" || d.Referer != "" || d.UserAgent != "" {
		t.Fatalf("after Retry = %+v, want queued with the stream cleared", d)
	}
}

func TestRetryWhileAnotherUnfinishedDownloadOwnsTheDestinationIsRefused(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "queue.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mgr := New(s, nil, nil, 1, 0)
	out := filepath.Join(dir, "Movie.mkv")
	a := queueAt(t, mgr, "A", out)
	if err := s.UpdateStreamInfo(a, "http://old", "http", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}
	b := queueAt(t, mgr, "B", out)
	legacy, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.Exec(`UPDATE downloads SET status = 'failed', error = 'cancelled by user' WHERE id = ?`, a); err != nil {
		t.Fatal(err)
	}

	err = mgr.Retry(a)
	var owned *store.DestinationOwnedError
	if !errors.As(err, &owned) || owned.OwnerID != b {
		t.Fatalf("Retry = %v, want DestinationOwnedError naming #%d", err, b)
	}
	d, _ := mgr.Store().GetDownload(a)
	if d.Status != "failed" || d.StreamURL != "http://old" {
		t.Fatalf("refused Retry changed the row: %+v", d)
	}
}

func TestRetryOfADownloadThatHasNotFailedIsRefused(t *testing.T) {
	for _, status := range []string{"queued", "downloading", "paused", "completed"} {
		t.Run(status, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
			if err := mgr.Store().UpdateStatus(a, status, ""); err != nil {
				t.Fatal(err)
			}
			if err := mgr.Retry(a); !errors.Is(err, store.ErrNotFailed) {
				t.Fatalf("Retry = %v, want ErrNotFailed", err)
			}
			requireStatus(t, mgr, a, status)
		})
	}
}

func TestRetryOfAMissingDownloadFails(t *testing.T) {
	mgr, _, _ := setupTestManager(t, nil)
	if err := mgr.Retry(42); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Retry(42) = %v, want ErrNotFound", err)
	}
}

func TestPauseThenResumeOfACompletedDownloadCannotRequeueAnOwnedDestination(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	out := filepath.Join(dir, "Movie.mkv")
	a := queueAt(t, mgr, "A", out)
	if err := mgr.Store().UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}
	queueAt(t, mgr, "B", out)

	if err := mgr.Pause(a); !errors.Is(err, store.ErrNotActive) {
		t.Fatalf("Pause of a completed download = %v, want ErrNotActive", err)
	}
	if err := mgr.Resume(a); !errors.Is(err, store.ErrNotPaused) {
		t.Fatalf("Resume of a completed download = %v, want ErrNotPaused", err)
	}
	requireStatus(t, mgr, a, "completed")
}

func TestPauseOfAFailedDownloadLeavesItFailed(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
	if err := mgr.Store().UpdateStatus(a, "failed", "boom"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Pause(a); !errors.Is(err, store.ErrNotActive) {
		t.Fatalf("Pause of a failed download = %v, want ErrNotActive", err)
	}
	requireStatus(t, mgr, a, "failed")
}

func TestPauseAndResumeOfAnActiveDownload(t *testing.T) {
	for _, status := range []string{"queued", "downloading"} {
		t.Run(status, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			a := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
			if err := mgr.Store().UpdateStatus(a, status, ""); err != nil {
				t.Fatal(err)
			}
			if err := mgr.Pause(a); err != nil {
				t.Fatal(err)
			}
			requireStatus(t, mgr, a, "paused")
			if err := mgr.Resume(a); err != nil {
				t.Fatal(err)
			}
			requireStatus(t, mgr, a, "queued")
		})
	}
}
