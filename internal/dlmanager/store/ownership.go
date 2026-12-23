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
)

// ErrDestinationOwned matches a DestinationOwnedError.
var ErrDestinationOwned = errors.New("destination already owned by another download")

// ErrNoDestination is returned when a download has no output path.
var ErrNoDestination = errors.New("download has no output path")

// ErrUnresolvableDestination is returned when a download's output path cannot be resolved to one file.
var ErrUnresolvableDestination = errors.New("cannot resolve output path")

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

// DestinationKey returns the lower-cased key under which a download owns path:
// the absolute path with filepath.EvalSymlinks applied to its longest existing
// prefix and the missing rest appended, a ".." in that rest cancelling the
// element before it. Only a missing element shortens the prefix. Any other
// resolution error, or a symlink that does not resolve, returns
// ErrUnresolvableDestination; an error making the path absolute is wrapped
// without it. Windows uses filepath.Abs, which cleans the path as its OS does.
func DestinationKey(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ErrNoDestination
	}
	if runtime.GOOS == "windows" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("resolving output path: %w", err)
		}
		path = abs
	} else if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolving output path: %w", err)
		}
		path = wd + string(filepath.Separator) + path
	}
	resolved, err := resolveExistingPrefix(path)
	if err != nil {
		return "", fmt.Errorf("%w %s: %w", ErrUnresolvableDestination, path, err)
	}
	return strings.ToLower(resolved), nil
}

func resolveExistingPrefix(path string) (string, error) {
	prefix, rest := path, ""
	var childErr error
	for {
		resolved, err := filepath.EvalSymlinks(prefix)
		if err == nil {
			elems := pathElements(rest)
			if len(elems) > 0 {
				if _, lerr := os.Lstat(filepath.Join(resolved, elems[0])); lerr == nil {
					return "", childErr
				}
			}
			for i, elem := range elems {
				if elem == ".." && i > 0 {
					next := append(append([]string{resolved}, elems[:i-1]...), elems[i+1:]...)
					return resolveExistingPrefix(strings.Join(next, string(filepath.Separator)))
				}
			}
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		childErr = err
		parent, base, ok := splitLastElement(prefix)
		if !ok {
			return filepath.Clean(path), nil
		}
		rest = base + string(filepath.Separator) + rest
		prefix = parent
	}
}

func splitLastElement(path string) (parent, base string, ok bool) {
	vol := filepath.VolumeName(path)
	end := len(path)
	for end > len(vol) && os.IsPathSeparator(path[end-1]) {
		end--
	}
	i := end - 1
	for i >= len(vol) && !os.IsPathSeparator(path[i]) {
		i--
	}
	if i < len(vol) {
		return "", "", false
	}
	if i == len(vol) {
		return path[:i+1], path[i+1 : end], true
	}
	return path[:i], path[i+1 : end], true
}

func pathElements(rest string) []string {
	var elems []string
	for _, elem := range strings.Split(filepath.ToSlash(rest), "/") {
		if elem != "" && elem != "." {
			elems = append(elems, elem)
		}
	}
	return elems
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

type unkeyedDownload struct {
	id           int
	path, status string
}

func keyOrParkExistingDownloads(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, output_path, status FROM downloads WHERE output_key = '' ORDER BY id`)
	if err != nil {
		return err
	}
	var pending []unkeyedDownload
	for rows.Next() {
		var d unkeyedDownload
		if err := rows.Scan(&d.id, &d.path, &d.status); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range pending {
		if err := keyExistingDownload(db, d); err != nil {
			return err
		}
	}
	return nil
}

func keyExistingDownload(db *sql.DB, d unkeyedDownload) error {
	key, err := DestinationKey(d.path)
	if err != nil {
		return parkUnkeyed(db, d, fmt.Sprintf("%v; Retry it once the path resolves, or remove it", err))
	}
	res, err := db.Exec(`UPDATE downloads SET output_key = ? WHERE id = ? AND output_key = ''
		AND (status = 'completed' OR NOT EXISTS (
			SELECT 1 FROM downloads WHERE output_key = ? AND status <> 'completed' AND id <> ?))`,
		key, d.id, key, d.id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	owner, err := findDestinationOwner(&Store{db: db}, key, d.path)
	if err != nil || owner == nil {
		return err
	}
	return parkUnkeyed(db, d, fmt.Sprintf("%v; Retry it once #%d completes or is removed", owner, owner.OwnerID))
}

func parkUnkeyed(db *sql.DB, d unkeyedDownload, reason string) error {
	_, err := db.Exec(`UPDATE downloads SET status = 'failed', error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND output_key = '' AND status = ? AND status NOT IN ('failed', 'completed')`,
		reason, d.id, d.status)
	return err
}
