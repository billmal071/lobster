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

func TestACompletionIsNotRecordedOnceARemoveTimedOutBetweenTries(t *testing.T) {
	mgr, eng, id, done := startGated(t, nil)
	f := failOutcomes(mgr, 1)
	mgr.outcomeRetryWait = 300 * time.Millisecond
	close(eng.release)
	waitFor(t, f.failed, "the first record to fail")
	timeOutRemove(t, mgr, id)
	waitFor(t, done, "the attempt")
	requireStatus(t, mgr, id, "downloading")
	if err := mgr.Remove(id); err != nil {
		t.Fatalf("second Remove = %v", err)
	}
	requireDeleted(t, mgr, id)
}

func TestShutdownDuringTheWaitBetweenTriesRecordsTheCompletionWithoutWaiting(t *testing.T) {
	mgr, eng, id, done := startShutdownableGated(t, nil)
	f := failOutcomes(mgr, 1)
	mgr.outcomeRetryWait = time.Hour
	close(eng.release)
	waitFor(t, f.failed, "the first record to fail")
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
