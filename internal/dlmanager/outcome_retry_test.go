package dlmanager

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

var errDBLocked = errors.New("database is locked")

type flakyOutcomes struct {
	failures int32
	calls    atomic.Int32
	failed   chan struct{}
}

func failOutcomes(mgr *Manager, failures int) *flakyOutcomes {
	f := &flakyOutcomes{failures: int32(failures), failed: make(chan struct{}, 16)}
	record := mgr.store.FinishAttempt
	mgr.outcomeRetryWait = time.Millisecond
	mgr.recordOutcome = func(id, attempt int, status, errMsg string) error {
		if f.calls.Add(1) <= f.failures {
			f.failed <- struct{}{}
			return errDBLocked
		}
		return record(id, attempt, status, errMsg)
	}
	return f
}

func TestACompletionWhoseRecordFailsIsRetriedUntilRecorded(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	failOutcomes(mgr, 2)
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "completed")
}

func TestAFailureWhoseRecordFailsIsRetriedSoTheDownloadCanBeRetried(t *testing.T) {
	mgr, eng, id, done := startGated(t, errors.New("connection reset"))
	failOutcomes(mgr, 2)
	close(eng.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "failed")
	if err := mgr.Retry(id); err != nil {
		t.Fatalf("Retry = %v", err)
	}
	requireStatus(t, mgr, id, "queued")
}

func TestARecordThatKeepsFailingIsTriedABoundedNumberOfTimes(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	f := failOutcomes(mgr, 1000)
	close(eng.release)
	waitFor(t, done, "the attempt")
	if got, want := f.calls.Load(), int32(mgr.outcomeRetries+1); got != want {
		t.Fatalf("record tried %d times, want %d", got, want)
	}
	requireStatus(t, mgr, id, "downloading")
}

func TestARecordRefusedBecauseTheAttemptIsOverIsNotRetried(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	f := failOutcomes(mgr, 0)
	if err := mgr.Store().CancelDownload(id); err != nil {
		t.Fatal(err)
	}
	close(eng.release)
	waitFor(t, done, "the attempt")
	if got := f.calls.Load(); got > 1 {
		t.Fatalf("record tried %d times after the attempt was over, want at most 1", got)
	}
	requireStatus(t, mgr, id, "failed")
}

type heldRetryWait struct {
	entered chan struct{}
	release chan time.Time
}

func holdRetryWait(mgr *Manager) *heldRetryWait {
	h := &heldRetryWait{entered: make(chan struct{}, 16), release: make(chan time.Time)}
	mgr.retryTimer = func(time.Duration) <-chan time.Time {
		h.entered <- struct{}{}
		return h.release
	}
	return h
}

func TestACompletionIsNotRecordedOnceARemoveTimedOutBetweenTries(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	failOutcomes(mgr, 1)
	wait := holdRetryWait(mgr)
	close(eng.release)
	waitFor(t, wait.entered, "the wait after the first record failed")
	timeOutRemove(t, mgr, id)
	close(wait.release)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "downloading")
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	requireDeleted(t, mgr, id)
}

func TestShutdownDuringTheWaitBetweenTriesRecordsTheCompletionWithoutWaiting(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	failOutcomes(mgr, 1)
	wait := holdRetryWait(mgr)
	close(eng.release)
	waitFor(t, wait.entered, "the wait after the first record failed")
	mgr.cancel()
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "completed")
}

func TestARecordThatFailsWhileTheManagerIsStoppingIsTriedOnce(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	f := failOutcomes(mgr, 1000)
	mgr.outcomeRetryWait = time.Hour
	mgr.cancel()
	close(eng.release)
	waitFor(t, done, "the attempt")
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("record tried %d times while stopping, want 1", got)
	}
	requireStatus(t, mgr, id, "downloading")
}
