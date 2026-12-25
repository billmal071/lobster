//go:build !windows

package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func downloadThreeSegments(t *testing.T, out string) {
	t.Helper()
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s still exists: lstat err = %v", path, err)
	}
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s: content = %q, err = %v, want %q", path, got, err, want)
	}
}

func TestHLSDownloadRemovesOnlyTheLinkWhenStagingPathIsASymlink(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")
	target := filepath.Join(dir, "library")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("creating link target: %v", err)
	}
	foreign := filepath.Join(target, "seg_00007.ts")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o644); err != nil {
		t.Fatalf("writing foreign file: %v", err)
	}
	if err := os.Symlink(target, StagingDir(out)); err != nil {
		t.Fatalf("linking staging path: %v", err)
	}

	downloadThreeSegments(t, out)

	assertContent(t, foreign, "foreign")
	assertGone(t, StagingDir(out))
}

func TestHLSDownloadRemovesSegmentNamedSymlinkButNotItsTarget(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")
	partsDir := StagingDir(out)
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	target := filepath.Join(dir, "elsewhere.ts")
	if err := os.WriteFile(target, []byte("elsewhere"), 0o644); err != nil {
		t.Fatalf("writing link target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(partsDir, "seg_00004.ts")); err != nil {
		t.Fatalf("linking segment name: %v", err)
	}

	downloadThreeSegments(t, out)

	assertGone(t, partsDir)
	assertContent(t, target, "elsewhere")
}

func TestHLSDownloadRemovesConcatSymlinkButNotItsTarget(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "output.mkv")
	partsDir := StagingDir(out)
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	target := filepath.Join(dir, "list.txt")
	if err := os.WriteFile(target, []byte("list"), 0o644); err != nil {
		t.Fatalf("writing link target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(partsDir, "concat.txt")); err != nil {
		t.Fatalf("linking concat.txt: %v", err)
	}

	downloadThreeSegments(t, out)

	assertGone(t, partsDir)
	assertContent(t, target, "list")
}
