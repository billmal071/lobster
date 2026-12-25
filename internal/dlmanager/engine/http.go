package engine

import (
	"context"
	"errors"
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

// Download fetches the full file from streamURL to outputPath.
func (e *HTTPEngine) Download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	return e.download(ctx, streamURL, outputPath, hdr, progressFn, 0)
}

// Resume continues a partial download by checking the .part file size. A .part with more than one link is restarted from zero instead, leaving the other link untouched.
func (e *HTTPEngine) Resume(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc) error {
	partPath := outputPath + ".part"
	info, err := os.Stat(partPath)
	if err != nil || info.Size() == 0 {
		return e.Download(ctx, streamURL, outputPath, hdr, progressFn)
	}
	if f, err := safefile.Open(partPath); errors.Is(err, safefile.ErrLinked) {
		return e.Download(ctx, streamURL, outputPath, hdr, progressFn)
	} else if err == nil {
		f.Close()
	}
	return e.download(ctx, streamURL, outputPath, hdr, progressFn, info.Size())
}

// download writes the stream to outputPath+".part" and renames it into place on success. It retries with exponential backoff up to MaxRetries attempts (three when unset), resuming each retry from the bytes already on disk.
func (e *HTTPEngine) download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, offset int64) error {
	partPath := outputPath + ".part"

	if err := os.MkdirAll(filepath.Dir(partPath), 0755); err != nil {
		return fmt.Errorf("creating directory: %w", err)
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
			offset = resumeOffset(partPath, offset)
		}

		lastErr = e.doRequest(ctx, streamURL, partPath, hdr, progressFn, offset)
		if lastErr == nil {
			return os.Rename(partPath, outputPath)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if safefile.Refused(lastErr) {
			return lastErr
		}
	}
	return fmt.Errorf("after %d attempts: %w", maxRetries, lastErr)
}

// resumeOffset returns where the next attempt resumes: the size of the partial on disk, or zero while it is still hard-linked, so a restart stays a restart until lobster has created its own file.
func resumeOffset(partPath string, offset int64) int64 {
	info, err := os.Stat(partPath)
	if err != nil {
		return offset
	}
	if f, err := safefile.Open(partPath); errors.Is(err, safefile.ErrLinked) {
		return 0
	} else if err == nil {
		f.Close()
	}
	return info.Size()
}

// doRequest makes one request for url, asking for a byte range from offset when it is positive, and appends the body to partPath. A server that ignores the range restarts the file from the beginning.
func (e *HTTPEngine) doRequest(ctx context.Context, url, partPath string, hdr Headers, progressFn ProgressFunc, offset int64) error {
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

	// Handle range response.
	switch resp.StatusCode {
	case http.StatusOK:
		// Server doesn't support range or fresh download. Start from beginning.
		offset = 0
	case http.StatusPartialContent:
		// Range request honored, append to existing file.
	default:
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var totalBytes int64
	if resp.ContentLength > 0 {
		totalBytes = resp.ContentLength + offset
	}

	var f *os.File
	if offset > 0 && resp.StatusCode == http.StatusPartialContent {
		f, err = safefile.OpenAppend(partPath)
	} else {
		offset = 0
		f, err = safefile.Create(partPath, 0o644)
	}
	if err != nil {
		return fmt.Errorf("opening part file: %w", err)
	}
	defer f.Close()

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
