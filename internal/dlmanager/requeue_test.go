package dlmanager

import (
	"errors"
	"path/filepath"
	"testing"

	"lobster/internal/dlmanager/store"
)

func TestACompletedDownloadCannotBeReopenedOverADestinationAnotherDownloadOwns(t *testing.T) {
	for name, reopen := range map[string]func(m *Manager, id int) error{
		"cancel": (*Manager).Cancel,
		"pause":  (*Manager).Pause,
		"resume": (*Manager).Resume,
		"retry":  (*Manager).Retry,
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			path := filepath.Join(dir, "Movie.mkv")
			download := func() *store.Download {
				return &store.Download{Title: "Movie", MediaTitle: "Movie", MediaType: "movie", OutputPath: path, Status: "queued", StreamType: "http"}
			}
			done, err := mgr.Queue(download())
			if err != nil {
				t.Fatal(err)
			}
			if err := mgr.store.UpdateStatus(done, "completed", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := mgr.Queue(download()); err != nil {
				t.Fatal(err)
			}

			if err := reopen(mgr, done); !errors.Is(err, store.ErrDestinationOwned) {
				t.Fatalf("%s: err = %v, want ErrDestinationOwned", name, err)
			}
			for _, requeue := range []func(int) error{mgr.Retry, mgr.Resume} {
				if err := requeue(done); !errors.Is(err, store.ErrDestinationOwned) {
					t.Fatalf("requeue after %s: err = %v, want ErrDestinationOwned", name, err)
				}
			}

			all, err := mgr.store.ListDownloads()
			if err != nil {
				t.Fatal(err)
			}
			unfinished := 0
			for _, d := range all {
				if d.OutputPath == path && d.Status != "completed" {
					unfinished++
				}
			}
			if unfinished != 1 {
				t.Fatalf("unfinished downloads on %s = %d, want 1", path, unfinished)
			}
		})
	}
}
