package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func downloadAt(path string) *Download {
	d := sampleDownload()
	d.OutputPath = path
	return d
}

func requireOwnedBy(t *testing.T, err error, ownerID int) {
	t.Helper()
	if !errors.Is(err, ErrDestinationOwned) {
		t.Fatalf("err = %v, want ErrDestinationOwned", err)
	}
	var owned *DestinationOwnedError
	if !errors.As(err, &owned) {
		t.Fatalf("err = %T, want *DestinationOwnedError", err)
	}
	if owned.OwnerID != ownerID {
		t.Fatalf("OwnerID = %d, want %d", owned.OwnerID, ownerID)
	}
	if !strings.Contains(err.Error(), "#") {
		t.Fatalf("message %q does not name the owning download", err.Error())
	}
}

func TestInsertRefusesADestinationOwnedByAnUnfinishedDownload(t *testing.T) {
	for _, status := range []string{"queued", "downloading", "paused", "failed", "pending"} {
		t.Run(status, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			first, err := s.InsertDownload(downloadAt(path))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.UpdateStatus(first, status, ""); err != nil {
				t.Fatal(err)
			}
			_, err = s.InsertDownload(downloadAt(path))
			requireOwnedBy(t, err, first)
			list, _ := s.ListDownloads()
			if len(list) != 1 {
				t.Fatalf("rows = %d, want the refused download not stored", len(list))
			}
		})
	}
}

func TestInsertAllowsADestinationWhoseDownloadCompleted(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	first, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(first, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertDownload(downloadAt(path)); err != nil {
		t.Fatalf("re-download of a completed destination: %v", err)
	}
}

func TestInsertAllowsADestinationWhoseDownloadWasRemoved(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	first, _ := s.InsertDownload(downloadAt(path))
	if err := s.DeleteDownload(first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertDownload(downloadAt(path)); err != nil {
		t.Fatalf("insert after removal: %v", err)
	}
}

func TestInsertAllowsDifferentDestinations(t *testing.T) {
	s := openTestStore(t)
	dir := t.TempDir()
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "a.mkv"))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "b.mkv"))); err != nil {
		t.Fatalf("different destination refused: %v", err)
	}
}

func TestConcurrentInsertsOfOneDestinationExactlyOneWins(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "downloads.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(t.TempDir(), "Movie.mkv")

	const n = 32
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.InsertDownload(downloadAt(path))
		}()
	}
	wg.Wait()

	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrDestinationOwned):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d inserts won, want exactly 1", won)
	}
}

func TestInsertRefusesAnEmptyDestination(t *testing.T) {
	s := openTestStore(t)
	for _, p := range []string{"", "   "} {
		if _, err := s.InsertDownload(downloadAt(p)); !errors.Is(err, ErrNoDestination) {
			t.Fatalf("InsertDownload(%q) = %v, want ErrNoDestination", p, err)
		}
	}
}

func TestDestinationSpellingsOfOneFileShareAnOwner(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(cwd, filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Skipf("no relative path to temp dir: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cases := map[string]string{
		"case":      filepath.Join(dir, "MOVIE.MKV"),
		"dot-dot":   filepath.Join(dir, "sub", "..", "Movie.mkv"),
		"unclean":   dir + string(filepath.Separator) + "." + string(filepath.Separator) + "Movie.mkv",
		"relative":  rel,
		"symlinked": filepath.Join(link, "Movie.mkv"),
	}
	for name, other := range cases {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			first, err := s.InsertDownload(downloadAt(filepath.Join(dir, "Movie.mkv")))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.InsertDownload(downloadAt(other))
			requireOwnedBy(t, err, first)
		})
	}
}

func TestVeryLongDestinationIsOwned(t *testing.T) {
	s := openTestStore(t)
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 200), strings.Repeat("a", 4000)+".mkv")
	first, err := s.InsertDownload(downloadAt(long))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.InsertDownload(downloadAt(long))
	requireOwnedBy(t, err, first)
}

func TestOpenKeepsDuplicateDestinationsFromAnOlderReleaseAndOwnsThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
		VALUES ('Dup', 'Old Show', 'tv', '/tmp/old.mkv', 'paused')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open with duplicate destinations: %v", err)
	}
	defer s.Close()
	list, err := s.ListDownloads()
	if err != nil || len(list) != 2 {
		t.Fatalf("ListDownloads = %d rows, %v; want both old rows", len(list), err)
	}
	_, err = s.InsertDownload(downloadAt("/tmp/old.mkv"))
	requireOwnedBy(t, err, list[0].ID)
}

func TestInsertRefusesADestinationItCannotInspect(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	s := openTestStore(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.MkdirAll(filepath.Join(private, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(private, 0755) })
	if _, err := s.InsertDownload(downloadAt(filepath.Join(private, "sub", "Movie.mkv"))); err == nil {
		t.Fatal("insert under an unreadable directory succeeded with an unresolved key")
	}
}

func stubOwnerLookup(t *testing.T, lookup func(s *Store, key, path string) (*DestinationOwnedError, error)) {
	t.Helper()
	real := findDestinationOwner
	findDestinationOwner = lookup
	t.Cleanup(func() { findDestinationOwner = real })
}

func TestInsertSucceedsWhenTheOwnerCompletesBetweenTheRefusalAndTheLookup(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	first, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	real := findDestinationOwner
	stubOwnerLookup(t, func(s *Store, key, path string) (*DestinationOwnedError, error) {
		if err := s.UpdateStatus(first, "completed", ""); err != nil {
			t.Fatal(err)
		}
		return real(s, key, path)
	})

	id, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatalf("insert after the owner completed = %v, want it stored", err)
	}
	if id == first || id == 0 {
		t.Fatalf("id = %d, want a new download", id)
	}
}

func TestInsertGivesUpWithoutNamingAnOwnerWhenOwnershipKeepsChanging(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	if _, err := s.InsertDownload(downloadAt(path)); err != nil {
		t.Fatal(err)
	}
	lookups := 0
	stubOwnerLookup(t, func(*Store, string, string) (*DestinationOwnedError, error) {
		lookups++
		return nil, nil
	})

	_, err := s.InsertDownload(downloadAt(path))
	if err == nil {
		t.Fatal("insert succeeded while the destination was owned")
	}
	var owned *DestinationOwnedError
	if errors.As(err, &owned) {
		t.Fatalf("err = %v, want no owner named when none was found", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %q, want it to name the destination", err)
	}
	if lookups != 3 {
		t.Fatalf("lookups = %d, want 3 attempts", lookups)
	}
	list, _ := s.ListDownloads()
	if len(list) != 1 {
		t.Fatalf("rows = %d, want the refused download not stored", len(list))
	}
}

func TestInsertRefusesADestinationOwnedByALegacyRowThatCouldNotBeKeyedAtOpen(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "downloads.db")
	private := filepath.Join(dir, "private")
	if err := os.MkdirAll(filepath.Join(private, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(private, "sub", "Movie.mkv")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
		VALUES ('Old', 'Old', 'movie', ?, 'paused')`, out); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if err := os.Chmod(private, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(private, 0755) })
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := os.Chmod(private, 0755); err != nil {
		t.Fatal(err)
	}

	var legacyID int
	if err := s.db.QueryRow(`SELECT id FROM downloads WHERE output_path = ?`, out).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	_, err = s.InsertDownload(downloadAt(out))
	requireOwnedBy(t, err, legacyID)
}
