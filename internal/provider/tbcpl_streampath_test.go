package provider

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A legacy ref's TMDB-shaped ID reaches Watch with no search or season listing
// behind it, so the stream path must come from the IDs alone.
func TestTBCPLStreamPathNeedsNoCachedCatalog(t *testing.T) {
	got, err := tbcplStreamPath("tv/219", "219:2:15")
	if err != nil || got != "tv/219/2/15" {
		t.Fatalf("tbcplStreamPath = %q, %v; want tv/219/2/15", got, err)
	}
	if !MintsTMDBShapedIDs(NewTBCPL("tbcpl")) {
		t.Fatal("TBCPL must declare TMDB-shaped IDs")
	}
}

// Through the real Watch: a fresh provider whose catalog (TMDB) endpoints all
// fail still streams "tv/219" episode "219:2:15", and never asks the catalog.
func TestTBCPLWatchNeedsNoCatalogForATMDBShapedID(t *testing.T) {
	var catalogHits []string
	p, _, cleanup := newTestTBCPL(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/streams/tv/219/2/15":
			fmt.Fprint(w, `{"language":"English","url":"https://cdn.example.test/tv/master.m3u8"}`)
		case "/subs/tv/219/2/15", "/streams/languages/tv/219/2/15":
			fmt.Fprint(w, `[]`)
		default:
			catalogHits = append(catalogHits, r.URL.Path)
			http.Error(w, "catalog down", http.StatusInternalServerError)
		}
	})
	defer cleanup()

	stream, err := p.Watch("tv/219", "219:2:15", "", "720")
	if err != nil {
		t.Fatalf("Watch with a failing catalog: %v", err)
	}
	if !strings.Contains(stream.URL, "/tv/") {
		t.Errorf("unexpected stream URL %q", stream.URL)
	}
	for _, path := range catalogHits {
		if strings.Contains(path, "search") || strings.Contains(path, "/3/") {
			t.Errorf("Watch asked the catalog: %s", path)
		}
	}
}
