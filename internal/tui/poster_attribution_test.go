package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/catalog"
	"lobster/internal/media"
	"lobster/internal/poster"
)

var (
	nativeA = media.SearchResult{ID: "movie/fight-club-1", Title: "Fight Club", Type: media.Movie}
	nativeB = media.SearchResult{ID: "movie/heat-2", Title: "Heat", Type: media.Movie}
)

func nativeRowsModel() AppModel {
	m := browseModel(tabMovies, stubProvider{})
	m.width, m.height = 160, 40
	m.results = []media.SearchResult{nativeA, nativeB}
	m.list.SetItems([]list.Item{listItem{result: nativeA}, listItem{result: nativeB}})
	m.currentItem = &m.results[0]
	return m
}

func hasAttribution(m AppModel) bool {
	return strings.Contains(m.View(), catalog.Attribution)
}

func TestNativeRowWithATMDBPosterShowsTheAttribution(t *testing.T) {
	cases := map[string]posterFetchedMsg{
		"char art": {id: nativeA.ID, poster: "art", fromTMDB: true},
		"inline":   {id: nativeA.ID, inline: true, b64: "aW1n", imgW: 2, imgH: 3, fromTMDB: true},
	}
	for name, msg := range cases {
		if m := apply(t, nativeRowsModel(), msg); !hasAttribution(m) {
			t.Errorf("%s: a TMDB poster is shown without the attribution", name)
		}
	}
}

func TestNativeRowWithItsOwnPosterShowsNoAttribution(t *testing.T) {
	if m := apply(t, nativeRowsModel(), posterFetchedMsg{id: nativeA.ID, poster: "art"}); hasAttribution(m) {
		t.Error("a provider's own poster carries the TMDB attribution")
	}
}

func TestTMDBPosterThatFailedToLoadShowsNoAttribution(t *testing.T) {
	cases := map[string]posterFetchedMsg{
		"char art": {id: nativeA.ID, fromTMDB: true},
		"inline":   {id: nativeA.ID, inline: true, fromTMDB: true},
	}
	for name, msg := range cases {
		if m := apply(t, nativeRowsModel(), msg); hasAttribution(m) {
			t.Errorf("%s: attribution shown for a TMDB poster that never loaded", name)
		}
	}
}

func TestTMDBPosterForAnEarlierSelectionShowsNoAttribution(t *testing.T) {
	m := nativeRowsModel()
	m.currentItem = &m.results[1]
	if m = apply(t, m, posterFetchedMsg{id: nativeA.ID, poster: "art", fromTMDB: true}); hasAttribution(m) {
		t.Error("a late TMDB poster for the previous row brought the attribution back")
	}
}

func TestTMDBPosterAttributionLeavesWithIt(t *testing.T) {
	moves := map[string]func(t *testing.T, m AppModel) AppModel{
		"selection": func(t *testing.T, m AppModel) AppModel {
			return apply(t, m, tea.KeyMsg{Type: tea.KeyDown})
		},
		"listing": func(t *testing.T, m AppModel) AppModel {
			return apply(t, m, resultsFetchedMsg{tab: tabMovies, gen: m.tabReqGen, results: []media.SearchResult{nativeB}})
		},
		"tab": func(t *testing.T, m AppModel) AppModel {
			m.switchTab(tabSeries)
			return m
		},
		"live rows": func(t *testing.T, m AppModel) AppModel {
			m.setLiveRows([]liveRow{{result: nativeB}})
			return m
		},
		"search submit": func(t *testing.T, m AppModel) AppModel {
			m, _ = submitSearch(t, m, "heat")
			return m
		},
		"failed search": func(t *testing.T, m AppModel) AppModel {
			m, _ = submitSearch(t, m, "heat")
			return apply(t, m, errMsg{err: errors.New("search failed")})
		},
	}
	for name, move := range moves {
		m := apply(t, nativeRowsModel(), posterFetchedMsg{id: nativeA.ID, poster: "art", fromTMDB: true})
		if !hasAttribution(m) {
			t.Fatalf("%s: setup lacks the attribution", name)
		}
		if m = move(t, m); hasAttribution(m) {
			t.Errorf("%s: the attribution outlived the TMDB poster", name)
		}
	}
}

func TestPosterCmdReportsWhetherItsPosterIsFromTMDB(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "")
	if poster.IsInlineImage() {
		t.Skip("terminal detected as inline-image capable; this check needs the char-art path")
	}
	cases := []struct {
		name   string
		item   media.SearchResult
		lookup func(string, string, bool) string
		want   bool
	}{
		{"TMDB match", media.SearchResult{ID: "a", Poster: "https://flixhq.to/x.jpg"}, func(string, string, bool) string { return "https://image.tmdb.org/t/p/w500/y.jpg" }, true},
		{"already on TMDB", media.SearchResult{ID: "b", Poster: "https://image.tmdb.org/t/p/w500/z.jpg"}, func(string, string, bool) string { return "" }, true},
		{"own poster", media.SearchResult{ID: "c", Poster: "https://flixhq.to/x.jpg"}, func(string, string, bool) string { return "" }, false},
	}
	for _, c := range cases {
		msg, ok := fetchPosterForItemCmd(c.item, 0, 0, c.lookup)().(posterFetchedMsg)
		if !ok {
			t.Fatalf("%s: not a posterFetchedMsg", c.name)
		}
		if msg.fromTMDB != c.want {
			t.Errorf("%s: fromTMDB = %v, want %v", c.name, msg.fromTMDB, c.want)
		}
	}
}

func TestInlineTMDBPosterAndItsAttributionLeaveOrStayTogether(t *testing.T) {
	moves := map[string]func(t *testing.T, m AppModel) AppModel{
		"selection": func(t *testing.T, m AppModel) AppModel {
			return apply(t, m, tea.KeyMsg{Type: tea.KeyDown})
		},
		"listing": func(t *testing.T, m AppModel) AppModel {
			return apply(t, m, resultsFetchedMsg{tab: tabMovies, gen: m.tabReqGen, results: []media.SearchResult{nativeB}})
		},
		"tab": func(t *testing.T, m AppModel) AppModel {
			m.switchTab(tabSeries)
			return m
		},
		"refused downloads tab": func(t *testing.T, m AppModel) AppModel {
			m.switchTab(tabDownloads)
			return m
		},
		"live rows": func(t *testing.T, m AppModel) AppModel {
			m.setLiveRows([]liveRow{{result: nativeB}})
			return m
		},
		"search submit": func(t *testing.T, m AppModel) AppModel {
			m, _ = submitSearch(t, m, "heat")
			return m
		},
		"search submit then fetch error": func(t *testing.T, m AppModel) AppModel {
			m, _ = submitSearch(t, m, "heat")
			return apply(t, m, fetchErrMsg{err: errors.New("search failed"), tab: m.activeTab, gen: m.tabReqGen})
		},
	}
	for name, move := range moves {
		t.Run(name, func(t *testing.T) {
			m := apply(t, nativeRowsModel(), posterFetchedMsg{id: nativeA.ID, inline: true, b64: "aW1n", imgW: 2, imgH: 3, fromTMDB: true})
			if !m.posterVisible() || !hasAttribution(m) {
				t.Fatal("setup lacks the inline TMDB poster or its attribution")
			}
			m = move(t, m)
			if poster, attributed := m.posterVisible(), hasAttribution(m); poster != attributed {
				t.Errorf("poster visible = %v, attribution shown = %v; they must leave or stay together", poster, attributed)
			}
		})
	}
}
