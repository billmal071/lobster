package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type legacyRow struct {
	path, status, errText string
}

type rowState struct {
	ID                            int
	Status, Error, Key, UpdatedAt string
}

func legacyDB(t *testing.T, rows ...legacyRow) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "downloads.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM downloads; DELETE FROM sqlite_sequence`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status, error)
			VALUES ('Legacy', 'Old Show', 'tv', ?, ?, ?)`, r.path, r.status, r.errText); err != nil {
			t.Fatal(err)
		}
	}
	return dbPath
}

func openPath(t *testing.T, dbPath string) *Store {
	t.Helper()
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func rowStates(t *testing.T, s *Store) []rowState {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, status, COALESCE(error, ''), output_key, updated_at FROM downloads ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []rowState
	for rows.Next() {
		var r rowState
		if err := rows.Scan(&r.ID, &r.Status, &r.Error, &r.Key, &r.UpdatedAt); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func requireEveryClaimingRowKeyedOnce(t *testing.T, s *Store) {
	t.Helper()
	var unkeyed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM downloads
		WHERE output_key = '' AND status NOT IN ('failed', 'completed')`).Scan(&unkeyed); err != nil {
		t.Fatal(err)
	}
	if unkeyed != 0 {
		t.Fatalf("%d unfinished rows left unkeyed after Open; states %+v", unkeyed, rowStates(t, s))
	}
	var shared int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT output_key FROM downloads
		WHERE output_key <> '' AND status <> 'completed' GROUP BY output_key HAVING COUNT(*) > 1)`).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if shared != 0 {
		t.Fatalf("%d destinations have more than one owner; states %+v", shared, rowStates(t, s))
	}
}

func requireParked(t *testing.T, r rowState, reason string) {
	t.Helper()
	if r.Status != "failed" || r.Key != "" {
		t.Fatalf("row %d = %+v, want it parked as failed with no key", r.ID, r)
	}
	if !strings.Contains(r.Error, reason) || !strings.Contains(r.Error, "Retry") {
		t.Fatalf("row %d error = %q, want it to give %q and a Retry hint", r.ID, r.Error, reason)
	}
}

func danglingFolderPath(t *testing.T) (path, missingTarget string) {
	t.Helper()
	dir := t.TempDir()
	missingTarget = filepath.Join(dir, "missing")
	link := filepath.Join(dir, "link")
	symlinkOrSkip(t, missingTarget, link)
	return filepath.Join(link, "Movie.mkv"), missingTarget
}

func TestOpenParksAnUnfinishedOlderRowItCannotKey(t *testing.T) {
	unkeyable := map[string]func(t *testing.T) string{
		"dangling symlink": func(t *testing.T) string {
			p, _ := danglingFolderPath(t)
			return p
		},
		"empty":      func(t *testing.T) string { return "" },
		"whitespace": func(t *testing.T) string { return "  \t" },
		"nul byte":   func(t *testing.T) string { return filepath.Join(t.TempDir(), "Mo\x00vie.mkv") },
		"unreadable folder": func(t *testing.T) string {
			if os.Getuid() == 0 || filepath.Separator == '\\' {
				t.Skip("needs POSIX permissions enforced")
			}
			private := filepath.Join(t.TempDir(), "private")
			if err := os.MkdirAll(filepath.Join(private, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(private, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(private, 0o755) })
			return filepath.Join(private, "sub", "Movie.mkv")
		},
	}
	for name, mk := range unkeyable {
		for _, status := range []string{"queued", "downloading", "paused", "pending"} {
			t.Run(name+"/"+status, func(t *testing.T) {
				path := mk(t)
				_, keyErr := DestinationKey(path)
				if keyErr == nil {
					t.Fatalf("DestinationKey(%q) succeeded; the case needs an unkeyable path", path)
				}
				s := openPath(t, legacyDB(t, legacyRow{path: path, status: status}))
				states := rowStates(t, s)
				if len(states) != 1 {
					t.Fatalf("rows = %+v, want the one older row kept", states)
				}
				requireParked(t, states[0], keyErr.Error())
				requireEveryClaimingRowKeyedOnce(t, s)
			})
		}
	}
}

func TestOpenKeysKeyableOlderRows(t *testing.T) {
	dir := t.TempDir()
	long := filepath.Join(dir, strings.Repeat("d", 200), strings.Repeat("a", 4000)+".mkv")
	rows := []legacyRow{
		{path: filepath.Join(dir, "Queued.mkv"), status: "queued"},
		{path: filepath.Join(dir, "Paused.mkv"), status: "paused"},
		{path: filepath.Join(dir, "Failed.mkv"), status: "failed", errText: "network down"},
		{path: filepath.Join(dir, "Done.mkv"), status: "completed"},
		{path: long, status: "queued"},
	}
	s := openPath(t, legacyDB(t, rows...))
	states := rowStates(t, s)
	for i, r := range rows {
		if states[i].Key != mustKey(t, r.path) {
			t.Errorf("%s row key = %q, want %q", r.status, states[i].Key, mustKey(t, r.path))
		}
		if states[i].Status != r.status || states[i].Error != r.errText {
			t.Errorf("row %d = %+v, want status %q and error %q unchanged", states[i].ID, states[i], r.status, r.errText)
		}
	}
	requireEveryClaimingRowKeyedOnce(t, s)
	_, err := s.InsertDownload(downloadAt(long))
	requireOwnedBy(t, err, states[4].ID)
}

func TestOpenLeavesFinishedOlderRowsItCannotKeyAlone(t *testing.T) {
	path, _ := danglingFolderPath(t)
	rows := []legacyRow{
		{path: path, status: "completed"},
		{path: path, status: "failed", errText: "cancelled by user"},
		{path: "", status: "failed", errText: "network down"},
	}
	dbPath := legacyDB(t, rows...)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE downloads SET updated_at = '2000-01-01 00:00:00'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := openPath(t, dbPath)
	for i, r := range rowStates(t, s) {
		if r.Status != rows[i].status || r.Error != rows[i].errText || r.Key != "" || !strings.HasPrefix(r.UpdatedAt, "2000-01-01") {
			t.Errorf("row = %+v, want %+v left alone", r, rows[i])
		}
	}
}

func TestOpenGivesADuplicatedOlderDestinationToTheFirstRow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Movie.mkv")
	other := filepath.Join(dir, "MOVIE.MKV")
	s := openPath(t, legacyDB(t,
		legacyRow{path: path, status: "paused"},
		legacyRow{path: other, status: "queued"},
		legacyRow{path: path, status: "failed", errText: "cancelled by user"},
		legacyRow{path: other, status: "completed"},
	))
	states := rowStates(t, s)
	if states[0].Key != mustKey(t, path) || states[0].Status != "paused" {
		t.Fatalf("first row = %+v, want it to keep ownership", states[0])
	}
	owned := (&DestinationOwnedError{Path: other, OwnerID: states[0].ID, OwnerTitle: "Legacy"}).Error()
	requireParked(t, states[1], owned)
	if states[2].Key != "" || states[2].Status != "failed" || states[2].Error != "cancelled by user" {
		t.Fatalf("failed duplicate = %+v, want it left failed, unkeyed and its error kept", states[2])
	}
	if states[3].Key != mustKey(t, path) || states[3].Status != "completed" {
		t.Fatalf("completed duplicate = %+v, want it keyed and still completed", states[3])
	}
	requireEveryClaimingRowKeyedOnce(t, s)
	_, err := s.InsertDownload(downloadAt(other))
	requireOwnedBy(t, err, states[0].ID)
}

func TestASecondOpenChangesNoParkedOrKeyedRow(t *testing.T) {
	dir := t.TempDir()
	dangling, _ := danglingFolderPath(t)
	dbPath := legacyDB(t,
		legacyRow{path: filepath.Join(dir, "Movie.mkv"), status: "queued"},
		legacyRow{path: filepath.Join(dir, "Movie.mkv"), status: "paused"},
		legacyRow{path: dangling, status: "downloading"},
		legacyRow{path: "", status: "pending"},
	)
	s := openPath(t, dbPath)
	if _, err := s.db.Exec(`UPDATE downloads SET updated_at = '2000-01-01 00:00:00'`); err != nil {
		t.Fatal(err)
	}
	before := rowStates(t, s)
	s.Close()

	after := rowStates(t, openPath(t, dbPath))
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("second Open changed rows:\n before %+v\n after  %+v", before, after)
	}
}

func TestAParkedRowIsKeyedAtTheFirstOpenThatResolvesItsPath(t *testing.T) {
	path, missing := danglingFolderPath(t)
	dbPath := legacyDB(t, legacyRow{path: path, status: "queued"})
	s := openPath(t, dbPath)
	parked := rowStates(t, s)[0]
	s.Close()
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}

	s = openPath(t, dbPath)
	got := rowStates(t, s)[0]
	if got.Key != mustKey(t, path) || got.Status != "failed" || got.Error != parked.Error {
		t.Fatalf("row = %+v, want it keyed and still parked with %q", got, parked.Error)
	}
	_, err := s.InsertDownload(downloadAt(path))
	requireOwnedBy(t, err, got.ID)
}

func TestAParkedRowThatResolvesToANewerDownloadsFileStaysUnkeyed(t *testing.T) {
	path, missing := danglingFolderPath(t)
	dbPath := legacyDB(t, legacyRow{path: path, status: "queued"})
	s := openPath(t, dbPath)
	parked := rowStates(t, s)[0]
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	newer, err := s.InsertDownload(downloadAt(filepath.Join(missing, "Movie.mkv")))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = openPath(t, dbPath)
	got := rowStates(t, s)[0]
	if got != parked {
		t.Fatalf("parked row = %+v, want it unchanged %+v while #%d owns its file", got, parked, newer)
	}
	requireEveryClaimingRowKeyedOnce(t, s)
	_, err = s.InsertDownload(downloadAt(path))
	requireOwnedBy(t, err, newer)
}

func stubRowHook(t *testing.T, hook *func(int), fn func(int)) {
	t.Helper()
	real := *hook
	*hook = fn
	t.Cleanup(func() { *hook = real })
}

func otherWriter(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func requireBusy(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Errorf("write from another connection inside the keying transaction = %v, want SQLITE_BUSY", err)
	}
}

func requireFired(t *testing.T, fired bool) {
	t.Helper()
	if !fired {
		t.Fatal("the hook never ran, so the race was not exercised")
	}
}

func insertUnkeyed(t *testing.T, s *Store, path, status string) int {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
		VALUES ('Legacy', 'Old Show', 'tv', ?, ?)`, path, status)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return int(id)
}

func insertWithStatus(t *testing.T, s *Store, path, status string) int {
	t.Helper()
	id, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(id, status, ""); err != nil {
		t.Fatal(err)
	}
	return id
}

func stateOf(t *testing.T, s *Store, id int) rowState {
	t.Helper()
	for _, r := range rowStates(t, s) {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("row %d not found", id)
	return rowState{}
}

func TestOpenKeepsOneOwnerWhenTheOwnerCompletesWhileARowIsKeyed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	dbPath := legacyDB(t, legacyRow{path: path, status: "queued"}, legacyRow{path: path, status: "paused"})
	other := otherWriter(t, dbPath)
	fired := false
	stubRowHook(t, &whileKeyingRow, func(id int) {
		if id == 2 {
			fired = true
			_, err := other.Exec(`UPDATE downloads SET status = 'completed' WHERE id = 1`)
			requireBusy(t, err)
		}
	})
	requireEveryClaimingRowKeyedOnce(t, openPath(t, dbPath))
	requireFired(t, fired)
}

func TestOpenKeepsOneOwnerWhenAnotherRowTakesTheKeyWhileARowIsKeyed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	dbPath := legacyDB(t, legacyRow{path: path, status: "paused"})
	other := otherWriter(t, dbPath)
	key := mustKey(t, path)
	fired := false
	stubRowHook(t, &whileKeyingRow, func(id int) {
		if id == 1 {
			fired = true
			_, err := other.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
				VALUES ('Newer', 'Old Show', 'tv', ?, ?, 'queued')`, path, key)
			requireBusy(t, err)
		}
	})
	requireEveryClaimingRowKeyedOnce(t, openPath(t, dbPath))
	requireFired(t, fired)
}

func TestOpenParksARowWhoseStatusChangedAfterItWasListed(t *testing.T) {
	path, _ := danglingFolderPath(t)
	dbPath := legacyDB(t, legacyRow{path: path, status: "paused"})
	other := otherWriter(t, dbPath)
	fired := false
	stubRowHook(t, &beforeKeyingRow, func(id int) {
		fired = true
		if _, err := other.Exec(`UPDATE downloads SET status = 'queued' WHERE id = ?`, id); err != nil {
			t.Errorf("resuming row %d: %v", id, err)
		}
	})
	s := openPath(t, dbPath)
	requireFired(t, fired)
	_, keyErr := DestinationKey(path)
	requireParked(t, rowStates(t, s)[0], keyErr.Error())
}

func TestOpenLeavesARowKeyedSinceItWasListedAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	dbPath := legacyDB(t, legacyRow{path: path, status: "paused"})
	other := otherWriter(t, dbPath)
	key := mustKey(t, path)
	fired := false
	stubRowHook(t, &beforeKeyingRow, func(id int) {
		fired = true
		if _, err := other.Exec(`UPDATE downloads SET output_key = ? WHERE id = ?`, key, id); err != nil {
			t.Errorf("keying row %d: %v", id, err)
		}
	})
	got := rowStates(t, openPath(t, dbPath))[0]
	requireFired(t, fired)
	if got.Status != "paused" || got.Key != key || got.Error != "" {
		t.Fatalf("row = %+v, want it left paused and keyed", got)
	}
}

func TestOpenGivesAnUnfinishedOlderRowTheKeyOverAFailedOne(t *testing.T) {
	for name, order := range map[string][]legacyRow{
		"failed first": {{status: "failed", errText: "cancelled by user"}, {status: "paused"}},
		"failed last":  {{status: "paused"}, {status: "failed", errText: "cancelled by user"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			for i := range order {
				order[i].path = path
			}
			s := openPath(t, legacyDB(t, order...))
			for i, r := range rowStates(t, s) {
				want := rowState{ID: r.ID, Status: order[i].status, Error: order[i].errText, UpdatedAt: r.UpdatedAt}
				if order[i].status == "paused" {
					want.Key = mustKey(t, path)
				}
				if r != want {
					t.Errorf("row = %+v, want %+v", r, want)
				}
			}
			requireEveryClaimingRowKeyedOnce(t, s)
		})
	}
}

func TestOpenGivesAnUnkeyedUnfinishedRowTheKeyAFailedRowHolds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	movie := filepath.Join(t.TempDir(), "Movie.mkv")
	s := openPath(t, path)
	failed := insertWithStatus(t, s, movie, "failed")
	retried := insertUnkeyed(t, s, movie, "queued")
	s.Close()

	s = openPath(t, path)
	if got := stateOf(t, s, retried); got.Key != mustKey(t, movie) || got.Status != "queued" {
		t.Fatalf("unfinished row = %+v, want it keyed and still queued", got)
	}
	if got := stateOf(t, s, failed); got.Key != "" || got.Status != "failed" {
		t.Fatalf("failed row = %+v, want it unkeyed and still failed", got)
	}
	requireEveryClaimingRowKeyedOnce(t, s)
}

func TestOpenDoesNotCountACompletedRowAsAnOwner(t *testing.T) {
	t.Run("older release", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "Movie.mkv")
		s := openPath(t, legacyDB(t, legacyRow{path: path, status: "completed"}, legacyRow{path: path, status: "queued"}))
		if got := rowStates(t, s)[1]; got.Key != mustKey(t, path) || got.Status != "queued" {
			t.Fatalf("queued row = %+v, want it keyed beside the completed one", got)
		}
	})
	for _, status := range []string{"queued", "failed"} {
		t.Run("keyed completed row/"+status, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "downloads.db")
			movie := filepath.Join(t.TempDir(), "Movie.mkv")
			s := openPath(t, path)
			insertWithStatus(t, s, movie, "completed")
			id := insertUnkeyed(t, s, movie, status)
			s.Close()

			s = openPath(t, path)
			if got := stateOf(t, s, id); got.Key != mustKey(t, movie) || got.Status != status {
				t.Fatalf("%s row = %+v, want it keyed beside the completed one", status, got)
			}
		})
	}
}

func TestOpenLeavesNoHalfKeyedRowWhenKeyingFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	movie := filepath.Join(t.TempDir(), "Movie.mkv")
	s := openPath(t, path)
	failed := insertWithStatus(t, s, movie, "failed")
	queued := insertUnkeyed(t, s, movie, "queued")
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_new_key BEFORE UPDATE OF output_key ON downloads
		WHEN NEW.output_key <> '' BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("Open succeeded although keying the queued row failed")
	}
	s = &Store{db: openRaw(t, path)}
	if _, err := s.db.Exec(`DROP TRIGGER refuse_new_key`); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, failed); got.Key != mustKey(t, movie) {
		t.Fatalf("failed row = %+v, want it to keep its key when the queued row could not take it", got)
	}
	if got := stateOf(t, s, queued); got.Key != "" || got.Status != "queued" {
		t.Fatalf("queued row = %+v, want it untouched", got)
	}
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestInImmediateTxRollsBackWhenItsWorkFails(t *testing.T) {
	s := openTestStore(t)
	id := insertWithStatus(t, s, filepath.Join(t.TempDir(), "Movie.mkv"), "queued")
	refused := errors.New("refused")
	err := inImmediateTx(s.db, func(c *sql.Conn) error {
		if _, err := c.ExecContext(context.Background(), `UPDATE downloads SET status = 'failed' WHERE id = ?`, id); err != nil {
			return err
		}
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("inImmediateTx = %v, want the work's error", err)
	}
	if got := stateOf(t, s, id); got.Status != "queued" {
		t.Fatalf("row = %+v, want the failed work rolled back", got)
	}
	if _, err := s.db.Exec(`BEGIN IMMEDIATE; COMMIT`); err != nil {
		t.Fatalf("a new transaction after the failed one: %v", err)
	}
}

func TestOpenStampsAParkedRowsUpdatedAt(t *testing.T) {
	path, _ := danglingFolderPath(t)
	dbPath := legacyDB(t, legacyRow{path: path, status: "paused"})
	db := openRaw(t, dbPath)
	if _, err := db.Exec(`UPDATE downloads SET updated_at = '2000-01-01 00:00:00'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	got := rowStates(t, openPath(t, dbPath))[0]
	if got.Status != "failed" || strings.HasPrefix(got.UpdatedAt, "2000-01-01") {
		t.Fatalf("parked row = %+v, want it failed with updated_at stamped", got)
	}
}

func TestRetryQueuesARowParkedBehindAnotherDownloadWithoutItsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	s := openPath(t, legacyDB(t,
		legacyRow{path: path, status: "paused"},
		legacyRow{path: path, status: "queued"},
	))
	parked := rowStates(t, s)[1]
	requireParked(t, parked, "Retry")
	if err := s.RetryDownload(parked.ID); err != nil {
		t.Fatalf("RetryDownload on a parked row = %v, want it queued", err)
	}
	states := rowStates(t, s)
	if states[1].Status != "queued" || states[1].Key != "" || states[1].Error != "" {
		t.Fatalf("retried row = %+v, want it queued without its file and its error cleared", states[1])
	}
	if states[0].Status != "paused" || states[0].Key != mustKey(t, path) {
		t.Fatalf("owner = %+v, want it still paused and keyed", states[0])
	}
}
