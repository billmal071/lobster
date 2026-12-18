package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// ErrDestinationOwned matches a DestinationOwnedError.
var ErrDestinationOwned = errors.New("destination already owned by another download")

// ErrNoDestination is returned when a download has no output path.
var ErrNoDestination = errors.New("download has no output path")

// ErrNotFound is returned for a download id the queue does not hold.
var ErrNotFound = errors.New("not found")

// ErrNotActive is returned when cancelling or pausing a download that already completed or failed.
var ErrNotActive = errors.New("download is not active")

// ErrNotPaused is returned when resuming a download that is not paused.
var ErrNotPaused = errors.New("only a paused download can be resumed")

// ErrNotFailed is returned when retrying a download that has not failed.
var ErrNotFailed = errors.New("only a failed download can be retried")

// DestinationOwnedError reports that a download's output path already belongs to an unfinished download.
type DestinationOwnedError struct {
	Path       string
	OwnerID    int
	OwnerTitle string
}

func (e *DestinationOwnedError) Error() string {
	return fmt.Sprintf("%s is already in the download queue as #%d (%s)", e.Path, e.OwnerID, e.OwnerTitle)
}

func (e *DestinationOwnedError) Is(target error) bool { return target == ErrDestinationOwned }

// DestinationKey returns the key under which a download owns path: the absolute
// path with symlinks in its existing part resolved, lower-cased on every OS.
func DestinationKey(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ErrNoDestination
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolving output path: %w", err)
	}
	resolved, err := resolveExistingPrefix(abs)
	if err != nil {
		return "", err
	}
	return strings.ToLower(resolved), nil
}

func resolveExistingPrefix(abs string) (string, error) {
	cur, rest := abs, ""
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("resolving output path: %w", err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

var findDestinationOwner = (*Store).destinationOwner

func (s *Store) destinationOwner(key, path string) (*DestinationOwnedError, error) {
	owned := &DestinationOwnedError{Path: path}
	err := s.db.QueryRow(`SELECT id, title FROM downloads
		WHERE output_key = ? AND status <> 'completed' ORDER BY id LIMIT 1`, key).
		Scan(&owned.OwnerID, &owned.OwnerTitle)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("finding destination owner: %w", err)
	}
	return owned, nil
}

func backfillDestinationKeys(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, output_path FROM downloads WHERE output_key = ''`)
	if err != nil {
		return err
	}
	type row struct {
		id   int
		path string
	}
	var pending []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.path); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range pending {
		key, err := DestinationKey(r.path)
		if err != nil {
			continue
		}
		if _, err := db.Exec(`UPDATE downloads SET output_key = ? WHERE id = ? AND output_key = ''`, key, r.id); err != nil {
			return err
		}
	}
	return nil
}

// CancelDownload marks a download that has not completed or failed as failed
// with "cancelled by user". It returns ErrNotActive for a completed or failed
// download and leaves that row unchanged.
func (s *Store) CancelDownload(id int) error {
	return s.transition(id, "failed", "cancelled by user", "status NOT IN ('completed', 'failed')", ErrNotActive)
}

// PauseDownload marks a download that has not completed or failed as paused.
// It returns ErrNotActive for a completed or failed download.
func (s *Store) PauseDownload(id int) error {
	return s.transition(id, "paused", "", "status NOT IN ('completed', 'failed')", ErrNotActive)
}

// ResumeDownload queues a paused download again. It returns ErrNotPaused for
// any other download.
func (s *Store) ResumeDownload(id int) error {
	return s.transition(id, "queued", "", "status = 'paused'", ErrNotPaused)
}

func (s *Store) transition(id int, status, errMsg, from string, refused error) error {
	res, err := s.db.Exec(`UPDATE downloads SET status = ?, error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND `+from, status, errMsg, id)
	if err != nil {
		return fmt.Errorf("setting download %d %s: %w", id, status, err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	d, err := s.GetDownload(id)
	if err != nil {
		return err
	}
	return fmt.Errorf("download %d is %s: %w", id, d.Status, refused)
}

// RetryDownload requeues a failed download with its stream cleared so it is
// resolved again. In the same statement it refuses the retry while another
// download that has not completed owns the output path, returning a
// *DestinationOwnedError. A download that has not failed gets ErrNotFailed.
func (s *Store) RetryDownload(id int) error {
	for range insertAttempts {
		res, err := s.db.Exec(`UPDATE downloads
			SET status = 'queued', error = '', stream_url = '', stream_type = '', referer = '', user_agent = '',
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = 'failed' AND NOT EXISTS (
				SELECT 1 FROM downloads AS other
				WHERE other.output_key = downloads.output_key AND other.id <> downloads.id AND other.status <> 'completed')`, id)
		if err != nil {
			return fmt.Errorf("retrying download: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		d, err := s.GetDownload(id)
		if err != nil {
			return err
		}
		if d.Status != "failed" {
			return fmt.Errorf("download %d is %s: %w", id, d.Status, ErrNotFailed)
		}
		owner, err := s.otherDestinationOwner(id, d.OutputPath)
		if err != nil {
			return err
		}
		if owner != nil {
			return owner
		}
	}
	return fmt.Errorf("retrying download %d: the owner of its output path kept changing; try again", id)
}

func (s *Store) otherDestinationOwner(id int, path string) (*DestinationOwnedError, error) {
	owned := &DestinationOwnedError{Path: path}
	err := s.db.QueryRow(`SELECT other.id, other.title FROM downloads AS self
		JOIN downloads AS other ON other.output_key = self.output_key
		WHERE self.id = ? AND other.id <> self.id AND other.status <> 'completed'
		ORDER BY other.id LIMIT 1`, id).
		Scan(&owned.OwnerID, &owned.OwnerTitle)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("finding destination owner: %w", err)
	}
	return owned, nil
}
