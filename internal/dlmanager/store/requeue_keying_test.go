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

func fileStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "downloads.db")
	return openPath(t, dbPath), dbPath
}

func requireUnchanged(t *testing.T, s *Store, before rowState) {
	t.Helper()
	if got := stateOf(t, s, before.ID); got != before {
		t.Fatalf("row = %+v, want it unchanged %+v", got, before)
	}
}

func requireKeyedAs(t *testing.T, s *Store, id int, status, path string) {
	t.Helper()
	got := stateOf(t, s, id)
	if got.Status != status || got.Key != mustKey(t, path) {
		t.Fatalf("row = %+v, want status %q and the key of %s", got, status, path)
	}
}

func TestAStatusChangeThatClaimsADestinationRefusesOneThatCannotBeKeyed(t *testing.T) {
	paths := map[string]func(t *testing.T) string{
		"dangling symlink": func(t *testing.T) string {
			p, _ := danglingFolderPath(t)
			return p
		},
		"empty":      func(*testing.T) string { return "" },
		"whitespace": func(*testing.T) string { return "  \t" },
	}
	for _, tc := range []struct{ from, to string }{
		{"completed", "queued"},
		{"completed", "paused"},
		{"completed", "failed"},
		{"failed", "queued"},
		{"failed", "paused"},
		{"failed", "downloading"},
		{"paused", "queued"},
	} {
		for name, mk := range paths {
			t.Run(tc.from+" to "+tc.to+" with "+name, func(t *testing.T) {
				s := openTestStore(t)
				id := insertUnkeyed(t, s, mk(t), tc.from)
				before := stateOf(t, s, id)
				err := s.UpdateStatus(id, tc.to, "")
				if !errors.Is(err, ErrUnresolvableDestination) && !errors.Is(err, ErrNoDestination) {
					t.Fatalf("err = %v, want a refusal to key the destination", err)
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

func TestStatusChangesThatClaimNothingLeaveAnUnkeyableRowUnkeyed(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{"downloading", "paused"},
		{"downloading", "failed"},
		{"queued", "downloading"},
		{"downloading", "completed"},
		{"paused", "failed"},
		{"failed", "failed"},
		{"failed", "completed"},
		{"completed", "completed"},
	} {
		t.Run(tc.from+" to "+tc.to, func(t *testing.T) {
			s := openTestStore(t)
			path, _ := danglingFolderPath(t)
			id := insertUnkeyed(t, s, path, tc.from)
			if err := s.UpdateStatus(id, tc.to, "why"); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, id); got.Status != tc.to || got.Error != "why" || got.Key != "" {
				t.Fatalf("row = %+v, want status %q, error %q and no key", got, tc.to, "why")
			}
		})
	}
}

func TestRequeueKeysAnUnkeyedRow(t *testing.T) {
	for _, from := range []string{"completed", "failed", "paused"} {
		t.Run(from, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Old.mkv")
			id := insertUnkeyed(t, s, path, from)
			if err := s.UpdateStatus(id, "queued", ""); err != nil {
				t.Fatal(err)
			}
			requireKeyedAs(t, s, id, "queued", path)
			_, err := s.InsertDownload(downloadAt(path))
			requireOwnedBy(t, err, id)
		})
	}
}

func TestRequeueOfARowThatHoldsItsKeyKeepsIt(t *testing.T) {
	for _, from := range []string{"failed", "completed", "paused"} {
		t.Run(from, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			id := insertWithStatus(t, s, path, from)
			if err := s.UpdateStatus(id, "queued", ""); err != nil {
				t.Fatalf("requeue: %v", err)
			}
			requireKeyedAs(t, s, id, "queued", path)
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

	if err := s.UpdateStatus(parked.ID, "queued", ""); err != nil {
		t.Fatalf("retry: %v", err)
	}
	requireKeyedAs(t, s, parked.ID, "queued", path)
	requireEveryClaimingRowKeyedOnce(t, s)
	_, err := s.InsertDownload(downloadAt(path))
	requireOwnedBy(t, err, parked.ID)
}

func TestRetryOfAParkedRowIsRefusedWhileItsPathCannotBeResolved(t *testing.T) {
	path, _ := danglingFolderPath(t)
	s := openPath(t, legacyDB(t, legacyRow{path: path, status: "queued"}))
	parked := rowStates(t, s)[0]

	err := s.UpdateStatus(parked.ID, "queued", "")
	if !errors.Is(err, ErrUnresolvableDestination) {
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
	owner, parked := states[0], states[1]

	requireOwnedBy(t, s.UpdateStatus(parked.ID, "queued", ""), owner.ID)
	requireUnchanged(t, s, parked)

	if err := s.UpdateStatus(owner.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(parked.ID, "queued", ""); err != nil {
		t.Fatalf("retry once the owner completed: %v", err)
	}
	requireKeyedAs(t, s, parked.ID, "queued", path)
}

func TestRetryOfAFailedRowWhoseKeyOpenGaveAwayIsRefused(t *testing.T) {
	s, dbPath := fileStore(t)
	movie := filepath.Join(t.TempDir(), "Movie.mkv")
	failed := insertWithStatus(t, s, movie, "failed")
	queued := insertUnkeyed(t, s, movie, "queued")
	s.Close()
	s = openPath(t, dbPath)
	stripped := stateOf(t, s, failed)
	if stripped.Key != "" {
		t.Fatalf("failed row = %+v, want Open to have given its key to #%d", stripped, queued)
	}

	requireOwnedBy(t, s.UpdateStatus(failed, "queued", ""), queued)
	requireUnchanged(t, s, stripped)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestRetryIsRefusedOntoAFileAFailedDownloadHolds(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	holder := insertWithStatus(t, s, path, "failed")
	retried := insertUnkeyed(t, s, path, "failed")

	requireOwnedBy(t, s.UpdateStatus(retried, "queued", ""), holder)
	if got := stateOf(t, s, retried); got.Status != "failed" || got.Key != "" {
		t.Fatalf("retried row = %+v, want it still failed with no key", got)
	}
}

func TestResumeOfAPausedRow(t *testing.T) {
	t.Run("keyed", func(t *testing.T) {
		s := openTestStore(t)
		path := filepath.Join(t.TempDir(), "Movie.mkv")
		id := insertWithStatus(t, s, path, "paused")
		if err := s.UpdateStatus(id, "queued", ""); err != nil {
			t.Fatal(err)
		}
		requireKeyedAs(t, s, id, "queued", path)
	})
	t.Run("unkeyed and owned by another download", func(t *testing.T) {
		s := openTestStore(t)
		path := filepath.Join(t.TempDir(), "Movie.mkv")
		owner, err := s.InsertDownload(downloadAt(path))
		if err != nil {
			t.Fatal(err)
		}
		paused := insertUnkeyed(t, s, path, "paused")
		before := stateOf(t, s, paused)
		requireOwnedBy(t, s.UpdateStatus(paused, "queued", ""), owner)
		requireUnchanged(t, s, before)
	})
}

func TestRequeueRefusesADestinationNowOwnedByAnotherDownload(t *testing.T) {
	for name, keyed := range map[string]bool{"keyed": true, "unkeyed": false} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			var done int
			if keyed {
				done = insertWithStatus(t, s, path, "completed")
			} else {
				done = insertUnkeyed(t, s, path, "completed")
			}
			owner, err := s.InsertDownload(downloadAt(path))
			if err != nil {
				t.Fatal(err)
			}
			before := stateOf(t, s, done)
			requireOwnedBy(t, s.UpdateStatus(done, "queued", ""), owner)
			requireUnchanged(t, s, before)
		})
	}
}

func TestConcurrentRequeuesOfOneDestinationExactlyOneWins(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	ids := []int{insertUnkeyed(t, s, path, "completed"), insertUnkeyed(t, s, path, "completed")}
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.UpdateStatus(id, "queued", "")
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
		t.Fatalf("requeues that succeeded = %d, want exactly 1 (errs %v)", won, errs)
	}
}

func TestRequeueIsRefusedWhenAnotherProcessTookTheKeyBeforeTheDecision(t *testing.T) {
	s, dbPath := fileStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	retried := insertUnkeyed(t, s, path, "failed")
	before := stateOf(t, s, retried)
	other := otherWriter(t, dbPath)
	var taker int64
	stubRowHook(t, &beforeStatusTx, func(id int) {
		res, err := other.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
			VALUES ('Newer', 'Old Show', 'tv', ?, ?, 'queued')`, path, mustKey(t, path))
		if err != nil {
			t.Fatalf("other process taking the key: %v", err)
		}
		taker, _ = res.LastInsertId()
	})

	requireOwnedBy(t, s.UpdateStatus(retried, "queued", ""), int(taker))
	requireUnchanged(t, s, before)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestAnotherProcessCannotTakeTheKeyWhileARequeueDecides(t *testing.T) {
	s, dbPath := fileStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	retried := insertUnkeyed(t, s, path, "failed")
	other := otherWriter(t, dbPath)
	fired := false
	stubRowHook(t, &whileStatusTx, func(id int) {
		fired = true
		_, err := other.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
			VALUES ('Newer', 'Old Show', 'tv', ?, ?, 'queued')`, path, mustKey(t, path))
		requireBusy(t, err)
	})

	if err := s.UpdateStatus(retried, "queued", ""); err != nil {
		t.Fatalf("retry: %v", err)
	}
	requireFired(t, fired)
	requireKeyedAs(t, s, retried, "queued", path)
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestAnotherProcessCannotFinishTheOwnerWhileARequeueDecides(t *testing.T) {
	s, dbPath := fileStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	owner, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	retried := insertUnkeyed(t, s, path, "failed")
	before := stateOf(t, s, retried)
	other := otherWriter(t, dbPath)
	fired := false
	stubRowHook(t, &whileStatusTx, func(id int) {
		fired = true
		_, err := other.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, owner)
		requireBusy(t, err)
	})

	requireOwnedBy(t, s.UpdateStatus(retried, "queued", ""), owner)
	requireFired(t, fired)
	requireUnchanged(t, s, before)
	if got := stateOf(t, s, owner); got.Status != "queued" {
		t.Fatalf("owner = %+v, want it still queued", got)
	}
}

func TestRequeueSucceedsWhenAnotherProcessRequeuedTheRowFirst(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	done := insertUnkeyed(t, s, path, "failed")
	owner, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	stubRowHook(t, &beforeStatusTx, func(int) {
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, owner); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'queued', output_key = ? WHERE id = ?`, mustKey(t, path), done); err != nil {
			t.Fatal(err)
		}
	})

	if err := s.UpdateStatus(done, "queued", ""); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	requireKeyedAs(t, s, done, "queued", path)
}

func TestPauseRacingACompletionAndANewOwnerIsRefused(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	first := insertWithStatus(t, s, path, "downloading")
	var second int
	stubRowHook(t, &beforeStatusTx, func(int) {
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, first); err != nil {
			t.Fatal(err)
		}
		var err error
		if second, err = s.InsertDownload(downloadAt(path)); err != nil {
			t.Fatal(err)
		}
	})

	requireOwnedBy(t, s.UpdateStatus(first, "paused", ""), second)
	if got := stateOf(t, s, first); got.Status != "completed" {
		t.Fatalf("row = %+v, want it still completed", got)
	}
}

func TestPauseKeepsAKeyAssignedBeforeTheDecision(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	id := insertUnkeyed(t, s, path, "downloading")
	stubRowHook(t, &beforeStatusTx, func(int) {
		if err := keyOrParkExistingDownloads(s.db); err != nil {
			t.Fatal(err)
		}
	})

	if err := s.UpdateStatus(id, "paused", ""); err != nil {
		t.Fatal(err)
	}
	requireKeyedAs(t, s, id, "paused", path)
}
