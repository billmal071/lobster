package cmd

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

func titled(id, year string) media.SearchResult {
	return media.SearchResult{ID: id, Title: "Some Show", Year: year, Type: media.TV}
}

// The selected fallback hit lists the season but not its episodes; its
// same-work reserve candidate has them. episodesRun must recover from the
// reserve rather than refuse.
func TestEpisodesRecoversFromTheSelectedHitsReserve(t *testing.T) {
	hostileEnv(t)
	fb := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      []media.SearchResult{titled("a", ""), titled("b", "")},
		seasons:      map[string][]media.Season{"a": seasonsOf(1, 2), "b": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"b": oneEpisode("b-s2e1")},
	}
	chainOf(t, fb)
	buf := captureAgentOut(t)
	primary := &stubProvider{seasonsErr: provider.ErrNoResults}
	withBase(t, "eztv")
	withStubProvider(t, primary)
	withStubProviderBase(t, primary, "eztv")
	withEpisodesFlags(t, tvRef(t, ""), 2)
	if err := episodesRun(episodesCmd, nil); err != nil {
		t.Fatalf("episodesRun: %v, want b's season 2 list from the reserve", err)
	}
	if !strings.Contains(buf.String(), `"number":1`) && !strings.Contains(buf.String(), `"number": 1`) {
		t.Fatalf("output = %s, want one episode", buf.String())
	}
}

// A later same-title entry must be judged against the ref's year as well as the
// first kept entry's: 2015 ref, 2016 kept, 2017 is another work.
func TestAKeptEntrysYearDoesNotWidenTheRefsYearWindow(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      []media.SearchResult{titled("a", "2016"), titled("c", "2017")},
		seasons:      map[string][]media.Season{"a": seasonsOf(1), "c": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"c": oneEpisode("c-s2e1")},
	}
	req := resolver.Request{ID: "x/1", Title: "Some Show", Year: "2015", MediaType: media.TV}
	hits, failed := probeSeasons(t.Context(), p, req, []int{1, 2})
	if failed || len(hits) == 0 || hits[0].id != "a" {
		t.Fatalf("hits = %v, failed = %v; want a kept by a scan that did not fail", hitIDs(hits), failed)
	}
	for _, h := range hits {
		if h.id == "c" {
			t.Fatalf("kept %q: the 2017 entry is not the 2015 work", h.id)
		}
		for _, r := range []*candidateReserve{h.reserve} {
			if r == nil {
				continue
			}
			for _, c := range r.candidates {
				if c.id == "c" {
					t.Fatalf("reserve holds %q, want it excluded", c.id)
				}
			}
		}
	}
}

// A candidate whose season lookup failed transiently is the same work and must
// stay retriable when another candidate is kept but cannot list the episodes.
func TestAFailedCandidateStaysInTheReserveBesideAKeptOne(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1, 2), "b": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"a": oneEpisode("a-s1e1")},
		once:         map[string]error{"seasons:a": errBoom},
	}
	hits, failed := scanFor(t, p, []int{1, 2})
	a, err := confirmedEpisodeList(hits, failed, 1, "Show")
	if err != nil || a == nil || a.hit.id != "a" {
		t.Fatalf("answer = %+v, err = %v; want a's list, recovered after its transient failure", a, err)
	}
}

// Reserve lookups get their own deadline: retained lookups that used the whole
// budget must not cancel them.
func TestReserveRecoveryIsNotCancelledByRetainedLookupsThatUsedTheDeadline(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1, 2), "b": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"b": oneEpisode("b-s1e1")},
		slow:         map[string]time.Duration{"episodes:a": 400 * time.Millisecond},
	}
	hits, failed := scanFor(t, p, []int{1, 2})
	old := episodesFallbackTimeout
	episodesFallbackTimeout = 150 * time.Millisecond
	t.Cleanup(func() { episodesFallbackTimeout = old })
	a, err := confirmedEpisodeList(hits, failed, 1, "Show")
	if err != nil || a == nil || a.hit.id != "b" {
		t.Fatalf("answer = %+v, err = %v; want b's list from the reserve", a, err)
	}
}

// A reserve is consulted once however the hits sharing it are ordered.
func TestAReserveSharedByNonAdjacentHitsIsAskedOnce(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"r": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"r": oneEpisode("r-s1e1")},
		once:         nil,
	}
	res := &candidateReserve{provider: p, candidates: []reserveCandidate{{id: "r", title: "Show"}}}
	h1 := &seasonHit{seasonLookup: seasonLookup{provider: p, kind: lookupListed, seasons: seasonsOf(2)}, reserve: res}
	other := &seasonHit{seasonLookup: seasonLookup{provider: &stubProvider{}, kind: lookupListed, seasons: seasonsOf(2)}}
	h2 := &seasonHit{seasonLookup: seasonLookup{provider: p, kind: lookupListed, seasons: seasonsOf(2)}, reserve: res}
	lists, _ := episodeLists([]*seasonHit{h1, other, h2}, 1)
	n := 0
	for _, c := range p.asked {
		if c == "episodes:r" {
			n++
		}
	}
	if n != 1 || len(lists) != 1 {
		t.Fatalf("episodes:r asked %d times, lists = %d; want the reserve asked once and listed once", n, len(lists))
	}
}

// A reserve candidate whose season lookup keeps failing keeps the batch honest
// for every season, not just the first.
func TestASeasonListerKeepsAFailingReserveVisibleAcrossSeasons(t *testing.T) {
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      showResults("a", "b"),
		seasons:      map[string][]media.Season{"a": seasonsOf(1, 2), "b": seasonsOf(1, 2)},
		errs:         map[string]error{"seasons:b": errBoom},
	}
	hostileEnv(t)
	chainOf(t, p)
	l := newSeasonLister(&stubProvider{seasons: seasonsOf(1, 2)}, media.SearchResult{ID: "x/1", Title: "Show", Type: media.TV}, seasonsOf(1, 2)...)
	for _, n := range []int{1, 2} {
		if eps, err := l.episodes(media.Season{ID: fmt.Sprint(n), Number: n}); err == nil {
			t.Fatalf("season %d: %d episodes, no error; want the failed reserve lookup reported", n, len(eps))
		}
	}
}

// A reserve ordered after a complete list cannot change which list is used, so
// it is not asked (it could cost a whole extra deadline).
func TestAReserveAfterACompleteListIsNotAsked(t *testing.T) {
	first := &byIDLookup{stubProvider: &stubProvider{}, episodes: map[string][]media.Episode{"f": oneEpisode("f-s1e1")}}
	later := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"r": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"r": oneEpisode("r-s1e1")},
	}
	res := &candidateReserve{provider: later, candidates: []reserveCandidate{{id: "r", title: "Show"}}}
	h1 := &seasonHit{seasonLookup: seasonLookup{provider: first, id: "f", kind: lookupListed, seasons: seasonsOf(1)}}
	h2 := &seasonHit{seasonLookup: seasonLookup{provider: later, id: "l", kind: lookupListed, seasons: seasonsOf(1)}, reserve: res}
	lists, _ := episodeLists([]*seasonHit{h1, h2}, 1)
	if len(lists) != 1 || lists[0].hit != h1 {
		t.Fatalf("lists = %d, want only the first provider's complete list", len(lists))
	}
	for _, c := range later.asked {
		if c == "seasons:r" || c == "episodes:r" {
			t.Fatalf("calls = %v, want the later reserve left unasked", later.asked)
		}
	}
}

// A reserve stops starting provider calls once its deadline has passed.
func TestAReserveStopsAskingOnceItsDeadlineHasPassed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &byIDLookup{
		stubProvider: &stubProvider{},
		seasons:      map[string][]media.Season{"a": seasonsOf(1), "b": seasonsOf(1)},
		episodes:     map[string][]media.Episode{"b": oneEpisode("b-s1e1")},
		after:        func(string) { cancel() },
	}
	res := &candidateReserve{provider: p, candidates: []reserveCandidate{{id: "a", title: "Show"}, {id: "b", title: "Show"}}}
	found, failed := res.episodeLists(ctx, 1, confirmedElseFirst)
	if len(found) != 0 || !failed {
		t.Fatalf("found = %d, failed = %v; want nothing found and the unfinished work flagged", len(found), failed)
	}
	time.Sleep(50 * time.Millisecond) // a call launched past the deadline would have landed by now
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.asked {
		if c == "seasons:b" || c == "episodes:b" {
			t.Fatalf("calls = %v, want b left unasked after the deadline", p.asked)
		}
	}
}

// A later provider's hit is selected for the season, but cannot list its
// episodes; an earlier provider that lacked the season still holds a same-work
// candidate (its season lookup failed transiently) that can. The earlier
// provider's reserve must stay available for recovery.
func TestEpisodesRecoversFromAnEarlierProvidersReserveWhenALaterHitIsSelected(t *testing.T) {
	hostileEnv(t)
	early := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      []media.SearchResult{titled("a1", ""), titled("a2", "")},
		seasons:      map[string][]media.Season{"a1": seasonsOf(1), "a2": seasonsOf(1, 2)},
		episodes:     map[string][]media.Episode{"a2": oneEpisode("a2-s2e1")},
		once:         map[string]error{"seasons:a2": errBoom},
	}
	late := &byIDLookup{
		stubProvider: &stubProvider{},
		results:      []media.SearchResult{titled("b", "")},
		seasons:      map[string][]media.Season{"b": seasonsOf(1, 2)},
	}
	chainOf(t, early, late)
	buf := captureAgentOut(t)
	primary := &stubProvider{seasonsErr: provider.ErrNoResults}
	withBase(t, "eztv")
	withStubProvider(t, primary)
	withStubProviderBase(t, primary, "eztv")
	withEpisodesFlags(t, tvRef(t, ""), 2)
	if err := episodesRun(episodesCmd, nil); err != nil {
		t.Fatalf("episodesRun: %v, want a2's season 2 list from the earlier provider's reserve", err)
	}
	if !strings.Contains(buf.String(), `"number":1`) && !strings.Contains(buf.String(), `"number": 1`) {
		t.Fatalf("output = %s, want one episode", buf.String())
	}
}
