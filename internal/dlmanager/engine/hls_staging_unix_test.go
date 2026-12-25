//go:build !windows

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type cleanupLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *cleanupLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestHLSDownloadSucceedsAndLogsWhenStagedFilesCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	partsDir := StagingDir(out)
	t.Cleanup(func() { _ = os.Chmod(partsDir, 0o755) })

	var log cleanupLog
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, Logf: log.logf}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		if done == total {
			if err := os.Chmod(partsDir, 0o555); err != nil {
				t.Errorf("making staging directory read-only: %v", err)
			}
		}
	})
	if err != nil {
		t.Fatalf("download failed because cleanup failed: %v", err)
	}

	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Errorf("output not written: info = %v, err = %v", info, err)
	}
	if len(log.lines) == 0 || !strings.Contains(strings.Join(log.lines, "\n"), "seg_00000.ts") {
		t.Errorf("cleanup failure not logged: %q", log.lines)
	}
}

func TestHLSDownloadLogsNothingWhenForeignEntriesKeepTheStagingDirectory(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	foreign := filepath.Join(StagingDir(out), "notes.txt")
	if err := os.MkdirAll(filepath.Dir(foreign), 0o755); err != nil {
		t.Fatalf("creating staging directory: %v", err)
	}
	if err := os.WriteFile(foreign, []byte("notes"), 0o644); err != nil {
		t.Fatalf("writing foreign file: %v", err)
	}

	var log cleanupLog
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, Logf: log.logf}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	assertContent(t, foreign, "notes")
	if len(log.lines) != 0 {
		t.Errorf("expected leftover logged as a failure: %q", log.lines)
	}
}

func TestHLSDownloadReplacesASegmentNamedSymlinkWithoutWritingToItsTarget(t *testing.T) {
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
	if err := os.Symlink(target, filepath.Join(partsDir, "seg_00000.ts")); err != nil {
		t.Fatalf("linking segment name: %v", err)
	}

	downloadThreeSegments(t, out)

	assertContent(t, target, "elsewhere")
	assertContent(t, out, strings.Repeat("FAKE_TS_SEGMENT_DATA_1234567890", 3))
	assertGone(t, partsDir)
}

type fakeFFmpeg struct {
	argvPath, listPath string
}

func installFakeFFmpeg(t *testing.T) fakeFFmpeg {
	t.Helper()
	dir := t.TempDir()
	fake := fakeFFmpeg{argvPath: filepath.Join(dir, "argv"), listPath: filepath.Join(dir, "list")}
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\0' \"$a\"; done > '" + fake.argvPath + "'\n" +
		"prev=\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$prev\" = -i ] && [ ! -e '" + fake.listPath + "' ]; then cat \"$a\" > '" + fake.listPath + "' || exit 1; fi\n" +
		"  prev=\"$a\"\n" +
		"done\n" +
		"[ -z \"$FAKE_FFMPEG_FAILS\" ] || exit 1\n" +
		"printf muxed > \"$prev\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatalf("writing fake ffmpeg: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return fake
}

func (f fakeFFmpeg) inputs(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.argvPath)
	if err != nil {
		t.Fatalf("fake ffmpeg was never run: %v", err)
	}
	argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	var inputs []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-i" {
			inputs = append(inputs, argv[i+1])
		}
	}
	return inputs
}

func TestHLSSubtitleMuxGivesFFmpegItsOwnConcatListBesideAForeignConcatTxt(t *testing.T) {
	fake := installFakeFFmpeg(t)
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	partsDir := StagingDir(out)
	foreignDir := filepath.Join(partsDir, "concat.txt")
	if err := os.MkdirAll(foreignDir, 0o755); err != nil {
		t.Fatalf("creating foreign directory: %v", err)
	}

	const subtitleURL = "https://subs.example/en.vtt"
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, SubtitleURL: subtitleURL}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}

	assertContent(t, out, "muxed")
	assertContent(t, fake.listPath, "file 'seg_00000.ts'\nfile 'seg_00001.ts'\nfile 'seg_00002.ts'\n")
	inputs := fake.inputs(t)
	if len(inputs) != 2 || inputs[1] != subtitleURL {
		t.Fatalf("ffmpeg inputs = %q, want the concat list then %q", inputs, subtitleURL)
	}
	if matched, _ := filepath.Match("concat-*.txt", inputs[0]); !matched {
		t.Errorf("concat list passed as %q, want a bare concat-*.txt name", inputs[0])
	}
	entries, err := os.ReadDir(partsDir)
	if err != nil {
		t.Fatalf("reading staging directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "concat.txt" || !entries[0].IsDir() {
		t.Errorf("staging directory holds %v, want only the foreign concat.txt directory", entries)
	}
}

func TestHLSSubtitleMuxFailureLeavesSegmentsButNoConcatList(t *testing.T) {
	installFakeFFmpeg(t)
	t.Setenv("FAKE_FFMPEG_FAILS", "1")
	srv := makeHLSServer(t, 3)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	e := &HLSEngine{Client: srv.Client(), RetryDelay: 1 * time.Millisecond, SubtitleURL: "https://subs.example/en.vtt"}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded although ffmpeg failed")
	}

	entries, err := os.ReadDir(StagingDir(out))
	if err != nil {
		t.Fatalf("reading staging directory: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if got, want := strings.Join(names, " "), "seg_00000.ts seg_00001.ts seg_00002.ts"; got != want {
		t.Errorf("staging directory holds %q, want %q", got, want)
	}
}
