package cmd

import (
	"fmt"
	"reflect"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
)

func TestMultiSeasonBatchDownloadsASeasonListedWithCatalogueGaps(t *testing.T) {
	gap := fmt.Errorf("%w: %w; episode 2 is not on EZTV", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried)
	cases := []struct {
		name     string
		listed   []media.Episode
		err      error
		want     []string
		wantWarn bool
	}{
		{"a list with catalogue gaps", []media.Episode{{ID: "e1", Number: 1}, {ID: "e3", Number: 3}}, gap, []string{"fallback-1:1:1", "fallback-1:1:3"}, true},
		{"an empty list with catalogue gaps", nil, gap, []string{}, false},
		{"a list that may be cut short", []media.Episode{{ID: "e1", Number: 1}}, fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList), []string{}, false},
		{"a plain error", []media.Episode{{ID: "e1", Number: 1}}, errProviderCannotList, []string{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			warned := captureWarnings(t)
			fb := multiSeasonBatchHarness(t)
			fb.episodesErr = errProviderCannotList

			primary := &stubProvider{
				seasons:         []media.Season{{ID: "s1", Number: 1}},
				episodesWithErr: c.listed,
				episodesErr:     c.err,
			}
			sel := media.SearchResult{ID: "tv/1403", Title: "Some Show", Year: "2013", Type: media.TV}

			_ = batchDownloadMultiSeason(primary, sel, primary.seasons)

			if got := fb.episodesAsked(); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("the chain was asked to stream %v, want %v", got, c.want)
			}
			if got := containsSubstring(*warned, "season 1"); got != c.wantWarn {
				t.Fatalf("warnings = %q, want a season 1 warning: %v", *warned, c.wantWarn)
			}
		})
	}
}

func TestMultiSeasonBatchKeepsAGapListedSeasonOverTheChainsList(t *testing.T) {
	hostileEnv(t)
	fb := multiSeasonBatchHarness(t)

	primary := &stubProvider{
		seasons:         []media.Season{{ID: "s1", Number: 1}},
		episodesWithErr: []media.Episode{{ID: "e1", Number: 1}, {ID: "e3", Number: 3}},
		episodesErr:     fmt.Errorf("%w: %w; episode 2 is not on EZTV", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried),
	}
	sel := media.SearchResult{ID: "tv/1403", Title: "Some Show", Year: "2013", Type: media.TV}

	_ = batchDownloadMultiSeason(primary, sel, primary.seasons)

	if got, want := fb.episodesAsked(), []string{"fallback-1:1:1", "fallback-1:1:3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the chain was asked to stream %v, want %v from the primary's gap-listed season", got, want)
	}
}
