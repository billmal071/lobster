package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"lobster/internal/config"
)

func TestTBCPLWarnfWritesOneWarningLine(t *testing.T) {
	var buf bytes.Buffer
	old := tbcplWarnOut
	tbcplWarnOut = &buf
	t.Cleanup(func() { tbcplWarnOut = old })

	tbcplWarnf("TBCPL list is %d days old", 40)

	if got, want := buf.String(), "warning: TBCPL list is 40 days old\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTBCPLCatalogLoadPrintsTheClientsWarnings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir) // unix (config.configDir)
	t.Setenv("APPDATA", dir)         // windows
	cache, err := config.TBCPLCachePath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cache, dir) {
		t.Fatalf("cache path %q is outside the test directory %q", cache, dir)
	}
	const list = `{"categories":[{"id":"movies","name":"M","sites":[
		{"name":"Cached","url":"https://cached.example/","enabled":true,"status":"trusted"}]}]}`
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}

	prevCfg := cfg
	cfg = &config.Config{TBCPLFeed: true, TBCPLRegion: "not a region"}
	tbcplCatOnce, tbcplCatVal = sync.Once{}, nil
	t.Cleanup(func() {
		cfg = prevCfg
		tbcplCatOnce, tbcplCatVal = sync.Once{}, nil
	})
	var buf bytes.Buffer
	old := tbcplWarnOut
	tbcplWarnOut = &buf
	t.Cleanup(func() { tbcplWarnOut = old })

	cat := tbcplCatalogContext(context.Background())
	if cat == nil || len(cat.Sites) != 1 || cat.Sites[0].URL != "https://cached.example/" {
		t.Fatalf("catalog = %+v, want the fresh cached list (no network)", cat)
	}
	if got := buf.String(); !strings.HasPrefix(got, `warning: tbcpl_region "not a region" is `) || strings.Count(got, "\n") != 1 {
		t.Fatalf("stderr = %q, want one warning naming the bad tbcpl_region", got)
	}
}
