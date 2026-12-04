package cmd

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/resolver"
)

func hitIDs(hits []*seasonHit) []string {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.id)
	}
	return ids
}

func TestProbeSeasonsKeepsEachCandidateThatAddsAWantedSeason(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}
	only := func(nums ...int) seasonOutcome { return seasonOutcome{seasons: seasonsOf(nums...)} }
	cut := seasonOutcome{seasons: seasonsOf(2), err: fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)}
	cases := []struct {
		name       string
		p          *scriptedLookup
		wants      []int
		wantIDs    []string
		wantFailed bool
	}{
		{"two candidates each list one wanted season", scripted(showResults("a", "b"), only(1), only(2)), []int{1, 2}, []string{"a", "b"}, false},
		{"a later candidate that adds no wanted season is dropped", scripted(showResults("a", "b"), only(1), only(1)), []int{1, 2}, []string{"a"}, false},
		{"a later candidate listing only unwanted seasons is dropped", scripted(showResults("a", "b"), only(1), only(7)), []int{1, 2}, []string{"a"}, false},
		{"a season already covered is not kept twice", scripted(showResults("a", "b", "c"), only(1), only(2), only(2)), []int{1, 2}, []string{"a", "b"}, false},
		{"the first listed stays first when it lists no wanted season", scripted(showResults("a", "b"), only(7), only(2)), []int{1, 2}, []string{"a", "b"}, false},
		{"three candidates cover three seasons in provider order", scripted(showResults("a", "b", "c"), only(3), only(1), only(2)), []int{1, 2, 3}, []string{"a", "b", "c"}, false},
		{"a failed lookup between two kept candidates is reported", scripted(showResults("a", "b", "c"), only(1), seasonOutcome{err: errBoom}, only(2)), []int{1, 2}, []string{"a", "c"}, true},
		{"a later list cut short is kept for its season and leaves the scan unsure", scripted(showResults("a", "b"), only(1), cut), []int{1, 2}, []string{"a", "b"}, true},
		{"a first list cut short that lacks a wanted season leaves the scan unsure", scripted(showResults("a"), cut), []int{1, 2}, []string{"a"}, true},
		{"a first list cut short that has every wanted season is an answer", scripted(showResults("a"), cut), []int{2}, []string{"a"}, false},
		{"a later list cut short that adds no wanted season is still kept", scripted(showResults("a", "b"), only(1), cutAt(1)), []int{1, 2}, []string{"a", "b"}, true},
		{"a candidate listing every wanted season goes first, ahead of those kept before it", scripted(showResults("a", "b", "c"), only(1), only(1, 2, 3), only(2)), []int{1, 2, 3}, []string{"b", "a"}, false},
		{"one wanted season keeps a single candidate", scripted(showResults("a", "b"), only(1, 2), only(1, 2, 3)), []int{4}, []string{"a"}, false},
		{"a duplicated wanted season", scripted(showResults("a", "b"), only(1), only(2)), []int{2, 1, 2}, []string{"a", "b"}, false},
		{"no wanted season keeps the first listed", scripted(showResults("a", "b"), only(1), only(2)), nil, []string{"a"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hits, failed := probeSeasons(context.Background(), c.p, req, c.wants)
			if got := hitIDs(hits); !reflect.DeepEqual(got, c.wantIDs) {
				t.Fatalf("candidates kept = %v, want %v", got, c.wantIDs)
			}
			if failed != c.wantFailed {
				t.Errorf("failed = %v, want %v", failed, c.wantFailed)
			}
		})
	}
}

func cutAt(nums ...int) seasonOutcome {
	return seasonOutcome{seasons: seasonsOf(nums...), err: fmt.Errorf("%w: page 2 failed", provider.ErrIncompleteEpisodeList)}
}

func TestTruncatedFallbackListGivesOneSeasonVerdictWhateverTheCandidateOrder(t *testing.T) {
	req := resolver.Request{ID: "x/1", Title: "Show", MediaType: media.TV}
	primary := seasonLookup{provider: &stubProvider{}, id: "p", kind: lookupListed, seasons: seasonsOf(1, 3)}
	orders := map[string][]seasonOutcome{
		"cut-short list first": {cutAt(1), {seasons: seasonsOf(1)}},
		"cut-short list last":  {{seasons: seasonsOf(1)}, cutAt(1)},
	}
	for name, outcomes := range orders {
		t.Run(name, func(t *testing.T) {
			hits, failed := probeSeasons(context.Background(), scripted(showResults("a", "b"), outcomes...), req, []int{2})
			if got := combineSeasons(primary, hits, failed, 2).verdict; got != seasonUndetermined {
				t.Fatalf("verdict = %v, want seasonUndetermined: a list cut short anywhere leaves the season unconfirmed", got)
			}
		})
	}
}

type episodesByID struct {
	*scriptedLookup
	lists map[string][]media.Episode
}

func (p *episodesByID) GetEpisodes(id, _ string) ([]media.Episode, error) {
	if eps, ok := p.lists[id]; ok {
		return eps, nil
	}
	return nil, noEpisodeIndex()
}

func TestBatchListerFallsBackToAnEarlierCandidateWhenTheCompleteOneCannotListEpisodes(t *testing.T) {
	hostileEnv(t)
	fb := &episodesByID{
		scriptedLookup: scripted(showResults("a", "b"), seasonOutcome{seasons: seasonsOf(1)}, seasonOutcome{seasons: seasonsOf(1, 2)}),
		lists:          map[string][]media.Episode{"a": {{ID: "e1", Number: 1}}},
	}
	chainOf(t, fb)
	l := newSeasonLister(&stubProvider{episodesErr: errBoom}, media.SearchResult{ID: "x/1", Title: "Show", Type: media.TV}, seasonsOf(1, 2)...)
	if eps, err := l.episodes(media.Season{ID: "1", Number: 1}); err != nil || len(eps) != 1 {
		t.Fatalf("season 1: episodes = %d, err = %v; want the earlier candidate's list when the one listing every season has no episode index", len(eps), err)
	}
}

func splitShowBatch(t *testing.T) (*episodesByID, *seasonLister) {
	t.Helper()
	hostileEnv(t)
	fb := &episodesByID{
		scriptedLookup: scripted(showResults("a", "b"), seasonOutcome{seasons: seasonsOf(1)}, seasonOutcome{seasons: seasonsOf(2)}),
		lists:          map[string][]media.Episode{"a": oneEpisode("a-e1"), "b": oneEpisode("b-e1")},
	}
	chainOf(t, fb)
	return fb, newSeasonLister(&stubProvider{episodesErr: errBoom}, media.SearchResult{ID: "x/1", Title: "Show", Type: media.TV}, seasonsOf(1, 2)...)
}

func TestBatchListerReachesASeasonOnlyALaterCandidateLists(t *testing.T) {
	fb, l := splitShowBatch(t)
	for _, s := range seasonsOf(1, 2) {
		want := map[int]string{1: "a-e1", 2: "b-e1"}[s.Number]
		if eps, err := l.episodes(s); err != nil || len(eps) != 1 || eps[0].ID != want {
			t.Fatalf("season %d: episodes = %v, err = %v; want %s from the candidate that has this season", s.Number, eps, err, want)
		}
	}
	if fb.calls != 2 {
		t.Fatalf("GetSeasons calls = %d, want 2: one scan for the whole batch", fb.calls)
	}
}

func TestBatchListerRescansASplitShowAfterARetryForgetsTheScan(t *testing.T) {
	fb, l := splitShowBatch(t)
	if _, err := l.episodes(media.Season{ID: "2", Number: 2}); err != nil {
		t.Fatalf("first listing: %v", err)
	}
	l.forgetScan(seasonsOf(2))
	fb.calls = 0
	if eps, err := l.episodes(media.Season{ID: "2", Number: 2}); err != nil || len(eps) != 1 || eps[0].ID != "b-e1" {
		t.Fatalf("after a retry: episodes = %v, err = %v; want season 2 from the later candidate again", eps, err)
	}
	if fb.calls != 2 {
		t.Fatalf("GetSeasons calls after a retry = %d, want 2: one rescan of both candidates", fb.calls)
	}
}

func TestProbeSeasonsKeepsCoverageToTheWorkItFirstKept(t *testing.T) {
	work := func(id, year string) media.SearchResult {
		return media.SearchResult{ID: id, Title: "Show", Year: year, Type: media.TV}
	}
	only := func(nums ...int) seasonOutcome { return seasonOutcome{seasons: seasonsOf(nums...)} }
	cases := []struct {
		name    string
		reqYear string
		results []media.SearchResult
		wants   []int
		wantIDs []string
	}{
		{"a same-title remake does not supply a season the ref's year lacks", "2015", []media.SearchResult{work("orig", "2015"), work("remake", "2024")}, []int{2}, []string{"orig"}},
		{"a same-title remake listing every wanted season is not promoted", "2015", []media.SearchResult{work("orig", "2015"), work("remake", "2024")}, []int{1, 2}, []string{"orig"}},
		{"without a ref year the first kept candidate's year decides", "", []media.SearchResult{work("orig", "2015"), work("remake", "2024")}, []int{1, 2}, []string{"orig"}},
		{"a same-work candidate a year apart still supplies a season", "2015", []media.SearchResult{work("a", "2015"), work("b", "2016")}, []int{1, 2}, []string{"b", "a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := resolver.Request{ID: "x/1", Title: "Show", Year: c.reqYear, MediaType: media.TV}
			hits, _ := probeSeasons(context.Background(), scripted(c.results, only(1), only(1, 2)), req, c.wants)
			if got := hitIDs(hits); !reflect.DeepEqual(got, c.wantIDs) {
				t.Fatalf("candidates kept = %v, want %v", got, c.wantIDs)
			}
		})
	}
}
