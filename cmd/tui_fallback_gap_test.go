package cmd

import (
	"fmt"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
)

func TestTUIEpisodeListFallbackFlagsOnlyACatalogueGapAsPartial(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"a list with catalogue gaps", fmt.Errorf("%w: %w", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried), true},
		{"a list that may be cut short", fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList), false},
		{"a complete list", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			eps := []media.Episode{{ID: "a", Number: 2}, {ID: "b", Number: 5}}
			fb := &stubProvider{
				results:         []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}},
				seasons:         []media.Season{{ID: "s2", Number: 2}},
				episodes:        eps,
				episodesWithErr: eps,
				episodesErr:     c.err,
			}
			withRecordingFallbackChain(t, fb)
			got, partial, err := tuiEpisodeListFallback(&stubProvider{}, media.SearchResult{ID: "tv/1", Title: "Show", Type: media.TV}, 2)
			if err != nil || len(got) != 2 {
				t.Fatalf("episodes = %d, err = %v; want the 2 listed episodes", len(got), err)
			}
			if partial != c.want {
				t.Fatalf("partial = %v, want %v", partial, c.want)
			}
		})
	}
}
