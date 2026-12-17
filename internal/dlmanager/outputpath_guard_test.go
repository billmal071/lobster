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

func runToFinalStatus(t *testing.T, outputPath string) (ProgressUpdate, []byte) {
	t.Helper()
	data := make([]byte, 2*1024)
	rand.Read(data)
	mgr, srv, _ := setupTestManager(t, data)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mgr.wg.Wait() }()
	mgr.Start(ctx)

	id, err := mgr.Queue(&store.Download{
		Title: "T", MediaTitle: "T", MediaType: "movie",
		StreamURL: srv.URL, StreamType: "http",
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
				return p, data
			}
		case <-deadline:
			t.Fatal("timed out waiting for a final status")
		}
	}
}

func TestManagerRefusesOutputPathThatClimbsOutOfItsDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "downloads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	escaped := filepath.Join(filepath.Dir(dir), "escape.mkv")

	p, _ := runToFinalStatus(t, dir+"/../escape.mkv")

	if p.Status != "failed" || !strings.Contains(p.Error, "unsafe output path") {
		t.Errorf("status %q error %q, want failed with an unsafe output path error", p.Status, p.Error)
	}
	if _, err := os.Stat(escaped); !os.IsNotExist(err) {
		t.Errorf("file written outside the download directory: %v", err)
	}
}

func TestManagerRefusesRelativeOutputPath(t *testing.T) {
	t.Chdir(t.TempDir())
	p, _ := runToFinalStatus(t, "relative.mkv")

	if p.Status != "failed" || !strings.Contains(p.Error, "unsafe output path") {
		t.Errorf("status %q error %q, want failed with an unsafe output path error", p.Status, p.Error)
	}
}

func TestManagerStillDownloadsOldStyleQueuedPath(t *testing.T) {
	dir := t.TempDir()
	old := dir + "/Fate/Zero.mkv"

	p, data := runToFinalStatus(t, old)

	if p.Status != "completed" {
		t.Fatalf("status %q error %q, want completed", p.Status, p.Error)
	}
	got, err := os.ReadFile(filepath.FromSlash(old))
	if err != nil || len(got) != len(data) {
		t.Errorf("old-style path not written: %d bytes, err %v", len(got), err)
	}
}
