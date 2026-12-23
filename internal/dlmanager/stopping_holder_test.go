package dlmanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"lobster/internal/dlmanager/store"
)

func TestARequeueCannotTakeTheFileOfACancelledDownloadThatIsStillStopping(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		requeue func(m *Manager, id int) error
	}{
		"retry":  {"failed", (*Manager).Retry},
		"resume": {"paused", (*Manager).Resume},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			mgr.ctx = context.Background()
			eng := newGatedEngine(nil)
			mgr.httpEngine = eng
			queue := func(title, path string) int {
				t.Helper()
				id, err := mgr.Queue(&store.Download{Title: title, MediaTitle: title, MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: path})
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			b := queue("B", filepath.Join(dir, "lib", "Movie.mkv"))
			if err := mgr.Store().UpdateStatus(b, tc.status, ""); err != nil {
				t.Fatal(err)
			}
			real := filepath.Join(dir, "real")
			if err := os.Mkdir(real, 0o755); err != nil {
				t.Fatal(err)
			}
			a := queue("A", filepath.Join(real, "Movie.mkv"))
			if err := os.Symlink(real, filepath.Join(dir, "lib")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			var release sync.Once
			t.Cleanup(func() { release.Do(func() { close(eng.release) }) })
			claimed, err := mgr.Store().ClaimNextQueued()
			if err != nil || claimed == nil || claimed.ID != a {
				t.Fatalf("claim = %+v, %v; want #%d", claimed, err, a)
			}
			done := run(mgr, claimed)
			waitFor(t, eng.entered, "the engine")
			if err := mgr.Cancel(a); err != nil {
				t.Fatal(err)
			}

			err = tc.requeue(mgr, b)
			var owned *store.DestinationOwnedError
			if !errors.As(err, &owned) || owned.OwnerID != a {
				t.Fatalf("requeue while #%d is still stopping = %v, want it refused naming #%d", a, err, a)
			}
			requireStatus(t, mgr, b, tc.status)
			if _, err := mgr.Queue(&store.Download{Title: "C", MediaTitle: "C", MediaType: "movie", OutputPath: filepath.Join(real, "Movie.mkv")}); !errors.Is(err, store.ErrDestinationOwned) {
				t.Fatalf("queue at the stopping download's file = %v, want ErrDestinationOwned", err)
			}

			release.Do(func() { close(eng.release) })
			waitFor(t, done, "the cancelled attempt")
			if err := tc.requeue(mgr, b); err != nil {
				t.Fatalf("requeue once #%d has stopped = %v", a, err)
			}
			requireStatus(t, mgr, b, "queued")
		})
	}
}
