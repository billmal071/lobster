package tui

import (
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/media"
	"lobster/internal/provider"
)

type gatedTrending struct {
	provider.Provider
	gate <-chan struct{}
	rows []media.SearchResult
}

func (g gatedTrending) Trending(media.MediaType) ([]media.SearchResult, error) {
	if g.gate != nil {
		<-g.gate
	}
	return g.rows, nil
}

type gatedDetail struct {
	gatedTrending
	calls  *atomic.Int32
	gate   <-chan struct{}
	asked  chan<- struct{}
	latest *media.ContentDetail
}

func (g gatedDetail) GetDetails(string) (*media.ContentDetail, error) {
	if g.calls.Add(1) == 1 {
		g.asked <- struct{}{}
		<-g.gate
		return nil, assertErr("the first detail request failed late")
	}
	return g.latest, nil
}

func raceModel(active tab, general, anime provider.Provider) AppModel {
	m := browseModel(active, general)
	m.animeProvider = anime
	return m
}

func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	return flatten(cmd())
}

func applyAll(m AppModel, msgs []tea.Msg, keep func(tea.Msg) bool) (AppModel, []tea.Cmd) {
	var cmds []tea.Cmd
	for _, msg := range msgs {
		if !keep(msg) {
			continue
		}
		updated, cmd := m.Update(msg)
		m = updated.(AppModel)
		cmds = append(cmds, cmd)
	}
	return m, cmds
}

func isListing(msg tea.Msg) bool {
	_, ok := msg.(resultsFetchedMsg)
	return ok
}

func isDetailReply(msg tea.Msg) bool {
	switch msg.(type) {
	case detailFetchedMsg, detailErrMsg:
		return true
	}
	return false
}

func TestSeriesListingThatFinishesAfterTheSwitchToAnimeIsDropped(t *testing.T) {
	gate := make(chan struct{})
	series := gatedTrending{gate: gate, rows: []media.SearchResult{{ID: "tv/1", Title: "Series row", Type: media.TV}}}
	anime := gatedTrending{rows: []media.SearchResult{{ID: "anime/1", Title: "Anime row", Type: media.TV}}}
	m := raceModel(tabMovies, series, anime)

	seriesFetch := m.switchTab(tabSeries)
	late := make(chan []tea.Msg)
	go func() { late <- run(seriesFetch) }()

	animeFetch := m.switchTab(tabAnime)
	m, _ = applyAll(m, run(animeFetch), isListing)
	close(gate)
	m, _ = applyAll(m, <-late, isListing)

	if got := shownTitles(m); len(got) != 1 || got[0] != "Anime row" {
		t.Fatalf("Anime tab shows %v; the Series listing finished after the switch and must be dropped", got)
	}
}

func TestDetailFailureThatFinishesAfterANewerRequestForTheSameTitleIsDropped(t *testing.T) {
	gate := make(chan struct{})
	asked := make(chan struct{})
	latest := &media.ContentDetail{Description: "second"}
	anime := gatedDetail{
		gatedTrending: gatedTrending{rows: []media.SearchResult{{ID: "anime/1", Title: "Same", Type: media.TV}}},
		calls:         new(atomic.Int32), gate: gate, asked: asked, latest: latest,
	}
	m := raceModel(tabMovies, gatedTrending{}, anime)

	firstFetch := m.switchTab(tabAnime)
	m, cmds := applyAll(m, run(firstFetch), isListing)
	late := make(chan []tea.Msg)
	go func() { late <- run(tea.Batch(cmds...)) }()
	<-asked

	m.switchTab(tabMovies)
	secondFetch := m.switchTab(tabAnime)
	m, cmds = applyAll(m, run(secondFetch), isListing)
	m, _ = applyAll(m, run(tea.Batch(cmds...)), isDetailReply)
	close(gate)
	m, _ = applyAll(m, <-late, isDetailReply)

	if m.err != nil {
		t.Fatalf("err = %v; the first request's failure finished after the second request's detail", m.err)
	}
	if m.currentDetail != latest {
		t.Fatalf("detail = %+v, want the second request's", m.currentDetail)
	}
}
