package dlmanager

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lobster/internal/dlmanager/store"
)

func runToFinalStatus(t *testing.T, outputPath string) (ProgressUpdate, *store.Download, []byte) {
	t.Helper()
	data := make([]byte, 2*1024)
	rand.Read(data)
	mgr, srv, _ := setupTestManager(t, data)
	p, row := runQueued(t, mgr, srv.URL, outputPath)
	return p, row, data
}

func runQueued(t *testing.T, mgr *Manager, streamURL, outputPath string) (ProgressUpdate, *store.Download) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mgr.wg.Wait() }()
	mgr.Start(ctx)

	id, err := mgr.Queue(&store.Download{
		Title: "T", MediaTitle: "T", MediaType: "movie",
		StreamURL: streamURL, StreamType: "http",
		OutputPath: outputPath, Status: "queued",
	})
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case p := <-mgr.Progress():
			if p.DownloadID == id && (p.Status == "completed" || p.Status == "failed") {
				row, err := mgr.store.GetDownload(id)
				if err != nil {
					t.Fatalf("reading download %d: %v", id, err)
				}
				return p, row
			}
		case <-deadline:
			t.Fatal("timed out waiting for a final status")
		}
	}
}

func TestManagerRefusesOutputPathThatClimbsOutOfItsDirectory(t *testing.T) {
	dir := filepath.Join(absTempDir(t), "downloads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	escaped := filepath.Join(filepath.Dir(dir), "escape.mkv")

	p, row, _ := runToFinalStatus(t, dir+"/../escape.mkv")

	assertFailedAsUnsafe(t, p, row)
	if _, err := os.Stat(escaped); !os.IsNotExist(err) {
		t.Errorf("file written outside the download directory: %v", err)
	}
}

func TestManagerRefusesRelativeOutputPath(t *testing.T) {
	mgr, srv, dir := setupTestManager(t, []byte("video"))
	t.Chdir(dir)
	p, row := runQueued(t, mgr, srv.URL, "relative.mkv")

	assertFailedAsUnsafe(t, p, row)
}

func assertFailedAsUnsafe(t *testing.T, p ProgressUpdate, row *store.Download) {
	t.Helper()
	if p.Status != "failed" || !strings.Contains(p.Error, "unsafe output path") {
		t.Errorf("progress status %q error %q, want failed with an unsafe output path error", p.Status, p.Error)
	}
	if row.Status != "failed" || !strings.Contains(row.Error, "unsafe output path") {
		t.Errorf("stored status %q error %q, want failed with an unsafe output path error", row.Status, row.Error)
	}
}

func TestManagerStillDownloadsOldStyleQueuedPath(t *testing.T) {
	dir := absTempDir(t)
	old := dir + "/Fate/Zero.mkv"

	p, _, data := runToFinalStatus(t, old)

	if p.Status != "completed" {
		t.Fatalf("status %q error %q, want completed", p.Status, p.Error)
	}
	got, err := os.ReadFile(filepath.FromSlash(old))
	if err != nil || len(got) != len(data) {
		t.Errorf("old-style path not written: %d bytes, err %v", len(got), err)
	}
}
