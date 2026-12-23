package dlmanager

import (
	"errors"
	"path/filepath"
	"testing"

	"lobster/internal/dlmanager/store"
)

func TestACompletedDownloadCannotBeReopenedOverADestinationAnotherDownloadOwns(t *testing.T) {
	for name, tc := range map[string]struct {
		reopen func(m *Manager, id int) error
		want   error
	}{
		"cancel": {(*Manager).Cancel, store.ErrNotActive},
		"pause":  {(*Manager).Pause, store.ErrNotActive},
		"resume": {(*Manager).Resume, store.ErrNotPaused},
		"retry":  {(*Manager).Retry, store.ErrNotFailed},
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

			if err := tc.reopen(mgr, done); !errors.Is(err, tc.want) {
				t.Fatalf("%s: err = %v, want %v", name, err, tc.want)
			}
			if err := mgr.Retry(done); !errors.Is(err, store.ErrNotFailed) {
				t.Fatalf("retry after %s: err = %v, want ErrNotFailed", name, err)
			}
			if err := mgr.Resume(done); !errors.Is(err, store.ErrNotPaused) {
				t.Fatalf("resume after %s: err = %v, want ErrNotPaused", name, err)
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
