package dlmanager

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

type gatedEngine struct {
	entered chan struct{}
	release chan struct{}
	result  error
}

func newGatedEngine(result error) *gatedEngine {
	return &gatedEngine{entered: make(chan struct{}), release: make(chan struct{}), result: result}
}

func (g *gatedEngine) Download(context.Context, string, string, engine.Headers, engine.ProgressFunc) error {
	close(g.entered)
	<-g.release
	return g.result
}

func (g *gatedEngine) Resume(ctx context.Context, url, out string, hdr engine.Headers, fn engine.ProgressFunc) error {
	return g.Download(ctx, url, out, hdr, fn)
}

func (g *gatedEngine) Type() string { return "http" }

func startGated(t *testing.T, result error) (*Manager, *gatedEngine, int, chan struct{}) {
	t.Helper()
	mgr, _, dir := setupTestManager(t, nil)
	mgr.ctx = context.Background()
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

func TestALateCompletionOfAPausedAttemptLeavesItPaused(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	if err := mgr.Pause(id); err != nil {
		t.Fatal(err)
	}
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "paused")
}

func TestALateFailureOfAPausedAttemptLeavesItPaused(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	mgr.ctx = context.Background()
	gate := failingResolver(mgr)
	id, done := startClaimed(t, mgr, filepath.Join(dir, "Movie.mkv"))
	<-gate.entered
	if err := mgr.Pause(id); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "paused")
}

func TestALateCompletionOfAStoppedAttemptLeavesTheNextAttemptsRow(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	pauseResumeAndClaim(t, mgr, id)
	close(eng.release)
	waitFor(t, done, "the first attempt")
	requireStatus(t, mgr, id, "downloading")
}

func failingResolver(mgr *Manager) blockingResolve {
	r := blockingResolve{entered: make(chan struct{}), release: make(chan struct{})}
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		close(r.entered)
		<-r.release
		return nil, errors.New("provider down")
	})
	return r
}

func TestALateFailureOfAStoppedAttemptLeavesTheNextAttemptsRow(t *testing.T) {
	mgr, _, dir := setupTestManager(t, nil)
	mgr.ctx = context.Background()
	gate := failingResolver(mgr)
	id, done := startClaimed(t, mgr, filepath.Join(dir, "Movie.mkv"))
	<-gate.entered
	pauseResumeAndClaim(t, mgr, id)
	close(gate.release)
	waitFor(t, done, "the first attempt")
	d, err := mgr.Store().GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != "downloading" || d.Error != "" {
		t.Fatalf("row = %s %q, want the second attempt's downloading", d.Status, d.Error)
	}
}

func TestAClaimOvertakenByALaterClaimDoesNotStart(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("NEW"))
	mgr.ctx = context.Background()
	var calls atomic.Int32
	mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
		calls.Add(1)
		return &StreamResult{URL: srv.URL, StreamType: "http"}, nil
	})
	id := queueAt(t, mgr, "A", filepath.Join(dir, "Movie.mkv"))
	stale, err := mgr.Store().ClaimNextQueued()
	if err != nil || stale == nil {
		t.Fatalf("claim = %+v, %v", stale, err)
	}
	pauseResumeAndClaim(t, mgr, id)

	mgr.processDownload(stale)

	if n := calls.Load(); n != 0 {
		t.Fatalf("overtaken claim resolved its stream %d time(s)", n)
	}
	requireStatus(t, mgr, id, "downloading")
}

func TestAClaimStoppedBeforeItsWorkerStartsDoesNotStart(t *testing.T) {
	for _, stop := range []string{"pause", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			mgr, srv, dir := setupTestManager(t, []byte("NEW"))
			mgr.ctx = context.Background()
			var calls atomic.Int32
			mgr.SetResolver(func(ResolveRequest) (*StreamResult, error) {
				calls.Add(1)
				return &StreamResult{URL: srv.URL, StreamType: "http"}, nil
			})
			out := filepath.Join(dir, "Movie.mkv")
			id := queueAt(t, mgr, "A", out)
			claimed, err := mgr.Store().ClaimNextQueued()
			if err != nil || claimed == nil {
				t.Fatalf("claim = %+v, %v", claimed, err)
			}
			if stop == "pause" {
				err = mgr.Pause(id)
			} else {
				err = mgr.Cancel(id)
			}
			if err != nil {
				t.Fatal(err)
			}

			mgr.processDownload(claimed)

			if n := calls.Load(); n != 0 {
				t.Fatalf("stopped claim resolved its stream %d time(s)", n)
			}
			requireNoFile(t, out)
		})
	}
}

func TestRetryWaitsUntilTheCancelledAttemptHasStopped(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	if err := mgr.Cancel(id); err != nil {
		t.Fatal(err)
	}

	if err := mgr.Retry(id); !errors.Is(err, ErrStillStopping) {
		t.Fatalf("Retry while the cancelled attempt runs = %v, want ErrStillStopping", err)
	}
	requireStatus(t, mgr, id, "failed")
	if again, err := mgr.Store().ClaimNextQueued(); err != nil || again != nil {
		t.Fatalf("claim after a refused Retry = %+v, %v; want nothing to claim", again, err)
	}

	close(eng.release)
	waitFor(t, done, "the cancelled attempt")
	if err := mgr.Retry(id); err != nil {
		t.Fatalf("Retry after the attempt stopped = %v", err)
	}
	requireStatus(t, mgr, id, "queued")
}

func TestALateCompletionAfterATimedOutRemoveKeepsTheDestinationOwned(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	mgr.removeWait = 10 * time.Millisecond
	if err := mgr.Remove(id); !errors.Is(err, ErrStillStopping) {
		t.Fatalf("Remove = %v, want ErrStillStopping", err)
	}
	close(eng.release)
	waitFor(t, done, "the removed attempt")

	d, err := mgr.Store().GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Queue(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: d.OutputPath}); !errors.Is(err, store.ErrDestinationOwned) {
		t.Fatalf("Queue after a timed-out Remove = %v, want ErrDestinationOwned (row %s)", err, d.Status)
	}
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
}
