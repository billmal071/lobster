package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"lobster/internal/catalog"
	"lobster/internal/history"
	"lobster/internal/media"
	"lobster/internal/provider"
	"lobster/internal/ui"
)

// historyCheckpoint returns a player checkpoint callback that persists the
// given watch's position to history mid-playback, so a hard shutdown loses at
// most one checkpoint interval of resume position. It writes through
// history.Save — the same update-in-place routine as the exit-time save — so
// a checkpoint row and a final row are structurally identical, and the
// exit-time save (which runs strictly after the last checkpoint; the player
// guarantees no callback after Play returns) simply overwrites it. Zero
// positions are skipped: writing 0 would clobber a real resume position from
// an earlier watch of the same title.
func historyCheckpoint(id, title string, mediaType media.MediaType, season, episode int) func(position, duration float64) {
	return func(position, duration float64) {
		if position <= 0 {
			return
		}
		entry := media.HistoryEntry{
			ID:       id,
			Title:    title,
			Type:     mediaType,
			Season:   season,
			Episode:  episode,
			Position: position,
			Duration: duration,
		}
		if err := history.Save(entry); err != nil {
			debugf("checkpoint history save failed: %v", err)
		}
	}
}

var historyCmd = &cobra.Command{
	Use:   "history",
	Short: "Resume from watch history",
	RunE:  historyRun,
}

func historyRun(cmd *cobra.Command, args []string) error {
	entries, err := history.Load()
	if err != nil {
		return fmt.Errorf("loading history: %w", err)
	}

	if len(entries) == 0 {
		fmt.Println("No history entries found.")
		return nil
	}

	// Show history in fzf
	items := history.FormatForDisplay(entries)
	idx, err := ui.Select("History", items)
	if err != nil {
		return err
	}

	selected := entries[idx]
	debugf("resuming: %s (ID: %s)", selected.Title, selected.ID)

	// Re-resolve and play from the saved position
	p := newProvider()

	results, err := historySearch(p, selected)
	if err != nil {
		return fmt.Errorf("searching for %q: %w", selected.Title, err)
	}
	return resumeSaved(p, selected, results)
}

var (
	resumePicker = resumeViaPicker
	resumeFlow   = playFlow
)

func catalogueEntry(p provider.Provider, e media.HistoryEntry) bool {
	return !provider.MintsTMDBShapedIDs(p) && catalog.IsID(e.ID)
}

func resumeSaved(p provider.Provider, selected media.HistoryEntry, results []media.SearchResult) error {
	for _, r := range results {
		if r.ID == selected.ID {
			// No flagContinue override here: resuming is the registered
			// default (root.go), and forcing it would override the one
			// caller who said --continue=false, i.e. "replay this from the
			// start" — a coherent request even when picking off the history
			// list.
			return resolveAndPlay(p, r, selected.Season, selected.Episode)
		}
	}

	if catalogueEntry(p, selected) {
		return resumePicker(p, selected, results)
	}

	// If exact ID not found, let user pick from search results
	return resumeFlow(p, selected.Title)
}

func historySearch(p provider.Provider, e media.HistoryEntry) ([]media.SearchResult, error) {
	results, err := p.Search(e.Title)
	if err != nil && catalogueEntry(p, e) && errors.Is(err, provider.ErrNoResults) {
		return nil, nil
	}
	return results, err
}

func resumeViaPicker(p provider.Provider, e media.HistoryEntry, results []media.SearchResult) error {
	var rows []media.SearchResult
	var items []string
	for _, r := range results {
		if r.Type == e.Type {
			rows = append(rows, r)
			items = append(items, provider.FormatDisplayTitle(r))
		}
	}
	row := media.SearchResult{ID: e.ID, Title: e.Title, Type: e.Type, FromCatalogue: true}
	if len(rows) > 0 {
		idx, err := selectItem("Select", items)
		if err != nil {
			return err
		}
		row = rows[idx]
		row.ID, row.ProviderID, row.Title, row.FromCatalogue = e.ID, rows[idx].ID, e.Title, true
		if row.Year == "" {
			if _, row, err = datedCatalogueRow(p, row); err != nil {
				return err
			}
		}
	}
	return resolveAndPlay(p, row, e.Season, e.Episode)
}
