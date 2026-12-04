package cmd

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

func askedCall(p *byIDLookup, call string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.asked {
		if c == call {
			return true
		}
	}
	return false
}

// prefixWithReserve is one hit whose own list is a flagged prefix and whose
// shared reserve holds a complete list for the same season.
func prefixWithReserve() (*seasonHit, *byIDLookup) {
	first := &byIDLookup{
		stubProvider: &stubProvider{},
		episodes:     map[string][]media.Episode{"f": oneEpisode("f-s1e1")},
		errs:         map[string]error{"episodes:f": fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)},
	}
	reserved := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"r": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"r": oneEpisode("r-s1e1")},
	}
	res := &candidateReserve{provider: reserved, candidates: []reserveCandidate{{id: "r", title: "Show"}}}
	hit := &seasonHit{seasonLookup: seasonLookup{provider: first, id: "f", kind: lookupListed, seasons: seasonsOf(1)}, reserve: res}
	return hit, reserved
}

// A first-listed caller reads only the first answer, so a reserve whose answers
// would follow a flagged prefix is not worth a lookup budget. A caller that
// wants a confirmed list still needs it.
func TestAReserveAfterAFlaggedPrefixIsAskedOnlyWhenAConfirmedListIsWanted(t *testing.T) {
	cases := []struct {
		pref      listPreference
		wantAsked bool
		wantLists int
	}{
		{firstListed, false, 1},
		{confirmedElseFirst, true, 2},
		{confirmedOnly, true, 2},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.pref), func(t *testing.T) {
			hit, reserved := prefixWithReserve()
			lists, _ := episodeListsFor([]*seasonHit{hit}, 1, c.pref)
			if got := askedCall(reserved, "episodes:r"); got != c.wantAsked {
				t.Fatalf("reserve asked = %v, want %v", got, c.wantAsked)
			}
			if len(lists) != c.wantLists {
				t.Fatalf("lists = %d, want %d", len(lists), c.wantLists)
			}
			if lists[0].hit != hit {
				t.Fatalf("first list from %q, want the prefix", lists[0].hit.id)
			}
		})
	}
}

// A reserve ordered before every answer can still supply the first one, so a
// first-listed caller keeps asking it.
func TestAReserveBeforeEveryAnswerIsStillAskedForAFirstListedCaller(t *testing.T) {
	reserved := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"r": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"r": oneEpisode("r-s1e1")},
	}
	res := &candidateReserve{provider: reserved, candidates: []reserveCandidate{{id: "r", title: "Show"}}}
	lacking := &byIDLookup{stubProvider: &stubProvider{}}
	complete := &byIDLookup{stubProvider: &stubProvider{}, episodes: map[string][]media.Episode{"c": oneEpisode("c-s1e1")}}
	h0 := &seasonHit{seasonLookup: seasonLookup{provider: lacking, id: "l", kind: lookupListed, seasons: seasonsOf(1)}, reserve: res}
	h1 := &seasonHit{seasonLookup: seasonLookup{provider: complete, id: "c", kind: lookupListed, seasons: seasonsOf(1)}}
	lists, _ := episodeListsFor([]*seasonHit{h0, h1}, 1, firstListed)
	if !askedCall(reserved, "episodes:r") {
		t.Fatal("reserve not asked, want it asked: it is ordered before the only answer")
	}
	if len(lists) != 2 {
		t.Fatalf("lists = %d, want 2", len(lists))
	}
	if lists[0].hit.id != "r" {
		t.Fatalf("first list from %q; want the reserve's list ahead of the later hit", lists[0].hit.id)
	}
}

func TestAFirstListedCallerStopsAReserveAtItsFirstListEvenAFlaggedPrefix(t *testing.T) {
	reserved := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"r1": seasonsOf(1), "r2": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"r1": oneEpisode("r1-s1e1"), "r2": oneEpisode("r2-s1e1")},
		errs:         map[string]error{"episodes:r1": fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)},
	}
	res := &candidateReserve{provider: reserved, candidates: []reserveCandidate{{id: "r1", title: "Show"}, {id: "r2", title: "Show"}}}
	lacking := &byIDLookup{stubProvider: &stubProvider{}}
	hit := &seasonHit{seasonLookup: seasonLookup{provider: lacking, id: "l", kind: lookupListed, seasons: seasonsOf(1)}, reserve: res}
	lists, _ := episodeListsFor([]*seasonHit{hit}, 1, firstListed)
	if askedCall(reserved, "episodes:r2") {
		t.Fatalf("calls = %v, want r2 unasked once r1 listed a prefix", reserved.asked)
	}
	if len(lists) != 1 || lists[0].hit.id != "r1" || !lists[0].shortfall.mayBeTruncated() {
		t.Fatalf("lists = %d, want only r1's flagged prefix", len(lists))
	}
}

// The scan deadline passes while candidate b is being asked: candidate c must
// not be started, a is still kept, and the scan is reported as unfinished.
func TestProbeSeasonsStartsNoCandidateAfterTheDeadline(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b", "c"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1), "b": seasonsOf(1, 2), "c": seasonsOf(2)},
		slow:         map[string]time.Duration{"seasons:b": 400 * time.Millisecond},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	hits, failed := probeSeasons(ctx, p, resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}, []int{2})
	if got := hitIDs(hits); !reflect.DeepEqual(got, []string{"a"}) || !failed {
		t.Fatalf("hits = %v, failed = %v; want [a] kept and the scan flagged unfinished", got, failed)
	}
	time.Sleep(50 * time.Millisecond) // a call started past the deadline would have been recorded by now
	if askedCall(p, "seasons:c") {
		t.Fatalf("calls = %v, want c left unasked after the deadline", p.asked)
	}
}

type cancelOnSeasons struct {
	*byIDLookup
	id     string
	cancel context.CancelFunc
}

func (c *cancelOnSeasons) GetSeasons(id string) ([]media.Season, error) {
	if id == c.id {
		c.cancel()
	}
	return c.byIDLookup.GetSeasons(id)
}

func probeWithDeadlineAtB(t *testing.T) ([]*seasonHit, bool, *byIDLookup) {
	t.Helper()
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b", "c"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1), "c": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"c": oneEpisode("c-s1e1")},
		errs: map[string]error{
			"seasons:b":  fmt.Errorf("upstream down"),
			"episodes:a": fmt.Errorf("upstream down"),
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hits, failed := probeSeasons(ctx, &cancelOnSeasons{byIDLookup: p, id: "b", cancel: cancel},
		resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}, []int{2})
	return hits, failed, p
}

func TestProbeSeasonsReservesTheCandidatesLeftUnaskedAtTheDeadline(t *testing.T) {
	hits, failed, p := probeWithDeadlineAtB(t)
	if got := hitIDs(hits); !reflect.DeepEqual(got, []string{"a"}) || !failed {
		t.Fatalf("hits = %v, failed = %v; want [a] kept and the scan flagged unfinished", got, failed)
	}
	if askedCall(p, "seasons:c") {
		t.Fatalf("calls = %v, want c left unasked after the deadline", p.asked)
	}
	var got []reserveCandidate
	if hits[0].reserve != nil {
		got = hits[0].reserve.candidates
	}
	want := []reserveCandidate{{id: "b", title: "Show", rank: 1}, {id: "c", title: "Show", rank: 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reserve = %+v, want %+v", got, want)
	}
}

func TestEpisodeListsReachACandidateLeftUnaskedAtTheDeadline(t *testing.T) {
	hits, _, p := probeWithDeadlineAtB(t)
	lists, _ := episodeListsFor(hits, 1, confirmedElseFirst)
	if len(lists) == 0 {
		t.Fatalf("no lists, calls = %v; want c's season 1 list", p.asked)
	}
	if lists[0].hit.id != "c" {
		t.Fatalf("first list from %q, want c", lists[0].hit.id)
	}
}

// Candidates left once nothing is outstanding are not a deadline: no failure.
func TestProbeSeasonsIsNotUnfinishedWhenTheDeadlineHoldsOut(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1), "b": seasonsOf(1, 2)},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	hits, failed := probeSeasons(ctx, p, resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}, []int{2})
	if got := hitIDs(hits); !reflect.DeepEqual(got, []string{"b", "a"}) || failed {
		t.Fatalf("hits = %v, failed = %v; want [b a] and a finished scan", got, failed)
	}
}

// A yearless first candidate is still the work later ones are judged against:
// the ref's own title fits both editions, the kept one's does not.
func TestProbeSeasonsKeepsToTheFirstKeptTitleWhenItHasNoYear(t *testing.T) {
	edition := func(id, title string) media.SearchResult {
		return media.SearchResult{ID: id, Title: title, Type: media.TV}
	}
	req := resolver.Request{ID: "x/1", Title: "The Office", MediaType: media.TV}
	cases := []struct {
		name    string
		results []media.SearchResult
		seasons map[string][]media.Season
		wantIDs []string
	}{
		{
			"a sibling edition is not the kept work",
			[]media.SearchResult{edition("us", "The Office (US)"), edition("uk", "The Office (UK)")},
			map[string][]media.Season{"us": seasonsOf(1), "uk": seasonsOf(1, 2)},
			[]string{"us"},
		},
		{
			"the unqualified title still supplies the kept work's other season",
			[]media.SearchResult{edition("plain", "The Office"), edition("us", "The Office (US)")},
			map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1, 2)},
			[]string{"us", "plain"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &byIDLookup{stubProvider: &stubProvider{}, results: c.results, seasons: c.seasons}
			hits, _ := probeSeasons(context.Background(), p, req, []int{1, 2})
			if got := hitIDs(hits); !reflect.DeepEqual(got, c.wantIDs) {
				t.Fatalf("candidates kept = %v, want %v", got, c.wantIDs)
			}
			for _, h := range hits {
				if h.reserve == nil {
					continue
				}
				for _, rc := range h.reserve.candidates {
					if rc.id == "uk" {
						t.Fatalf("reserve holds %q, want the other edition excluded", rc.id)
					}
				}
			}
		})
	}
}

func TestProbeSeasonsKeepsSiblingEditionsApartBehindAnUnqualifiedTitle(t *testing.T) {
	edition := func(id, title string) media.SearchResult {
		return media.SearchResult{ID: id, Title: title, Type: media.TV}
	}
	req := resolver.Request{ID: "x/1", Title: "The Office", MediaType: media.TV}
	results := []media.SearchResult{edition("plain", "The Office"), edition("us", "The Office (US)"), edition("uk", "The Office (UK)")}
	cases := []struct {
		name    string
		seasons map[string][]media.Season
		wants   []int
		wantIDs []string
	}{
		{
			"a season only the other edition lists is not kept",
			map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1, 2), "uk": seasonsOf(3)},
			[]int{1, 2, 3},
			[]string{"plain", "us"},
		},
		{
			"the other edition is not held in reserve",
			map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1, 2), "uk": seasonsOf(1, 2)},
			[]int{2},
			[]string{"us", "plain"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &byIDLookup{stubProvider: &stubProvider{}, results: results, seasons: c.seasons}
			hits, _ := probeSeasons(context.Background(), p, req, c.wants)
			if got := hitIDs(hits); !reflect.DeepEqual(got, c.wantIDs) {
				t.Fatalf("candidates kept = %v, want %v", got, c.wantIDs)
			}
			for _, h := range hits {
				if h.reserve == nil {
					continue
				}
				for _, rc := range h.reserve.candidates {
					if rc.id == "uk" {
						t.Fatalf("reserve holds %q, want the other edition excluded", rc.id)
					}
				}
			}
		})
	}
}

func officeEditions() []media.SearchResult {
	return []media.SearchResult{
		{ID: "plain", Title: "The Office", Type: media.TV},
		{ID: "us", Title: "The Office (US)", Type: media.TV},
		{ID: "uk", Title: "The Office (UK)", Type: media.TV},
	}
}

func TestProbeSeasonsDropsAReservedEditionThatConflictsWithOneKeptLater(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "The Office", MediaType: media.TV}
	cases := []struct {
		name    string
		seasons map[string][]media.Season
		wantIDs []string
	}{
		{
			"a later edition adds a wanted season",
			map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1), "uk": seasonsOf(2)},
			[]string{"plain", "uk"},
		},
		{
			"a later edition lists every wanted season",
			map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1), "uk": seasonsOf(1, 2)},
			[]string{"uk", "plain"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &byIDLookup{stubProvider: &stubProvider{}, results: officeEditions(), seasons: c.seasons}
			hits, _ := probeSeasons(context.Background(), p, req, []int{1, 2})
			if got := hitIDs(hits); !reflect.DeepEqual(got, c.wantIDs) {
				t.Fatalf("candidates kept = %v, want %v", got, c.wantIDs)
			}
			for _, h := range hits {
				if h.reserve == nil {
					continue
				}
				for _, rc := range h.reserve.candidates {
					if rc.id == "us" {
						t.Fatalf("reserve holds %q beside kept uk, want the other edition excluded", rc.id)
					}
				}
			}
		})
	}
}

func TestEpisodeListDoesNotServeAnEditionConflictingWithOneKeptLater(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      officeEditions(),
		seasons:      map[string][]media.Season{"plain": seasonsOf(1), "us": seasonsOf(1), "uk": seasonsOf(2)},
		episodes:     map[string][]media.Episode{"us": oneEpisode("us-s1e1"), "uk": oneEpisode("uk-s2e1")},
		errs:         map[string]error{"episodes:plain": errBoom},
	}
	hostileEnv(t)
	chainOf(t, p)
	hits, failed := fallbackSeasonScan(&stubProvider{}, resolver.Request{ID: "x/1", Title: "The Office", MediaType: media.TV}, []int{1, 2})
	if got := hitIDs(hits); !reflect.DeepEqual(got, []string{"plain", "uk"}) {
		t.Fatalf("candidates kept = %v, want [plain uk]", got)
	}
	if a, _ := confirmedEpisodeList(hits, failed, 2, "The Office"); a == nil || a.hit.id != "uk" || a.episodes[0].ID != "uk-s2e1" {
		t.Fatalf("confirmed season 2 = %+v, want the uk list", a)
	}
	if a := firstEpisodeList(hits, 2); a == nil || a.hit.id != "uk" || a.episodes[0].ID != "uk-s2e1" {
		t.Fatalf("first season 2 list = %+v, want the uk list", a)
	}
	if a, _ := confirmedEpisodeList(hits, failed, 1, "The Office"); a != nil && a.hit.id == "us" {
		t.Fatalf("confirmed season 1 from %q beside kept uk", a.hit.id)
	}
	if a := firstEpisodeList(hits, 1); a != nil && a.hit.id == "us" {
		t.Fatalf("first season 1 list from %q beside kept uk", a.hit.id)
	}
}

func TestSeasonListerTakesEveryReservedSeasonFromOneEdition(t *testing.T) {
	cases := []struct {
		name    string
		results []media.SearchResult
		seasons map[string][]media.Season
		want    map[int]string
	}{
		{
			"us answers first",
			officeEditions(),
			map[string][]media.Season{"plain": seasonsOf(1, 2), "us": seasonsOf(1), "uk": seasonsOf(2)},
			map[int]string{1: "us-e1"},
		},
		{
			"uk answers first",
			officeEditions(),
			map[string][]media.Season{"plain": seasonsOf(1, 2), "us": seasonsOf(2), "uk": seasonsOf(1)},
			map[int]string{1: "uk-e1"},
		},
		{
			"one edition lists both seasons",
			officeEditions(),
			map[string][]media.Season{"plain": seasonsOf(1, 2), "us": seasonsOf(1, 2), "uk": seasonsOf(2)},
			map[int]string{1: "us-e1", 2: "us-e1"},
		},
		{
			"editions told apart by year",
			[]media.SearchResult{
				{ID: "plain", Title: "The Office", Type: media.TV},
				{ID: "us", Title: "The Office", Year: "2005", Type: media.TV},
				{ID: "uk", Title: "The Office", Year: "2001", Type: media.TV},
			},
			map[string][]media.Season{"plain": seasonsOf(1, 2), "us": seasonsOf(1), "uk": seasonsOf(2)},
			map[int]string{1: "us-e1"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &byIDLookup{
				stubProvider: &stubProvider{},
				results:      c.results,
				seasons:      c.seasons,
				episodes:     map[string][]media.Episode{"us": oneEpisode("us-e1"), "uk": oneEpisode("uk-e1")},
				errs:         map[string]error{"episodes:plain": errBoom},
			}
			hostileEnv(t)
			chainOf(t, p)
			batch := seasonsOf(1, 2)
			l := newSeasonLister(&stubProvider{episodesErr: errBoom}, media.SearchResult{ID: "x/1", Title: "The Office", Type: media.TV}, batch...)
			got := map[int]string{}
			for _, s := range batch {
				if eps, err := l.episodes(s); err == nil && len(eps) > 0 {
					got[s.Number] = eps[0].ID
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("episodes by season = %v, want %v", got, c.want)
			}
		})
	}
}

func catalogueGappedFallback(t *testing.T, seasons ...int) {
	t.Helper()
	fb := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a"),
		seasons:      map[string][]media.Season{"a": seasonsOf(seasons...)},
		episodes:     map[string][]media.Episode{"a": oneEpisode("a-e1")},
		errs:         map[string]error{"seasons:a": gapErr()},
	}
	hostileEnv(t)
	chainOf(t, fb)
}

func seasonGapWarnings(warnings []string) []string {
	var out []string
	for _, w := range warnings {
		if strings.Contains(w, "has no standalone release for some seasons") {
			out = append(out, w)
		}
	}
	return out
}

// The primary lists a season list that lacks the requested season; the chain
// supplies it from a list with a catalogue gap. Playback moves onto that list,
// so the gap is said out loud.
func TestResolveAndPlayWarnsWhenSeasonRecoveryAdoptsAGappedList(t *testing.T) {
	warnings := captureWarnings(t)
	catalogueGappedFallback(t, 1, 3)
	playStreamHarness(t, &stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 100}})
	primary := &stubProvider{seasons: seasonsOf(1), episodes: oneEpisode("p-e1")}
	_ = resolveAndPlay(primary, media.SearchResult{ID: "x/1", Title: "Show", Type: media.TV}, 3, 1)
	if got := seasonGapWarnings(*warnings); len(got) != 1 {
		t.Fatalf("warnings = %q, want one season-gap warning for the adopted list", *warnings)
	}
}

// The primary lists the season but cannot list its episodes; the chain's
// provider can, from a season list with a catalogue gap.
func TestResolveAndPlayWarnsWhenEpisodeRecoveryAdoptsAGappedList(t *testing.T) {
	warnings := captureWarnings(t)
	catalogueGappedFallback(t, 1, 3)
	playStreamHarness(t, &stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 100}})
	primary := &stubProvider{seasons: seasonsOf(1, 2), episodesErr: errBoom}
	_ = resolveAndPlay(primary, media.SearchResult{ID: "x/1", Title: "Show", Type: media.TV}, 1, 1)
	if got := seasonGapWarnings(*warnings); len(got) != 1 {
		t.Fatalf("warnings = %q, want one season-gap warning for the adopted list", *warnings)
	}
}

func TestWarnAdoptedSeasonGapIsSilentUnlessTheListHasACatalogueGap(t *testing.T) {
	warnings := captureWarnings(t)
	for _, gap := range []listGap{gapNone, gapShort} {
		warnAdoptedSeasonGap(seasonLookup{provider: &stubProvider{}, gap: gap, err: errBoom}, "Show")
	}
	if len(*warnings) != 0 {
		t.Fatalf("warnings = %q, want none for a list without a catalogue gap", *warnings)
	}
	warnAdoptedSeasonGap(seasonLookup{provider: &stubProvider{}, gap: gapCatalogue, err: gapErr()}, "Show")
	if got := seasonGapWarnings(*warnings); len(got) != 1 || !strings.Contains(got[0], `"Show"`) {
		t.Fatalf("warnings = %q, want one naming the show", *warnings)
	}
}
