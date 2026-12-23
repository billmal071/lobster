// Package store provides SQLite-backed persistence for download state.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Download represents a queued or active download.
type Download struct {
	ID            int
	Title         string
	MediaTitle    string
	MediaType     string // "movie" or "tv"
	Year          string // release year, disambiguates same-title works at resolve time
	FromCatalogue bool
	Season        int
	Episode       int
	MediaID       string // provider content ID
	EpisodeID     string // provider episode ID
	StreamURL     string
	StreamType    string // "hls" or "http"
	Referer       string
	UserAgent     string
	OutputPath    string
	SubtitleURL   string
	Status        string // pending, queued, downloading, paused, completed, failed
	Error         string
	TotalBytes    int64
	DoneBytes     int64
	TotalSegments int
	DoneSegments  int
	Attempt       int // set only by ClaimNextQueued
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Segment represents an HLS segment tracked for resume.
type Segment struct {
	ID         int
	DownloadID int
	Idx        int
	URL        string
	Completed  bool
}

// Store wraps a SQLite database for download persistence.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS downloads (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    title          TEXT NOT NULL,
    media_title    TEXT NOT NULL,
    media_type     TEXT NOT NULL,
    year           TEXT NOT NULL DEFAULT '',
    from_catalogue INTEGER NOT NULL DEFAULT 0,
    season         INTEGER DEFAULT 0,
    episode        INTEGER DEFAULT 0,
    media_id       TEXT NOT NULL DEFAULT '',
    episode_id     TEXT NOT NULL DEFAULT '',
    stream_url     TEXT NOT NULL DEFAULT '',
    stream_type    TEXT NOT NULL DEFAULT '',
    referer        TEXT DEFAULT '',
    user_agent     TEXT NOT NULL DEFAULT '',
    output_path    TEXT NOT NULL,
    output_key     TEXT NOT NULL DEFAULT '',
    subtitle_url   TEXT DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'queued',
    error          TEXT DEFAULT '',
    total_bytes    INTEGER DEFAULT 0,
    done_bytes     INTEGER DEFAULT 0,
    total_segments INTEGER DEFAULT 0,
    done_segments  INTEGER DEFAULT 0,
    attempt        INTEGER NOT NULL DEFAULT 0,
    created_at     DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at     DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS segments (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    download_id INTEGER NOT NULL REFERENCES downloads(id) ON DELETE CASCADE,
    idx         INTEGER NOT NULL,
    url         TEXT NOT NULL,
    completed   BOOLEAN DEFAULT 0,
    UNIQUE(download_id, idx)
);
`

// Open creates or opens a SQLite database at the given path.
// Use ":memory:" for testing.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	// For in-memory databases, we must limit to one connection because
	// each connection to ":memory:" creates a separate database.
	// For file-backed databases, this is still safe with WAL mode.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, fmt.Errorf("setting busy timeout: %w", err)
	}

	// Enable WAL mode for better concurrent read/write performance.
	if err := execWhileLocked(db, "PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("setting WAL mode: %w", err)
	}

	// Enable foreign keys for CASCADE deletes.
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		db.Close()
		return nil, fmt.Errorf("enabling foreign keys: %w", err)
	}

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating schema: %w", err)
	}

	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

// execWhileLocked runs a statement, retrying for up to five seconds while
// another process holds the database: SQLite does not honour busy_timeout
// when a journal-mode switch collides with another connection's open.
func execWhileLocked(db *sql.DB, stmt string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := db.Exec(stmt)
		if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// migrate brings a database created by an older release up to the current
// schema. CREATE TABLE IF NOT EXISTS is a no-op against an existing table, so
// columns added after a release need an explicit ALTER here.
func migrate(db *sql.DB) error {
	for _, col := range []struct{ name, ddl string }{
		{"year", "ALTER TABLE downloads ADD COLUMN year TEXT NOT NULL DEFAULT ''"},
		{"user_agent", "ALTER TABLE downloads ADD COLUMN user_agent TEXT NOT NULL DEFAULT ''"},
		{"from_catalogue", "ALTER TABLE downloads ADD COLUMN from_catalogue INTEGER NOT NULL DEFAULT 0"},
		{"output_key", "ALTER TABLE downloads ADD COLUMN output_key TEXT NOT NULL DEFAULT ''"},
		{"attempt", "ALTER TABLE downloads ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0"},
	} {
		has, err := hasColumn(db, "downloads", col.name)
		if err != nil {
			return fmt.Errorf("inspecting downloads schema: %w", err)
		}
		if has {
			continue
		}
		if err := addColumn(db, col.ddl); err != nil {
			return fmt.Errorf("adding downloads.%s: %w", col.name, err)
		}
	}
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS downloads_output_key ON downloads(output_key)"); err != nil {
		return fmt.Errorf("indexing downloads.output_key: %w", err)
	}
	if err := keyOrParkExistingDownloads(db); err != nil {
		return fmt.Errorf("keying existing downloads: %w", err)
	}
	return nil
}

// addColumn runs an ALTER TABLE ADD COLUMN, treating a column another process
// added since hasColumn looked as success.
func addColumn(db *sql.DB, ddl string) error {
	_, err := db.Exec(ddl)
	if err != nil && strings.Contains(err.Error(), "duplicate column name") {
		return nil
	}
	return err
}

// hasColumn reports whether a table already defines a column.
func hasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(context.Background(), "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close closes the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// InsertDownload adds a new download and returns its ID. It returns a
// *DestinationOwnedError when a download that has not completed owns the
// output path.
func (s *Store) InsertDownload(d *Download) (int, error) {
	key, err := DestinationKey(d.OutputPath)
	if err != nil {
		return 0, err
	}
	for range insertAttempts {
		id, inserted, err := s.insertUnowned(d, key)
		if err != nil || inserted {
			return id, err
		}
		owner, err := findDestinationOwner(s, key, d.OutputPath)
		if err != nil {
			return 0, err
		}
		if owner != nil {
			return 0, owner
		}
	}
	return 0, fmt.Errorf("inserting download: the owner of %s kept changing; try again", d.OutputPath)
}

const insertAttempts = 3

func (s *Store) insertUnowned(d *Download, key string) (int, bool, error) {
	res, err := s.db.Exec(`
		INSERT INTO downloads (title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, output_key, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM downloads WHERE output_key = ? AND status <> 'completed')`,
		d.Title, d.MediaTitle, d.MediaType, d.Year, d.FromCatalogue, d.Season, d.Episode,
		d.MediaID, d.EpisodeID, d.StreamURL, d.StreamType, d.Referer, d.UserAgent,
		d.OutputPath, key, d.SubtitleURL, d.Status, d.Error,
		d.TotalBytes, d.DoneBytes, d.TotalSegments, d.DoneSegments,
		key,
	)
	if err != nil {
		return 0, false, fmt.Errorf("inserting download: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("inserting download: %w", err)
	}
	if n == 0 {
		return 0, false, nil
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("getting insert ID: %w", err)
	}
	return int(id), true, nil
}

// GetDownload retrieves a download by ID.
func (s *Store) GetDownload(id int) (*Download, error) {
	d := &Download{}
	err := s.db.QueryRow(`
		SELECT id, title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments,
			created_at, updated_at
		FROM downloads WHERE id = ?`, id,
	).Scan(
		&d.ID, &d.Title, &d.MediaTitle, &d.MediaType, &d.Year, &d.FromCatalogue, &d.Season, &d.Episode,
		&d.MediaID, &d.EpisodeID, &d.StreamURL, &d.StreamType, &d.Referer, &d.UserAgent,
		&d.OutputPath, &d.SubtitleURL, &d.Status, &d.Error,
		&d.TotalBytes, &d.DoneBytes, &d.TotalSegments, &d.DoneSegments,
		&d.CreatedAt, &d.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("getting download: %w", err)
	}
	return d, nil
}

// ListDownloads returns all downloads ordered by creation time (FIFO).
func (s *Store) ListDownloads() ([]Download, error) {
	rows, err := s.db.Query(`
		SELECT id, title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments,
			created_at, updated_at
		FROM downloads ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing downloads: %w", err)
	}
	defer rows.Close()

	var result []Download
	for rows.Next() {
		var d Download
		if err := rows.Scan(
			&d.ID, &d.Title, &d.MediaTitle, &d.MediaType, &d.Year, &d.FromCatalogue, &d.Season, &d.Episode,
			&d.MediaID, &d.EpisodeID, &d.StreamURL, &d.StreamType, &d.Referer, &d.UserAgent,
			&d.OutputPath, &d.SubtitleURL, &d.Status, &d.Error,
			&d.TotalBytes, &d.DoneBytes, &d.TotalSegments, &d.DoneSegments,
			&d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning download: %w", err)
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

// UpdateStatus sets the status and optional error message for a download.
// A change that claims the download's destination keys it in the same
// transaction as the status write: leaving "completed", leaving "failed" for
// any status but "completed", or queueing a download that has no key. It
// returns DestinationKey's error when the path cannot be keyed, and a
// *DestinationOwnedError when another download that has not completed holds
// the key.
func (s *Store) UpdateStatus(id int, status, errMsg string) error {
	var path string
	err := s.db.QueryRow(`SELECT output_path FROM downloads WHERE id = ?`, id).Scan(&path)
	if err == sql.ErrNoRows {
		return fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("updating status: %w", err)
	}
	pathKey, keyErr := DestinationKey(path)
	beforeStatusTx(id)
	return inImmediateTx(s.db, func(c *sql.Conn) error {
		return setStatus(c, id, status, errMsg, path, pathKey, keyErr)
	})
}

var (
	beforeStatusTx = func(id int) {}
	whileStatusTx  = func(id int) {}
)

func setStatus(c *sql.Conn, id int, status, errMsg, path, pathKey string, keyErr error) error {
	ctx := context.Background()
	var current, key string
	err := c.QueryRowContext(ctx, `SELECT status, output_key FROM downloads WHERE id = ?`, id).Scan(&current, &key)
	if err == sql.ErrNoRows {
		return fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("updating status: %w", err)
	}
	whileStatusTx(id)
	if claimsDestination(current, status, key) {
		if key == "" {
			if errors.Is(keyErr, ErrNoDestination) {
				return fmt.Errorf("download #%d: %w; remove the download", id, keyErr)
			}
			if keyErr != nil {
				return fmt.Errorf("download #%d: %w; fix its access or remove the download", id, keyErr)
			}
			key = pathKey
		}
		owner, err := ownerOf(c, key, path, id)
		if err != nil {
			return err
		}
		if owner != nil {
			return owner
		}
	}
	if _, err := c.ExecContext(ctx, `
		UPDATE downloads SET status = ?, error = ?, output_key = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, status, errMsg, key, id); err != nil {
		return fmt.Errorf("updating status: %w", err)
	}
	return nil
}

func claimsDestination(current, status, key string) bool {
	switch {
	case status == "completed":
		return false
	case current == "completed":
		return true
	case current == "failed":
		return status != "failed"
	default:
		return key == "" && status == "queued"
	}
}

// UpdateProgress updates byte and segment progress counters.
func (s *Store) UpdateProgress(id int, doneBytes int64, doneSegments int) error {
	res, err := s.db.Exec(`
		UPDATE downloads SET done_bytes = ?, done_segments = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, doneBytes, doneSegments, id)
	if err != nil {
		return fmt.Errorf("updating progress: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	return nil
}

// UpdateStreamInfo sets the resolved stream URL, type, referer and user agent.
func (s *Store) UpdateStreamInfo(id int, streamURL, streamType, referer, userAgent string) error {
	res, err := s.db.Exec(`
		UPDATE downloads SET stream_url = ?, stream_type = ?, referer = ?, user_agent = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, streamURL, streamType, referer, userAgent, id)
	if err != nil {
		return fmt.Errorf("updating stream info: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	return nil
}

// DeleteDownload removes a download and its segments (via CASCADE).
func (s *Store) DeleteDownload(id int) error {
	res, err := s.db.Exec("DELETE FROM downloads WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting download: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("download %d %w", id, ErrNotFound)
	}
	return nil
}

// RecoverStale finds downloads stuck in "downloading" state older than maxAge
// and resets them to "paused" so they can be resumed.
func (s *Store) RecoverStale(maxAge time.Duration) ([]Download, error) {
	cutoff := time.Now().Add(-maxAge)
	_, err := s.db.Exec(`
		UPDATE downloads SET status = 'paused', updated_at = CURRENT_TIMESTAMP
		WHERE status = 'downloading' AND updated_at < ?`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("recovering stale downloads: %w", err)
	}

	rows, err := s.db.Query(`
		SELECT id, title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments,
			created_at, updated_at
		FROM downloads WHERE status = 'paused' ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing recovered downloads: %w", err)
	}
	defer rows.Close()

	var result []Download
	for rows.Next() {
		var d Download
		if err := rows.Scan(
			&d.ID, &d.Title, &d.MediaTitle, &d.MediaType, &d.Year, &d.FromCatalogue, &d.Season, &d.Episode,
			&d.MediaID, &d.EpisodeID, &d.StreamURL, &d.StreamType, &d.Referer, &d.UserAgent,
			&d.OutputPath, &d.SubtitleURL, &d.Status, &d.Error,
			&d.TotalBytes, &d.DoneBytes, &d.TotalSegments, &d.DoneSegments,
			&d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning recovered download: %w", err)
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

// ClearCompleted removes all downloads with status "completed".
func (s *Store) ClearCompleted() error {
	_, err := s.db.Exec("DELETE FROM downloads WHERE status = 'completed'")
	if err != nil {
		return fmt.Errorf("clearing completed: %w", err)
	}
	return nil
}

// InsertSegments bulk-inserts HLS segments for a download.
func (s *Store) InsertSegments(downloadID int, segments []Segment) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(`
		INSERT INTO segments (download_id, idx, url, completed)
		VALUES (?, ?, ?, 0)`)
	if err != nil {
		return fmt.Errorf("preparing statement: %w", err)
	}
	defer stmt.Close()

	for _, seg := range segments {
		if _, err := stmt.Exec(downloadID, seg.Idx, seg.URL); err != nil {
			return fmt.Errorf("inserting segment %d: %w", seg.Idx, err)
		}
	}

	// Update total_segments count on the download.
	if _, err := tx.Exec(`
		UPDATE downloads SET total_segments = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, len(segments), downloadID); err != nil {
		return fmt.Errorf("updating total segments: %w", err)
	}

	return tx.Commit()
}

// GetSegments returns all segments for a download, ordered by index.
func (s *Store) GetSegments(downloadID int) ([]Segment, error) {
	rows, err := s.db.Query(`
		SELECT id, download_id, idx, url, completed
		FROM segments WHERE download_id = ? ORDER BY idx ASC`, downloadID)
	if err != nil {
		return nil, fmt.Errorf("getting segments: %w", err)
	}
	defer rows.Close()

	var result []Segment
	for rows.Next() {
		var seg Segment
		if err := rows.Scan(&seg.ID, &seg.DownloadID, &seg.Idx, &seg.URL, &seg.Completed); err != nil {
			return nil, fmt.Errorf("scanning segment: %w", err)
		}
		result = append(result, seg)
	}
	return result, rows.Err()
}

// MarkSegmentDone marks a specific segment as completed.
func (s *Store) MarkSegmentDone(downloadID, idx int) error {
	_, err := s.db.Exec(`
		UPDATE segments SET completed = 1
		WHERE download_id = ? AND idx = ?`, downloadID, idx)
	if err != nil {
		return fmt.Errorf("marking segment done: %w", err)
	}
	return nil
}

// CountSegments returns total and completed segment counts.
func (s *Store) CountSegments(downloadID int) (total, done int, err error) {
	err = s.db.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(completed), 0)
		FROM segments WHERE download_id = ?`, downloadID).Scan(&total, &done)
	if err != nil {
		return 0, 0, fmt.Errorf("counting segments: %w", err)
	}
	return total, done, nil
}

// NextQueued returns the oldest download with status "queued", or nil if none.
func (s *Store) NextQueued() (*Download, error) {
	d := &Download{}
	err := s.db.QueryRow(`
		SELECT id, title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments,
			created_at, updated_at
		FROM downloads WHERE status = 'queued'
		ORDER BY created_at ASC LIMIT 1`,
	).Scan(
		&d.ID, &d.Title, &d.MediaTitle, &d.MediaType, &d.Year, &d.FromCatalogue, &d.Season, &d.Episode,
		&d.MediaID, &d.EpisodeID, &d.StreamURL, &d.StreamType, &d.Referer, &d.UserAgent,
		&d.OutputPath, &d.SubtitleURL, &d.Status, &d.Error,
		&d.TotalBytes, &d.DoneBytes, &d.TotalSegments, &d.DoneSegments,
		&d.CreatedAt, &d.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting next queued: %w", err)
	}
	return d, nil
}

// ClaimNextQueued atomically finds the oldest queued download, sets its
// status to "downloading" and starts a new attempt at it, returning it with
// that attempt. Returns nil if no queued work exists.
func (s *Store) ClaimNextQueued() (*Download, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback()

	d := &Download{}
	err = tx.QueryRow(`
		SELECT id, title, media_title, media_type, year, from_catalogue, season, episode,
			media_id, episode_id, stream_url, stream_type, referer, user_agent,
			output_path, subtitle_url, status, error,
			total_bytes, done_bytes, total_segments, done_segments, attempt,
			created_at, updated_at
		FROM downloads WHERE status = 'queued'
		ORDER BY created_at ASC LIMIT 1`,
	).Scan(
		&d.ID, &d.Title, &d.MediaTitle, &d.MediaType, &d.Year, &d.FromCatalogue, &d.Season, &d.Episode,
		&d.MediaID, &d.EpisodeID, &d.StreamURL, &d.StreamType, &d.Referer, &d.UserAgent,
		&d.OutputPath, &d.SubtitleURL, &d.Status, &d.Error,
		&d.TotalBytes, &d.DoneBytes, &d.TotalSegments, &d.DoneSegments, &d.Attempt,
		&d.CreatedAt, &d.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claiming next queued: %w", err)
	}

	d.Attempt++
	_, err = tx.Exec(`UPDATE downloads SET status = 'downloading', attempt = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, d.Attempt, d.ID)
	if err != nil {
		return nil, fmt.Errorf("updating claimed download: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing claim: %w", err)
	}

	d.Status = "downloading"
	return d, nil
}

// FinishAttempt records a worker attempt's outcome. It changes the row only
// while that attempt is the latest claim and the download is still
// downloading, and returns ErrAttemptOver otherwise.
func (s *Store) FinishAttempt(id, attempt int, status, errMsg string) error {
	res, err := s.db.Exec(`UPDATE downloads SET status = ?, error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND attempt = ? AND status = 'downloading'`, status, errMsg, id, attempt)
	if err != nil {
		return fmt.Errorf("recording download %d %s: %w", id, status, err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return fmt.Errorf("download %d attempt %d: %w", id, attempt, ErrAttemptOver)
}

// AttemptIsCurrent reports whether attempt is the latest claim of a download
// that is still downloading.
func (s *Store) AttemptIsCurrent(id, attempt int) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM downloads WHERE id = ? AND attempt = ? AND status = 'downloading'`, id, attempt).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking download %d attempt: %w", id, err)
	}
	return n > 0, nil
}
