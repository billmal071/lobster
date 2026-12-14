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

func TestTUIEpisodeListFallbackLooksPastAListItCannotCallWhole(t *testing.T) {
	cutShort := fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)
	unconfirmed := fmt.Errorf("%w: %w: no second look", provider.ErrIncompleteEpisodeList, provider.ErrUnconfirmedEpisodeList)
	gap := fmt.Errorf("%w: %w", provider.ErrIncompleteEpisodeList, provider.ErrNotCarried)
	prefix := []media.Episode{{ID: "p1", Number: 1}, {ID: "p2", Number: 2}}
	whole := []media.Episode{{ID: "w1", Number: 1}, {ID: "w2", Number: 2}, {ID: "w3", Number: 3}, {ID: "w4", Number: 4}}
	gapped := []media.Episode{{ID: "g1", Number: 1}, {ID: "g3", Number: 3}}
	member := func(eps []media.Episode, err error) *stubProvider {
		return &stubProvider{
			results:         []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}},
			seasons:         []media.Season{{ID: "s2", Number: 2}},
			episodes:        eps,
			episodesWithErr: eps,
			episodesErr:     err,
		}
	}
	failing := &stubProvider{results: []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}}, seasonsErr: errors.New("down")}
	cases := []struct {
		name         string
		chain        []provider.Provider
		wantIDs      []string
		wantPartial  bool
		wantCutShort bool
	}{
		{"a cut-short prefix then a complete list", []provider.Provider{member(prefix, cutShort), member(whole, nil)}, []string{"w1", "w2", "w3", "w4"}, false, false},
		{"an unconfirmed prefix then a complete list", []provider.Provider{member(prefix, unconfirmed), member(whole, nil)}, []string{"w1", "w2", "w3", "w4"}, false, false},
		{"a cut-short prefix then a list with catalogue gaps", []provider.Provider{member(prefix, cutShort), member(gapped, gap)}, []string{"g1", "g3"}, true, false},
		{"a complete list ahead of a cut-short prefix", []provider.Provider{member(whole, nil), member(prefix, cutShort)}, []string{"w1", "w2", "w3", "w4"}, false, false},
		{"only a cut-short prefix", []provider.Provider{failing, member(prefix, cutShort)}, nil, false, true},
		{"only prefixes", []provider.Provider{member(prefix, unconfirmed), member(prefix, cutShort)}, nil, false, true},
		{"every member fails", []provider.Provider{failing, member(nil, errors.New("boom"))}, nil, false, false},
		{"every member lists nothing", []provider.Provider{member(nil, nil), member(nil, nil)}, nil, false, false},
		{"an empty chain", nil, nil, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hostileEnv(t)
			withRecordingFallbackChain(t, c.chain...)
			got, partial, err := tuiEpisodeListFallback(&stubProvider{}, media.SearchResult{ID: "tv/1", Title: "Show", Type: media.TV}, 2)
			if c.wantIDs == nil {
				if err == nil || len(got) != 0 || partial {
					t.Fatalf("episodes = %d, partial = %v, err = %v; want no list and an error", len(got), partial, err)
				}
				if errors.Is(err, provider.ErrIncompleteEpisodeList) != c.wantCutShort {
					t.Fatalf("err = %v; wraps ErrIncompleteEpisodeList = %v, want %v", err, !c.wantCutShort, c.wantCutShort)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want the list a later chain member gave whole", err)
			}
			ids := make([]string, len(got))
			for i, ep := range got {
				ids[i] = ep.ID
			}
			if fmt.Sprint(ids) != fmt.Sprint(c.wantIDs) {
				t.Fatalf("episodes = %v, want %v", ids, c.wantIDs)
			}
			if partial != c.wantPartial {
				t.Fatalf("partial = %v, want %v", partial, c.wantPartial)
			}
		})
	}
}

func TestFallbackEpisodeListStillAnswersWithTheFirstPrefixInChainOrder(t *testing.T) {
	hostileEnv(t)
	cutShort := fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)
	mk := func(eps []media.Episode, err error) *stubProvider {
		return &stubProvider{
			results:         []media.SearchResult{{ID: "tv/1", Title: "Show", Type: media.TV}},
			seasons:         []media.Season{{ID: "s2", Number: 2}},
			episodes:        eps,
			episodesWithErr: eps,
			episodesErr:     err,
		}
	}
	first := mk([]media.Episode{{ID: "p1", Number: 1}}, cutShort)
	withRecordingFallbackChain(t, first, mk([]media.Episode{{ID: "w1", Number: 1}, {ID: "w2", Number: 2}}, nil))
	a := fallbackEpisodeList(&stubProvider{}, media.SearchResult{ID: "tv/1", Title: "Show", Type: media.TV}, 2)
	if a == nil || a.hit.provider != first || a.shortfall.code != "episode_list_incomplete" {
		t.Fatalf("answer = %+v, want the first member's flagged prefix: the playback and episodes paths warn about it rather than skip it", a)
	}
}
