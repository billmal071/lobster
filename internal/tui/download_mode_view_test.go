package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"lobster/internal/catalog"
	"lobster/internal/media"
)

func modePickerView(episodes []media.Episode, partial bool, width, height int) string {
	return modePickerViewWithSeasons([]media.Season{{ID: "1", Number: 1}}, episodes, partial, width, height)
}

func modePickerViewWithSeasons(seasons []media.Season, episodes []media.Episode, partial bool, width, height int) string {
	d := newDownloadDialog()
	d.active = true
	d.item = media.SearchResult{Title: "Show"}
	d.seasons = seasons
	d.Update(dlEpisodesMsg{episodes: episodes, partial: partial})
	return d.View(width, height)
}

var shortTerminals = [][2]int{{76, 12}, {76, 13}, {116, 12}}

func TestModePickerWithAPartialListFitsAShortTerminal(t *testing.T) {
	lists := map[string][]media.Episode{
		"gaps":   episodesNumbered(4, 6, 8),
		"single": episodesNumbered(2),
		"empty":  nil,
	}
	for name, eps := range lists {
		for _, size := range shortTerminals {
			w, h := size[0], size[1]
			t.Run(fmt.Sprintf("%s/%dx%d", name, w, h), func(t *testing.T) {
				view := modePickerView(eps, true, w, h)
				if got := lipgloss.Height(view); got > h {
					t.Errorf("view is %d lines in a %d-line terminal:\n%s", got, h, view)
				}
				text := unwrapped(view)
				if !strings.Contains(text, "Partial list") || !strings.Contains(text, "Download all episodes") {
					t.Errorf("view lost the partial-list warning or the mode entries:\n%s", view)
				}
			})
		}
	}
}

func TestModePickerKeepsTheSeasonLineWhenOnlyTheSpacerMustGo(t *testing.T) {
	view := modePickerView(episodesNumbered(4, 6, 8), true, 116, 12)
	if !strings.Contains(unwrapped(view), "Season 1 - 3 episodes") {
		t.Errorf("view dropped the season line although dropping the spacer was enough:\n%s", view)
	}
}

func TestModePickerLayoutIsUnchangedWhereItFits(t *testing.T) {
	cases := []struct {
		golden        string
		partial       bool
		width, height int
	}{
		{"mode_full_76x12.golden", false, 76, 12},
		{"mode_full_76x13.golden", false, 76, 13},
		{"mode_full_116x12.golden", false, 116, 12},
		{"mode_partial_80x40.golden", true, 80, 40},
	}
	for _, c := range cases {
		t.Run(c.golden, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", c.golden))
			if err != nil {
				t.Fatal(err)
			}
			if got := modePickerView(episodesNumbered(4, 6, 8), c.partial, c.width, c.height); got != string(want) {
				t.Errorf("view changed:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestModePickerWithAPartialListAddsNoLinesWhenTheTerminalIsTooShortForAny(t *testing.T) {
	eps := episodesNumbered(4, 6, 8)
	view := modePickerView(eps, true, 76, 10)
	without := modePickerView(eps, false, 76, 10)
	if got, limit := lipgloss.Height(view), lipgloss.Height(without); got > limit {
		t.Errorf("view is %d lines, taller than the %d lines without the warning:\n%s", got, limit, view)
	}
	if !strings.Contains(unwrapped(view), "Partial list") {
		t.Errorf("view lost the partial-list warning:\n%s", view)
	}
}

func TestModePickerWithoutASeasonLineShortensTheWarningToAddNoLines(t *testing.T) {
	eps := episodesNumbered(4, 6, 8)
	view := modePickerViewWithSeasons(nil, eps, true, 76, 10)
	without := modePickerViewWithSeasons(nil, eps, false, 76, 10)
	if got, limit := lipgloss.Height(view), lipgloss.Height(without); got > limit {
		t.Errorf("view is %d lines, taller than the %d lines without the warning:\n%s", got, limit, view)
	}
	if !strings.Contains(unwrapped(view), "Partial list") {
		t.Errorf("view lost the partial-list warning:\n%s", view)
	}
}

func TestModePickerShowsTheTMDBAttributionWithACatalogueTitle(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {76, 13}, {116, 16}} {
		w, h := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			d := newDownloadDialog()
			d.active = true
			d.item = media.SearchResult{Title: "Show", FromCatalogue: true}
			d.seasons = []media.Season{{ID: "1", Number: 1}}
			d.Update(dlEpisodesMsg{episodes: episodesNumbered(4, 6, 8)})
			view := d.View(w, h)
			if got := lipgloss.Height(view); got > h {
				t.Errorf("view is %d lines in a %d-line terminal:\n%s", got, h, view)
			}
			text := unwrapped(view)
			if !strings.Contains(text, "Download: Show") || !strings.Contains(text, catalog.Attribution) {
				t.Errorf("view lost the catalogue title or its TMDB attribution:\n%s", view)
			}
		})
	}
}
