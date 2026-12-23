package store

import (
	"context"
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

// ErrUnresolvableDestination is returned when a download's output path cannot be resolved to one file.
var ErrUnresolvableDestination = errors.New("cannot resolve output path")

// DestinationOwnedError reports that a download's output path already belongs to an unfinished download.
type DestinationOwnedError struct {
	Path        string
	OwnerID     int
	OwnerTitle  string
	OwnerStatus string
}

func (e *DestinationOwnedError) Error() string {
	if e.OwnerStatus == "stopping" {
		return fmt.Sprintf("%s is still in use by download #%d (%s), which is stopping; try again once it has stopped", e.Path, e.OwnerID, e.OwnerTitle)
	}
	if e.OwnerStatus == "failed" {
		return fmt.Sprintf("%s belongs to failed download #%d (%s); remove it to free the file", e.Path, e.OwnerID, e.OwnerTitle)
	}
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
	return ownerOf(s.db, key, path, 0, true)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func ownerOf(q rowQuerier, key, path string, exceptID int, failedOwns bool) (*DestinationOwnedError, error) {
	owned := &DestinationOwnedError{Path: path}
	err := q.QueryRowContext(context.Background(), `SELECT id, title, status FROM downloads
		WHERE output_key = ? AND status <> 'completed' AND (? OR status <> 'failed') AND id <> ?
		ORDER BY id LIMIT 1`, key, failedOwns, exceptID).
		Scan(&owned.OwnerID, &owned.OwnerTitle, &owned.OwnerStatus)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("finding destination owner: %w", err)
	}
	return owned, nil
}

var (
	beforeKeyingRow = func(id int) {}
	whileKeyingRow  = func(id int) {}
)

type unkeyedDownload struct {
	id   int
	path string
}

func keyOrParkExistingDownloads(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, output_path FROM downloads WHERE output_key = '' ORDER BY id`)
	if err != nil {
		return err
	}
	var pending []unkeyedDownload
	for rows.Next() {
		var d unkeyedDownload
		if err := rows.Scan(&d.id, &d.path); err != nil {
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
		beforeKeyingRow(d.id)
		key, keyErr := DestinationKey(d.path)
		if err := inImmediateTx(db, func(c *sql.Conn) error { return keyOrPark(c, d, key, keyErr) }); err != nil {
			return err
		}
	}
	return nil
}

func inImmediateTx(db *sql.DB, fn func(c *sql.Conn) error) error {
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	err = fn(c)
	if err == nil {
		_, err = c.ExecContext(ctx, "COMMIT")
	}
	if err != nil {
		c.ExecContext(ctx, "ROLLBACK")
	}
	return err
}

func keyOrPark(c *sql.Conn, d unkeyedDownload, key string, keyErr error) error {
	ctx := context.Background()
	var status, current string
	err := c.QueryRowContext(ctx, `SELECT status, output_key FROM downloads WHERE id = ?`, d.id).Scan(&status, &current)
	if err == sql.ErrNoRows || (err == nil && current != "") {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "completed" {
		if keyErr != nil {
			return nil
		}
		return setKey(c, d.id, key)
	}
	if status == "failed" {
		if keyErr != nil {
			return nil
		}
		var held bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM downloads
			WHERE output_key = ? AND status <> 'completed')`, key).Scan(&held); err != nil || held {
			return err
		}
		return setKey(c, d.id, key)
	}
	if keyErr != nil {
		return park(c, d.id, fmt.Sprintf("%v; Retry it once the path resolves, or remove it", keyErr))
	}
	owner := &DestinationOwnedError{Path: d.path}
	err = c.QueryRowContext(ctx, `SELECT id, title FROM downloads
		WHERE output_key = ? AND status NOT IN ('failed', 'completed') LIMIT 1`, key).
		Scan(&owner.OwnerID, &owner.OwnerTitle)
	if err == nil {
		return park(c, d.id, fmt.Sprintf("%v; Retry it once #%d completes or is removed", owner, owner.OwnerID))
	}
	if err != sql.ErrNoRows {
		return err
	}
	if _, err := c.ExecContext(ctx, `UPDATE downloads SET output_key = '' WHERE output_key = ? AND status = 'failed'`, key); err != nil {
		return err
	}
	return setKey(c, d.id, key)
}

func setKey(c *sql.Conn, id int, key string) error {
	whileKeyingRow(id)
	_, err := c.ExecContext(context.Background(), `UPDATE downloads SET output_key = ? WHERE id = ?`, key, id)
	return err
}

func park(c *sql.Conn, id int, reason string) error {
	whileKeyingRow(id)
	_, err := c.ExecContext(context.Background(),
		`UPDATE downloads SET status = 'failed', error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, reason, id)
	return err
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

// ResumeDownload queues the paused download dest was resolved for again,
// claiming its output path as RetryDownload does. It returns ErrNotPaused
// for any other download.
func (s *Store) ResumeDownload(dest Destination, running func(id int) bool) error {
	return s.requeue(dest, "paused", ErrNotPaused, "", running)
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

// RetryDownload requeues the failed download dest was resolved for, with its
// stream cleared so it is resolved again. In the same transaction as the
// status write it keys the download to dest's resolution, taking the key from
// any failed download that holds it. It returns DestinationKey's
// error when the path cannot be resolved, a *DestinationOwnedError while a
// download that has not completed or failed holds the key or while running
// reports a failed holder as still running, and ErrNotFailed for a download
// that has not failed; a refused retry changes nothing. running may be nil.
func (s *Store) RetryDownload(dest Destination, running func(id int) bool) error {
	return s.requeue(dest, "failed", ErrNotFailed, ", stream_url = '', stream_type = '', referer = '', user_agent = ''", running)
}

// Destination is a download's output path as ResolveDestination resolved it.
type Destination struct {
	id        int
	path, key string
	keyErr    error
}

// ResolveDestination reads a download's output path, which never changes
// after it is queued, and resolves it with DestinationKey for RetryDownload
// or ResumeDownload. It returns ErrNotFound for an unknown download.
func (s *Store) ResolveDestination(id int) (Destination, error) {
	dest := Destination{id: id}
	err := s.db.QueryRow(`SELECT output_path FROM downloads WHERE id = ?`, id).Scan(&dest.path)
	if err == sql.ErrNoRows {
		return dest, fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	if err != nil {
		return dest, fmt.Errorf("resolving download %d: %w", id, err)
	}
	dest.key, dest.keyErr = DestinationKey(dest.path)
	return dest, nil
}

func (s *Store) requeue(dest Destination, from string, wrongStatus error, alsoSet string, running func(id int) bool) error {
	id, path, key, keyErr := dest.id, dest.path, dest.key, dest.keyErr
	beforeRequeueTx(id)
	return inImmediateTx(s.db, func(c *sql.Conn) error {
		ctx := context.Background()
		var status string
		err := c.QueryRowContext(ctx, `SELECT status FROM downloads WHERE id = ?`, id).Scan(&status)
		if err == sql.ErrNoRows {
			return fmt.Errorf("download %d %w", id, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("requeueing download %d: %w", id, err)
		}
		if status != from {
			return fmt.Errorf("download %d is %s: %w", id, status, wrongStatus)
		}
		whileRequeueTx(id)
		if errors.Is(keyErr, ErrNoDestination) {
			return fmt.Errorf("download #%d: %w; remove the download", id, keyErr)
		}
		if keyErr != nil {
			return fmt.Errorf("download #%d: %w; fix its access or remove the download", id, keyErr)
		}
		owner, err := ownerOf(c, key, path, id, false)
		if err != nil {
			return err
		}
		if owner != nil {
			return owner
		}
		if owner, err := runningFailedHolder(c, key, path, id, running); err != nil || owner != nil {
			if err != nil {
				return err
			}
			return owner
		}
		if _, err := c.ExecContext(ctx, `UPDATE downloads SET output_key = '' WHERE output_key = ? AND status = 'failed' AND id <> ?`, key, id); err != nil {
			return fmt.Errorf("requeueing download %d: %w", id, err)
		}
		if _, err := c.ExecContext(ctx, `UPDATE downloads SET status = 'queued', error = '', output_key = ?, updated_at = CURRENT_TIMESTAMP`+alsoSet+`
			WHERE id = ?`, key, id); err != nil {
			return fmt.Errorf("requeueing download %d: %w", id, err)
		}
		return nil
	})
}

func runningFailedHolder(c *sql.Conn, key, path string, exceptID int, running func(id int) bool) (*DestinationOwnedError, error) {
	if running == nil {
		return nil, nil
	}
	rows, err := c.QueryContext(context.Background(), `SELECT id, title FROM downloads
		WHERE output_key = ? AND status = 'failed' AND id <> ? ORDER BY id`, key, exceptID)
	if err != nil {
		return nil, fmt.Errorf("finding destination owner: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		holder := &DestinationOwnedError{Path: path, OwnerStatus: "stopping"}
		if err := rows.Scan(&holder.OwnerID, &holder.OwnerTitle); err != nil {
			return nil, fmt.Errorf("finding destination owner: %w", err)
		}
		if running(holder.OwnerID) {
			return holder, nil
		}
	}
	return nil, rows.Err()
}

var (
	beforeRequeueTx = func(id int) {}
	whileRequeueTx  = func(id int) {}
)
