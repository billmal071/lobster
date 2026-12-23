package dlmanager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

type oneGatedPath struct {
	gate *gatedEngine
	path string
}

func (e *oneGatedPath) Download(ctx context.Context, url, out string, hdr engine.Headers, fn engine.ProgressFunc) error {
	if out == e.path {
		return e.gate.Download(ctx, url, out, hdr, fn)
	}
	return nil
}

func (e *oneGatedPath) Resume(ctx context.Context, url, out string, hdr engine.Headers, fn engine.ProgressFunc) error {
	return e.Download(ctx, url, out, hdr, fn)
}

func (e *oneGatedPath) Type() string { return "http" }

type stoppingHolder struct {
	mgr        *Manager
	dir        string
	holder     int
	holderPath string
	requeued   int
	done       chan struct{}
	release    func()
}

func queueStream(t *testing.T, mgr *Manager, title, path string) int {
	t.Helper()
	id, err := mgr.Queue(&store.Download{Title: title, MediaTitle: title, MediaType: "movie", StreamURL: "http://stream", StreamType: "http", OutputPath: path})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func startStoppingHolder(t *testing.T, requeuedStatus string) stoppingHolder {
	t.Helper()
	mgr, _, dir := setupTestManager(t, nil)
	mgr.ctx = context.Background()
	real := filepath.Join(dir, "real")
	eng := &oneGatedPath{gate: newGatedEngine(nil), path: filepath.Join(real, "Movie.mkv")}
	mgr.httpEngine = eng

	b := queueStream(t, mgr, "B", filepath.Join(dir, "lib", "Movie.mkv"))
	if err := mgr.Store().UpdateStatus(b, requeuedStatus, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	a := queueStream(t, mgr, "A", eng.path)
	if err := os.Symlink(real, filepath.Join(dir, "lib")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var once sync.Once
	release := func() { once.Do(func() { close(eng.gate.release) }) }
	t.Cleanup(release)
	claimed, err := mgr.Store().ClaimNextQueued()
	if err != nil || claimed == nil || claimed.ID != a {
		t.Fatalf("claim = %+v, %v; want #%d", claimed, err, a)
	}
	done := run(mgr, claimed)
	waitFor(t, eng.gate.entered, "the engine")
	if err := mgr.Cancel(a); err != nil {
		t.Fatal(err)
	}
	return stoppingHolder{mgr: mgr, dir: dir, holder: a, holderPath: eng.path, requeued: b, done: done, release: release}
}

func requireRefusedFor(t *testing.T, err error, holder int) {
	t.Helper()
	var owned *store.DestinationOwnedError
	if !errors.As(err, &owned) || owned.OwnerID != holder {
		t.Fatalf("requeue while #%d is still stopping = %v, want it refused naming #%d", holder, err, holder)
	}
}

func TestARequeueCannotTakeTheFileOfACancelledDownloadThatIsStillStopping(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		requeue func(m *Manager, id int) error
	}{
		"retry":  {"failed", (*Manager).Retry},
		"resume": {"paused", (*Manager).Resume},
	} {
		t.Run(name, func(t *testing.T) {
			h := startStoppingHolder(t, tc.status)

			requireRefusedFor(t, tc.requeue(h.mgr, h.requeued), h.holder)
			requireStatus(t, h.mgr, h.requeued, tc.status)
			if _, err := h.mgr.Queue(&store.Download{Title: "C", MediaTitle: "C", MediaType: "movie", OutputPath: h.holderPath}); !errors.Is(err, store.ErrDestinationOwned) {
				t.Fatalf("queue at the stopping download's file = %v, want ErrDestinationOwned", err)
			}

			h.release()
			waitFor(t, h.done, "the cancelled attempt")
			if err := tc.requeue(h.mgr, h.requeued); err != nil {
				t.Fatalf("requeue once #%d has stopped = %v", h.holder, err)
			}
			requireStatus(t, h.mgr, h.requeued, "queued")
		})
	}
}

func TestARefusedRequeueReadsRunningAttemptsWhileOthersFinish(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		requeue func(m *Manager, id int) error
	}{
		"retry":  {"failed", (*Manager).Retry},
		"resume": {"paused", (*Manager).Resume},
	} {
		t.Run(name, func(t *testing.T) {
			h := startStoppingHolder(t, tc.status)
			finishing := make(chan struct{})
			go func() {
				defer close(finishing)
				var runs []chan struct{}
				for i := range 40 {
					queueStream(t, h.mgr, "X", filepath.Join(h.dir, "x", string(rune('a'+i%26))+string(rune('a'+i/26))+".mkv"))
					claimed, err := h.mgr.Store().ClaimNextQueued()
					if err != nil || claimed == nil {
						t.Errorf("claim = %+v, %v", claimed, err)
						return
					}
					runs = append(runs, run(h.mgr, claimed))
				}
				for _, r := range runs {
					<-r
				}
			}()
			for range 200 {
				requireRefusedFor(t, tc.requeue(h.mgr, h.requeued), h.holder)
			}
			waitFor(t, finishing, "the other attempts")
		})
	}
}

func TestARequeueResolvesThePathWithoutHoldingTheManagerLock(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		requeue func(m *Manager, id int) error
	}{
		"retry":  {"failed", (*Manager).Retry},
		"resume": {"paused", (*Manager).Resume},
	} {
		t.Run(name, func(t *testing.T) {
			mgr, _, dir := setupTestManager(t, nil)
			id := queueStream(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
			if err := mgr.Store().UpdateStatus(id, tc.status, ""); err != nil {
				t.Fatal(err)
			}
			resolved := false
			mgr.resolveDestination = func(id int) (store.Destination, error) {
				resolved = true
				if !mgr.mu.TryLock() {
					t.Error("the path was resolved while the manager lock was held")
				} else {
					mgr.mu.Unlock()
				}
				return mgr.Store().ResolveDestination(id)
			}
			if err := tc.requeue(mgr, id); err != nil {
				t.Fatal(err)
			}
			if !resolved {
				t.Fatal("the requeue did not resolve the path through the manager")
			}
			requireStatus(t, mgr, id, "queued")
		})
	}
}
