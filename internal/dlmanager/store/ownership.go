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
