package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type requeue struct {
	from string
	run  func(s *Store, id int) error
}

var requeues = map[string]requeue{
	"retry":  {"failed", func(s *Store, id int) error { return retryDownload(s, id, nil) }},
	"resume": {"paused", func(s *Store, id int) error { return resumeDownload(s, id, nil) }},
}

func retryDownload(s *Store, id int, running func(int) bool) error {
	dest, err := s.ResolveDestination(id)
	if err != nil {
		return err
	}
	return s.RetryDownload(dest, running)
}

func resumeDownload(s *Store, id int, running func(int) bool) error {
	dest, err := s.ResolveDestination(id)
	if err != nil {
		return err
	}
	return s.ResumeDownload(dest, running)
}

func fileStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "downloads.db")
	return openPath(t, dbPath), dbPath
}

type requeueState struct {
	rowState
	Stream string
}

func requeueStateOf(t *testing.T, s *Store, id int) requeueState {
	t.Helper()
	d, err := s.GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	return requeueState{stateOf(t, s, id), d.StreamURL + "|" + d.StreamType + "|" + d.Referer + "|" + d.UserAgent}
}

func requireUnchanged(t *testing.T, s *Store, before requeueState) {
	t.Helper()
	if got := requeueStateOf(t, s, before.ID); got != before {
		t.Fatalf("row = %+v, want it unchanged %+v", got, before)
	}
}

func requireQueuedWithKeyOf(t *testing.T, s *Store, id int, path string) {
	t.Helper()
	got := stateOf(t, s, id)
	if got.Status != "queued" || got.Key != mustKey(t, path) {
		t.Fatalf("row = %+v, want it queued with the key of %s", got, path)
	}
}

func withStream(t *testing.T, s *Store, id int) {
	t.Helper()
	if err := s.UpdateStreamInfo(id, "http://old", "http", "ref", "ua"); err != nil {
		t.Fatal(err)
	}
}

func keyedThenDangling(t *testing.T, s *Store, status string) int {
	t.Helper()
	path, missing := danglingFolderPath(t)
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	id := insertWithStatus(t, s, path, status)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestARequeueRefusesAPathThatCannotBeResolved(t *testing.T) {
	for name, rq := range requeues {
		paths := map[string]func(t *testing.T, s *Store) int{
			"unkeyed dangling symlink": func(t *testing.T, s *Store) int {
				p, _ := danglingFolderPath(t)
				return insertUnkeyed(t, s, p, rq.from)
			},
			"unkeyed empty":       func(t *testing.T, s *Store) int { return insertUnkeyed(t, s, "", rq.from) },
			"unkeyed whitespace":  func(t *testing.T, s *Store) int { return insertUnkeyed(t, s, "  \t", rq.from) },
			"keyed, now dangling": func(t *testing.T, s *Store) int { return keyedThenDangling(t, s, rq.from) },
		}
		for pathName, mk := range paths {
			t.Run(name+"/"+pathName, func(t *testing.T) {
				s := openTestStore(t)
				id := mk(t, s)
				withStream(t, s, id)
				before := requeueStateOf(t, s, id)
				err := rq.run(s, id)
				if !errors.Is(err, ErrUnresolvableDestination) && !errors.Is(err, ErrNoDestination) {
					t.Fatalf("err = %v, want a refusal to resolve the destination", err)
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("#%d", id)) || !strings.Contains(err.Error(), "remove the download") {
					t.Fatalf("message %q does not name the download and say to remove it", err)
				}
				if fixable := strings.Contains(err.Error(), "fix its access"); fixable != errors.Is(err, ErrUnresolvableDestination) {
					t.Fatalf("message %q: says to fix its access = %v, want it only for an unresolvable path", err, fixable)
				}
				requireUnchanged(t, s, before)
			})
		}
	}
}

func TestARequeueChecksTheStatusBeforeThePath(t *testing.T) {
	for name, tc := range map[string]struct {
		run    func(s *Store, id int) error
		status string
		want   error
	}{
		"retry of a paused row":  {requeues["retry"].run, "paused", ErrNotFailed},
		"resume of a failed row": {requeues["resume"].run, "failed", ErrNotPaused},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			id := insertUnkeyed(t, s, "", tc.status)
			if err := tc.run(s, id); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestARequeueOfAMissingRowIsNotFound(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			if err := rq.run(openTestStore(t), 42); !errors.Is(err, ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestARequeueKeysAnUnkeyedRow(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Old.mkv")
			id := insertUnkeyed(t, s, path, rq.from)
			if err := rq.run(s, id); err != nil {
				t.Fatal(err)
			}
			requireQueuedWithKeyOf(t, s, id, path)
			_, err := s.InsertDownload(downloadAt(path))
			requireOwnedBy(t, err, id)
		})
	}
}

func TestARequeueOfARowThatHoldsItsKeyKeepsIt(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			id := insertWithStatus(t, s, path, rq.from)
			if err := rq.run(s, id); err != nil {
				t.Fatalf("requeue: %v", err)
			}
			requireQueuedWithKeyOf(t, s, id, path)
		})
	}
}

func staleKeyedRow(t *testing.T, s *Store, status string) (id int, path, real string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "lib", "Movie.mkv")
	id = insertWithStatus(t, s, path, status)
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, realDir, filepath.Join(dir, "lib"))
	return id, path, filepath.Join(realDir, "Movie.mkv")
}

func TestARequeueRefusesTheFileItsPathNowLeadsToWhenAnotherDownloadOwnsIt(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			id, _, real := staleKeyedRow(t, s, rq.from)
			owner, err := s.InsertDownload(downloadAt(real))
			if err != nil {
				t.Fatalf("insert at the file the stale path leads to: %v", err)
			}
			withStream(t, s, id)
			before := requeueStateOf(t, s, id)

			requireOwnedBy(t, rq.run(s, id), owner)
			requireUnchanged(t, s, before)
			requireEveryClaimingRowKeyedOnce(t, s)
		})
	}
}

func TestARequeueMovesAStaleKeyToTheFileItsPathNowLeadsTo(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			id, path, real := staleKeyedRow(t, s, rq.from)
			if mustKey(t, path) != mustKey(t, real) {
				t.Fatalf("setup: %s does not resolve to %s", path, real)
			}
			if err := rq.run(s, id); err != nil {
				t.Fatalf("requeue: %v", err)
			}
			requireQueuedWithKeyOf(t, s, id, real)
			_, err := s.InsertDownload(downloadAt(real))
			requireOwnedBy(t, err, id)
		})
	}
}

func TestRetryKeysAParkedRowOnceItsPathResolves(t *testing.T) {
	path, missing := danglingFolderPath(t)
	s := openPath(t, legacyDB(t, legacyRow{path: path, status: "queued"}))
	parked := rowStates(t, s)[0]
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := retryDownload(s, parked.ID, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	requireQueuedWithKeyOf(t, s, parked.ID, path)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestRetryOfAParkedRowIsRefusedWhileItsPathCannotBeResolved(t *testing.T) {
	path, _ := danglingFolderPath(t)
	s := openPath(t, legacyDB(t, legacyRow{path: path, status: "queued"}))
	parked := requeueStateOf(t, s, rowStates(t, s)[0].ID)

	if err := retryDownload(s, parked.ID, nil); !errors.Is(err, ErrUnresolvableDestination) {
		t.Fatalf("retry = %v, want ErrUnresolvableDestination", err)
	}
	requireUnchanged(t, s, parked)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestRetryOfAParkedDuplicateWaitsForTheRowThatOwnsItsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Movie.mkv")
	s := openPath(t, legacyDB(t,
		legacyRow{path: path, status: "paused"},
		legacyRow{path: filepath.Join(dir, "MOVIE.MKV"), status: "queued"},
	))
	states := rowStates(t, s)
	owner := states[0]
	parked := requeueStateOf(t, s, states[1].ID)

	requireOwnedBy(t, retryDownload(s, parked.ID, nil), owner.ID)
	requireUnchanged(t, s, parked)
	requireEveryClaimingRowKeyedOnce(t, s)

	if err := s.UpdateStatus(owner.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := retryDownload(s, parked.ID, nil); err != nil {
		t.Fatalf("retry once the owner completed: %v", err)
	}
	requireQueuedWithKeyOf(t, s, parked.ID, path)
}

func TestRetryOfAFailedRowWhoseKeyOpenGaveAwayIsRefused(t *testing.T) {
	s, dbPath := fileStore(t)
	movie := filepath.Join(t.TempDir(), "Movie.mkv")
	failed := insertWithStatus(t, s, movie, "failed")
	queued := insertUnkeyed(t, s, movie, "queued")
	s.Close()
	s = openPath(t, dbPath)
	stripped := requeueStateOf(t, s, failed)
	if stripped.Key != "" {
		t.Fatalf("failed row = %+v, want Open to have given its key to #%d", stripped, queued)
	}

	requireOwnedBy(t, retryDownload(s, failed, nil), queued)
	requireUnchanged(t, s, stripped)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestARequeueTakesTheFileFromAFailedDownload(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			done := insertWithStatus(t, s, path, "completed")
			holder := insertWithStatus(t, s, path, "failed")
			if err := s.UpdateStatus(holder, "failed", "network down"); err != nil {
				t.Fatal(err)
			}
			id := insertUnkeyed(t, s, path, rq.from)

			if err := rq.run(s, id); err != nil {
				t.Fatalf("requeue beside a failed holder: %v", err)
			}
			if got := stateOf(t, s, done); got.Key != mustKey(t, path) {
				t.Fatalf("completed row = %+v, want it to keep its key", got)
			}
			requireQueuedWithKeyOf(t, s, id, path)
			if got := stateOf(t, s, holder); got.Status != "failed" || got.Key != "" || got.Error != "network down" {
				t.Fatalf("failed holder = %+v, want it still failed with its error and no key", got)
			}
			requireEveryClaimingRowKeyedOnce(t, s)
			requireOwnedBy(t, retryDownload(s, holder, nil), id)
		})
	}
}

func TestConcurrentRetriesOfOneDestinationExactlyOneWins(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	ids := []int{insertUnkeyed(t, s, path, "failed"), insertUnkeyed(t, s, path, "failed")}
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = retryDownload(s, id, nil)
		}()
	}
	wg.Wait()
	won := 0
	for i, err := range errs {
		if err == nil {
			won++
			continue
		}
		requireOwnedBy(t, err, ids[1-i])
	}
	if won != 1 {
		t.Fatalf("retries that succeeded = %d, want exactly 1 (errs %v)", won, errs)
	}
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestARequeueIsRefusedWhenAnotherProcessTookTheKeyBeforeTheDecision(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s, dbPath := fileStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			id := insertUnkeyed(t, s, path, rq.from)
			before := requeueStateOf(t, s, id)
			other := otherWriter(t, dbPath)
			var taker int64
			stubRowHook(t, &beforeRequeueTx, func(int) {
				res, err := other.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
					VALUES ('Newer', 'Old Show', 'tv', ?, ?, 'queued')`, path, mustKey(t, path))
				if err != nil {
					t.Fatalf("other process taking the key: %v", err)
				}
				taker, _ = res.LastInsertId()
			})

			requireOwnedBy(t, rq.run(s, id), int(taker))
			requireUnchanged(t, s, before)
		})
	}
}

func TestARequeueRereadsTheStatusInsideTheTransaction(t *testing.T) {
	s := openTestStore(t)
	id := insertUnkeyed(t, s, filepath.Join(t.TempDir(), "Movie.mkv"), "failed")
	stubRowHook(t, &beforeRequeueTx, func(int) {
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'queued' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	})
	if err := retryDownload(s, id, nil); !errors.Is(err, ErrNotFailed) {
		t.Fatalf("retry of a row another process requeued = %v, want ErrNotFailed", err)
	}
}

func TestAnotherProcessCannotTakeTheKeyWhileARequeueDecides(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s, dbPath := fileStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			id := insertUnkeyed(t, s, path, rq.from)
			other := otherWriter(t, dbPath)
			fired := false
			stubRowHook(t, &whileRequeueTx, func(int) {
				fired = true
				_, err := other.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
					VALUES ('Newer', 'Old Show', 'tv', ?, ?, 'queued')`, path, mustKey(t, path))
				requireBusy(t, err)
			})

			if err := rq.run(s, id); err != nil {
				t.Fatalf("requeue: %v", err)
			}
			requireFired(t, fired)
			requireQueuedWithKeyOf(t, s, id, path)
			requireEveryClaimingRowKeyedOnce(t, s)
		})
	}
}

func TestAnotherProcessCannotFinishTheOwnerWhileARetryDecides(t *testing.T) {
	s, dbPath := fileStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	owner, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	retried := insertUnkeyed(t, s, path, "failed")
	before := requeueStateOf(t, s, retried)
	other := otherWriter(t, dbPath)
	fired := false
	stubRowHook(t, &whileRequeueTx, func(int) {
		fired = true
		_, err := other.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, owner)
		requireBusy(t, err)
	})

	requireOwnedBy(t, retryDownload(s, retried, nil), owner)
	requireFired(t, fired)
	requireUnchanged(t, s, before)
	if got := stateOf(t, s, owner); got.Status != "queued" {
		t.Fatalf("owner = %+v, want it still queued", got)
	}
}

func TestTheRefusalNamesAFailedHolderAsFailed(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	holder := insertWithStatus(t, s, path, "failed")
	_, err := s.InsertDownload(downloadAt(path))
	requireOwnedBy(t, err, holder)
	if msg := err.Error(); strings.Contains(msg, "in the download queue") || !strings.Contains(msg, "failed download") {
		t.Fatalf("message %q, want it to name #%d as a failed download, not one in the queue", msg, holder)
	}
}

func TestARequeueWaitsForAFailedHolderThatIsStillRunning(t *testing.T) {
	for name, rq := range map[string]struct {
		from string
		run  func(s *Store, id int, running func(int) bool) error
	}{
		"retry":  {"failed", retryDownload},
		"resume": {"paused", resumeDownload},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			idle := insertWithStatus(t, s, filepath.Join(t.TempDir(), "Other.mkv"), "failed")
			holder := insertWithStatus(t, s, path, "failed")
			id := insertUnkeyed(t, s, path, rq.from)
			before := requeueStateOf(t, s, id)
			running := map[int]bool{holder: true, idle: true}

			err := rq.run(s, id, func(id int) bool { return running[id] })
			requireOwnedBy(t, err, holder)
			if !strings.Contains(err.Error(), "stopping") {
				t.Fatalf("message %q, want it to say #%d is stopping", err, holder)
			}
			requireUnchanged(t, s, before)
			if got := stateOf(t, s, holder); got.Key != mustKey(t, path) {
				t.Fatalf("holder = %+v, want it to keep its key while it runs", got)
			}

			running[holder] = false
			if err := rq.run(s, id, func(id int) bool { return running[id] }); err != nil {
				t.Fatalf("requeue once the holder stopped: %v", err)
			}
			requireQueuedWithKeyOf(t, s, id, path)
		})
	}
}

func TestARequeueStampsUpdatedAt(t *testing.T) {
	for name, rq := range requeues {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			id := insertWithStatus(t, s, filepath.Join(t.TempDir(), "Movie.mkv"), rq.from)
			if _, err := s.db.Exec(`UPDATE downloads SET updated_at = '2000-01-01 00:00:00' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if err := rq.run(s, id); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, id); strings.HasPrefix(got.UpdatedAt, "2000-01-01") {
				t.Fatalf("row = %+v, want updated_at stamped by the requeue", got)
			}
		})
	}
}
