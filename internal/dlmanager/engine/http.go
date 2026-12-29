package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// download writes the stream to outputPath+".part" through one open handle and renames it over outputPath on success, unless ctx was cancelled by then: the .part is then removed and outputPath left as it was. It retries with exponential backoff up to MaxRetries attempts (three when unset), each attempt continuing from the bytes already in the .part, and leaves the .part in place when it fails. It stops without retrying when the .part name no longer names the file it holds.
func (e *HTTPEngine) download(ctx context.Context, streamURL, outputPath string, hdr Headers, progressFn ProgressFunc, resume bool) error {
	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return fmt.Errorf("creating directory: %w", err)
	}

	part, _, err := safefile.Resume(outputPath, 0o644)
	if err != nil {
		return fmt.Errorf("opening part file: %w", err)
	}
	defer part.Keep()
	fromStart := !resume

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

		var accepted bool
		accepted, lastErr = e.doRequest(ctx, streamURL, part, hdr, progressFn, fromStart)
		fromStart = fromStart && !accepted
		if lastErr == nil {
			if err := ctx.Err(); err != nil {
				part.Abort()
				return err
			}
			if err := commitPart(part); err != nil && !errors.Is(err, safefile.ErrModeNotFinal) {
				return fmt.Errorf("publishing download: %w", err)
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(lastErr, safefile.ErrChanged) {
			return lastErr
		}
	}
	return fmt.Errorf("after %d attempts: %w", maxRetries, lastErr)
}

var commitPart = (*safefile.Stage).Commit

// doRequest makes one request for url, asking for the bytes after the end of
// part, where it also moves the write position, or for the whole file when
// fromStart is set, and appends the body to part. A response with the whole
// file restarts part from the beginning; partial content is refused when no
// range was asked for or when its Content-Range is malformed or starts at
// another byte, and a body that ends before the total it declares is an error.
// It returns ErrChanged, writing nothing, when the part's name no longer
// names the open file, as after another worker published it: that is checked
// before the request and again before a response is written. Part is not
// changed before a response is accepted, which accepted reports.
func (e *HTTPEngine) doRequest(ctx context.Context, url string, part *safefile.Stage, hdr Headers, progressFn ProgressFunc, fromStart bool) (accepted bool, err error) {
	if err := part.Verify(); err != nil {
		return false, fmt.Errorf("checking part file: %w", err)
	}
	f := part.File()
	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return false, fmt.Errorf("reading part file: %w", err)
	}
	if fromStart {
		offset = 0
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Errorf("creating request: %w", err)
	}

	hdr.apply(req)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := e.Client.Do(req)
	if err != nil {
		return false, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	var declaredTotal int64
	switch resp.StatusCode {
	case http.StatusOK:
		if err := part.Truncate(); err != nil {
			return false, fmt.Errorf("restarting part file: %w", err)
		}
		offset = 0
	case http.StatusPartialContent:
		if offset == 0 {
			return false, fmt.Errorf("partial content for a request without a range")
		}
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			start, total := parseContentRange(cr)
			if start != offset {
				return false, fmt.Errorf("partial content %q is not a byte range starting at byte %d", cr, offset)
			}
			declaredTotal = total
		}
		if err := part.Verify(); err != nil {
			return false, fmt.Errorf("checking part file: %w", err)
		}
	default:
		return false, fmt.Errorf("unexpected status %d", resp.StatusCode)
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
				return true, fmt.Errorf("writing: %w", wErr)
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
			return true, fmt.Errorf("reading: %w", readErr)
		}
	}

	// Final progress report.
	if progressFn != nil {
		progressFn(written, totalBytes)
	}

	if written < declaredTotal {
		return true, fmt.Errorf("received %d of the %d bytes the server declared", written, declaredTotal)
	}
	return true, nil
}

// parseContentRange reads "bytes start-end/total" and returns start and
// total, with total 0 when it is "*". It returns a start of -1 for another
// unit, a missing or non-numeric part, an end before start and a total not
// past end.
func parseContentRange(v string) (start, total int64) {
	unit, rest, _ := strings.Cut(v, " ")
	span, size, _ := strings.Cut(rest, "/")
	first, last, _ := strings.Cut(span, "-")
	from, errFrom := strconv.ParseUint(first, 10, 63)
	to, errTo := strconv.ParseUint(last, 10, 63)
	if !strings.EqualFold(unit, "bytes") || errFrom != nil || errTo != nil || to < from {
		return -1, 0
	}
	if size == "*" {
		return int64(from), 0
	}
	whole, err := strconv.ParseUint(size, 10, 63)
	if err != nil || whole <= to {
		return -1, 0
	}
	return int64(from), int64(whole)
}
