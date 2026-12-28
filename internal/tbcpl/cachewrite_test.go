package tbcpl

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func onlyEntry(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("cache directory holds %q, want the cache file alone", names)
	}
	return entries[0].Name()
}

func TestLoadPublishesTheCacheByRenamingACompleteFileOverIt(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	cl := NewClient(cache, time.Hour, nil, nil)
	renames := 0
	cl.rename = func(oldpath, newpath string) error {
		renames++
		if newpath != cache || filepath.Dir(oldpath) != filepath.Dir(cache) || oldpath == cache {
			t.Errorf("rename(%q, %q), want a file beside the cache moved onto %q", oldpath, newpath, cache)
		}
		if got, _ := os.ReadFile(oldpath); string(got) != altJSON {
			t.Errorf("file about to be published = %q, want the whole refreshed list", got)
		}
		if got, _ := os.ReadFile(cache); string(got) != sampleJSON {
			t.Errorf("cache before the rename = %q, want the old list untouched", got)
		}
		return os.Rename(oldpath, newpath)
	}
	cl.Load(context.Background(), "")
	if renames != 1 {
		t.Fatalf("cache published by %d renames, want 1", renames)
	}
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("cache = %q, want the refreshed list", got)
	}
	onlyEntry(t, filepath.Dir(cache))
}

func TestLoadKeepsTheOldCacheWhenTheNewOneCannotBeMovedIntoPlace(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	var log recorder
	cl := NewClient(cache, time.Hour, log.printf, nil)
	cl.rename = func(string, string) error { return errors.New("destination is open elsewhere") }
	cl.sleep = func(time.Duration) {}
	cat := cl.Load(context.Background(), "")
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("the refreshed list was not returned: %+v", cat.Sites)
	}
	if got, _ := os.ReadFile(cache); string(got) != sampleJSON {
		t.Fatalf("cache = %q, want the old list left untouched", got)
	}
	onlyEntry(t, filepath.Dir(cache))
	if len(log.lines) != 1 || !strings.Contains(log.lines[0], "destination is open elsewhere") {
		t.Fatalf("log = %q, want the failed cache write", log.lines)
	}
}

func TestWriteCacheNeverExposesAPartialFile(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	payloads := [][]byte{bytes.Repeat([]byte("a"), 1<<19), bytes.Repeat([]byte("b"), 1<<19)}
	cl := NewClient(cache, time.Hour, nil, nil)
	cl.sleep = func(time.Duration) {}
	cl.writeCache(payloads[0])

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var torn []int
	var reads atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := os.ReadFile(cache)
			if err != nil {
				continue
			}
			if !bytes.Equal(got, payloads[0]) && !bytes.Equal(got, payloads[1]) {
				torn = append(torn, len(got))
			}
			reads.Add(1)
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; i < 200 || reads.Load() < 50; i++ {
		if time.Now().After(deadline) {
			break
		}
		cl.writeCache(payloads[i%2])
	}
	close(stop)
	wg.Wait()
	if reads.Load() < 50 {
		t.Fatalf("the reader completed only %d reads while the cache was being rewritten, want at least 50", reads.Load())
	}
	if len(torn) != 0 {
		t.Fatalf("a reader saw %d partial cache files (first of %d bytes)", len(torn), torn[0])
	}
}

func flakyRename(failures int, calls *int) func(string, string) error {
	return func(oldpath, newpath string) error {
		*calls++
		if *calls <= failures {
			return errors.New("destination is open elsewhere")
		}
		return os.Rename(oldpath, newpath)
	}
}

func TestLoadRetriesAFailedCacheRenameAfterABackoff(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	var warn recorder
	cl := NewClient(cache, time.Hour, nil, warn.printf)
	renames := 0
	cl.rename = flakyRename(cacheRenameAttempts-1, &renames)
	var slept []time.Duration
	cl.sleep = func(d time.Duration) { slept = append(slept, d) }
	cl.Load(context.Background(), "")
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("cache = %q, want the refreshed list after the retries", got)
	}
	if renames != cacheRenameAttempts {
		t.Fatalf("rename tried %d times, want %d", renames, cacheRenameAttempts)
	}
	if len(slept) != cacheRenameAttempts-1 || slept[0] != cacheRenameBackoff {
		t.Fatalf("slept %v, want %d waits of %v", slept, cacheRenameAttempts-1, cacheRenameBackoff)
	}
	if len(warn.lines) != 0 {
		t.Fatalf("warned %q though the cache was updated", warn.lines)
	}
	onlyEntry(t, filepath.Dir(cache))
}

func TestLoadWarnsOncePerClientWhenTheCacheRenameKeepsFailing(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	var warn recorder
	cl := NewClient(cache, time.Hour, nil, warn.printf)
	renames := 0
	cl.rename = flakyRename(1000, &renames)
	var slept []time.Duration
	cl.sleep = func(d time.Duration) { slept = append(slept, d) }
	cat := cl.Load(context.Background(), "")
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("the refreshed list was not returned: %+v", cat.Sites)
	}
	if renames != cacheRenameAttempts || len(slept) != cacheRenameAttempts-1 {
		t.Fatalf("rename tried %d times with %d waits, want %d tries and no wait after the last", renames, len(slept), cacheRenameAttempts)
	}
	if len(warn.lines) != 1 || warn.lines[0] != "TBCPL cache could not be updated: destination is open elsewhere" {
		t.Fatalf("warnings = %q, want one saying the cache could not be updated", warn.lines)
	}
	cl.Load(context.Background(), "")
	if renames != 2*cacheRenameAttempts {
		t.Fatalf("second load tried the rename %d times in all, want %d", renames, 2*cacheRenameAttempts)
	}
	if len(warn.lines) != 1 {
		t.Fatalf("warned again on a second load: %q", warn.lines)
	}
	if got, _ := os.ReadFile(cache); string(got) != sampleJSON {
		t.Fatalf("cache = %q, want the old list left untouched", got)
	}
	onlyEntry(t, filepath.Dir(cache))
}

func TestLoadDoesNotWaitOrWarnWhenTheCacheRenameSucceeds(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	var warn recorder
	cl := NewClient(cache, time.Hour, nil, warn.printf)
	waits := 0
	cl.sleep = func(time.Duration) { waits++ }
	cl.Load(context.Background(), "")
	if waits != 0 || len(warn.lines) != 0 {
		t.Fatalf("waited %d times and warned %q on a clean cache update", waits, warn.lines)
	}
}

func TestLoadDoesNotWarnWhenTheCacheDirectoryCannotBeWritten(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warn recorder
	cl := NewClient(filepath.Join(blocker, "tbcpl-cache.json"), time.Hour, nil, warn.printf)
	waits := 0
	cl.sleep = func(time.Duration) { waits++ }
	if cat := cl.Load(context.Background(), ""); !hasSite(cat, "https://alt.example/") {
		t.Fatalf("the refreshed list was not returned: %+v", cat.Sites)
	}
	if waits != 0 || len(warn.lines) != 0 {
		t.Fatalf("waited %d times and warned %q for a cache directory that cannot exist", waits, warn.lines)
	}
}

func cacheMode(t *testing.T, cache string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(cache)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("cache is %v, want a regular file", info.Mode())
	}
	return info.Mode().Perm()
}

func TestLoadKeepsAnExistingCachesModeAndLetsItsOwnerReadAndWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not kept on Windows")
	}
	modes := map[os.FileMode]os.FileMode{
		0o600: 0o600, 0o640: 0o640, 0o644: 0o644, 0o666: 0o666,
		0o000: 0o600, 0o200: 0o600, 0o400: 0o600, 0o044: 0o644,
	}
	for mode, want := range modes {
		t.Run(mode.String(), func(t *testing.T) {
			useBases(t, serve(t, "", altJSON))
			cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
			if err := os.Chmod(cache, mode); err != nil {
				t.Fatal(err)
			}
			NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
			if got := cacheMode(t, cache); got != want {
				t.Fatalf("cache mode = %v after refreshing a %v cache, want %v", got, mode, want)
			}
			if got, _ := os.ReadFile(cache); string(got) != altJSON {
				t.Fatalf("cache = %q, want the refreshed list", got)
			}
		})
	}
}

func TestLoadCreatesANewCacheReadableByItsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not kept on Windows")
	}
	useBases(t, serve(t, "", altJSON))
	cache := filepath.Join(t.TempDir(), "tbcpl-cache.json")
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if got := cacheMode(t, cache); got != 0o600 {
		t.Fatalf("new cache mode = %v, want 0600", got)
	}
}

func TestLoadReplacesASymlinkAtTheCachePathWithAnOwnerOnlyFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	useBases(t, serve(t, "", altJSON))
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte(sampleJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "tbcpl-cache.json")
	if err := os.Symlink(target, cache); err != nil {
		t.Fatal(err)
	}
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if got := cacheMode(t, cache); got != 0o600 {
		t.Fatalf("cache mode = %v, want 0600 rather than the link target's mode", got)
	}
	if got, _ := os.ReadFile(target); string(got) != sampleJSON {
		t.Fatalf("the link's target was rewritten: %q", got)
	}
}
