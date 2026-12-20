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

// ErrNotFound is returned for a download id the queue does not hold.
var ErrNotFound = errors.New("not found")

// ErrNotActive is returned when cancelling or pausing a download that already completed or failed.
var ErrNotActive = errors.New("download is not active")

// ErrNotPaused is returned when resuming a download that is not paused.
var ErrNotPaused = errors.New("only a paused download can be resumed")

// ErrNotFailed is returned when retrying a download that has not failed.
var ErrNotFailed = errors.New("only a failed download can be retried")

// ErrAttemptOver is returned when a worker attempt no longer owns its download's row.
var ErrAttemptOver = errors.New("attempt no longer owns the download")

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

// DestinationKey returns the lower-cased key under which a download owns path.
// It applies ".." where the OS does: Windows cleans the path before following
// symlinks; elsewhere filepath.EvalSymlinks resolves the longest existing
// prefix of the path as written, and a ".." in the missing rest cancels the
// element before it before resolving again. A symlink whose target is missing
// is followed by its text, since the OS creates the target. A relative path is
// taken from the working directory.
func DestinationKey(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", ErrNoDestination
	}
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolving output path: %w", err)
		}
		path = wd + string(filepath.Separator) + path
	}
	resolved, err := resolveExistingPrefix(path, 0)
	if err != nil {
		return "", err
	}
	return strings.ToLower(resolved), nil
}

const maxSymlinkHops = 40

var errTooManySymlinks = errors.New("too many symlinks")

func resolveExistingPrefix(path string, hops int) (string, error) {
	if runtime.GOOS == "windows" {
		path = filepath.Clean(path)
	}
	prefix, rest := path, ""
	for {
		resolved, err := filepath.EvalSymlinks(prefix)
		if err == nil {
			links, err := countSymlinks(prefix, maxSymlinkHops-hops)
			if err != nil {
				return "", fmt.Errorf("resolving output path %s: %w", path, err)
			}
			hops += links
			elems := pathElements(rest)
			for i, elem := range elems {
				if elem == ".." && i == 0 {
					next := append([]string{filepath.Dir(resolved)}, elems[1:]...)
					return resolveExistingPrefix(strings.Join(next, string(filepath.Separator)), hops)
				}
				if elem == ".." {
					next := append(append([]string{resolved}, elems[:i-1]...), elems[i+1:]...)
					return resolveExistingPrefix(strings.Join(next, string(filepath.Separator)), hops)
				}
			}
			return filepath.Join(resolved, rest), nil
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("resolving output path: %w", err)
		}
		parent, base, ok := splitLastElement(prefix)
		if !ok {
			return filepath.Clean(path), nil
		}
		if target, isLink := danglingLinkTarget(prefix, parent); isLink {
			if hops >= maxSymlinkHops {
				return "", fmt.Errorf("resolving output path %s: %w", path, errTooManySymlinks)
			}
			return resolveExistingPrefix(target+string(filepath.Separator)+rest, hops+1)
		}
		rest = base + string(filepath.Separator) + rest
		prefix = parent
	}
}

func countSymlinks(path string, limit int) (int, error) {
	vol := filepath.VolumeName(path)
	dest := vol + string(filepath.Separator)
	pending := pathElements(path[len(vol):])
	links := 0
	for len(pending) > 0 {
		elem := pending[0]
		pending = pending[1:]
		if elem == ".." {
			dest = filepath.Dir(dest)
			continue
		}
		next := filepath.Join(dest, elem)
		info, err := os.Lstat(next)
		if err != nil {
			return links, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			dest = next
			continue
		}
		links++
		if links > limit {
			return links, errTooManySymlinks
		}
		target, err := os.Readlink(next)
		if err != nil {
			return links, err
		}
		targetVol := filepath.VolumeName(target)
		if rooted := target[len(targetVol):]; rooted != "" && os.IsPathSeparator(rooted[0]) {
			if targetVol == "" {
				targetVol = filepath.VolumeName(dest)
			}
			dest = targetVol + string(filepath.Separator)
			target = rooted
		}
		pending = append(pathElements(target), pending...)
	}
	return links, nil
}

func danglingLinkTarget(link, parent string) (string, bool) {
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return "", false
	}
	target, err := os.Readlink(link)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = parent + string(filepath.Separator) + target
	}
	return target, true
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

var keyLegacyDestination = DestinationKey

func backfillDestinationKeys(db *sql.DB) (unkeyed, err error) {
	rows, err := db.Query(`SELECT id, output_path, status FROM downloads WHERE output_key = ''`)
	if err != nil {
		return nil, err
	}
	type row struct {
		id     int
		path   string
		status string
	}
	var pending []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.path, &r.status); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, r := range pending {
		key, keyErr := keyLegacyDestination(r.path)
		if keyErr != nil {
			if unkeyed != nil || r.status == "completed" || errors.Is(keyErr, ErrNoDestination) {
				continue
			}
			unfinished, err := stillUnfinished(db, r.id)
			if err != nil {
				return nil, err
			}
			if unfinished {
				unkeyed = fmt.Errorf("cannot check download #%d's output path %s; fix its access or remove the download: %w", r.id, r.path, keyErr)
			}
			continue
		}
		if _, err := db.Exec(`UPDATE downloads SET output_key = ? WHERE id = ? AND output_key = ''`, key, r.id); err != nil {
			return nil, err
		}
	}
	return unkeyed, nil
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

func stillUnfinished(db *sql.DB, id int) (bool, error) {
	var status string
	err := db.QueryRow(`SELECT status FROM downloads WHERE id = ?`, id).Scan(&status)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status != "completed", nil
}
