// Package engine defines the download engine interface and implementations.
package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"lobster/internal/safefile"
)

// ProgressFunc is called periodically with download progress.
type ProgressFunc func(doneBytes int64, totalBytes int64)

// Headers are the request headers a stream's CDN requires; zero values mean
// the engine's own defaults.
type Headers struct {
	Referer   string
	UserAgent string
	Origin    string
}

// Engine downloads a stream URL to a local file with resume support.
type Engine interface {
	// Download fetches the stream to outputPath. It and Resume return
	// safefile.ErrInUse when another download keeps writing outputPath.
	// Cancel via ctx to pause or abort. progressFn may be nil.
	Download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error

	// Resume continues a previously interrupted download.
	Resume(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error

	// Type returns the engine type identifier ("http" or "hls").
	Type() string
}

// lockWait is how long a download waits for another one of the same output,
// as a paused one that is still stopping when it is resumed.
var lockWait = 10 * time.Second

const lockPoll = 50 * time.Millisecond

// lockOutput creates outputPath's directory and takes its lock, waiting up
// to lockWait while it is in use. It returns safefile.ErrInUse when it still
// is by then.
func lockOutput(ctx context.Context, outputPath string) (*safefile.OutputLock, error) {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, fmt.Errorf("creating directory: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	for {
		lock, err := safefile.LockOutput(outputPath)
		if !errors.Is(err, safefile.ErrInUse) || time.Now().After(deadline) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

const defaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:109.0) Gecko/20100101 Firefox/121.0"

// apply sets the request headers the stream needs: its User-Agent (a default Firefox one when none is given), and its Referer and Origin when present.
func (h Headers) apply(req *http.Request) {
	ua := h.UserAgent
	if ua == "" {
		ua = defaultUserAgent
	}
	req.Header.Set("User-Agent", ua)
	if h.Referer != "" {
		req.Header.Set("Referer", h.Referer)
	}
	if h.Origin != "" {
		req.Header.Set("Origin", h.Origin)
	}
}
