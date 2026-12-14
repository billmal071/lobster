package cmd

import (
	"fmt"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
)

type perSeasonErrStub struct {
	*stubProvider
	errBySeason map[string]error
}

func (s *perSeasonErrStub) GetEpisodes(_, seasonID string) ([]media.Episode, error) {
	return s.episodesBySeason[seasonID], s.errBySeason[seasonID]
}

func seasonOneListedWith(err error) *perSeasonErrStub {
	stub := gappedSeasonsStub(false, 1, 2)
	stub.episodesBySeason["s1"] = []media.Episode{{ID: "s1e1", Number: 1}, {ID: "s1e3", Number: 3}}
	return &perSeasonErrStub{stubProvider: stub, errBySeason: map[string]error{"s1": err}}
}

var (
	errCatalogueGap = fmt.Errorf("%w: %w; episode 2 is not on EZTV", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried)
	errCutShort     = fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)
)

func TestAutoplayContinuesThroughAPrimarySeasonListedWithCatalogueGaps(t *testing.T) {
	played, warned := autoplayFrom(t, seasonOneListedWith(errCatalogueGap), 1)
	wantPlayed(t, played, []playedEp{{1, 1}, {1, 3}, {2, 1}})
	if !containsSubstring(*warned, "episode 2 is not on EZTV") {
		t.Fatalf("warnings = %q, want the gap disclosed", *warned)
	}
}

func TestAutoplayStopsInAPrimarySeasonListThatMayBeCutShort(t *testing.T) {
	played, _ := autoplayFrom(t, seasonOneListedWith(errCutShort), 1)
	wantPlayed(t, played, []playedEp{{1, 1}})
}

func TestAutoplayContinuesThroughAChainSeasonListedWithCatalogueGaps(t *testing.T) {
	primary := gappedSeasonsStub(false, 1, 2)
	primary.episodesErr = errProviderCannotList
	played, warned := autoplayFrom(t, primary, 1, seasonOneListedWith(errCatalogueGap))
	wantPlayed(t, played, []playedEp{{1, 1}, {1, 3}, {2, 1}})
	if !containsSubstring(*warned, "episode 2 is not on EZTV") {
		t.Fatalf("warnings = %q, want the gap disclosed", *warned)
	}
}

func TestAutoplayStopsInAChainSeasonListThatMayBeCutShort(t *testing.T) {
	primary := gappedSeasonsStub(false, 1, 2)
	primary.episodesErr = errProviderCannotList
	played, _ := autoplayFrom(t, primary, 1, seasonOneListedWith(errCutShort))
	wantPlayed(t, played, []playedEp{{1, 1}})
}
