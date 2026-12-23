package store

import (
	"database/sql"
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
	if _, err := db.Exec(`DELETE FROM downloads`); err != nil {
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
	unkeyable := map[string]func(t *testing.T) (string, string){
		"dangling symlink": func(t *testing.T) (string, string) {
			p, _ := danglingFolderPath(t)
			return p, ErrUnresolvableDestination.Error()
		},
		"empty":      func(t *testing.T) (string, string) { return "", ErrNoDestination.Error() },
		"whitespace": func(t *testing.T) (string, string) { return "  \t", ErrNoDestination.Error() },
		"nul byte": func(t *testing.T) (string, string) {
			return filepath.Join(t.TempDir(), "Mo\x00vie.mkv"), ErrUnresolvableDestination.Error()
		},
	}
	for name, mk := range unkeyable {
		for _, status := range []string{"queued", "downloading", "paused", "pending"} {
			t.Run(name+"/"+status, func(t *testing.T) {
				path, reason := mk(t)
				if _, err := DestinationKey(path); err == nil {
					t.Fatalf("DestinationKey(%q) succeeded; the case needs an unkeyable path", path)
				}
				s := openPath(t, legacyDB(t, legacyRow{path: path, status: status}))
				states := rowStates(t, s)
				if len(states) != 1 {
					t.Fatalf("rows = %+v, want the one older row kept", states)
				}
				requireParked(t, states[0], reason)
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
