package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"lobster/internal/catalog"
	"lobster/internal/media"
)

func seasonsNumbered(n int) []media.Season {
	seasons := make([]media.Season, n)
	for i := range seasons {
		seasons[i] = media.Season{ID: fmt.Sprint(i + 1), Number: i + 1}
	}
	return seasons
}

func dialogAt(step dlStep, seasons []media.Season, seasonsPartial, partial, fromCatalogue bool) downloadDialog {
	d := newDownloadDialog()
	d.active = true
	d.item = media.SearchResult{Title: "Show", FromCatalogue: fromCatalogue}
	d.Update(dlSeasonsMsg{seasons: seasons, partial: seasonsPartial})
	d.Update(dlEpisodesMsg{episodes: episodesNumbered(4, 6, 8, 10, 11, 12, 15, 20, 21, 30), partial: partial})
	d.step = step
	return d
}

func TestDownloadDialogViewsFitTheTerminal(t *testing.T) {
	seasonKeeps := func(d downloadDialog, seasonsPartial, _ bool) []string {
		keeps := []string{fmt.Sprintf("> Season %d", d.seasons[d.seasonCursor].Number)}
		if seasonsPartial {
			keeps = append(keeps, "Partial season list")
		}
		return keeps
	}
	views := []struct {
		name         string
		step         dlStep
		seasons      int
		showsCatalog bool
		keeps        func(d downloadDialog, seasonsPartial, partial bool) []string
	}{
		{"seasons", dlStepPickSeason, 3, false, seasonKeeps},
		{"many-seasons", dlStepPickSeason, 24, false, seasonKeeps},
		{"mode", dlStepPickMode, 3, true, func(_ downloadDialog, seasonsPartial, partial bool) []string {
			keeps := append([]string{}, modeLabels...)
			if seasonsPartial {
				keeps = append(keeps, "Partial season list")
			}
			if partial {
				keeps = append(keeps, "Partial list")
			}
			return keeps
		}},
		{"range", dlStepRangeInput, 3, false, func(_ downloadDialog, _, partial bool) []string {
			if partial {
				return []string{"Episode Range", "Partial list"}
			}
			return []string{"Episode Range"}
		}},
	}
	for _, v := range views {
		for _, w := range []int{60, 76, 116} {
			for h := 10; h <= 16; h++ {
				for _, seasonsPartial := range []bool{false, true} {
					for _, partial := range []bool{false, true} {
						for _, fromCatalogue := range []bool{false, true} {
							name := fmt.Sprintf("%s/%dx%d/seasonsPartial=%v/partial=%v/fromCatalogue=%v", v.name, w, h, seasonsPartial, partial, fromCatalogue)
							t.Run(name, func(t *testing.T) {
								d := dialogAt(v.step, seasonsNumbered(v.seasons), seasonsPartial, partial, fromCatalogue)
								d.seasonCursor = v.seasons - 2
								view := d.View(w, h)
								if got := lipgloss.Height(view); got > h {
									t.Errorf("view is %d lines in a %d-line terminal:\n%s", got, h, view)
								}
								if got := lipgloss.Width(view); got > w {
									t.Errorf("view is %d columns in a %d-column terminal:\n%s", got, w, view)
								}
								text := unwrapped(view)
								for _, want := range v.keeps(d, seasonsPartial, partial) {
									if !strings.Contains(text, want) {
										t.Errorf("view lost %q:\n%s", want, view)
									}
								}
								titled := strings.Contains(text, "Download: Show")
								if v.showsCatalog && !fromCatalogue && !titled {
									t.Errorf("view dropped the provider's title:\n%s", view)
								}
								wantAttribution := v.showsCatalog && fromCatalogue && titled
								if got := strings.Contains(text, catalog.Attribution); got != wantAttribution {
									t.Errorf("TMDB attribution shown = %v, want %v:\n%s", got, wantAttribution, view)
								}
							})
						}
					}
				}
			}
		}
	}
}
