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

func TestLoadReplacesTheCacheFileRatherThanRewritingItInPlace(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	before, err := os.Stat(cache)
	if err != nil {
		t.Fatal(err)
	}
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	after, err := os.Stat(cache)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("the cache was rewritten in place, so a reader can see it half written")
	}
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("cache = %q, want the refreshed list", got)
	}
	if runtime.GOOS != "windows" && after.Mode().Perm() != 0o644 {
		t.Fatalf("cache mode = %v, want 0644", after.Mode().Perm())
	}
	onlyEntry(t, filepath.Dir(cache))
}

func TestLoadKeepsTheOldCacheWhenTheNewOneCannotBeMovedIntoPlace(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache := writeAgedCache(t, sampleJSON, 2*time.Hour)
	var log recorder
	cl := NewClient(cache, time.Hour, log.printf, nil)
	cl.rename = func(string, string) error { return errors.New("destination is open elsewhere") }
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
	cl.writeCache(payloads[0])

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var torn []int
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
		}
	}()
	for i := range 200 {
		cl.writeCache(payloads[i%2])
	}
	close(stop)
	wg.Wait()
	if len(torn) != 0 {
		t.Fatalf("a reader saw %d partial cache files (first of %d bytes)", len(torn), torn[0])
	}
}
