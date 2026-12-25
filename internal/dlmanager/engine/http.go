package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"lobster/internal/safefile"
)

// HTTPEngine downloads files via HTTP with byte-range resume.
type HTTPEngine struct {
	Client     *http.Client
	RetryDelay time.Duration // base delay for retries; 0 defaults to 2s
	MaxRetries int           // max download attempts; 0 defaults to 3
}

func (e *HTTPEngine) Type() string { return "http" }

// Download fetches the full file from streamURL to outputPath, starting over any .part an earlier download left.
func (e *HTTPEngine) Download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.download(ctx, streamURL, outputPath, hdr, progressFn, false)
}

// Resume continues a partial download from the bytes already in the .part file.
func (e *HTTPEngine) Resume(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.download(ctx, streamURL, outputPath, hdr, progressFn, true)
}

// download writes the stream to outputPath+".part" through one open handle and renames it over outputPath on success. It retries with exponential backoff up to MaxRetries attempts (three when unset), each attempt continuing from the bytes already in the .part, and leaves the .part in place when it fails.
func (e *HTTPEngine) download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, resume bool) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return fmt.Errorf("creating directory: %w", err)
	}

	part, _, err := safefile.Resume(outputPath, 0o644)
	if err != nil {
		return fmt.Errorf("opening part file: %w", err)
	}
	defer part.Keep()
	if !resume {
		if err := part.Truncate(); err != nil {
			return fmt.Errorf("restarting part file: %w", err)
		}
	}

	maxRetries := e.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}

	var lastErr error
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			base := e.RetryDelay
			if base == 0 {
				base = 2 * time.Second
			}
			delay := base * time.Duration(1<<uint(attempt-1))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		lastErr = e.doRequest(ctx, streamURL, part, hdr, progressFn)
		if lastErr == nil {
			if err := part.Commit(); err != nil {
				return fmt.Errorf("publishing download: %w", err)
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("after %d attempts: %w", maxRetries, lastErr)
}

// doRequest makes one request for url, asking for the bytes after those already in part, and appends the body to part. A server that ignores the range restarts part from the beginning.
func (e *HTTPEngine) doRequest(ctx context.Context, url string, part *safefile.Stage, hdr Headers, progressFn ProgressFunc) error {
	f := part.File()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("reading part file: %w", err)
	}
	offset := info.Size()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	hdr.apply(req)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := e.Client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		if err := part.Truncate(); err != nil {
			return fmt.Errorf("restarting part file: %w", err)
		}
		offset = 0
	case http.StatusPartialContent:
	default:
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var totalBytes int64
	if resp.ContentLength > 0 {
		totalBytes = resp.ContentLength + offset
	}

	// Copy with progress reporting.
	buf := make([]byte, 32*1024)
	written := offset
	lastReport := time.Now()

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return fmt.Errorf("writing: %w", wErr)
			}
			written += int64(n)

			if progressFn != nil && time.Since(lastReport) >= 500*time.Millisecond {
				progressFn(written, totalBytes)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("reading: %w", readErr)
		}
	}

	// Final progress report.
	if progressFn != nil {
		progressFn(written, totalBytes)
	}

	return nil
}
