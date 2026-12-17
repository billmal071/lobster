package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lobster/internal/catalog"
	"lobster/internal/config"
	"lobster/internal/history"
	"lobster/internal/media"
)

func tmdbDetails(t *testing.T, status int, body string) *atomic.Int32 {
	t.Helper()
	calls := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		rw.WriteHeader(status)
		io.WriteString(rw, body)
	}))
	t.Cleanup(srv.Close)
	prevCfg, prevNew := cfg, newCatalogClient
	t.Cleanup(func() { cfg, newCatalogClient = prevCfg, prevNew })
	c := config.Default()
	if cfg != nil {
		cp := *cfg
		c = &cp
	}
	c.TMDBAPIKey = "k"
	cfg = c
	newCatalogClient = func(k string) *catalog.Client { return catalog.NewWithBase(k, srv.URL, srv.Client()) }
	return calls
}

func yearlessResume() media.HistoryEntry {
	return media.HistoryEntry{ID: "tv/37854", Title: "Some Show", Type: media.TV, Season: 1, Episode: 22}
}

func TestResumeOfAYearlessCatalogueEntryPlaysTheChainRowFromTheCatalogueYear(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	fb := newListingChainProvider(url)
	fb.results[0].Year = "2013"
	withFallbackChain(t, fb)
	inner := &idRecordingProvider{stubProvider: &stubProvider{}}

	if err := resumeViaPicker(emptySearchPlayProvider{inner}, yearlessResume(), nil); err != nil {
		t.Fatalf("resumeViaPicker = %v", err)
	}
	entries, err := history.Load()
	if err != nil || len(entries) != 1 || entries[0].ID != "tv/37854" {
		t.Fatalf("history = %+v, %v; want one row under tv/37854", entries, err)
	}
}

func TestYearlessCatalogueRowIsRefusedWhenTheCatalogueCannotNameItsYear(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	fb := newListingChainProvider(url)
	withFallbackChain(t, fb)
	inner := &idRecordingProvider{stubProvider: &stubProvider{}}

	if err := resumeViaPicker(emptySearchPlayProvider{inner}, yearlessResume(), nil); err == nil {
		t.Fatal("resumeViaPicker = nil; nothing confirmed which Some Show was saved")
	}
	if asked := fb.mediaAsked(); asked != "" {
		t.Fatalf("%s was asked for a stream on a title match alone", asked)
	}
}

func TestYearlessCatalogueRowLeftUnresolvedIsAskedOfThePrimaryOnceTheCatalogueNamesItsYear(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	withFallbackChain(t, newListingChainProvider(url))
	prov := &idRecordingProvider{stubProvider: &stubProvider{
		results:          []media.SearchResult{{ID: "tv/original-2013", Title: "Some Show", Year: "2013", Type: media.TV}},
		seasons:          []media.Season{{ID: "s1", Number: 1}},
		episodesBySeason: map[string][]media.Episode{"s1": twentyTwoEpisodes()},
	}}
	sel := resolveCatalogueRow(prov, media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Type: media.TV})
	if !sel.Unresolved {
		t.Fatalf("setup: a yearless row should start Unresolved, got %+v", sel)
	}

	if err := resolveAndPlay(prov, sel, 1, 22); err != nil {
		t.Fatalf("resolveAndPlay = %v", err)
	}
	if len(prov.seasonIDs) == 0 || prov.seasonIDs[0] != "tv/original-2013" {
		t.Fatalf("primary was asked for %v; want tv/original-2013", prov.seasonIDs)
	}
}

func TestARowTheTUIResolvedIsNotDatedAgainBeforePlayback(t *testing.T) {
	var origCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		origCalls.Add(1)
		io.WriteString(rw, `{"id":37854,"first_air_date":"2013-04-01"}`)
	}))
	t.Cleanup(srv.Close)
	inner := &stubProvider{results: []media.SearchResult{
		{ID: "tv/some-show-2013", Title: "Some Show", Type: media.TV, Year: "2013"},
		{ID: "tv/some-show-2020", Title: "Some Show", Type: media.TV, Year: "2020"},
	}}
	w := catalog.Wrap(inner, catalog.NewWithBase("k", srv.URL, srv.Client()), catalog.General)
	row := w.ResolveRow(media.SearchResult{ID: "tv/37854", Title: "Some Show", Type: media.TV, FromCatalogue: true})

	calls := tmdbDetails(t, http.StatusInternalServerError, `{}`)
	before := origCalls.Load()
	got, err := identifyCatalogueRow(w, row)
	if err != nil || got.ProviderID != "tv/some-show-2013" {
		t.Fatalf("identifyCatalogueRow = %+v, %v; want tv/some-show-2013", got, err)
	}
	if calls.Load() != 0 || origCalls.Load() != before {
		t.Fatalf("TMDB details asked %d+%d times for a row the TUI already dated", calls.Load(), origCalls.Load()-before)
	}
}

func TestDownloadDialogFallbackUsesTheYearTheTUIAlreadyRecoveredWhenTMDBLaterFails(t *testing.T) {
	url := catalogueHarness(t)
	details := 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/trending/") {
			io.WriteString(rw, `{"results":[{"id":37854,"name":"Some Show"}]}`)
			return
		}
		details++
		if details > 1 {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		io.WriteString(rw, `{"id":37854,"first_air_date":"2013-04-01"}`)
	}))
	t.Cleanup(srv.Close)
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	inner := &stubProvider{
		results: []media.SearchResult{{ID: "tv/some-show-2013", Title: "Some Show", Type: media.TV, Year: "2013"}},
		seasons: []media.Season{{ID: "s1", Number: 1}},
	}
	w := catalog.Wrap(inner, catalog.NewWithBase("k", srv.URL, srv.Client()), catalog.General)
	rows, err := w.Trending(media.TV)
	if err != nil || len(rows) != 1 || rows[0].Year != "" {
		t.Fatalf("setup: Trending = %+v, %v; want one yearless row", rows, err)
	}
	if _, err := w.GetSeasons(rows[0].ID); err != nil {
		t.Fatalf("setup: GetSeasons = %v", err)
	}
	fb := newListingChainProvider(url)
	fb.results[0].Year = "2013"
	withFallbackChain(t, fb)

	eps, _, err := tuiEpisodeListFallback(w, rows[0], 1)
	if err != nil || len(eps) != 22 {
		t.Fatalf("tuiEpisodeListFallback = %d episodes, %v; want the 2013 series' 22", len(eps), err)
	}
}

type mintingProvider struct{ *stubProvider }

func (mintingProvider) MintsTMDBShapedIDs() bool { return true }

func TestYearlessCatalogueRowUsesTheDirectIDOfAProviderThatMintsTMDBIDsWhenDetailsFail(t *testing.T) {
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	row := media.SearchResult{ID: "tv/37854", Title: "Some Show", Type: media.TV, FromCatalogue: true}
	got, err := identifyCatalogueRow(mintingProvider{&stubProvider{}}, row)
	if err != nil || got.ProviderID != "tv/37854" || got.Unresolved {
		t.Fatalf("identifyCatalogueRow = %+v, %v; want the direct ID with no year needed", got, err)
	}
}

func TestYearlessDirectIDCatalogueRowIsDatedWhenTheCatalogueNamesItsYear(t *testing.T) {
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	row := media.SearchResult{ID: "tv/37854", Title: "Some Show", Type: media.TV, FromCatalogue: true}
	got, err := identifyCatalogueRow(mintingProvider{&stubProvider{}}, row)
	if err != nil || got.Year != "2013" || got.ProviderID != "tv/37854" {
		t.Fatalf("identifyCatalogueRow = %+v, %v; want the direct ID dated 2013", got, err)
	}
}

type yearlessTwinPlayProvider struct {
	*idRecordingProvider
}

func (yearlessTwinPlayProvider) Search(string) ([]media.SearchResult, error) {
	return []media.SearchResult{
		{ID: "tv/some-show-a", Title: "Some Show", Type: media.TV},
		{ID: "tv/some-show-b", Title: "Some Show", Type: media.TV},
	}, nil
}

func TestResumeViaPickerPlaysTheYearlessRowThePickerChoseAmongSameTitledTwins(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	withFallbackChain(t, newListingChainProvider(url))
	recordSelections(t, 1)
	inner := &idRecordingProvider{stubProvider: &stubProvider{
		seasons:          []media.Season{{ID: "s1", Number: 1}},
		episodesBySeason: map[string][]media.Episode{"s1": twentyTwoEpisodes()},
	}}
	p := yearlessTwinPlayProvider{inner}

	if err := resumeViaPicker(p, yearlessResume(), mustSearch(t, p)); err != nil {
		t.Fatalf("resumeViaPicker = %v", err)
	}
	if len(inner.seasonIDs) == 0 || inner.seasonIDs[0] != "tv/some-show-b" {
		t.Fatalf("primary was asked for %v; want the picked tv/some-show-b", inner.seasonIDs)
	}
}

func TestResumeViaPickerRefusesAPickedYearlessRowWhenTheCatalogueCannotNameItsYear(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	fb := newListingChainProvider(url)
	withFallbackChain(t, fb)
	recordSelections(t, 1)
	inner := &idRecordingProvider{stubProvider: &stubProvider{}}
	p := yearlessTwinPlayProvider{inner}

	if err := resumeViaPicker(p, yearlessResume(), mustSearch(t, p)); err == nil {
		t.Fatal("resumeViaPicker = nil; nothing confirmed which Some Show was saved")
	}
	if len(inner.seasonIDs) != 0 || fb.mediaAsked() != "" {
		t.Fatalf("asked for seasons %v / a stream from %q without knowing which Some Show", inner.seasonIDs, fb.mediaAsked())
	}
}

type searchCountingProvider struct {
	*idRecordingProvider
	searches atomic.Int32
}

func (p *searchCountingProvider) Search(q string) ([]media.SearchResult, error) {
	p.searches.Add(1)
	return p.idRecordingProvider.Search(q)
}

func TestDatedRowPreResolutionLeftUnresolvedIsNotSearchedAgainForPlayback(t *testing.T) {
	url := catalogueHarness(t)
	withFallbackChain(t, newListingChainProvider(url))
	prov := &searchCountingProvider{idRecordingProvider: &idRecordingProvider{stubProvider: &stubProvider{
		results: []media.SearchResult{
			{ID: "tv/some-show-a", Title: "Some Show", Year: "2013", Type: media.TV},
			{ID: "tv/some-show-b", Title: "Some Show", Year: "2013", Type: media.TV},
		},
	}}}
	sel := resolveCatalogueRow(prov, media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV})
	if !sel.Unresolved {
		t.Fatalf("setup: two same-year twins should leave the row Unresolved, got %+v", sel)
	}

	_ = resolveAndPlay(prov, sel, 1, 22)
	if n := prov.searches.Load(); n != 1 {
		t.Fatalf("primary searched %d times; the dated row was already searched once", n)
	}
	if len(prov.seasonIDs) != 0 {
		t.Fatalf("primary was asked for seasons of %v for an unresolved row", prov.seasonIDs)
	}
}

func TestYearlessDirectIDCatalogueRowNeverRecoversOntoASameTitledSeriesOfUnknownYear(t *testing.T) {
	url := catalogueHarness(t)
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	fb := newListingChainProvider(url)
	fb.results[0].Year = "2020"
	withFallbackChain(t, fb)
	item := media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Type: media.TV}

	if eps, _, err := tuiEpisodeListFallback(mintingProvider{&stubProvider{}}, item, 1); err == nil {
		t.Fatalf("tuiEpisodeListFallback = %d episodes of a series whose year could not be compared", len(eps))
	}
}
