package cmd

import (
	"testing"

	"lobster/internal/history"
	"lobster/internal/media"
)

func playUnresolvedUtopia(t *testing.T, fallbackYear string) (*listingChainProvider, error) {
	t.Helper()
	url := catalogueHarness(t)
	fb := newListingChainProvider(url)
	fb.results = []media.SearchResult{{ID: "tv/utopia-" + fallbackYear, Title: "Utopia", Year: fallbackYear, Type: media.TV}}
	withFallbackChain(t, fb)
	prov := &stubProvider{}
	sel := media.SearchResult{ID: "tv/46511", Unresolved: true, FromCatalogue: true, Title: "Utopia", Year: "2013", Type: media.TV}
	return fb, resolveAndPlay(prov, sel, 1, 1)
}

func TestUnresolvedCatalogueRowRefusesAFallbackWorkFromAnotherYear(t *testing.T) {
	fb, err := playUnresolvedUtopia(t, "2020")
	if err == nil {
		t.Fatal("resolveAndPlay = nil; the 2020 Utopia was played for the 2013 row")
	}
	if got := fb.mediaAsked(); got != "" {
		t.Fatalf("fallback was asked to stream %q", got)
	}
	entries, loadErr := history.Load()
	if loadErr != nil || len(entries) != 0 {
		t.Fatalf("history = %+v, %v; want nothing saved", entries, loadErr)
	}
}

func TestUnresolvedCatalogueRowStillPlaysAFallbackWorkFromTheSameOrAdjacentYear(t *testing.T) {
	for _, year := range []string{"2013", "2012", "2014"} {
		t.Run(year, func(t *testing.T) {
			fb, err := playUnresolvedUtopia(t, year)
			if err != nil {
				t.Fatalf("resolveAndPlay = %v", err)
			}
			if got := fb.mediaAsked(); got != "tv/utopia-"+year {
				t.Fatalf("fallback streamed %q, want tv/utopia-%s", got, year)
			}
			entries, loadErr := history.Load()
			if loadErr != nil || len(entries) != 1 || entries[0].ID != "tv/46511" {
				t.Fatalf("history = %+v, %v; want one row under tv/46511", entries, loadErr)
			}
		})
	}
}
