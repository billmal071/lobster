package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	var unkeyed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM downloads WHERE output_key = ''`).Scan(&unkeyed); err != nil || unkeyed != 0 {
		t.Fatalf("unkeyed rows after Open = %d, %v; want every old row keyed", unkeyed, err)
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

func mustKey(t *testing.T, path string) string {
	t.Helper()
	key, err := DestinationKey(path)
	if err != nil {
		t.Fatalf("DestinationKey(%q): %v", path, err)
	}
	return key
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestDestinationKeyResolvesDotDotAfterASymlinkTheWayTheOSDoes(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	bSub := filepath.Join(root, "b", "sub")
	if err := os.MkdirAll(a, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bSub, 0755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, bSub, filepath.Join(a, "link"))

	viaLink := a + string(filepath.Separator) + "link" + string(filepath.Separator) + ".." + string(filepath.Separator) + "Movie.mkv"
	if err := os.WriteFile(viaLink, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	written, other := filepath.Join(root, "b", "Movie.mkv"), filepath.Join(a, "Movie.mkv")
	if _, err := os.Stat(written); err != nil {
		written, other = other, written
	}
	if _, err := os.Stat(written); err != nil {
		t.Fatalf("cannot find the file the OS wrote for %q: %v", viaLink, err)
	}
	os.Remove(written)

	got := mustKey(t, viaLink)
	if want := mustKey(t, written); got != want {
		t.Fatalf("key(%q) = %q, want %q (the file the OS writes)", viaLink, got, want)
	}
	if never := mustKey(t, other); got == never {
		t.Fatalf("key(%q) = %q, a path the OS never writes", viaLink, got)
	}
}

func TestDestinationKeyFollowsASymlinkedDirectory(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	symlinkOrSkip(t, target, link)
	if got, want := mustKey(t, filepath.Join(link, "Show", "E01.mkv")), mustKey(t, filepath.Join(target, "Show", "E01.mkv")); got != want {
		t.Fatalf("key through link = %q, want %q", got, want)
	}
}

func TestDestinationKeyKeepsAMissingTailUnderTheResolvedPrefix(t *testing.T) {
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := mustKey(t, filepath.Join(dir, "Missing", "Deeper", "Movie.mkv"))
	if want := strings.ToLower(filepath.Join(resolved, "Missing", "Deeper", "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyCleansDotDotAfterAMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	sep := string(filepath.Separator)
	if got, want := mustKey(t, dir+sep+"missing"+sep+".."+sep+"Movie.mkv"), mustKey(t, filepath.Join(dir, "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyResolvesASymlinkReachedAfterAMissingDirectoryAndDotDot(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	symlinkOrSkip(t, target, filepath.Join(dir, "link"))
	sep := string(filepath.Separator)
	got := mustKey(t, dir+sep+"missing"+sep+".."+sep+"link"+sep+"Movie.mkv")
	if want := mustKey(t, filepath.Join(target, "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyFoldsCase(t *testing.T) {
	dir := t.TempDir()
	if got, want := mustKey(t, filepath.Join(dir, "MOVIE.MKV")), mustKey(t, filepath.Join(dir, "movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyIgnoresATrailingSeparator(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Movie.mkv")
	if got, want := mustKey(t, path+string(filepath.Separator)), mustKey(t, path); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyResolvesARelativePathAgainstTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if got, want := mustKey(t, "Movie.mkv"), mustKey(t, filepath.Join(dir, "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
	if !filepath.IsAbs(mustKey(t, "Movie.mkv")) {
		t.Fatal("relative destination keyed as a relative path")
	}
}

func TestDestinationKeyFollowsALongChainOfSymlinks(t *testing.T) {
	for _, links := range []int{41, 45} {
		t.Run(fmt.Sprint(links), func(t *testing.T) {
			root := t.TempDir()
			real := filepath.Join(root, "real")
			if err := os.Mkdir(real, 0755); err != nil {
				t.Fatal(err)
			}
			prev := "real"
			for i := range links {
				name := fmt.Sprintf("l%d", i)
				symlinkOrSkip(t, prev, filepath.Join(root, name))
				prev = name
			}
			if got, want := mustKey(t, filepath.Join(root, prev, "Movie.mkv")), mustKey(t, filepath.Join(real, "Movie.mkv")); got != want {
				t.Fatalf("key through %d links = %q, want %q", links, got, want)
			}
		})
	}
}

func TestSplitLastElementStopsAtTheRootAndSkipsTrailingSeparators(t *testing.T) {
	cases := []struct {
		in, parent, base string
		ok               bool
	}{
		{"/a/b", "/a", "b", true},
		{"/a/b//", "/a", "b", true},
		{"/a", "/", "a", true},
		{"/", "", "", false},
		{"//", "", "", false},
	}
	for _, c := range cases {
		parent, base, ok := splitLastElement(c.in)
		if parent != c.parent || base != c.base || ok != c.ok {
			t.Errorf("splitLastElement(%q) = %q, %q, %v; want %q, %q, %v", c.in, parent, base, ok, c.parent, c.base, c.ok)
		}
	}
}

func TestDestinationKeyFollowsASymlinkBeforeItsDotDotAfterAMissingDirectory(t *testing.T) {
	root := t.TempDir()
	otherSub := filepath.Join(t.TempDir(), "sub")
	if err := os.MkdirAll(otherSub, 0755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, otherSub, filepath.Join(root, "link"))
	sep := string(filepath.Separator)
	got := mustKey(t, root+sep+"missing"+sep+".."+sep+"link"+sep+".."+sep+"Movie.mkv")
	want := mustKey(t, filepath.Join(filepath.Dir(otherSub), "Movie.mkv"))
	if runtime.GOOS == "windows" {
		want = mustKey(t, filepath.Join(root, "Movie.mkv"))
	}
	if got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeySkipsDotBeforeDotDotAfterAMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	sep := string(filepath.Separator)
	if got, want := mustKey(t, dir+sep+"missing"+sep+"."+sep+".."+sep+"Movie.mkv"), mustKey(t, filepath.Join(dir, "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestDestinationKeyRefusesASymlinkCycle(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	symlinkOrSkip(t, b, a)
	symlinkOrSkip(t, a, b)
	requireUnresolvable(t, filepath.Join(a, "Movie.mkv"))
}

func TestInsertRefusesWhileAnUnfinishedLegacyRowCannotBeKeyed(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "downloads.db")
	real := filepath.Join(dir, "real")
	private := filepath.Join(dir, "private")
	for _, d := range []string{real, private} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, real, filepath.Join(private, "link"))
	legacy := filepath.Join(private, "link", "Movie.mkv")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
		VALUES ('Old', 'Old', 'movie', ?, 'paused')`, legacy); err != nil {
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

	var legacyID int
	if err := s.db.QueryRow(`SELECT id FROM downloads WHERE output_path = ?`, legacy).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	before, _ := s.ListDownloads()
	want := fmt.Sprintf("#%d", legacyID)
	if _, err := s.InsertDownload(downloadAt(filepath.Join(real, "Movie.mkv"))); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want a refusal naming download %s", err, want)
	}
	after, _ := s.ListDownloads()
	if len(after) != len(before) {
		t.Fatalf("rows = %d, want %d: the new download must not be stored", len(after), len(before))
	}
}

func TestInsertIgnoresACompletedLegacyRowThatCannotBeKeyed(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "downloads.db")
	private := filepath.Join(dir, "private")
	if err := os.MkdirAll(filepath.Join(private, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
		VALUES ('Old', 'Old', 'movie', ?, 'completed'), ('Blank', 'Blank', 'movie', '', 'paused')`, filepath.Join(private, "sub", "Movie.mkv")); err != nil {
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

	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "Movie.mkv"))); err != nil {
		t.Fatalf("insert: %v", err)
	}
}

func TestDestinationKeyFollowsAnExistingRelativeDirectorySymlink(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"real", "dir"} {
		if err := os.Mkdir(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	symlinkOrSkip(t, filepath.Join("..", "real"), filepath.Join(root, "dir", "link"))
	got := mustKey(t, filepath.Join(root, "dir", "link", "Movie.mkv"))
	if want := mustKey(t, filepath.Join(root, "real", "Movie.mkv")); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
}

func TestInsertDoesNotRefuseForALegacyRowThatFinishedWhileItWasBeingKeyed(t *testing.T) {
	for name, finish := range map[string]string{
		"completed": `UPDATE downloads SET status = 'completed' WHERE id = ?`,
		"removed":   `DELETE FROM downloads WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			dir := t.TempDir()
			legacy := filepath.Join(dir, "Old.mkv")
			res, err := s.db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
				VALUES ('Old', 'Old', 'movie', ?, '', 'downloading')`, legacy)
			if err != nil {
				t.Fatal(err)
			}
			legacyID, _ := res.LastInsertId()
			original := keyLegacyDestination
			t.Cleanup(func() { keyLegacyDestination = original })
			keyLegacyDestination = func(path string) (string, error) {
				if path != legacy {
					return original(path)
				}
				if _, err := s.db.Exec(finish, legacyID); err != nil {
					t.Fatal(err)
				}
				return "", fs.ErrPermission
			}

			if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err != nil {
				t.Fatalf("insert: %v; the legacy row was %s before the refusal", err, name)
			}
		})
	}
}

func TestInsertRefusesForACompletedLegacyRowRequeuedWhileItWasBeingKeyed(t *testing.T) {
	s := openTestStore(t)
	dir := t.TempDir()
	legacy := filepath.Join(dir, "Old.mkv")
	res, err := s.db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
		VALUES ('Old', 'Old', 'movie', ?, '', 'completed')`, legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, _ := res.LastInsertId()
	original := keyLegacyDestination
	t.Cleanup(func() { keyLegacyDestination = original })
	keyLegacyDestination = func(path string) (string, error) {
		if path != legacy {
			return original(path)
		}
		if err := s.UpdateStatus(int(legacyID), "queued", ""); err != nil {
			t.Fatal(err)
		}
		return "", fs.ErrPermission
	}

	want := fmt.Sprintf("#%d", legacyID)
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want a refusal naming download %s", err, want)
	}
}

func TestInsertStillRefusesForALegacyRowThatStaysUnfinishedAndCannotBeKeyed(t *testing.T) {
	s := openTestStore(t)
	dir := t.TempDir()
	legacy := filepath.Join(dir, "Old.mkv")
	res, err := s.db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
		VALUES ('Old', 'Old', 'movie', ?, '', 'downloading')`, legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, _ := res.LastInsertId()
	original := keyLegacyDestination
	t.Cleanup(func() { keyLegacyDestination = original })
	keyLegacyDestination = func(path string) (string, error) {
		if path != legacy {
			return original(path)
		}
		return "", fs.ErrPermission
	}

	want := fmt.Sprintf("#%d", legacyID)
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want a refusal naming download %s", err, want)
	}
}

func TestInsertDoesNotRefuseForALegacyRowThatFinishedWhileLaterRowsWereBeingKeyed(t *testing.T) {
	for name, finish := range map[string]string{
		"completed": `UPDATE downloads SET status = 'completed' WHERE id = ?`,
		"removed":   `DELETE FROM downloads WHERE id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			dir := t.TempDir()
			blocking := filepath.Join(dir, "Old.mkv")
			blockingID := insertLegacy(t, s, blocking, "downloading")
			later := filepath.Join(dir, "Later.mkv")
			insertLegacy(t, s, later, "completed")
			original := keyLegacyDestination
			t.Cleanup(func() { keyLegacyDestination = original })
			keyLegacyDestination = func(path string) (string, error) {
				switch path {
				case blocking:
					return "", fs.ErrPermission
				case later:
					if _, err := s.db.Exec(finish, blockingID); err != nil {
						t.Fatal(err)
					}
				}
				return original(path)
			}

			if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err != nil {
				t.Fatalf("insert: %v; the blocking row was %s while later rows were keyed", err, name)
			}
		})
	}
}

func TestInsertRefusesForAnotherUnkeyableRowWhenTheFirstFinishedDuringKeying(t *testing.T) {
	s := openTestStore(t)
	dir := t.TempDir()
	first := filepath.Join(dir, "First.mkv")
	firstID := insertLegacy(t, s, first, "downloading")
	second := filepath.Join(dir, "Second.mkv")
	secondID := insertLegacy(t, s, second, "downloading")
	original := keyLegacyDestination
	t.Cleanup(func() { keyLegacyDestination = original })
	keyLegacyDestination = func(path string) (string, error) {
		switch path {
		case first:
			return "", fs.ErrPermission
		case second:
			if _, err := s.db.Exec(`DELETE FROM downloads WHERE id = ?`, firstID); err != nil {
				t.Fatal(err)
			}
			return "", fs.ErrPermission
		}
		return original(path)
	}

	want := fmt.Sprintf("#%d", secondID)
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want a refusal naming download %s", err, want)
	}
}

func requireUnresolvable(t *testing.T, path string) error {
	t.Helper()
	key, err := DestinationKey(path)
	if !errors.Is(err, ErrUnresolvableDestination) {
		t.Fatalf("DestinationKey(%q) = %q, %v; want ErrUnresolvableDestination", path, key, err)
	}
	return err
}

func TestDestinationKeyRefusesADanglingSymlinkAsTheFile(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "Movie.mkv")
	symlinkOrSkip(t, filepath.Join(dir, "missing", "Target.mkv"), link)
	requireUnresolvable(t, link)
}

func TestDestinationKeyRefusesADanglingSymlinkWithATrailingSeparator(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "dangling")
	symlinkOrSkip(t, filepath.Join(dir, "gone"), link)
	requireUnresolvable(t, link+string(filepath.Separator))
}

func TestDestinationKeyRefusesADanglingSymlinkBeneathALongChainOfFolderLinks(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, filepath.Join(root, "gone"), filepath.Join(real, "dangling"))
	parent := real
	for i := range 45 {
		link := filepath.Join(root, fmt.Sprintf("link%d", i))
		symlinkOrSkip(t, parent, link)
		parent = link
	}
	requireUnresolvable(t, filepath.Join(parent, "dangling", "Movie.mkv"))
}

func TestDestinationKeyRefusesADanglingSymlinkInTheFolderPath(t *testing.T) {
	for name, target := range map[string]func(root string) string{
		"relative": func(string) string { return filepath.Join("..", "real", "sub") },
		"absolute": func(root string) string { return filepath.Join(root, "real", "sub") },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "dir")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, target(root), filepath.Join(dir, "link"))
			requireUnresolvable(t, filepath.Join(dir, "link", "Show", "E01.mkv"))
		})
	}
}

func TestDestinationKeyRefusesADanglingSymlinkReachedThroughAParentSymlink(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, real, filepath.Join(root, "parent"))
	symlinkOrSkip(t, filepath.Join(root, "parent", "gone"), filepath.Join(real, "dangling"))
	requireUnresolvable(t, filepath.Join(root, "parent", "dangling", "Movie.mkv"))
}

func TestDestinationKeyRefusesAFolderPathThroughAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("on Windows EvalSymlinks reports notes.txt\\sub as not existing, and filepath.Clean removes notes.txt\\.. before resolution")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(file, nil, 0644); err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.Separator)
	requireUnresolvable(t, file+sep+"sub"+sep+"Movie.mkv")
	requireUnresolvable(t, file+sep+".."+sep+"Movie.mkv")
}

func TestDestinationKeyRefusesAFolderItCannotRead(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.MkdirAll(filepath.Join(private, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(private, 0755) })
	if err := requireUnresolvable(t, filepath.Join(private, "sub", "Movie.mkv")); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("err = %v, want it to wrap the permission error", err)
	}
}

func TestInsertRefusesWhileAnUnfinishedLegacyRowHasADanglingSymlink(t *testing.T) {
	for _, tc := range []struct {
		status  string
		refused bool
	}{{"paused", true}, {"completed", false}} {
		t.Run(tc.status, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "downloads.db")
			symlinkOrSkip(t, filepath.Join(dir, "gone"), filepath.Join(dir, "link"))
			db, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(previousReleaseSchema); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
				VALUES ('Dangling', 'Dangling', 'movie', ?, ?)`, filepath.Join(dir, "link", "Old.mkv"), tc.status); err != nil {
				t.Fatal(err)
			}
			db.Close()
			s, err := Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var legacyID int
			if err := s.db.QueryRow(`SELECT id FROM downloads WHERE title = 'Dangling'`).Scan(&legacyID); err != nil {
				t.Fatal(err)
			}

			_, err = s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv")))
			if !tc.refused {
				if err != nil {
					t.Fatalf("insert: %v; a completed legacy row must not block", err)
				}
				return
			}
			if want := fmt.Sprintf("#%d", legacyID); err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, ErrUnresolvableDestination) {
				t.Fatalf("err = %v, want an unresolvable-destination refusal naming download %s", err, want)
			}
		})
	}
}

func insertLegacy(t *testing.T, s *Store, path, status string) int {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, output_key, status)
		VALUES ('Old', 'Old', 'movie', ?, '', ?)`, path, status)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return int(id)
}

func requireStatus(t *testing.T, s *Store, id int, want string) {
	t.Helper()
	got, err := s.GetDownload(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != want {
		t.Fatalf("status = %q, want %q", got.Status, want)
	}
}

func danglingPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	link := filepath.Join(dir, "Movie.mkv")
	symlinkOrSkip(t, filepath.Join(dir, "missing", "Target.mkv"), link)
	return link
}

func TestRequeueDuringKeyingCannotHideAnUnkeyableLegacyRowFromInsert(t *testing.T) {
	s := openTestStore(t)
	dir := t.TempDir()
	unkeyable := insertLegacy(t, s, danglingPath(t), "completed")
	later := filepath.Join(dir, "Later.mkv")
	insertLegacy(t, s, later, "completed")
	original := keyLegacyDestination
	t.Cleanup(func() { keyLegacyDestination = original })
	var requeueErr error
	keyLegacyDestination = func(path string) (string, error) {
		if path == later {
			requeueErr = s.UpdateStatus(unkeyable, "queued", "")
		}
		return original(path)
	}

	_, insertErr := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv")))
	if !errors.Is(requeueErr, ErrUnresolvableDestination) {
		t.Fatalf("requeue err = %v, want ErrUnresolvableDestination", requeueErr)
	}
	if insertErr != nil {
		t.Fatalf("insert: %v", insertErr)
	}
	requireStatus(t, s, unkeyable, "completed")
}

func TestLeavingCompletedOrRequeueingRefusesADestinationThatCannotBeKeyed(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{"completed", "queued"},
		{"completed", "paused"},
		{"completed", "failed"},
		{"failed", "queued"},
		{"paused", "queued"},
	} {
		for name, path := range map[string]string{"dangling symlink": "dangling", "no path": ""} {
			t.Run(tc.from+" to "+tc.to+" with "+name, func(t *testing.T) {
				s := openTestStore(t)
				if path != "" {
					path = danglingPath(t)
				}
				id := insertLegacy(t, s, path, tc.from)
				err := s.UpdateStatus(id, tc.to, "")
				if !errors.Is(err, ErrUnresolvableDestination) && !errors.Is(err, ErrNoDestination) {
					t.Fatalf("err = %v, want a refusal to key the destination", err)
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("#%d", id)) {
					t.Fatalf("message %q does not name the download", err)
				}
				if !strings.Contains(err.Error(), "remove the download") {
					t.Fatalf("message %q does not say to remove the download", err)
				}
				if path != "" && !strings.Contains(err.Error(), "fix its access") {
					t.Fatalf("message %q does not say to fix its access", err)
				}
				requireStatus(t, s, id, tc.from)
			})
		}
	}
}

func TestStatusChangesThatKeepAnUnkeyableRowUnfinishedAreAllowed(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{"downloading", "paused"},
		{"downloading", "failed"},
		{"queued", "downloading"},
		{"downloading", "completed"},
	} {
		t.Run(tc.from+" to "+tc.to, func(t *testing.T) {
			s := openTestStore(t)
			id := insertLegacy(t, s, danglingPath(t), tc.from)
			if err := s.UpdateStatus(id, tc.to, ""); err != nil {
				t.Fatal(err)
			}
			requireStatus(t, s, id, tc.to)
		})
	}
}

func TestRequeueKeysALegacyRowsDestination(t *testing.T) {
	for _, from := range []string{"completed", "failed"} {
		t.Run(from, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Old.mkv")
			id := insertLegacy(t, s, path, from)
			if err := s.UpdateStatus(id, "queued", ""); err != nil {
				t.Fatal(err)
			}
			var key string
			if err := s.db.QueryRow(`SELECT output_key FROM downloads WHERE id = ?`, id).Scan(&key); err != nil {
				t.Fatal(err)
			}
			if want := mustKey(t, path); key != want {
				t.Fatalf("output_key = %q, want %q", key, want)
			}
		})
	}
}

func TestRequeueRefusesADestinationNowOwnedByAnotherDownload(t *testing.T) {
	for name, keyed := range map[string]bool{"keyed": true, "legacy": false} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			path := filepath.Join(t.TempDir(), "Movie.mkv")
			var done int
			if keyed {
				id, err := s.InsertDownload(downloadAt(path))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.UpdateStatus(id, "completed", ""); err != nil {
					t.Fatal(err)
				}
				done = id
			} else {
				done = insertLegacy(t, s, path, "completed")
			}
			owner, err := s.InsertDownload(downloadAt(path))
			if err != nil {
				t.Fatal(err)
			}
			requireOwnedBy(t, s.UpdateStatus(done, "queued", ""), owner)
			requireStatus(t, s, done, "completed")
		})
	}
}

func TestConcurrentRequeuesOfOneDestinationExactlyOneWins(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	ids := []int{insertLegacy(t, s, path, "completed"), insertLegacy(t, s, path, "completed")}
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

func TestRequeueSucceedsWhenItsOwnRowWasRequeuedBeforeTheOwnerLookup(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	done := insertLegacy(t, s, path, "completed")
	other, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	real := findDestinationOwner
	stubOwnerLookup(t, func(s *Store, key, path string) (*DestinationOwnedError, error) {
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, other); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'queued', output_key = ? WHERE id = ?`, key, done); err != nil {
			t.Fatal(err)
		}
		return real(s, key, path)
	})

	if err := s.UpdateStatus(done, "queued", ""); err != nil {
		t.Fatalf("requeue: %v", err)
	}
	requireStatus(t, s, done, "queued")
}

func onceBetweenStatusReadAndWrite(t *testing.T, change func(s *Store)) {
	t.Helper()
	real := betweenStatusReadAndWrite
	fired := false
	betweenStatusReadAndWrite = func(s *Store) {
		if !fired {
			fired = true
			change(s)
		}
	}
	t.Cleanup(func() { betweenStatusReadAndWrite = real })
}

func TestPauseRacingACompletionAndANewOwnerIsRefused(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	first, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStatus(first, "downloading", ""); err != nil {
		t.Fatal(err)
	}
	var second int
	onceBetweenStatusReadAndWrite(t, func(s *Store) {
		if _, err := s.db.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, first); err != nil {
			t.Fatal(err)
		}
		if second, err = s.InsertDownload(downloadAt(path)); err != nil {
			t.Fatal(err)
		}
	})

	err = s.UpdateStatus(first, "paused", "")
	requireOwnedBy(t, err, second)
	requireStatus(t, s, first, "completed")
}

func TestPauseKeepsAKeyAssignedBetweenTheReadAndTheWrite(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "Movie.mkv")
	legacy := insertLegacy(t, s, path, "downloading")
	onceBetweenStatusReadAndWrite(t, func(s *Store) {
		if unkeyed, err := backfillDestinationKeys(s.db); err != nil || unkeyed != nil {
			t.Fatalf("backfill: %v, %v", unkeyed, err)
		}
	})

	if err := s.UpdateStatus(legacy, "paused", ""); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, s, legacy, "paused")
	var key string
	if err := s.db.QueryRow(`SELECT output_key FROM downloads WHERE id = ?`, legacy).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if want := mustKey(t, path); key != want {
		t.Fatalf("output_key = %q, want %q", key, want)
	}
}

func TestOpenKeysKeyableOlderRowsAndInsertRefusesBesideAnUnkeyableOne(t *testing.T) {
	dir := t.TempDir()
	keyable := filepath.Join(dir, "Keyable.mkv")
	dangling := filepath.Join(dir, "Dangling.mkv")
	symlinkOrSkip(t, filepath.Join(dir, "missing", "Target.mkv"), dangling)

	dbPath := filepath.Join(t.TempDir(), "downloads.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(previousReleaseSchema); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{keyable, dangling} {
		if _, err := db.Exec(`INSERT INTO downloads (title, media_title, media_type, output_path, status)
			VALUES ('Legacy', 'Old Show', 'tv', ?, 'paused')`, p); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open with an unkeyable older row: %v", err)
	}
	defer s.Close()
	keys := map[string]string{}
	ids := map[string]int{}
	rows, err := s.db.Query(`SELECT id, output_path, output_key FROM downloads WHERE output_path IN (?, ?)`, keyable, dangling)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int
		var p, k string
		if err := rows.Scan(&id, &p, &k); err != nil {
			t.Fatal(err)
		}
		keys[p] = k
		ids[p] = id
	}
	rows.Close()
	if keys[keyable] != mustKey(t, keyable) {
		t.Fatalf("keyable row key = %q, want %q", keys[keyable], mustKey(t, keyable))
	}
	if k, ok := keys[dangling]; !ok || k != "" {
		t.Fatalf("unkeyable row key = %q (present %v), want it left empty", k, ok)
	}

	before, _ := s.ListDownloads()
	_, err = s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv")))
	if want := fmt.Sprintf("#%d", ids[dangling]); err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, ErrUnresolvableDestination) {
		t.Fatalf("insert beside an unkeyable unfinished older row = %v, want an unresolvable-destination refusal naming download %s", err, want)
	}
	if after, _ := s.ListDownloads(); len(after) != len(before) {
		t.Fatalf("rows = %d, want %d: the refused download must not be stored", len(after), len(before))
	}

	if _, err := s.db.Exec(`UPDATE downloads SET status = 'completed' WHERE id = ?`, ids[dangling]); err != nil {
		t.Fatal(err)
	}
	_, err = s.InsertDownload(downloadAt(keyable))
	requireOwnedBy(t, err, ids[keyable])
	if _, err := s.InsertDownload(downloadAt(filepath.Join(dir, "New.mkv"))); err != nil {
		t.Fatalf("insert beside a completed unkeyable older row = %v, want it stored", err)
	}
}

func TestDestinationKeyResolvesADriveRootedPathAgainstTheCurrentDrive(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive-rooted paths exist only on Windows")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rooted := `\lobster-missing-dir\Movie.mkv`
	if got, want := mustKey(t, rooted), mustKey(t, filepath.VolumeName(wd)+rooted); got != want {
		t.Fatalf("DestinationKey(%q) = %q, want %q", rooted, got, want)
	}
}
