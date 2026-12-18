package store

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"
)

var instanceIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

func reopen(t *testing.T, path string) string {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return s.InstanceID()
}

func TestInstanceIDIsStableAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	first := reopen(t, path)
	if !instanceIDPattern.MatchString(first) {
		t.Fatalf("InstanceID = %q, want 16 lowercase hex digits", first)
	}
	if again := reopen(t, path); again != first {
		t.Fatalf("InstanceID after reopen = %q, want %q", again, first)
	}
}

func TestTwoDatabasesHaveDifferentInstanceIDs(t *testing.T) {
	dir := t.TempDir()
	a := reopen(t, filepath.Join(dir, "a.db"))
	b := reopen(t, filepath.Join(dir, "b.db"))
	if a == b {
		t.Fatalf("both databases have instance id %q", a)
	}
}

func TestDatabaseFromAnOlderReleaseGetsAStableInstanceID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downloads.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE downloads (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, media_title TEXT NOT NULL,
		media_type TEXT NOT NULL, season INTEGER DEFAULT 0, episode INTEGER DEFAULT 0, media_id TEXT NOT NULL DEFAULT '',
		episode_id TEXT NOT NULL DEFAULT '', stream_url TEXT NOT NULL DEFAULT '', stream_type TEXT NOT NULL DEFAULT '',
		referer TEXT DEFAULT '', output_path TEXT NOT NULL, subtitle_url TEXT DEFAULT '', status TEXT NOT NULL DEFAULT 'queued',
		error TEXT DEFAULT '', total_bytes INTEGER DEFAULT 0, done_bytes INTEGER DEFAULT 0, total_segments INTEGER DEFAULT 0,
		done_segments INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	first := reopen(t, path)
	if !instanceIDPattern.MatchString(first) {
		t.Fatalf("InstanceID = %q, want 16 lowercase hex digits", first)
	}
	if again := reopen(t, path); again != first {
		t.Fatalf("InstanceID after reopen = %q, want %q", again, first)
	}
}
