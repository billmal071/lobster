package cmd

import (
	"strings"
	"testing"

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
	hits, _ := probeSeasons(t.Context(), p, req, []int{1, 2})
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
