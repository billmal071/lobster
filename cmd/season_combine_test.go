package cmd

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

type catalogueStub struct{ *stubProvider }

func (catalogueStub) CatalogueSource() bool { return true }

func seasonsOf(nums ...int) []media.Season {
	var ss []media.Season
	for _, n := range nums {
		ss = append(ss, media.Season{ID: fmt.Sprint(n), Number: n})
	}
	return ss
}

var errBoom = errors.New("boom")

func TestClassifySeasonLookup(t *testing.T) {
	cases := []struct {
		name    string
		seasons int
		err     error
		kind    lookupKind
		gap     listGap
	}{
		{"seasons, no error", 2, nil, lookupListed, gapNone},
		{"one season, no error", 1, nil, lookupListed, gapNone},
		{"empty, no error", 0, nil, lookupAbsent, gapNone},
		{"ErrNoResults", 0, provider.ErrNoResults, lookupAbsent, gapNone},
		{"wrapped ErrNoResults", 0, fmt.Errorf("x: %w", provider.ErrNoResults), lookupAbsent, gapNone},
		{"ErrNotCarried", 0, provider.ErrNotCarried, lookupAbsent, gapNone},
		{"ErrNoEpisodeIndex", 0, provider.ErrNoEpisodeIndex, lookupAbsent, gapNone},
		{"ErrNoEpisodeIndex beside seasons", 2, provider.ErrNoEpisodeIndex, lookupFailed, gapNone},
		{"transport error", 0, errBoom, lookupFailed, gapNone},
		{"incomplete list", 2, provider.ErrIncompleteEpisodeList, lookupListed, gapShort},
		{"catalogue gap", 2, errCatalogueGap, lookupListed, gapCatalogue},
		{"catalogue gap with no seasons", 0, errCatalogueGap, lookupAbsent, gapNone},
		{"incomplete error with no seasons", 0, provider.ErrIncompleteEpisodeList, lookupFailed, gapNone},
		{"transport error beside seasons", 2, errBoom, lookupFailed, gapNone},
		{"oversized list", 5000, nil, lookupListed, gapNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifySeasonLookup(seasonsOf(make([]int, c.seasons)...), c.err)
			if got.kind != c.kind || got.gap != c.gap {
				t.Fatalf("got kind=%v gap=%v, want kind=%v gap=%v", got.kind, got.gap, c.kind, c.gap)
			}
			if got.err != c.err || len(got.seasons) != c.seasons {
				t.Fatalf("got err=%v and %d seasons, want the lookup's own %v and %d", got.err, len(got.seasons), c.err, c.seasons)
			}
		})
	}
}

func TestCombineSeasonsTruthTable(t *testing.T) {
	prim := &stubProvider{}
	other := &stubProvider{}
	list := func(gap listGap, nums ...int) seasonLookup {
		return seasonLookup{provider: prim, id: "p", kind: lookupListed, gap: gap, seasons: seasonsOf(nums...)}
	}
	hit := func(gap listGap, nums ...int) *seasonHit {
		return &seasonHit{seasonLookup: seasonLookup{provider: other, id: "h", kind: lookupListed, gap: gap, seasons: seasonsOf(nums...)}}
	}
	catalogue := func(gap listGap, nums ...int) seasonLookup {
		l := list(gap, nums...)
		l.provider = catalogueStub{prim}
		return l
	}
	absent := seasonLookup{provider: prim, id: "p", kind: lookupAbsent}
	failed := seasonLookup{provider: prim, id: "p", kind: lookupFailed, err: errBoom}

	cases := []struct {
		name       string
		primary    seasonLookup
		hits       []*seasonHit
		scanFailed bool
		want       seasonVerdict
		gapSource  provider.Provider
		fromHit    bool
		wantGap    listGap
		primLacks  bool
	}{
		{"complete primary has the season", list(gapNone, 1, 2), nil, false, seasonFound, nil, false, gapNone, false},
		{"short primary has the season and keeps its gap", list(gapShort, 1, 2), nil, false, seasonFound, nil, false, gapShort, false},
		{"primary lists the season twice", list(gapNone, 2, 2), nil, false, seasonFound, nil, false, gapNone, false},
		{"complete primary lacks it", list(gapNone, 1, 3), nil, false, seasonAbsent, nil, false, 0, false},
		{"complete primary lacks it, fallback lookup failed: the primary stands", list(gapNone, 1, 3), nil, true, seasonAbsent, nil, false, 0, false},
		{"complete primary lacks it, a fallback list is partial", list(gapNone, 1, 3), []*seasonHit{hit(gapShort, 1)}, false, seasonUndetermined, nil, false, 0, false},
		{"gapped primary lacks it, chain empty", list(gapCatalogue, 1, 3), nil, false, seasonAbsent, prim, false, 0, false},
		{"gapped primary lacks it, fallback lists complete without it: no source named", list(gapCatalogue, 1, 3), []*seasonHit{hit(gapNone, 1, 3)}, false, seasonAbsent, nil, false, 0, false},
		{"gapped primary lacks it, fallback gapped too: the first is named", list(gapCatalogue, 1, 3), []*seasonHit{hit(gapCatalogue, 1, 3)}, false, seasonAbsent, prim, false, 0, false},
		{"complete primary lacks it, fallback has it", list(gapNone, 1, 3), []*seasonHit{hit(gapNone, 2)}, false, seasonFound, nil, true, gapNone, true},
		{"complete primary lacks it, fallback gapped without it: no source named", list(gapNone, 1, 3), []*seasonHit{hit(gapCatalogue, 1, 3)}, false, seasonAbsent, nil, false, 0, false},
		{"absent primary, fallback complete without it", absent, []*seasonHit{hit(gapNone, 1, 3)}, false, seasonAbsent, nil, false, 0, false},
		{"absent primary, fallback partial without it", absent, []*seasonHit{hit(gapShort, 1, 3)}, false, seasonUndetermined, nil, false, 0, false},
		{"failed primary, fallback partial without it", failed, []*seasonHit{hit(gapShort, 1, 3)}, false, seasonUndetermined, nil, false, 0, false},
		{"catalogue primary complete lacks it, fallback lookup failed", catalogue(gapNone, 1, 3), nil, true, seasonUndetermined, nil, false, 0, false},
		{"catalogue primary complete lacks it, nothing failed", catalogue(gapNone, 1, 3), nil, false, seasonAbsent, nil, false, 0, false},
		{"catalogue primary complete lacks it, fallback has it", catalogue(gapNone, 1, 3), []*seasonHit{hit(gapNone, 2)}, true, seasonFound, nil, true, gapNone, true},
		{"gapped primary lacks it, fallback lookup failed", list(gapCatalogue, 1, 3), nil, true, seasonUndetermined, nil, false, 0, false},
		{"gapped primary lacks it, a fallback list is partial: partial wins over the gap", list(gapCatalogue, 1, 3), []*seasonHit{hit(gapShort, 1, 3)}, false, seasonUndetermined, nil, false, 0, false},
		{"short primary lacks it", list(gapShort, 1, 3), nil, false, seasonUndetermined, nil, false, 0, false},
		{"short primary lacks it, fallback complete without it", list(gapShort, 1, 3), []*seasonHit{hit(gapNone, 1, 3)}, false, seasonUndetermined, nil, false, 0, false},
		{"primary lists nothing, chain empty", absent, nil, false, seasonNoList, nil, false, 0, false},
		{"primary lists nothing, fallback lookup failed", absent, nil, true, seasonUndetermined, nil, false, 0, false},
		{"primary failed, chain empty", failed, nil, false, seasonLookupFailed, nil, false, 0, false},
		{"primary failed, fallback lookup failed", failed, nil, true, seasonUndetermined, nil, false, 0, false},
		{"primary failed, fallback complete without it", failed, []*seasonHit{hit(gapNone, 1, 3)}, false, seasonAbsent, nil, false, 0, false},
		{"primary failed, fallback gapped without it names the fallback", failed, []*seasonHit{hit(gapCatalogue, 1, 3)}, false, seasonAbsent, other, false, 0, false},
		{"primary failed, fallback complete without it, another lookup failed", failed, []*seasonHit{hit(gapNone, 1, 3)}, true, seasonUndetermined, nil, false, 0, false},
		{"primary failed, fallback has it", failed, []*seasonHit{hit(gapNone, 1, 2)}, true, seasonFound, nil, true, gapNone, false},
		{"primary absent, gapped fallback has it keeps its source and gap", absent, []*seasonHit{hit(gapCatalogue, 2)}, false, seasonFound, nil, true, gapCatalogue, true},
		{"gapped primary lacks it, fallback has it", list(gapCatalogue, 1, 3), []*seasonHit{hit(gapNone, 2)}, false, seasonFound, nil, true, gapNone, true},
		{"short primary lacks it, fallback has it", list(gapShort, 1, 3), []*seasonHit{hit(gapNone, 2)}, false, seasonFound, nil, true, gapNone, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := combineSeasons("Show", c.primary, c.hits, c.scanFailed, 2)
			if got.verdict != c.want {
				t.Fatalf("verdict = %v, want %v", got.verdict, c.want)
			}
			if got.gapSource != c.gapSource {
				t.Errorf("gapSource = %v, want %v", got.gapSource, c.gapSource)
			}
			if c.want != seasonFound {
				return
			}
			if (got.look.provider == other) != c.fromHit || got.fromPrimary == c.fromHit {
				t.Errorf("list provider/fromPrimary wrong: fromHit want %v", c.fromHit)
			}
			if got.look.gap != c.wantGap {
				t.Errorf("list gap = %v, want %v", got.look.gap, c.wantGap)
			}
			if got.primaryLacks != c.primLacks {
				t.Errorf("primaryLacks = %v, want %v", got.primaryLacks, c.primLacks)
			}
			if got.season.Number != 2 {
				t.Errorf("season = %d, want 2", got.season.Number)
			}
		})
	}
}

func TestCombineSeasonsKeepsTheOtherHitsAsAlternatives(t *testing.T) {
	mk := func(nums ...int) *seasonHit {
		return &seasonHit{seasonLookup: seasonLookup{provider: &stubProvider{}, kind: lookupListed, seasons: seasonsOf(nums...)}}
	}
	first, second, third := mk(1), mk(1, 2), mk(2)
	got := combineSeasons("Show", seasonLookup{kind: lookupAbsent}, []*seasonHit{first, second, third}, false, 2)
	if got.verdict != seasonFound || got.look.provider != second.provider {
		t.Fatalf("verdict = %v, provider is the second hit: %v; want the first hit that has season 2", got.verdict, got.look.provider == second.provider)
	}
	if len(got.alts) != 2 || got.alts[0] != first || got.alts[1] != third {
		t.Fatalf("alts = %v, want every hit but the one used, in chain order", got.alts)
	}
}

func TestCombineSeasonsKeepsThePrimaryHitsAsAlternatives(t *testing.T) {
	h := &seasonHit{seasonLookup: seasonLookup{provider: &stubProvider{}, kind: lookupListed, seasons: seasonsOf(2)}}
	got := combineSeasons("Show", seasonLookup{kind: lookupListed, seasons: seasonsOf(2)}, []*seasonHit{h}, false, 2)
	if got.verdict != seasonFound || !got.fromPrimary || len(got.alts) != 1 || got.alts[0] != h {
		t.Fatalf("verdict = %v, fromPrimary = %v, alts = %v; want the primary's list with the hit kept", got.verdict, got.fromPrimary, got.alts)
	}
}

func TestCombineSeasonsPrefersAHitUnderItsOwnNumberOverASequelEntry(t *testing.T) {
	const title = "Show Season 2"
	sequel := &seasonHit{seasonLookup: seasonLookup{provider: &stubProvider{}, id: "nyaa/Show?s=2", kind: lookupListed, seasons: seasonsOf(2)}, requestTitle: title}
	own := &seasonHit{seasonLookup: seasonLookup{provider: &stubProvider{}, id: "tv/9", kind: lookupListed, seasons: seasonsOf(1)}, requestTitle: title}

	got := combineSeasons(title, seasonLookup{kind: lookupAbsent}, []*seasonHit{sequel, own}, false, 1)
	if got.verdict != seasonFound || got.look.provider != own.provider || got.season.Number != 1 {
		t.Fatalf("verdict = %v, season = %d, own hit used = %v; want season 1 from the hit that lists it as 1", got.verdict, got.season.Number, got.look.provider == own.provider)
	}

	got = combineSeasons(title, seasonLookup{kind: lookupAbsent}, []*seasonHit{sequel}, false, 1)
	if got.verdict != seasonFound || got.look.provider != sequel.provider || got.season.Number != 2 {
		t.Fatalf("verdict = %v, season = %d; want the sequel entry's season 2 when no hit lists season 1", got.verdict, got.season.Number)
	}
}

func TestCombineSeasonsMapsTheRequestTitleOntoThePrimarysSequelEntry(t *testing.T) {
	const title = "Show Season 2"
	primary := seasonLookup{provider: &stubProvider{}, id: "nyaa/Show?s=2", kind: lookupListed, seasons: seasonsOf(2)}
	got := combineSeasons(title, primary, nil, false, 1)
	if got.verdict != seasonFound || !got.fromPrimary || got.season.Number != 2 {
		t.Fatalf("verdict = %v, fromPrimary = %v, season = %d; want the primary's season 2", got.verdict, got.fromPrimary, got.season.Number)
	}
}

func TestCombineSeasonsWithNoSeasonRequestedUsesTheFirstListedSeason(t *testing.T) {
	cases := []struct {
		name    string
		primary seasonLookup
		hits    []*seasonHit
		want    int
	}{
		{"primary lists", seasonLookup{kind: lookupListed, seasons: seasonsOf(3, 4)}, nil, 3},
		{"fallback lists", seasonLookup{kind: lookupFailed}, []*seasonHit{{seasonLookup: seasonLookup{kind: lookupListed, seasons: seasonsOf(5, 6)}}}, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := combineSeasons("Show", c.primary, c.hits, false, seasonUnspecified)
			if got.verdict != seasonFound || got.season.Number != c.want {
				t.Fatalf("verdict = %v, season = %d; want found, season %d", got.verdict, got.season.Number, c.want)
			}
		})
	}
	if got := combineSeasons("Show", seasonLookup{kind: lookupAbsent}, nil, false, seasonUnspecified); got.verdict != seasonNoList {
		t.Fatalf("nothing listed: verdict = %v, want no list", got.verdict)
	}
}

func TestCombineSeasonsNeverPicksASeasonForAnUnlistableNumber(t *testing.T) {
	primary := seasonLookup{provider: &stubProvider{}, kind: lookupListed, seasons: seasonsOf(0, 1, 2)}
	for _, want := range []int{-2, 1 << 30} {
		if got := combineSeasons("Show", primary, nil, false, want); got.verdict != seasonAbsent {
			t.Errorf("want %d: verdict = %v, season = %d; want absent", want, got.verdict, got.season.Number)
		}
	}
	if got := combineSeasons("Show", primary, nil, false, 0); got.verdict != seasonFound || got.season.Number != 0 {
		t.Errorf("season 0: verdict = %v, season = %d; want season 0 itself", got.verdict, got.season.Number)
	}
}

func TestCombineSeasonsReportsWhetherAnySourceListed(t *testing.T) {
	listed := seasonLookup{kind: lookupListed, seasons: seasonsOf(1)}
	hit := &seasonHit{seasonLookup: listed}
	cases := []struct {
		name    string
		primary seasonLookup
		hits    []*seasonHit
		want    bool
	}{
		{"primary listed", listed, nil, true},
		{"a hit listed", seasonLookup{kind: lookupFailed}, []*seasonHit{hit}, true},
		{"nothing listed", seasonLookup{kind: lookupAbsent}, nil, false},
		{"primary failed, no hits", seasonLookup{kind: lookupFailed}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := combineSeasons("Show", c.primary, c.hits, false, 7); got.anyListed != c.want {
				t.Fatalf("anyListed = %v, want %v", got.anyListed, c.want)
			}
		})
	}
}

func TestProbeSeasonsRecordsTheListGap(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}
	cases := []struct {
		name string
		err  error
		gap  listGap
	}{
		{"complete list", nil, gapNone},
		{"short list", fmt.Errorf("x: %w", provider.ErrIncompleteEpisodeList), gapShort},
		{"catalogue gap", errCatalogueGap, gapCatalogue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &stubProvider{results: []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}}, seasons: seasonsOf(1, 2), seasonsErr: c.err}
			h, _ := probeSeasons(context.Background(), p, req)
			if h == nil {
				t.Fatal("no hit; want the listed candidate")
			}
			if h.kind != lookupListed || h.gap != c.gap || h.err != c.err || h.provider != p || h.id != "tv/1" {
				t.Fatalf("hit kind=%v gap=%v err=%v id=%q, want listed, gap %v, err %v, id tv/1", h.kind, h.gap, h.err, h.id, c.gap, c.err)
			}
			if h.partial != (c.gap != gapNone) {
				t.Fatalf("partial = %v, want %v", h.partial, c.gap != gapNone)
			}
		})
	}
}

func TestProbeSeasonsIsNoHitForACandidateThatListsNothing(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}
	for _, err := range []error{nil, provider.ErrNoResults, provider.ErrNotCarried, errBoom} {
		p := &stubProvider{results: []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}}, seasonsErr: err}
		if h, _ := probeSeasons(context.Background(), p, req); h != nil {
			t.Errorf("err %v: hit with %d seasons; want no hit", err, len(h.seasons))
		}
	}
}
