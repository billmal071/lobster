package store

import (
	"fmt"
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
	for status, reach := range map[string]func(s *Store, id int) error{
		"queued": func(*Store, int) error { return nil },
		"downloading": func(s *Store, id int) error {
			claimed, err := s.ClaimNextQueued()
			if err == nil && (claimed == nil || claimed.ID != id) {
				err = fmt.Errorf("claimed %+v, want #%d", claimed, id)
			}
			return err
		},
		"paused": (*Store).PauseDownload,
	} {
		t.Run(status, func(t *testing.T) {
			s := openTestStore(t)
			first, second := twoDownloadsAtOnePath(t, s)
			if err := retryDownload(s, first, nil); err != nil {
				t.Fatal(err)
			}
			if err := reach(s, first); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, first); got.Status != status || got.Key == "" {
				t.Fatalf("first = %+v, want it %s with its key", got, status)
			}
			requireOwnedBy(t, retryDownload(s, second, nil), first)
			if got := stateOf(t, s, second); got.Status != "failed" || got.Key != "" {
				t.Fatalf("refused download = %+v, want it failed with no key", got)
			}
			requireEveryClaimingRowKeyedOnce(t, s)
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
			if err := retryDownload(s, second, nil); err != nil {
				t.Fatalf("RetryDownload beside a %s download with its path = %v, want it queued", status, err)
			}
		})
	}
}
