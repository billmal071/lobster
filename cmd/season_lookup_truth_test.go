package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

type seasonOutcome struct {
	seasons []media.Season
	err     error
}

type scriptedLookup struct {
	*stubProvider
	searchResults []media.SearchResult
	searchErr     error
	outcomes      []seasonOutcome
	calls         int
}

func (s *scriptedLookup) Search(string) ([]media.SearchResult, error) {
	return s.searchResults, s.searchErr
}

func (s *scriptedLookup) GetSeasons(string) ([]media.Season, error) {
	if s.calls >= len(s.outcomes) {
		return nil, errors.New("unscripted GetSeasons call")
	}
	o := s.outcomes[s.calls]
	s.calls++
	return o.seasons, o.err
}

func showResults(ids ...string) []media.SearchResult {
	var rs []media.SearchResult
	for _, id := range ids {
		rs = append(rs, media.SearchResult{ID: id, Title: "Some Show", Type: media.TV})
	}
	return rs
}

func scripted(results []media.SearchResult, outcomes ...seasonOutcome) *scriptedLookup {
	return &scriptedLookup{stubProvider: &stubProvider{}, searchResults: results, outcomes: outcomes}
}

func chainDown() provider.Provider {
	return &scriptedLookup{stubProvider: &stubProvider{}, searchErr: errBoom}
}

func chainEmpty() provider.Provider {
	return &scriptedLookup{stubProvider: &stubProvider{}, searchErr: provider.ErrNoResults}
}

func chainOf(t *testing.T, ps ...provider.Provider) {
	t.Helper()
	prev := agentFallbackProviders
	agentFallbackProviders = func(provider.Provider) []provider.Provider { return ps }
	t.Cleanup(func() { agentFallbackProviders = prev })
}

func withAgentPrimary(t *testing.T, p provider.Provider) {
	t.Helper()
	prev := agentProvider
	agentProvider = func() provider.Provider { return p }
	t.Cleanup(func() { agentProvider = prev })
}

func withBaseLabel(t *testing.T, of provider.Provider, base string) {
	t.Helper()
	prev := searchProviderBase
	searchProviderBase = func(p provider.Provider) string {
		if p == of {
			return base
		}
		return prev(p)
	}
	t.Cleanup(func() { searchProviderBase = prev })
}

type episodesFailure struct {
	exit    int
	code    string
	message string
}

func episodesFailureFor(t *testing.T, primary provider.Provider, season int, chain ...provider.Provider) episodesFailure {
	t.Helper()
	hostileEnv(t)
	buf := captureAgentOut(t)
	chainOf(t, chain...)
	withAgentPrimary(t, primary)
	withEpisodesFlags(t, tvRef(t, ""), season)
	err := episodesRun(episodesCmd, nil)
	if err == nil {
		t.Fatalf("episodesRun succeeded, want an error\n%s", buf.String())
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("output is not JSON: %v (%q)", err, buf.String())
	}
	return episodesFailure{exit: exitCodeOf(err), code: env.Error.Code, message: env.Error.Message}
}

func TestEpisodesSeasonLookupTruthTable(t *testing.T) {
	x1337NoReleases := fmt.Errorf("1337x: no releases for %q: %w", "some show", provider.ErrNoResults)
	cases := []struct {
		name    string
		primary provider.Provider
		chain   func() []provider.Provider
		want    string
	}{
		{"primary answers ErrNoResults, every fallback answers ErrNoResults", &stubProvider{seasonsErr: provider.ErrNoResults}, func() []provider.Provider { return []provider.Provider{chainEmpty()} }, "no_results"},
		{"1337x primary has no releases, empty chain", &stubProvider{seasonsErr: x1337NoReleases}, func() []provider.Provider { return nil }, "no_results"},
		{"primary answers ErrNoResults, a fallback lookup failed", &stubProvider{seasonsErr: provider.ErrNoResults}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "providers_failed"},
		{"complete catalogue primary omits the season, fallback lookup failed", catalogueStub{&stubProvider{seasons: seasonsOf(1, 3)}}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "providers_failed"},
		{"complete catalogue primary omits the season, every fallback answered", catalogueStub{&stubProvider{seasons: seasonsOf(1, 3)}}, func() []provider.Provider { return []provider.Provider{chainEmpty()} }, "no_results"},
		{"primary lists nothing, fallback lookup failed", &stubProvider{}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "providers_failed"},
		{"primary lists nothing, every fallback answers ErrNoResults", &stubProvider{}, func() []provider.Provider { return []provider.Provider{chainEmpty()} }, "no_results"},
		{"primary lists nothing, one fallback failed and one answers empty", &stubProvider{}, func() []provider.Provider { return []provider.Provider{chainEmpty(), chainDown()} }, "providers_failed"},
		{"primary errors, fallback lookup failed", &stubProvider{seasonsErr: errBoom}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "providers_failed"},
		{"primary errors, every fallback answered", &stubProvider{seasonsErr: errBoom}, func() []provider.Provider { return []provider.Provider{chainEmpty()} }, "providers_failed"},
		{"primary answers ErrNotCarried, every fallback answers ErrNoResults", &stubProvider{seasonsErr: provider.ErrNotCarried}, func() []provider.Provider { return []provider.Provider{chainEmpty()} }, "no_results"},
		{"primary answers ErrNotCarried, a fallback lookup failed", &stubProvider{seasonsErr: provider.ErrNotCarried}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "providers_failed"},
		{"complete primary omits the season, fallback down", &stubProvider{seasons: seasonsOf(1, 3)}, func() []provider.Provider { return []provider.Provider{chainDown()} }, "no_results"},
		{"primary errors, a fallback lists other seasons", &stubProvider{seasonsErr: errBoom}, func() []provider.Provider {
			return []provider.Provider{scripted(showResults("a"), seasonOutcome{seasons: seasonsOf(1, 3)})}
		}, "no_results"},
		{"primary errors, a fallback lists other seasons after a failed candidate", &stubProvider{seasonsErr: errBoom}, func() []provider.Provider {
			return []provider.Provider{scripted(showResults("a", "b"), seasonOutcome{err: errBoom}, seasonOutcome{seasons: seasonsOf(1, 3)})}
		}, "providers_failed"},
	}
	wantExit := map[string]int{"no_results": exitNoResults, "providers_failed": exitProvidersFailed}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := episodesFailureFor(t, c.primary, 2, c.chain()...)
			if got.code != c.want || got.exit != wantExit[c.want] {
				t.Fatalf("code = %q exit %d (%s), want %q exit %d", got.code, got.exit, got.message, c.want, wantExit[c.want])
			}
		})
	}
}

func TestEpisodesPrimaryFailedAbsentAndListedReportDifferently(t *testing.T) {
	failed := episodesFailureFor(t, &stubProvider{seasonsErr: errors.New("primary exploded")}, 2, chainDown())
	if failed.code != "providers_failed" || !strings.HasPrefix(failed.message, `no provider could list the seasons of "Some Show": stubprovider reported primary exploded`) {
		t.Errorf("failed primary: %s %q, want providers_failed led by the primary's own error", failed.code, failed.message)
	}

	absent := episodesFailureFor(t, &stubProvider{}, 2, chainDown())
	if absent.code != "providers_failed" || !strings.Contains(absent.message, `stubprovider listed no seasons of "Some Show"`) || strings.Contains(absent.message, "reported") {
		t.Errorf("absent primary: %s %q, want providers_failed saying the primary listed nothing", absent.code, absent.message)
	}

	listed := episodesFailureFor(t, &stubProvider{seasons: seasonsOf(1, 3)}, 2, chainDown())
	if listed.code != "no_results" || listed.message != `season 2 not found for "Some Show"` {
		t.Errorf("listing primary: %s %q, want no_results season 2 not found", listed.code, listed.message)
	}
}

func TestEpisodesNamesTheCatalogueSourceOnlyWhenEveryListConsultedIsAGap(t *testing.T) {
	gapped := catalogueStub{&stubProvider{seasons: seasonsOf(1, 3), seasonsErr: errCatalogueGap}}
	withBaseLabel(t, gapped, "eztv")
	got := episodesFailureFor(t, gapped, 2, chainEmpty())
	if got.code != "no_results" || got.message != `EZTV has no standalone release for season 2 of "Some Show"` {
		t.Fatalf("%s %q, want no_results naming EZTV", got.code, got.message)
	}

	withBaseLabel(t, gapped, "eztv")
	got = episodesFailureFor(t, gapped, 2, scripted(showResults("a"), seasonOutcome{seasons: seasonsOf(1)}))
	if got.code != "no_results" || got.message != `season 2 not found for "Some Show"` {
		t.Fatalf("%s %q, want the generic refusal once a complete list was also consulted", got.code, got.message)
	}
}

func TestEpisodesSeasonListEdgeCases(t *testing.T) {
	t.Run("duplicated season list", func(t *testing.T) {
		hostileEnv(t)
		buf := captureAgentOut(t)
		chainOf(t)
		p := twoSeasonStub()
		p.seasons = append(p.seasons, p.seasons[1])
		withAgentPrimary(t, p)
		withEpisodesFlags(t, tvRef(t, ""), 2)
		if err := episodesRun(episodesCmd, nil); err != nil {
			t.Fatalf("episodesRun = %v (%s), want season 2 listed", err, buf.String())
		}
	})
	t.Run("oversized season list without the season", func(t *testing.T) {
		nums := make([]int, 0, 5000)
		for n := 3; n < 5003; n++ {
			nums = append(nums, n)
		}
		got := episodesFailureFor(t, &stubProvider{seasons: seasonsOf(nums...)}, 2, chainEmpty())
		if got.code != "no_results" {
			t.Fatalf("%s %q, want no_results", got.code, got.message)
		}
	})
	t.Run("empty season list everywhere", func(t *testing.T) {
		got := episodesFailureFor(t, &stubProvider{seasons: []media.Season{}}, 2, chainEmpty())
		if got.code != "no_results" || got.message != `no seasons found for "Some Show"` {
			t.Fatalf("%s %q, want no_results no seasons found", got.code, got.message)
		}
	})
}

type seasonsFailingStream struct {
	*recordingStreamProvider
}

func (seasonsFailingStream) GetSeasons(string) ([]media.Season, error) { return nil, errBoom }

func TestResolveAndPlaySeasonLookupTruthTable(t *testing.T) {
	sel := media.SearchResult{ID: "tv/1403", Title: "Show", Type: media.TV}
	listsOneAndThree := func() provider.Provider {
		return &scriptedLookup{stubProvider: &stubProvider{}, searchResults: []media.SearchResult{{ID: "a", Title: "Show", Type: media.TV}}, outcomes: []seasonOutcome{{seasons: seasonsOf(1, 3)}}}
	}
	cases := []struct {
		name        string
		failedFirst bool
		wantRefused bool
	}{
		{"another fallback could not enumerate: the resolver is tried by number", true, false},
		{"every fallback answered: season is absent", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			playStreamHarness(t, &stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 100}})
			rec := &recordingStreamProvider{result: sel, url: stubStreamServer(t)}
			var streamer provider.Provider = rec
			if c.failedFirst {
				streamer = seasonsFailingStream{rec}
			}
			withFallbackChain(t, listsOneAndThree(), streamer)

			err := resolveAndPlay(&stubProvider{seasonsErr: errBoom}, sel, 2, 1)
			var notFound errSeasonNotFound
			if refused := errors.As(err, &notFound); refused != c.wantRefused {
				t.Fatalf("resolveAndPlay = %v, refused = %v, want %v", err, refused, c.wantRefused)
			}
			if !c.wantRefused && rec.episodeAsked() != "1403:2:1" {
				t.Fatalf("resolver asked for %q, want 1403:2:1", rec.episodeAsked())
			}
		})
	}
}

func TestValidateSeasonEpisodeDefersForACatalogueListWhenAFallbackLookupFailed(t *testing.T) {
	hostileEnv(t)
	captureAgentOut(t)
	chainOf(t, chainDown())
	primary := catalogueStub{&stubProvider{seasons: seasonsOf(1, 3)}}
	if err := validateSeasonEpisode(primary, playRef{ID: "p", Title: "Show", Type: "tv"}, "p", 5, 1); err != nil {
		t.Fatalf("validateSeasonEpisode = %v, want nil: a failed fallback lookup cannot turn a catalogue's list into a refusal", err)
	}
}

func TestValidateSeasonEpisodeRefusalNamesTheCatalogueGapSource(t *testing.T) {
	hostileEnv(t)
	buf := captureAgentOut(t)
	chainOf(t, chainEmpty())
	primary := catalogueStub{&stubProvider{seasons: seasonsOf(1, 3), seasonsErr: errCatalogueGap}}
	withBaseLabel(t, primary, "eztv")
	err := validateSeasonEpisode(primary, playRef{ID: "p", Title: "Show", Type: "tv"}, "p", 2, 1)
	if exitCodeOf(err) != exitNoResults {
		t.Fatalf("validateSeasonEpisode = %v, want a no_results refusal", err)
	}
	if env := decodeErrEnvelope(t, buf.String()); env.Error.Message != `EZTV has no standalone release for season 2 of "Show"` {
		t.Fatalf("message = %q, want EZTV named", env.Error.Message)
	}
}

type episodeCarrierStub struct {
	*stubProvider
	carries error
}

func (c *episodeCarrierStub) CarriesEpisode(string, int, int) error { return c.carries }

func playLeadMessage(t *testing.T, primary provider.Provider) string {
	t.Helper()
	hostileEnv(t)
	playStreamHarness(t, &stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 100}})
	buf := captureAgentOut(t)
	withPlayerAvailable(t)
	a, b := newDeadChain("Some Show")
	withFallbackChain(t, a, b)
	withAgentPrimary(t, primary)
	withEpisodesFlags(t, tvRef(t, ""), 1)
	prevEpisode := flagEpisode
	flagEpisode = 1
	t.Cleanup(func() { flagEpisode = prevEpisode })
	err := playRun(playCmd, nil)
	if exitCodeOf(err) != exitProvidersFailed {
		t.Fatalf("playRun = %v, want providers_failed (%s)", err, buf.String())
	}
	return decodeErrEnvelope(t, buf.String()).Error.Message
}

func TestPlayProvidersFailedLeadsWithThePrimaryCatalogueVerdict(t *testing.T) {
	const generic = `no source could stream season 1 episode 1 of "Some Show"`
	cases := []struct {
		name     string
		carries  error
		wantLead string
	}{
		{"catalogue lacks the episode", fmt.Errorf("eztv: %w", provider.ErrNotCarried), `EZTV has no standalone release of Some Show S01E01; `},
		{"catalogue has the episode", nil, ""},
		{"catalogue lookup failed", errBoom, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			primary := &episodeCarrierStub{stubProvider: &stubProvider{seasonsErr: errBoom}, carries: c.carries}
			withBaseLabel(t, primary, "eztv")
			msg := playLeadMessage(t, primary)
			if !strings.HasPrefix(msg, c.wantLead+generic) {
				t.Fatalf("message = %q, want %q", msg, c.wantLead+generic+"...")
			}
		})
	}
}

func TestProbeSeasonsReportsLookupsThatFailed(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "Some Show", MediaType: media.TV}
	cases := []struct {
		name       string
		p          *scriptedLookup
		wantHit    bool
		wantFailed bool
	}{
		{"search ErrNoResults is an answer", &scriptedLookup{stubProvider: &stubProvider{}, searchErr: provider.ErrNoResults}, false, false},
		{"wrapped ErrNoResults is an answer", &scriptedLookup{stubProvider: &stubProvider{}, searchErr: fmt.Errorf("x: %w", provider.ErrNoResults)}, false, false},
		{"search error is a failure", &scriptedLookup{stubProvider: &stubProvider{}, searchErr: errBoom}, false, true},
		{"no candidates", scripted(nil), false, false},
		{"candidate for another show", scripted([]media.SearchResult{{ID: "a", Title: "Other", Type: media.TV}}), false, false},
		{"matching candidate with no seasons", scripted(showResults("a"), seasonOutcome{}), false, false},
		{"matching candidate whose lookup errors", scripted(showResults("a"), seasonOutcome{err: errBoom}), false, true},
		{"ErrNotCarried is an answer", scripted(showResults("a"), seasonOutcome{err: provider.ErrNotCarried}), false, false},
		{"ErrNoEpisodeIndex is an answer", scripted(showResults("a"), seasonOutcome{err: provider.ErrNoEpisodeIndex}), false, false},
		{"ErrNotCarried then a failed candidate still fails", scripted(showResults("a", "b"), seasonOutcome{err: provider.ErrNotCarried}, seasonOutcome{err: errBoom}), false, true},
		{"matching candidate with seasons", scripted(showResults("a"), seasonOutcome{seasons: seasonsOf(1)}), true, false},
		{"catalogue-gap list is not a failure", scripted(showResults("a"), seasonOutcome{seasons: seasonsOf(1), err: errCatalogueGap}), true, false},
		{"failed candidate then a hit keeps the failure", scripted(showResults("a", "b"), seasonOutcome{err: errBoom}, seasonOutcome{seasons: seasonsOf(1)}), true, true},
		{"empty candidate then a hit is complete", scripted(showResults("a", "b"), seasonOutcome{}, seasonOutcome{seasons: seasonsOf(1)}), true, false},
		{"a hit stops before a later candidate", scripted(showResults("a", "b"), seasonOutcome{seasons: seasonsOf(1)}, seasonOutcome{err: errBoom}), true, false},
		{"every candidate fails", scripted(showResults("a", "b"), seasonOutcome{err: errBoom}, seasonOutcome{err: errBoom}), false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hit, failed := probeSeasons(context.Background(), c.p, req)
			if (hit != nil) != c.wantHit || failed != c.wantFailed {
				t.Fatalf("hit = %v failed = %v, want hit %v failed %v", hit != nil, failed, c.wantHit, c.wantFailed)
			}
		})
	}
}

func TestResolveSeasonEdgeCases(t *testing.T) {
	req := resolver.Request{ID: "p", Title: "Some Show", MediaType: media.TV}
	listed := func(nums ...int) seasonLookup {
		return seasonLookup{provider: &stubProvider{}, id: "p", kind: lookupListed, seasons: seasonsOf(nums...)}
	}
	cases := []struct {
		name    string
		look    seasonLookup
		want    int
		verdict seasonVerdict
	}{
		{"duplicated list holds the season", listed(2, 2), 2, seasonFound},
		{"season 0 is a season", listed(0, 1), 0, seasonFound},
		{"season 0 missing from a complete list", listed(1, 2), 0, seasonAbsent},
		{"negative season is never listed", listed(1, 2), -2, seasonAbsent},
		{"unspecified season takes the first", listed(4, 5), seasonUnspecified, seasonFound},
		{"oversized list without the season", listed(make([]int, 5000)...), 7, seasonAbsent},
		{"absent primary and an empty chain", seasonLookup{kind: lookupAbsent}, 2, seasonNoList},
		{"failed primary and an empty chain", seasonLookup{kind: lookupFailed, err: errBoom}, 2, seasonLookupFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			chainOf(t, chainEmpty())
			if got := resolveSeason(&stubProvider{}, req, c.look, c.want); got.verdict != c.verdict {
				t.Fatalf("verdict = %v, want %v", got.verdict, c.verdict)
			}
		})
	}
}

func TestResolveSeasonKeepsAFailedScanWhenTheSeasonIsAbsent(t *testing.T) {
	cases := []struct {
		name          string
		other         provider.Provider
		wantUndecided bool
	}{
		{"another fallback fails", chainDown(), true},
		{"another fallback answers ErrNoResults", chainEmpty(), false},
		{"another fallback has nothing matching", scripted(nil), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			chainOf(t, scripted(showResults("a"), seasonOutcome{seasons: seasonsOf(3)}), c.other)
			primary := &stubProvider{seasonsErr: errBoom}
			got := resolveSeason(primary, resolver.Request{ID: "p", Title: "Some Show", MediaType: media.TV}, lookupPrimarySeasons(primary, "p"), 2)
			if got.verdict == seasonFound || (got.verdict == seasonUndetermined) != c.wantUndecided {
				t.Fatalf("verdict = %v, want undetermined %v", got.verdict, c.wantUndecided)
			}
		})
	}
}

func TestLookupPrimarySeasonsWithoutACallIDDoesNotAskThePrimary(t *testing.T) {
	primary := &scriptedLookup{stubProvider: &stubProvider{}}
	look := lookupPrimarySeasons(primary, "")
	if look.kind != lookupAbsent || primary.calls != 0 {
		t.Fatalf("kind = %v after %d GetSeasons calls, want absent without asking", look.kind, primary.calls)
	}
}

func TestEpisodesWithVidrockInTheChainIsAnAnswerNotAFailure(t *testing.T) {
	vidrock := matchedVidrock{provider.NewVidrock()}
	got := episodesFailureFor(t, &stubProvider{seasonsErr: provider.ErrNoResults}, 2, vidrock)
	if got.code != "no_results" {
		t.Fatalf("%s %q, want no_results: Vidrock never lists seasons, which is an answer", got.code, got.message)
	}
}

type matchedVidrock struct{ *provider.Vidrock }

func (matchedVidrock) Search(string) ([]media.SearchResult, error) {
	return showResults("tv/1"), nil
}

func TestPlayUnderAVidrockPrimaryDefersAnUnlistedSeasonToTheResolver(t *testing.T) {
	hostileEnv(t)
	captureAgentOut(t)
	chainOf(t, &stubProvider{}, chainEmpty())
	if err := validateSeasonEpisode(provider.NewVidrock(), playRef{ID: "tv/1", Title: "Some Show", Type: "tv"}, "tv/1", 3, 2); err != nil {
		t.Fatalf("validateSeasonEpisode = %v, want nil: Vidrock has no season index", err)
	}
}

func TestResolveSeasonTakesANyaaPrimarysOwnSequelNumber(t *testing.T) {
	hostileEnv(t)
	chainOf(t)
	req := resolver.Request{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", MediaType: media.TV}
	look := seasonLookup{provider: &stubProvider{}, id: "nyaa/Show?s=2", kind: lookupListed, seasons: []media.Season{{ID: "n2", Number: 2}}}
	res := resolveSeason(&stubProvider{}, req, look, 1)
	if res.verdict != seasonFound || !res.fromPrimary || res.season.ID != "n2" {
		t.Fatalf("verdict %v fromPrimary %v season %+v, want the primary's own season 2", res.verdict, res.fromPrimary, res.season)
	}
}

func TestResolveSeasonDoesNotScanTheChainWhenThePrimaryListsTheSeason(t *testing.T) {
	hostileEnv(t)
	built := 0
	prev := agentFallbackProviders
	agentFallbackProviders = func(provider.Provider) []provider.Provider { built++; return nil }
	t.Cleanup(func() { agentFallbackProviders = prev })
	look := seasonLookup{provider: &stubProvider{}, id: "p", kind: lookupListed, seasons: seasonsOf(1, 2)}
	res := resolveSeason(&stubProvider{}, resolver.Request{ID: "p", Title: "Some Show", MediaType: media.TV}, look, 2)
	if res.verdict != seasonFound || !res.fromPrimary || built != 0 {
		t.Fatalf("verdict %v fromPrimary %v after %d chain scans, want the primary's season and no scan", res.verdict, res.fromPrimary, built)
	}
}

func TestResolveAndPlayAsksTheChainByNumberWhenAListedPrimaryLacksTheSeasonAndAFallbackFailed(t *testing.T) {
	hostileEnv(t)
	playStreamHarness(t, &stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 100}})
	sel := media.SearchResult{ID: "tv/1403", Title: "Show", Type: media.TV}
	rec := &recordingStreamProvider{result: sel, url: stubStreamServer(t)}
	withFallbackChain(t, chainDown(), rec)

	err := resolveAndPlay(catalogueStub{&stubProvider{seasons: seasonsOf(1, 3)}}, sel, 2, 1)
	if err != nil || rec.episodeAsked() != "1403:2:1" {
		t.Fatalf("resolveAndPlay = %v, resolver asked for %q; want 1403:2:1 because a failed fallback lookup leaves season 2 unconfirmed", err, rec.episodeAsked())
	}
}

type idRecordingCarrier struct {
	*stubProvider
	asked []string
}

func (c *idRecordingCarrier) CarriesEpisode(id string, _, _ int) error {
	c.asked = append(c.asked, id)
	return fmt.Errorf("eztv: %w", provider.ErrNotCarried)
}

func TestPrimaryCatalogueVerdictAsksByTheProvidersOwnID(t *testing.T) {
	carrier := &idRecordingCarrier{stubProvider: &stubProvider{}}
	content := media.SearchResult{ID: "tv/37854", ProviderID: "eztv/1234567", FromCatalogue: true, Title: "Some Show", Type: media.TV}
	lead := primaryCatalogueVerdict(carrier, content, 1, 1, time.Now().Add(time.Minute))
	if len(carrier.asked) != 1 || carrier.asked[0] != "eztv/1234567" || lead == "" {
		t.Fatalf("asked %q, lead %q; want one lookup by eztv/1234567 and a lead", carrier.asked, lead)
	}
}

func TestPrimaryCatalogueVerdictSkipsACatalogueRowWithoutAProviderID(t *testing.T) {
	carrier := &idRecordingCarrier{stubProvider: &stubProvider{}}
	content := media.SearchResult{ID: "tv/37854", FromCatalogue: true, Title: "Some Show", Type: media.TV}
	lead := primaryCatalogueVerdict(carrier, content, 1, 1, time.Now().Add(time.Minute))
	if len(carrier.asked) != 0 || lead != "" {
		t.Fatalf("asked %q, lead %q; want no lookup and no lead for an ID the provider cannot resolve", carrier.asked, lead)
	}
}

type matchedTBCPLEmbed struct{ *provider.TBCPLEmbed }

func (matchedTBCPLEmbed) Search(string) ([]media.SearchResult, error) {
	return showResults("tv/1"), nil
}

func TestProbeSeasonsTreatsTBCPLEmbedsMissingSeasonIndexAsAnAnswer(t *testing.T) {
	req := resolver.Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV}
	hit, failed := probeSeasons(context.Background(), matchedTBCPLEmbed{provider.NewTBCPLEmbed(nil)}, req)
	if hit != nil || failed {
		t.Fatalf("hit = %v failed = %v, want no hit and no failure: TBCPLEmbed never lists seasons", hit != nil, failed)
	}
}
