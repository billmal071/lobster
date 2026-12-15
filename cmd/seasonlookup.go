package cmd

import (
	"errors"

	"lobster/internal/media"
	"lobster/internal/provider"
)

type lookupKind int

const (
	lookupAbsent lookupKind = iota
	lookupFailed
	lookupListed
)

type listGap int

const (
	gapNone listGap = iota
	gapShort
	gapCatalogue
)

// seasonLookup is one source's answer to "which seasons of this work do you
// have". Absent (ErrNoResults, ErrNotCarried, ErrNoEpisodeIndex, an empty list)
// is an answer; failed is not. gapShort: the list may be missing seasons it
// could not measure. gapCatalogue: the list is every season the source carries,
// and it carries only some.
type seasonLookup struct {
	provider provider.Provider
	id       string
	kind     lookupKind
	gap      listGap
	seasons  []media.Season
	err      error
}

func classifyList(n int, err error) (lookupKind, listGap) {
	switch {
	case err == nil && n > 0:
		return lookupListed, gapNone
	case err == nil, errors.Is(err, provider.ErrNoResults), n == 0 && (errors.Is(err, provider.ErrNotCarried) || errors.Is(err, provider.ErrNoEpisodeIndex)):
		return lookupAbsent, gapNone
	case provider.ListedWithCatalogueGap(n, err):
		return lookupListed, gapCatalogue
	case n > 0 && errors.Is(err, provider.ErrIncompleteEpisodeList):
		return lookupListed, gapShort
	}
	return lookupFailed, gapNone
}

func classifySeasonLookup(seasons []media.Season, err error) seasonLookup {
	kind, gap := classifyList(len(seasons), err)
	return seasonLookup{kind: kind, gap: gap, seasons: seasons, err: err}
}

type seasonVerdict int

const (
	seasonUndetermined seasonVerdict = iota
	seasonFound
	seasonAbsent
	seasonLookupFailed
	seasonNoList
)

// seasonResolution.gapSource names the provider whose catalogue gap explains an absence.
type seasonResolution struct {
	verdict      seasonVerdict
	season       media.Season
	look         seasonLookup
	fromPrimary  bool
	alts         []*seasonHit
	primaryLacks bool
	gapSource    provider.Provider
	anyListed    bool
}

// combineSeasons decides whether want exists across the primary's list and the
// chain's. A short list anywhere leaves it undetermined. A complete list from a
// non-catalogue primary settles absence on its own; any other absence needs some
// list and no failed fallback lookup.
func combineSeasons(requestTitle string, primary seasonLookup, hits []*seasonHit, scanFailed bool, want int) seasonResolution {
	res := combineLists(requestTitle, primary, hits, scanFailed, want)
	res.anyListed = primary.kind == lookupListed || len(hits) > 0
	return res
}

func combineLists(requestTitle string, primary seasonLookup, hits []*seasonHit, scanFailed bool, want int) seasonResolution {
	if primary.kind == lookupListed {
		if sel, ok := pickSeasonOf(requestTitle, primary.id, primary.seasons, want); ok {
			return seasonResolution{verdict: seasonFound, season: sel, look: primary, fromPrimary: true, alts: hits}
		}
	}
	lacks := primary.kind == lookupAbsent || (primary.kind == lookupListed && primary.gap != gapShort)
	for _, ownNumber := range []bool{true, false} {
		for i, h := range hits {
			sel, ok := h.pick(want)
			if !ok || (sel.Number == want) != ownNumber {
				continue
			}
			return seasonResolution{verdict: seasonFound, season: sel, look: h.seasonLookup, alts: withoutHit(hits, i), primaryLacks: lacks}
		}
	}

	lists := make([]seasonLookup, 0, len(hits)+1)
	if primary.kind == lookupListed {
		lists = append(lists, primary)
	}
	for _, h := range hits {
		lists = append(lists, h.seasonLookup)
	}
	for _, l := range lists {
		if l.gap == gapShort {
			return seasonResolution{verdict: seasonUndetermined}
		}
	}
	if primary.kind == lookupListed && primary.gap == gapNone && !provider.IsCatalogueSource(primary.provider) {
		return seasonResolution{verdict: seasonAbsent}
	}
	if scanFailed {
		return seasonResolution{verdict: seasonUndetermined}
	}
	if len(lists) == 0 {
		if primary.kind == lookupFailed {
			return seasonResolution{verdict: seasonLookupFailed}
		}
		return seasonResolution{verdict: seasonNoList}
	}
	for _, l := range lists {
		if l.gap != gapCatalogue {
			return seasonResolution{verdict: seasonAbsent}
		}
	}
	return seasonResolution{verdict: seasonAbsent, gapSource: lists[0].provider}
}
