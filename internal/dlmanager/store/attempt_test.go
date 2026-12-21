package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func claim(t *testing.T, s *Store) *Download {
	t.Helper()
	d, err := s.ClaimNextQueued()
	if err != nil || d == nil {
		t.Fatalf("claim = %+v, %v", d, err)
	}
	return d
}

func TestAnOldQueueGainsAttemptsAndClaimsItsRow(t *testing.T) {
	s, err := Open(oldSchemaDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := claim(t, s)
	if d.Attempt != 1 {
		t.Fatalf("first claim of an old row = attempt %d, want 1", d.Attempt)
	}
	if err := s.FinishAttempt(d.ID, d.Attempt, "completed", ""); err != nil {
		t.Fatal(err)
	}
}

func TestEachClaimStartsANewAttempt(t *testing.T) {
	s := openTestStore(t)
	id, err := s.InsertDownload(&Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: filepath.Join(t.TempDir(), "a.mkv"), Status: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	first := claim(t, s)
	if err := s.UpdateStatus(id, "queued", ""); err != nil {
		t.Fatal(err)
	}
	second := claim(t, s)
	if first.Attempt == second.Attempt {
		t.Fatalf("both claims got attempt %d", first.Attempt)
	}
	current, err := s.AttemptIsCurrent(id, first.Attempt)
	if err != nil || current {
		t.Fatalf("first attempt current = %v, %v; want false", current, err)
	}
	current, err = s.AttemptIsCurrent(id, second.Attempt)
	if err != nil || !current {
		t.Fatalf("second attempt current = %v, %v; want true", current, err)
	}
}

func TestFinishAttemptRecordsOnlyTheCurrentDownloadingAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		stale  bool
	}{
		{"stale attempt", "downloading", true},
		{"paused", "paused", false},
		{"queued", "queued", false},
		{"cancelled", "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			id, err := s.InsertDownload(&Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: filepath.Join(t.TempDir(), "a.mkv"), Status: "queued"})
			if err != nil {
				t.Fatal(err)
			}
			d := claim(t, s)
			attempt := d.Attempt
			if tc.stale {
				attempt--
			}
			if err := s.UpdateStatus(id, tc.status, "kept"); err != nil {
				t.Fatal(err)
			}
			if err := s.FinishAttempt(id, attempt, "completed", ""); !errors.Is(err, ErrAttemptOver) {
				t.Fatal("FinishAttempt recorded an attempt that does not own the row")
			}
			got, _ := s.GetDownload(id)
			if got.Status != tc.status || got.Error != "kept" {
				t.Fatalf("row = %s %q, want %s %q", got.Status, got.Error, tc.status, "kept")
			}
		})
	}
}

func TestFinishAttemptOfAMissingDownloadFails(t *testing.T) {
	s := openTestStore(t)
	if err := s.FinishAttempt(42, 1, "completed", ""); !errors.Is(err, ErrAttemptOver) {
		t.Fatal("FinishAttempt(42) succeeded")
	}
	if current, err := s.AttemptIsCurrent(42, 1); err != nil || current {
		t.Fatalf("AttemptIsCurrent(42) = %v, %v; want false, nil", current, err)
	}
}
