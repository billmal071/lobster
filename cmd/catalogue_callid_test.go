package cmd

import (
	"net/http"
	"testing"

	"lobster/internal/catalog"
	"lobster/internal/config"
	"lobster/internal/history"
	"lobster/internal/media"
	"lobster/internal/provider"
)

func someShowOnPrimary() *idRecordingProvider {
	return &idRecordingProvider{stubProvider: &stubProvider{
		results:          []media.SearchResult{{ID: "tv/some-show-2013", Title: "Some Show", Year: "2013", Type: media.TV}},
		seasons:          []media.Season{{ID: "s1", Number: 1}},
		episodesBySeason: map[string][]media.Episode{"s1": twentyTwoEpisodes()},
	}}
}

func TestDatedCatalogueRowWithNoProviderIDIsResolvedBeforeThePrimaryIsAsked(t *testing.T) {
	url := catalogueHarness(t)
	withFallbackChain(t, newListingChainProvider(url))
	prov := someShowOnPrimary()
	sel := media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}

	if err := resolveAndPlay(prov, sel, 1, 22); err != nil {
		t.Fatalf("resolveAndPlay = %v", err)
	}
	if len(prov.seasonIDs) != 1 || prov.seasonIDs[0] != "tv/some-show-2013" {
		t.Fatalf("primary was asked for %q, want its own ID tv/some-show-2013", prov.seasonIDs)
	}
	entries, err := history.Load()
	if err != nil || len(entries) != 1 || entries[0].ID != "tv/37854" {
		t.Fatalf("history = %+v, %v; want one row under tv/37854", entries, err)
	}
}

func TestWrappedPrimaryIsAskedDirectlyByTheIDItIssued(t *testing.T) {
	url := catalogueHarness(t)
	withFallbackChain(t, newListingChainProvider(url))
	prov := someShowOnPrimary()
	prov.results[0].ID = "tv/4242"
	sel := media.SearchResult{ID: "tv/37854", ProviderID: "tv/4242", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}

	if err := resolveAndPlay(catalog.Wrap(prov, nil, catalog.General), sel, 1, 22); err != nil {
		t.Fatalf("resolveAndPlay = %v", err)
	}
	if len(prov.seasonIDs) != 1 || prov.seasonIDs[0] != "tv/4242" {
		t.Fatalf("inner provider was asked for %q, want tv/4242", prov.seasonIDs)
	}
}

func TestCatalogueIDIsNeverHandedToTheProviderNamedAsItsOwner(t *testing.T) {
	primary := provider.NewEZTV()
	row := media.SearchResult{ID: "tv/37854", Provider: "eztv", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}

	if owner := idOwner(primary, row); owner != nil {
		t.Fatalf("idOwner = %T for a catalogue ID that provider never issued", owner)
	}
	row.FromCatalogue = false
	if owner := idOwner(primary, row); owner == nil {
		t.Fatal("idOwner = nil for the provider's own row")
	}
}

func TestCatalogueIDKeepsItsOwnerOnAProviderThatMintsTMDBIDs(t *testing.T) {
	primary := provider.NewVidrock()
	row := media.SearchResult{ID: "tv/37854", Provider: "vidrock", FromCatalogue: true, Title: "Some Show", Type: media.TV}

	if owner := idOwner(primary, row); owner == nil {
		t.Fatal("idOwner = nil; a TMDB-ID provider issued the catalogue ID too")
	}
}

func TestRefForACatalogueRowNeverCreditsTheBaseWithTheCatalogueID(t *testing.T) {
	prev := cfg
	cfg = &config.Config{Base: "eztv"}
	t.Cleanup(func() { cfg = prev })
	row := media.SearchResult{ID: "tv/37854", Provider: "eztv", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}

	ref, err := decodeRef(refFor(provider.NewEZTV(), row))
	if err != nil {
		t.Fatalf("decodeRef: %v", err)
	}
	if ref.IDFromBase || ref.Base != "" {
		t.Fatalf("ref = %+v; a replay would ask eztv for a catalogue ID", ref)
	}
	if ref.ID != "tv/37854" {
		t.Fatalf("ref ID = %q, want the catalogue ID", ref.ID)
	}
}

func TestCatalogueRowAsksThePrimaryForEpisodesByItsOwnID(t *testing.T) {
	url := catalogueHarness(t)
	withFallbackChain(t, newListingChainProvider(url))
	prov := someShowOnPrimary()
	sel := media.SearchResult{ID: "tv/37854", ProviderID: "tv/some-show-2013", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}

	if err := resolveAndPlay(prov, sel, 1, 22); err != nil {
		t.Fatalf("resolveAndPlay = %v", err)
	}
	if prov.lastEpisodesID != "tv/some-show-2013" {
		t.Fatalf("GetEpisodes was asked for %q, want tv/some-show-2013", prov.lastEpisodesID)
	}
}

func TestEpisodeListFallbackRefusesACatalogueRowTheCatalogueCannotDate(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	fb := newListingChainProvider(url)
	withFallbackChain(t, fb)
	item := media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Type: media.TV}

	if eps, _, err := tuiEpisodeListFallback(&stubProvider{}, item, 1); err == nil {
		t.Fatalf("tuiEpisodeListFallback = %d episodes for a row with no year to match on", len(eps))
	}
}

func TestYearlessCatalogueRowIsMatchedAgainOnceTheCatalogueNamesItsYear(t *testing.T) {
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	prov := &stubProvider{results: []media.SearchResult{
		{ID: "tv/some-show-2013", Title: "Some Show", Year: "2013", Type: media.TV},
		{ID: "tv/some-show-2020", Title: "Some Show", Year: "2020", Type: media.TV},
	}}
	row := media.SearchResult{ID: "tv/37854", ProviderID: "tv/some-show-2020", FromCatalogue: true, Title: "Some Show", Type: media.TV}

	got, err := identifyCatalogueRow(prov, row)
	if err != nil || got.ProviderID != "tv/some-show-2013" {
		t.Fatalf("identifyCatalogueRow = %+v, %v; want the 2013 series", got, err)
	}
}

func TestWrappedPrimaryThatMintsTMDBIDsKeepsTheDirectIDWhenDetailsFail(t *testing.T) {
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	row := media.SearchResult{ID: "tv/37854", Title: "Some Show", Type: media.TV, FromCatalogue: true}

	got, err := identifyCatalogueRow(catalog.Wrap(mintingProvider{&stubProvider{}}, nil, catalog.General), row)
	if err != nil || got.ProviderID != "tv/37854" {
		t.Fatalf("identifyCatalogueRow = %+v, %v; want the direct ID", got, err)
	}
}
