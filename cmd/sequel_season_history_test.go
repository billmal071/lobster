package cmd

import (
	"testing"

	"lobster/internal/history"
	"lobster/internal/media"
	"lobster/internal/player"
)

func sequelEntryChain(t *testing.T) *fiveSeasonLister {
	t.Helper()
	fb := &fiveSeasonLister{url: stubStreamServer(t), stubProvider: &stubProvider{
		results:          []media.SearchResult{{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", Type: media.TV}},
		seasons:          []media.Season{{ID: "n2", Number: 2}},
		episodesBySeason: map[string][]media.Episode{"n2": {{ID: "n2e1", Number: 1, Title: "Back"}}},
	}}
	withFallbackChain(t, fb)
	return fb
}

func assertSequelWatchKeptSeasonOne(t *testing.T, pl *countingPlayer, fb *fiveSeasonLister) {
	t.Helper()
	if got := fb.mediaWatched(); len(got) == 0 || got[0] != "nyaa/Show?s=2" {
		t.Fatalf("streamed media %v, want the Nyaa sequel row", got)
	}
	if pl.lastPos != 50 {
		t.Fatalf("player started at %gs, want the 50s S1E1 checkpoint: the resume lookup did not use season 1", pl.lastPos)
	}
	entries, err := history.Load()
	if err != nil {
		t.Fatalf("history.Load: %v", err)
	}
	for _, e := range entries {
		if e.ID == "tv/42" && e.Season != 1 {
			t.Fatalf("history row S%dE%d for tv/42, want only S1E1: the requested season is 1", e.Season, e.Episode)
		}
	}
	if len(entries) != 1 || entries[0].ID != "tv/42" || entries[0].Season != 1 || entries[0].Episode != 1 || entries[0].Position != 10 {
		t.Fatalf("history = %+v, want one tv/42 S1E1 row at 10s", entries)
	}
}

func seedSequelCheckpoint(t *testing.T) {
	t.Helper()
	flagContinue = true
	if err := history.Save(media.HistoryEntry{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV, Season: 1, Episode: 1, Position: 50, Duration: 1000}); err != nil {
		t.Fatalf("seeding history: %v", err)
	}
}

func TestPlayKeepsTheRequestedSeasonWhenTheChainListsTheSequelEntryUnderItsOwnNumber(t *testing.T) {
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
	playStreamHarness(t, pl)
	recordSelections(t, 0)
	fb := sequelEntryChain(t)
	seedSequelCheckpoint(t)

	primary := &stubProvider{seasons: []media.Season{{ID: "p1", Number: 1}}, episodesErr: errProviderCannotList}
	sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}

	if err := resolveAndPlay(primary, sel, 1, 1); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	assertSequelWatchKeptSeasonOne(t, pl, fb)
}

func TestPlayKeepsTheRequestedSeasonWhenOnlyTheSequelEntryHasIt(t *testing.T) {
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
	playStreamHarness(t, pl)
	recordSelections(t, 0)
	fb := sequelEntryChain(t)
	seedSequelCheckpoint(t)

	primary := &stubProvider{
		seasons:          []media.Season{{ID: "p3", Number: 3}},
		episodesBySeason: map[string][]media.Episode{"p3": {{ID: "p3e1", Number: 1}}},
	}
	sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}

	if err := resolveAndPlay(primary, sel, 1, 1); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	assertSequelWatchKeptSeasonOne(t, pl, fb)
}

func exactSeasonOneChain(t *testing.T) (nyaa, exact *fiveSeasonLister) {
	t.Helper()
	nyaa = &fiveSeasonLister{url: stubStreamServer(t), stubProvider: &stubProvider{
		results:          []media.SearchResult{{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", Type: media.TV}},
		seasons:          []media.Season{{ID: "n2", Number: 2}},
		episodesBySeason: map[string][]media.Episode{"n2": {{ID: "n2e1", Number: 1, Title: "Back"}}},
	}}
	exact = &fiveSeasonLister{url: stubStreamServer(t), stubProvider: &stubProvider{
		results:          []media.SearchResult{{ID: "x/42", Title: "Show 2nd Season", Type: media.TV}},
		seasons:          []media.Season{{ID: "x1", Number: 1}},
		episodesBySeason: map[string][]media.Episode{"x1": {{ID: "x1e1", Number: 1, Title: "Exact"}}},
	}}
	withFallbackChain(t, nyaa, exact)
	return nyaa, exact
}

func assertPlayedExactSeasonOne(t *testing.T, offered *[][]string, episode int, nyaa, exact *fiveSeasonLister) {
	t.Helper()
	if episode == 0 {
		if len(*offered) == 0 || len((*offered)[len(*offered)-1]) != 1 || (*offered)[len(*offered)-1][0] != "Episode 1: Exact" {
			t.Fatalf("episode menus offered %q, want [Episode 1: Exact] from the chain provider that lists season 1 itself", *offered)
		}
	}
	if got := nyaa.mediaWatched(); len(got) != 0 {
		t.Fatalf("Nyaa streamed %v, want nothing: a provider listing season 1 under its own number comes first", got)
	}
	if got := exact.mediaWatched(); len(got) == 0 || got[0] != "x/42" {
		t.Fatalf("exact provider streamed %v, want x/42", got)
	}
	entries, err := history.Load()
	if err != nil {
		t.Fatalf("history.Load: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != "tv/42" || entries[0].Season != 1 || entries[0].Episode != 1 {
		t.Fatalf("history = %+v, want one tv/42 S1E1 row", entries)
	}
}

func TestPlayPrefersAChainListUnderTheRequestedSeasonOverASequelEntry(t *testing.T) {
	for _, tc := range []struct {
		name            string
		season, episode int
	}{
		{"interactive season 1", 1, 0},
		{"season 1 episode 1", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostileEnv(t)
			pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
			playStreamHarness(t, pl)
			offered := recordSelections(t, 0)
			nyaa, exact := exactSeasonOneChain(t)

			primary := &stubProvider{seasons: []media.Season{{ID: "p1", Number: 1}}, episodesErr: errProviderCannotList}
			sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}

			if err := resolveAndPlay(primary, sel, tc.season, tc.episode); err != nil {
				t.Fatalf("resolveAndPlay: %v", err)
			}
			assertPlayedExactSeasonOne(t, offered, tc.episode, nyaa, exact)
		})
	}
}

func TestPlayRecoversSeasonOneFromAChainProviderListingItOverASequelEntry(t *testing.T) {
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
	playStreamHarness(t, pl)
	offered := recordSelections(t, 0)
	nyaa, exact := exactSeasonOneChain(t)

	primary := &stubProvider{
		seasons:          []media.Season{{ID: "p3", Number: 3}},
		episodesBySeason: map[string][]media.Episode{"p3": {{ID: "p3e1", Number: 1}}},
	}
	sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}

	if err := resolveAndPlay(primary, sel, 1, 1); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	assertPlayedExactSeasonOne(t, offered, 1, nyaa, exact)
}

func TestPlayOffersTheSequelEntrysListAsTheRequestedSeason(t *testing.T) {
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
	playStreamHarness(t, pl)
	offered := recordSelections(t, 0)
	fb := sequelEntryChain(t)
	seedSequelCheckpoint(t)

	primary := &stubProvider{seasons: []media.Season{{ID: "p1", Number: 1}}, episodesErr: errProviderCannotList}
	sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}

	if err := resolveAndPlay(primary, sel, 1, 0); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	if len(*offered) == 0 || len((*offered)[len(*offered)-1]) != 1 || (*offered)[len(*offered)-1][0] != "Episode 1: Back" {
		t.Fatalf("episode menus offered %q, want [Episode 1: Back] from the sequel entry", *offered)
	}
	if got := fb.episodesWatched(); len(got) == 0 || got[0] != "n2e1" {
		t.Fatalf("streamed episodes %v, want Nyaa's own n2e1", got)
	}
	assertSequelWatchKeptSeasonOne(t, pl, fb)
}

func playSequelOnlySeasonOne(t *testing.T, nyaaEpisodes []media.Episode) (*countingPlayer, *fiveSeasonLister) {
	t.Helper()
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 1000, Duration: 1000}}}
	playStreamHarness(t, pl)
	recordSelections(t, 0)
	prevAuto := flagAutoplay
	flagAutoplay = true
	t.Cleanup(func() { flagAutoplay = prevAuto })
	stub := &stubProvider{
		results: []media.SearchResult{{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", Type: media.TV}},
		seasons: []media.Season{{ID: "n2", Number: 2}},
	}
	if nyaaEpisodes != nil {
		stub.episodesBySeason = map[string][]media.Episode{"n2": nyaaEpisodes}
	} else {
		stub.episodesErr = errProviderCannotList
	}
	fb := &fiveSeasonLister{url: stubStreamServer(t), stubProvider: stub}
	withFallbackChain(t, fb)

	primary := &stubProvider{
		seasons:          []media.Season{{ID: "p3", Number: 3}},
		episodesBySeason: map[string][]media.Episode{"p3": {{ID: "p3e1", Number: 1}}},
	}
	sel := media.SearchResult{ID: "tv/42", Title: "Show 2nd Season", Type: media.TV}
	if err := resolveAndPlay(primary, sel, 1, 1); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	return pl, fb
}

func TestPlayAutoplaysThroughTheSequelEntrysListWhenOnlyItHasTheRequestedSeason(t *testing.T) {
	_, fb := playSequelOnlySeasonOne(t, []media.Episode{{ID: "n2e1", Number: 1, Title: "Back"}, {ID: "n2e2", Number: 2, Title: "Again"}})

	if got := fb.episodesWatched(); len(got) != 2 || got[0] != "n2e1" || got[1] != "n2e2" {
		t.Fatalf("streamed episodes %v, want n2e1 then n2e2: --autoplay needs the sequel entry's list", got)
	}
	entries, err := history.Load()
	if err != nil {
		t.Fatalf("history.Load: %v", err)
	}
	for _, e := range entries {
		if e.ID != "tv/42" || e.Season != 1 {
			t.Fatalf("history = %+v, want only tv/42 season 1 rows", entries)
		}
	}
}

func TestPlayStreamsOneSequelEpisodeWhenTheSequelEntryHasNoList(t *testing.T) {
	pl, fb := playSequelOnlySeasonOne(t, nil)

	if got := fb.mediaWatched(); len(got) != 1 || got[0] != "nyaa/Show?s=2" {
		t.Fatalf("streamed media %v, want one stream of the Nyaa sequel row", got)
	}
	if pl.played() != 1 {
		t.Fatalf("player ran %d times, want 1", pl.played())
	}
}

func TestPlayStreamsOneSequelEpisodeWhenTheSequelEntrysListLacksIt(t *testing.T) {
	pl, fb := playSequelOnlySeasonOne(t, []media.Episode{{ID: "n2e2", Number: 2, Title: "Again"}})

	if got := fb.mediaWatched(); len(got) != 1 || got[0] != "nyaa/Show?s=2" {
		t.Fatalf("streamed media %v, want one stream of the Nyaa sequel row", got)
	}
	if got := fb.episodesWatched(); len(got) != 1 || got[0] == "n2e2" {
		t.Fatalf("streamed episodes %v, want one resolver-built episode, not the listed episode 2", got)
	}
	if pl.played() != 1 {
		t.Fatalf("player ran %d times, want 1", pl.played())
	}
}

func TestPlayKeepsTheRequestedSeasonWhenANyaaPrimaryListsOnlyTheSequelEntrysSeason(t *testing.T) {
	hostileEnv(t)
	pl := &countingPlayer{stubPlayerImpl: stubPlayerImpl{result: player.PlayResult{Position: 10, Duration: 1000}}}
	playStreamHarness(t, pl)
	recordSelections(t, 0)
	withFallbackChain(t)
	flagContinue = true
	if err := history.Save(media.HistoryEntry{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", Type: media.TV, Season: 1, Episode: 1, Position: 50, Duration: 1000}); err != nil {
		t.Fatalf("seeding history: %v", err)
	}

	primary := &fiveSeasonLister{url: stubStreamServer(t), stubProvider: &stubProvider{
		seasons:          []media.Season{{ID: "n2", Number: 2}},
		episodesBySeason: map[string][]media.Episode{"n2": {{ID: "n2e1", Number: 1, Title: "Back"}}},
	}}
	sel := media.SearchResult{ID: "nyaa/Show?s=2", Title: "Show 2nd Season", Type: media.TV}

	if err := resolveAndPlay(primary, sel, 1, 1); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	if got := primary.episodesWatched(); len(got) == 0 || got[0] != "n2e1" {
		t.Fatalf("streamed episodes %v, want the primary's own n2e1", got)
	}
	if pl.lastPos != 50 {
		t.Fatalf("player started at %gs, want the 50s S1E1 checkpoint: the resume lookup did not use season 1", pl.lastPos)
	}
	entries, err := history.Load()
	if err != nil {
		t.Fatalf("history.Load: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != "nyaa/Show?s=2" || entries[0].Season != 1 || entries[0].Episode != 1 || entries[0].Position != 10 {
		t.Fatalf("history = %+v, want one nyaa/Show?s=2 S1E1 row at 10s", entries)
	}
}
