package cmd

import (
	"errors"
	"fmt"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
)

func TestTUIEpisodeListFallbackPassesOnlyListsItCanCallWhole(t *testing.T) {
	twoEps := []media.Episode{{ID: "a", Number: 2}, {ID: "b", Number: 5}}
	cases := []struct {
		name        string
		episodes    []media.Episode
		err         error
		wantRefused bool
		wantPartial bool
	}{
		{"a list with catalogue gaps", twoEps, fmt.Errorf("%w: %w", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried), false, true},
		{"a list that may be cut short", twoEps, fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList), true, false},
		{"a list whose end was never confirmed", twoEps, fmt.Errorf("%w: %w: no second look", provider.ErrIncompleteEpisodeList, provider.ErrUnconfirmedEpisodeList), true, false},
		{"a complete list", twoEps, nil, false, false},
		{"an empty list", nil, nil, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			fb := &stubProvider{
				results:         []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}},
				seasons:         []media.Season{{ID: "s2", Number: 2}},
				episodes:        c.episodes,
				episodesWithErr: c.episodes,
				episodesErr:     c.err,
			}
			withRecordingFallbackChain(t, fb)
			got, partial, err := tuiEpisodeListFallback(&stubProvider{}, media.SearchResult{ID: "tv/1", Title: "Show", Type: media.TV}, 2)
			if c.wantRefused {
				if err == nil || len(got) != 0 || partial {
					t.Fatalf("episodes = %d, partial = %v, err = %v; want no list and an error, so the dialog cannot offer it as the whole season", len(got), partial, err)
				}
				if c.err != nil && !errors.Is(err, provider.ErrIncompleteEpisodeList) {
					t.Errorf("err = %v, want it to wrap ErrIncompleteEpisodeList", err)
				}
				return
			}
			if err != nil || len(got) != 2 {
				t.Fatalf("episodes = %d, err = %v; want the 2 listed episodes", len(got), err)
			}
			if partial != c.wantPartial {
				t.Fatalf("partial = %v, want %v", partial, c.wantPartial)
			}
		})
	}
}
