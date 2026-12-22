package tbcpl

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lobster/internal/config"
)

func configCachePath(t *testing.T) (cache, legacy string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	cache, err := config.TBCPLCachePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	return cache, filepath.Join(filepath.Dir(cache), "tbcpl-cache.json")
}

func TestLoadIgnoresTheLegacyCacheFile(t *testing.T) {
	useBases(t, notFound(t))
	cache, legacy := configCachePath(t)
	if err := os.WriteFile(legacy, []byte(altJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if hasSite(cat, "https://alt.example/") {
		t.Fatal("the legacy tbcpl-cache.json was read")
	}
	if len(cat.Sites) == 0 || cat.DroppedCache != nil {
		t.Fatalf("want the embedded snapshot with no dropped cache, got %d sites, dropped %+v", len(cat.Sites), cat.DroppedCache)
	}
}

func TestLoadNeverWritesTheLegacyCacheFile(t *testing.T) {
	useBases(t, serve(t, "", altJSON))
	cache, legacy := configCachePath(t)
	if err := os.WriteFile(legacy, []byte(sampleJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if got, _ := os.ReadFile(legacy); string(got) != sampleJSON {
		t.Fatalf("legacy cache was rewritten: %q", got)
	}
	if got, _ := os.ReadFile(cache); string(got) != altJSON {
		t.Fatalf("cache holds %q, want the fetched list", got)
	}
}

func TestLoadUsesAFreshCacheAtTheConfiguredPath(t *testing.T) {
	useBases(t, notFound(t))
	cache, _ := configCachePath(t)
	if err := os.WriteFile(cache, []byte(altJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := NewClient(cache, time.Hour, nil, nil).Load(context.Background(), "")
	if !hasSite(cat, "https://alt.example/") {
		t.Fatalf("fresh cache not used: %+v", cat.Sites)
	}
}
