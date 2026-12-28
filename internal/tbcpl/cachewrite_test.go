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
	if info, err := os.Stat(cache); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o644) {
		t.Fatalf("cache stat = %v, %v; want mode 0644", info, err)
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
