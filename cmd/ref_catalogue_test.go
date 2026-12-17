package cmd

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"lobster/internal/config"
	"lobster/internal/media"
	"lobster/internal/provider"
)

func catalogueShowRow() media.SearchResult {
	return media.SearchResult{ID: "tv/37854", Provider: "flixhq.ws", FromCatalogue: true, Title: "Some Show", Year: "2013", Type: media.TV}
}

func TestRefForACatalogueRowStaysACatalogueRowOnAPrimaryThatDoesNotMintTMDBIDs(t *testing.T) {
	prev := cfg
	cfg = &config.Config{Base: "flixhq.ws"}
	t.Cleanup(func() { cfg = prev })

	ref, err := decodeRef(refFor(provider.NewFlixHQWS("flixhq.ws"), catalogueShowRow()))
	if err != nil {
		t.Fatalf("decodeRef: %v", err)
	}
	sel, err := ref.searchResult()
	if err != nil {
		t.Fatalf("searchResult: %v", err)
	}
	if !sel.FromCatalogue || sel.ID != "tv/37854" || sel.Title != "Some Show" || sel.Year != "2013" || sel.Type != media.TV {
		t.Fatalf("round trip = %+v, want the catalogue row tv/37854", sel)
	}
	if sel.Provider != "" || ref.legacyIssuer(provider.NewFlixHQWS("flixhq.ws")) != "" {
		t.Fatalf("round trip credits %q with the catalogue ID", sel.Provider)
	}
}

func TestRefForACatalogueRowOnAMintingPrimaryKeepsItsIssuer(t *testing.T) {
	prev := cfg
	cfg = &config.Config{Base: "tbcpl"}
	t.Cleanup(func() { cfg = prev })
	row := catalogueShowRow()
	row.Provider = "tbcpl"

	ref, err := decodeRef(refFor(provider.NewTBCPL("tbcpl"), row))
	if err != nil {
		t.Fatalf("decodeRef: %v", err)
	}
	sel, err := ref.searchResult()
	if err != nil {
		t.Fatalf("searchResult: %v", err)
	}
	if !sel.FromCatalogue || sel.Provider != "tbcpl" {
		t.Fatalf("round trip = %+v, want a catalogue row credited to tbcpl", sel)
	}
}

func catalogueShowPrimary() *idRecordingProvider {
	p := someShowOnPrimary()
	p.results = append(p.results, media.SearchResult{ID: "tv/some-show-2020", Title: "Some Show", Year: "2020", Type: media.TV})
	return p
}

func playCatalogueRef(t *testing.T, p provider.Provider, ref string, chain ...provider.Provider) (media.SearchResult, error) {
	t.Helper()
	hostileEnv(t)
	captureAgentOut(t)
	withFallbackChain(t, chain...)

	prevCheck := agentPlayerCheck
	agentPlayerCheck = func() (bool, string) { return true, "" }
	t.Cleanup(func() { agentPlayerCheck = prevCheck })
	prevProv := agentProvider
	agentProvider = func() provider.Provider { return p }
	t.Cleanup(func() { agentProvider = prevProv })
	var got media.SearchResult
	prevPlay := agentResolveAndPlay
	agentResolveAndPlay = func(_ provider.Provider, sel media.SearchResult, _, _ int) error {
		got = sel
		return nil
	}
	t.Cleanup(func() { agentResolveAndPlay = prevPlay })
	prevRef, prevS, prevE := flagRef, flagSeason, flagEpisode
	flagRef, flagSeason, flagEpisode = ref, 1, 22
	if len(chain) > 0 {
		flagSeason, flagEpisode = 5, 1
	}
	t.Cleanup(func() { flagRef, flagSeason, flagEpisode = prevRef, prevS, prevE })

	err := playRun(playCmd, nil)
	return got, err
}

func TestPlayRefOfACatalogueRowAsksThePrimaryByItsOwnIDNeverTheCatalogueID(t *testing.T) {
	prov := catalogueShowPrimary()
	ref := refFor(prov, catalogueShowRow())

	sel, err := playCatalogueRef(t, prov, ref)
	if err != nil {
		t.Fatalf("playRun: %v", err)
	}
	if slices.Contains(prov.seasonIDs, "tv/37854") {
		t.Fatalf("primary was asked for the catalogue ID: GetSeasons(%q)", prov.seasonIDs)
	}
	if len(prov.seasonIDs) != 1 || prov.seasonIDs[0] != "tv/some-show-2013" {
		t.Fatalf("primary was asked for %q, want its own ID tv/some-show-2013", prov.seasonIDs)
	}
	if !sel.FromCatalogue || sel.ID != "tv/37854" || sel.CallID() != "tv/some-show-2013" {
		t.Fatalf("resolver got %+v, want catalogue row tv/37854 resolved to tv/some-show-2013", sel)
	}
}

func TestPlayRefOfACatalogueRowThePrimaryCannotMatchSkipsTheSeasonCheck(t *testing.T) {
	prov := &idRecordingProvider{stubProvider: &stubProvider{seasons: []media.Season{{ID: "s1", Number: 1}}}}
	ref := refFor(prov, catalogueShowRow())

	sel, err := playCatalogueRef(t, prov, ref)
	if err != nil {
		t.Fatalf("playRun: %v", err)
	}
	if len(prov.seasonIDs) != 0 {
		t.Fatalf("primary was asked GetSeasons(%q) for a row it does not list", prov.seasonIDs)
	}
	if !sel.FromCatalogue || sel.ID != "tv/37854" {
		t.Fatalf("resolver got %+v, want the catalogue row", sel)
	}
}

func rawRef(json string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(json))
}

func TestPlayRefPrintedBeforeRefsRecordedCatalogueOriginResolvesAsBefore(t *testing.T) {
	prov := catalogueShowPrimary()
	ref := rawRef(`{"id":"tv/37854","title":"Some Show","year":"2013","type":"tv"}`)

	sel, err := playCatalogueRef(t, prov, ref)
	if err != nil {
		t.Fatalf("playRun: %v", err)
	}
	if len(prov.seasonIDs) != 1 || prov.seasonIDs[0] != "tv/37854" {
		t.Fatalf("primary was asked for %q, want the ref's ID tv/37854 as before", prov.seasonIDs)
	}
	if sel.FromCatalogue || sel.ID != "tv/37854" || sel.Provider != "" {
		t.Fatalf("resolver got %+v, want the plain row an old ref always gave", sel)
	}
}

func TestRefOriginOnlyNamesACatalogueRowWhenItIsExactlyCatalogue(t *testing.T) {
	cases := []struct {
		name, origin string
		want         bool
	}{
		{"exact", `"origin":"catalogue"`, true},
		{"empty", `"origin":""`, false},
		{"null", `"origin":null`, false},
		{"other case", `"origin":"Catalogue"`, false},
		{"padded", `"origin":" catalogue"`, false},
		{"unknown", `"origin":"provider"`, false},
		{"oversized", `"origin":"` + strings.Repeat("catalogue", 10000) + `"`, false},
		{"duplicated, last wins", `"origin":"provider","origin":"catalogue"`, true},
		{"duplicated, last unknown", `"origin":"catalogue","origin":"provider"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := decodeRef(rawRef(`{"id":"tv/37854","title":"Some Show","type":"tv",` + tc.origin + `}`))
			if err != nil {
				t.Fatalf("decodeRef: %v", err)
			}
			sel, err := r.searchResult()
			if err != nil {
				t.Fatalf("searchResult: %v", err)
			}
			if sel.FromCatalogue != tc.want {
				t.Fatalf("FromCatalogue = %v, want %v", sel.FromCatalogue, tc.want)
			}
		})
	}
}

func TestRefWithAMalformedOriginIsABadRef(t *testing.T) {
	if _, err := decodeRef(rawRef(`{"id":"tv/37854","title":"Some Show","type":"tv","origin":1}`)); err == nil {
		t.Fatal("decodeRef accepted a numeric origin")
	}
}

type seasonsByIDProvider struct {
	*stubProvider
	byID map[string][]media.Season
}

func (p *seasonsByIDProvider) GetSeasons(id string) ([]media.Season, error) {
	return p.byID[id], nil
}

func TestPlayRefOfAYearlessCatalogueRowChecksTheChainForTheWorkOfTheCatalogueYear(t *testing.T) {
	prov := catalogueShowPrimary()
	chain := &seasonsByIDProvider{
		stubProvider: &stubProvider{results: []media.SearchResult{
			{ID: "c-2020", Title: "Some Show", Year: "2020", Type: media.TV},
			{ID: "c-2013", Title: "Some Show", Year: "2013", Type: media.TV},
		}},
		byID: map[string][]media.Season{
			"c-2020": {{ID: "n1", Number: 1}},
			"c-2013": {{ID: "o1", Number: 1}, {ID: "o5", Number: 5}},
		},
	}
	row := catalogueShowRow()
	row.Year = ""
	ref := refFor(prov, row)

	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)
	dispatched, err := playCatalogueRef(t, prov, ref, chain)
	if err != nil {
		t.Fatalf("playRun = %v; the 2013 work on the chain has season 5", err)
	}
	if dispatched.Year != "2013" {
		t.Fatalf("resolver got %+v, want the 2013 work", dispatched)
	}
}

func listCatalogueRef(t *testing.T, p provider.Provider, ref string, chain ...provider.Provider) error {
	t.Helper()
	_, err := listCatalogueRefOutput(t, p, ref, chain...)
	return err
}

func listCatalogueRefOutput(t *testing.T, p provider.Provider, ref string, chain ...provider.Provider) (string, error) {
	t.Helper()
	hostileEnv(t)
	buf := captureAgentOut(t)
	withFallbackChain(t, chain...)
	prevProv := agentProvider
	agentProvider = func() provider.Provider { return p }
	t.Cleanup(func() { agentProvider = prevProv })
	withEpisodesFlags(t, ref, 1)
	err := episodesRun(episodesCmd, nil)
	return buf.String(), err
}

func TestEpisodesRefOfACatalogueRowAsksThePrimaryForTheIDPlayAsksFor(t *testing.T) {
	playProv := catalogueShowPrimary()
	if _, err := playCatalogueRef(t, playProv, refFor(playProv, catalogueShowRow())); err != nil {
		t.Fatalf("playRun: %v", err)
	}
	listProv := catalogueShowPrimary()
	if err := listCatalogueRef(t, listProv, refFor(listProv, catalogueShowRow())); err != nil {
		t.Fatalf("episodesRun: %v", err)
	}
	if !slices.Equal(listProv.seasonIDs, playProv.seasonIDs) || !slices.Equal(listProv.seasonIDs, []string{"tv/some-show-2013"}) {
		t.Fatalf("episodes asked the primary for %q, play asked for %q; both want tv/some-show-2013", listProv.seasonIDs, playProv.seasonIDs)
	}
}

func TestEpisodesRefOfAYearlessCatalogueRowAsksThePrimaryForTheWorkOfTheCatalogueYear(t *testing.T) {
	prov := catalogueShowPrimary()
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)

	if err := listCatalogueRef(t, prov, refFor(prov, row)); err != nil {
		t.Fatalf("episodesRun: %v", err)
	}
	if !slices.Equal(prov.seasonIDs, []string{"tv/some-show-2013"}) {
		t.Fatalf("primary was asked for %q, want the 2013 work tv/some-show-2013", prov.seasonIDs)
	}
}

func TestEpisodesRefOfACatalogueRowThePrimaryCannotMatchListsFromTheChain(t *testing.T) {
	prov := &idRecordingProvider{stubProvider: &stubProvider{seasons: []media.Season{{ID: "s1", Number: 1}}}}
	chain := someShowOnPrimary()

	if err := listCatalogueRef(t, prov, refFor(prov, catalogueShowRow()), chain); err != nil {
		t.Fatalf("episodesRun: %v", err)
	}
	if len(prov.seasonIDs) != 0 {
		t.Fatalf("primary was asked GetSeasons(%q) for a row it does not list", prov.seasonIDs)
	}
	if !slices.Equal(chain.seasonIDs, []string{"tv/some-show-2013"}) {
		t.Fatalf("chain was asked for %q, want its own ID tv/some-show-2013", chain.seasonIDs)
	}
}

func TestEpisodesRefPrintedBeforeRefsRecordedCatalogueOriginAsksForTheRefsID(t *testing.T) {
	prov := catalogueShowPrimary()
	ref := rawRef(`{"id":"tv/37854","title":"Some Show","year":"2013","type":"tv"}`)

	if err := listCatalogueRef(t, prov, ref); err != nil {
		t.Fatalf("episodesRun: %v", err)
	}
	if !slices.Equal(prov.seasonIDs, []string{"tv/37854"}) {
		t.Fatalf("primary was asked for %q, want the ref's ID tv/37854 as before", prov.seasonIDs)
	}
}

func TestEpisodesRefOfAYearlessCatalogueRowThePrimaryCannotMatchListsTheChainsWorkOfTheCatalogueYear(t *testing.T) {
	prov := &idRecordingProvider{stubProvider: &stubProvider{seasons: []media.Season{{ID: "s1", Number: 1}}}}
	chain := &seasonsByIDProvider{
		stubProvider: &stubProvider{
			results: []media.SearchResult{
				{ID: "c-2020", Title: "Some Show", Year: "2020", Type: media.TV},
				{ID: "c-2013", Title: "Some Show", Year: "2013", Type: media.TV},
			},
			episodesBySeason: map[string][]media.Episode{
				"n1": {{ID: "n1e1", Number: 1, Title: "Reboot Pilot"}},
				"o1": {{ID: "o1e1", Number: 1, Title: "Original Pilot"}},
			},
		},
		byID: map[string][]media.Season{
			"c-2020": {{ID: "n1", Number: 1}},
			"c-2013": {{ID: "o1", Number: 1}},
		},
	}
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)

	out, err := listCatalogueRefOutput(t, prov, refFor(prov, row), chain)
	if err != nil {
		t.Fatalf("episodesRun: %v", err)
	}
	if !strings.Contains(out, "Original Pilot") || strings.Contains(out, "Reboot Pilot") {
		t.Fatalf("episodes listed %s, want the 2013 work's episodes", out)
	}
}

func TestDetachedPlayOfAYearlessCatalogueRefHandsTheChildTheYearTheParentRecovered(t *testing.T) {
	childArgv := fakeSupervisor(t)
	prevDetach, prevSup := flagDetach, flagSupervised
	flagDetach, flagSupervised = true, false
	t.Cleanup(func() { flagDetach, flagSupervised = prevDetach, prevSup })
	prov := catalogueShowPrimary()
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusOK, `{"id":37854,"first_air_date":"2013-04-01"}`)

	if _, err := playCatalogueRef(t, prov, refFor(prov, row)); err != nil {
		t.Fatalf("playRun = %v, want the detached child started", err)
	}

	argv := childArgv()
	i := slices.Index(argv, "--ref")
	if i < 0 || i+1 >= len(argv) {
		t.Fatalf("child argv = %q, want a --ref", argv)
	}
	child, err := decodeRef(argv[i+1])
	if err != nil {
		t.Fatalf("decodeRef(child --ref): %v", err)
	}
	if child.Year != "2013" || child.ID != "tv/37854" || child.Origin != refOriginCatalogue {
		t.Fatalf("child ref = %+v, want catalogue ref tv/37854 of 2013", child)
	}
}

func TestEpisodesRefOfAYearlessCatalogueRowTMDBCannotDateIsRefusedLikePlayRefusesIt(t *testing.T) {
	prov := &idRecordingProvider{stubProvider: &stubProvider{seasons: []media.Season{{ID: "s1", Number: 1}}}}
	remake := &seasonsByIDProvider{
		stubProvider: &stubProvider{
			results:          []media.SearchResult{{ID: "c-2020", Title: "Some Show", Year: "2020", Type: media.TV}},
			episodesBySeason: map[string][]media.Episode{"n1": {{ID: "n1e1", Number: 1, Title: "Reboot Pilot"}}},
		},
		byID: map[string][]media.Season{"c-2020": {{ID: "n1", Number: 1}}},
	}
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	out, err := listCatalogueRefOutput(t, prov, refFor(prov, row), remake)
	if err == nil || strings.Contains(out, "Reboot Pilot") {
		t.Fatalf("episodesRun = %v, %s; want a refusal, not the 2020 work's episodes", err, out)
	}
	if !strings.Contains(out, "cannot tell which") {
		t.Fatalf("episodes refused with %s, want the reason play gives", out)
	}
	if len(prov.seasonIDs) != 0 {
		t.Fatalf("primary was asked GetSeasons(%q)", prov.seasonIDs)
	}
}

func detachForTest(t *testing.T) func() []string {
	t.Helper()
	childArgv := fakeSupervisor(t)
	prevDetach, prevSup := flagDetach, flagSupervised
	flagDetach, flagSupervised = true, false
	t.Cleanup(func() { flagDetach, flagSupervised = prevDetach, prevSup })
	return childArgv
}

func TestDetachedPlayOfAYearlessCatalogueRefTMDBCannotDateIsRefusedByTheParent(t *testing.T) {
	childArgv := detachForTest(t)
	prov := catalogueShowPrimary()
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	_, err := playCatalogueRef(t, prov, refFor(prov, row))

	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitProvidersFailed {
		t.Fatalf("playRun = %v, want exit %d from the parent", err, exitProvidersFailed)
	}
	if out := agentOut.(*bytes.Buffer).String(); !strings.Contains(out, "cannot tell which") {
		t.Fatalf("parent refused with %s, want the reason the child would give", out)
	}
	if argv := childArgv(); slices.Contains(argv, "--ref") {
		t.Fatalf("a detached child was started with %q", argv)
	}
}

func TestDetachedPlayOfADatedCatalogueRefStillStartsTheChild(t *testing.T) {
	childArgv := detachForTest(t)
	prov := catalogueShowPrimary()
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	if _, err := playCatalogueRef(t, prov, refFor(prov, catalogueShowRow())); err != nil {
		t.Fatalf("playRun = %v, want the detached child started", err)
	}

	if argv := childArgv(); !slices.Contains(argv, "--ref") {
		t.Fatalf("child argv = %q, want a detached child", argv)
	}
}

func TestDetachedPlayOfAProviderRefStillStartsTheChild(t *testing.T) {
	childArgv := detachForTest(t)
	prov := catalogueShowPrimary()
	tmdbDetails(t, http.StatusInternalServerError, `{}`)
	row := media.SearchResult{ID: "tv/some-show-2013", Title: "Some Show", Year: "2013", Type: media.TV}

	if _, err := playCatalogueRef(t, prov, refFor(prov, row)); err != nil {
		t.Fatalf("playRun = %v, want the detached child started", err)
	}

	if argv := childArgv(); !slices.Contains(argv, "--ref") {
		t.Fatalf("child argv = %q, want a detached child", argv)
	}
}

func TestDetachedPlayOfAYearlessCatalogueMovieRefTMDBCannotDateIsRefusedByTheParent(t *testing.T) {
	childArgv := detachForTest(t)
	prov := catalogueShowPrimary()
	row := media.SearchResult{ID: "movie/37854", Provider: "flixhq.ws", FromCatalogue: true, Title: "Some Film", Type: media.Movie}
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	_, err := playCatalogueRef(t, prov, refFor(prov, row))

	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitProvidersFailed {
		t.Fatalf("playRun = %v, want exit %d from the parent", err, exitProvidersFailed)
	}
	if out := agentOut.(*bytes.Buffer).String(); !strings.Contains(out, "cannot tell which") {
		t.Fatalf("parent refused with %s, want the reason the child would give", out)
	}
	if argv := childArgv(); slices.Contains(argv, "--ref") {
		t.Fatalf("a detached child was started with %q", argv)
	}
}

func TestDetachedPlayOfADatedCatalogueMovieRefStillStartsTheChild(t *testing.T) {
	childArgv := detachForTest(t)
	prov := catalogueShowPrimary()
	row := media.SearchResult{ID: "movie/37854", Provider: "flixhq.ws", FromCatalogue: true, Title: "Some Film", Year: "2013", Type: media.Movie}
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	if _, err := playCatalogueRef(t, prov, refFor(prov, row)); err != nil {
		t.Fatalf("playRun = %v, want the detached child started", err)
	}

	if argv := childArgv(); !slices.Contains(argv, "--ref") {
		t.Fatalf("child argv = %q, want a detached child", argv)
	}
}

func TestEpisodesRefOfAYearlessCatalogueRowOnAMintingPrimaryNeverListsASameTitledSeriesOfUnknownYear(t *testing.T) {
	prov := mintingProvider{&stubProvider{}}
	remake := &seasonsByIDProvider{
		stubProvider: &stubProvider{
			results:          []media.SearchResult{{ID: "c-x", Title: "Some Show", Type: media.TV}},
			episodesBySeason: map[string][]media.Episode{"n1": {{ID: "n1e1", Number: 1, Title: "Reboot Pilot"}}},
		},
		byID: map[string][]media.Season{"c-x": {{ID: "n1", Number: 1}}},
	}
	row := catalogueShowRow()
	row.Year = ""
	tmdbDetails(t, http.StatusInternalServerError, `{}`)

	out, err := listCatalogueRefOutput(t, prov, refFor(prov, row), remake)
	if err == nil || strings.Contains(out, "Reboot Pilot") {
		t.Fatalf("episodesRun = %v, %s; want a refusal, not the episodes of a series whose year could not be compared", err, out)
	}
}
