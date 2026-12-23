package store

import (
	"path/filepath"
	"testing"
)

func twoDownloadsAtOnePath(t *testing.T, s *Store) (first, second int) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "A.mkv")
	first, err := s.InsertDownload(downloadAt(path))
	if err != nil {
		t.Fatal(err)
	}
	second, err = s.InsertDownload(downloadAt(filepath.Join(dir, "B.mkv")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE downloads SET status = 'failed', output_key = '', output_path = ?`, path); err != nil {
		t.Fatal(err)
	}
	return first, second
}

func TestRetryOfAnUnkeyedDownloadIsRefusedWhileAnotherUnfinishedOneHasItsPath(t *testing.T) {
	for _, status := range []string{"queued", "downloading", "paused"} {
		t.Run(status, func(t *testing.T) {
			s := openTestStore(t)
			first, second := twoDownloadsAtOnePath(t, s)
			if _, err := s.db.Exec(`UPDATE downloads SET status = ? WHERE id = ?`, status, first); err != nil {
				t.Fatal(err)
			}
			requireOwnedBy(t, s.RetryDownload(second), first)
			if d, _ := s.GetDownload(second); d.Status != "failed" {
				t.Fatalf("refused download = %s, want failed", d.Status)
			}
		})
	}
}

func TestRetryOfAnUnkeyedDownloadIsNotRefusedByAFinishedOneWithItsPath(t *testing.T) {
	for _, status := range []string{"failed", "completed"} {
		t.Run(status, func(t *testing.T) {
			s := openTestStore(t)
			first, second := twoDownloadsAtOnePath(t, s)
			if _, err := s.db.Exec(`UPDATE downloads SET status = ? WHERE id = ?`, status, first); err != nil {
				t.Fatal(err)
			}
			if err := s.RetryDownload(second); err != nil {
				t.Fatalf("RetryDownload beside a %s download with its path = %v, want it queued", status, err)
			}
		})
	}
}
