package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
	"lobster/internal/poster"
	"lobster/internal/provider"

	tea "github.com/charmbracelet/bubbletea"
)

// fetchTabCmd fetches the default listing for a dashboard category.
func fetchTabCmd(p provider.Provider, active tab, gen int) tea.Cmd {
	return func() tea.Msg {
		mediaType := media.Movie
		if active == tabSeries || active == tabAnime {
			mediaType = media.TV
		}

		if t, ok := p.(interface {
			TrendingWithNotice(media.MediaType) ([]media.SearchResult, string, error)
		}); ok {
			results, notice, err := t.TrendingWithNotice(mediaType)
			if err != nil && notice != "" {
				return tea.BatchMsg{
					func() tea.Msg { return fetchErrMsg{err: err, tab: active, gen: gen} },
					func() tea.Msg { return noticeMsg{text: notice, tab: active, gen: gen} },
				}
			}
			if err != nil {
				return fetchErrMsg{err: err, tab: active, gen: gen}
			}
			if notice == "" {
				return resultsFetchedMsg{results: results, tab: active, gen: gen}
			}
			return tea.BatchMsg{
				func() tea.Msg { return resultsFetchedMsg{results: results, tab: active, gen: gen} },
				func() tea.Msg { return noticeMsg{text: notice, tab: active, gen: gen} },
			}
		}

		results, err := p.Trending(mediaType)
		if err != nil {
			return fetchErrMsg{err: err, tab: active, gen: gen}
		}
		if n, ok := p.(interface{ TakeNotice() string }); ok {
			if notice := n.TakeNotice(); notice != "" {
				return tea.BatchMsg{
					func() tea.Msg { return resultsFetchedMsg{results: results, tab: active, gen: gen} },
					func() tea.Msg { return noticeMsg{text: notice, tab: active, gen: gen} },
				}
			}
		}
		return resultsFetchedMsg{results: results, tab: active, gen: gen}
	}
}

// searchCmd searches for items matching the query using the primary provider
// and optional fallback providers. When the primary returns few results (< 3),
// fallbacks are searched in parallel and results are merged/deduplicated.
func searchCmd(p provider.Provider, query string, active tab, gen int, fallbacks ...provider.Provider) tea.Cmd {
	return func() tea.Msg {
		results, err := p.Search(query)
		if err != nil {
			return fetchErrMsg{err: err, tab: active, gen: gen}
		}

		// If we got enough results or have no fallbacks, return immediately.
		if len(results) >= 3 || len(fallbacks) == 0 {
			return resultsFetchedMsg{results: results, tab: active, gen: gen}
		}

		// Search fallbacks in parallel with a 5s timeout.
		// Provider provenance is not tracked when merging because all providers
		// use TMDB IDs as their universal content identifier — any provider can
		// resolve streams for results discovered by another.
		merged := tuiMultiSearch(results, fallbacks, query)
		return resultsFetchedMsg{results: merged, tab: active, gen: gen}
	}
}

// tuiMultiSearch searches fallback providers in parallel and merges with
// existing primary results, deduplicating by title (case-insensitive).
func tuiMultiSearch(primary []media.SearchResult, fallbacks []provider.Provider, query string) []media.SearchResult {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	fbResults := make([][]media.SearchResult, len(fallbacks))

	var wg sync.WaitGroup
	for i, fb := range fallbacks {
		wg.Add(1)
		go func(idx int, p provider.Provider) {
			defer wg.Done()
			ch := make(chan []media.SearchResult, 1)
			go func() {
				r, err := p.Search(query)
				if err != nil {
					ch <- nil
					return
				}
				ch <- r
			}()
			select {
			case <-ctx.Done():
				return
			case r := <-ch:
				mu.Lock()
				fbResults[idx] = r
				mu.Unlock()
			}
		}(i, fb)
	}
	wg.Wait()

	return tuiDeduplicateResults(primary, fbResults)
}

// tuiDeduplicateResults merges primary and fallback results, deduplicating
// by title (case-insensitive). Prefers the result with more metadata.
func tuiDeduplicateResults(primary []media.SearchResult, fallbackGroups [][]media.SearchResult) []media.SearchResult {
	type entry struct {
		idx   int
		score int
	}
	seen := make(map[string]entry)
	var merged []media.SearchResult

	catalogueTitle := map[string]bool{}
	addResult := func(r media.SearchResult) {
		key := strings.ToLower(strings.TrimSpace(r.Title))
		dated := key + "\x00" + r.Year
		switch {
		case r.FromCatalogue && r.Year != "":
			catalogueTitle[key] = true
			key = dated
		case r.Year != "":
			if _, ok := seen[dated]; ok {
				key = dated
			}
		}
		if !r.FromCatalogue && r.Year == "" && catalogueTitle[key] {
			return
		}
		score := tuiResultScore(r)
		if e, exists := seen[key]; exists {
			if score > e.score {
				merged[e.idx] = r
				seen[key] = entry{e.idx, score}
			}
			return
		}
		seen[key] = entry{len(merged), score}
		merged = append(merged, r)
	}

	for _, r := range primary {
		addResult(r)
	}
	for _, group := range fallbackGroups {
		for _, r := range group {
			addResult(r)
		}
	}

	return merged
}

// tuiResultScore returns a metadata completeness score for dedup preference.
func tuiResultScore(r media.SearchResult) int {
	score := 0
	if r.Year != "" {
		score++
	}
	if r.Poster != "" {
		score++
	}
	if r.Duration != "" {
		score++
	}
	if r.Seasons > 0 {
		score++
	}
	if r.Episodes > 0 {
		score++
	}
	if r.URL != "" {
		score++
	}
	return score
}

// posterURLForItem chooses the poster URL to render: upgrade an empty or
// non-TMDB poster to a confidently-matched TMDB one, else keep what the item
// already has (e.g. FlixHQ's own thumbnail). lookup is injected for testing.
func posterURLForItem(item media.SearchResult, lookup func(title, year string, isTV bool) string) string {
	u := item.Poster
	if !isTMDBImage(u) {
		if tu := lookup(item.Title, item.Year, item.Type == media.TV); tu != "" {
			u = tu
		}
	}
	return u
}

func isTMDBImage(url string) bool {
	return strings.Contains(url, "image.tmdb.org")
}

// fetchDetailCmd fetches detailed metadata for a specific item.
func fetchDetailCmd(p provider.Provider, id string, gen int) tea.Cmd {
	return func() tea.Msg {
		detail, err := p.GetDetails(id)
		if err != nil {
			return detailErrMsg{id: id, gen: gen, err: err}
		}
		return detailFetchedMsg{id: id, gen: gen, detail: detail}
	}
}

// queueDownloadCmd adds a single download to the queue.
func queueDownloadCmd(mgr *dlmanager.Manager, d *store.Download) tea.Cmd {
	return func() tea.Msg {
		id, err := mgr.Queue(d)
		if err != nil {
			return errMsg{err}
		}
		return downloadQueuedMsg{downloadID: id, title: d.Title}
	}
}

// queueSeasonCmd queues all episodes in a season for download.
func queueSeasonCmd(mgr *dlmanager.Manager, downloads []*store.Download) tea.Cmd {
	return func() tea.Msg {
		for _, d := range downloads {
			if _, err := mgr.Queue(d); err != nil {
				return errMsg{err}
			}
		}
		title := "Unknown"
		if len(downloads) > 0 {
			title = downloads[0].MediaTitle
		}
		return downloadBatchQueuedMsg{count: len(downloads), title: title}
	}
}

// fetchPosterForItemCmd resolves the best poster URL for item (upgrading to a
// TMDB high-res poster when the caller's lookup policy allows) and renders it
// for the detail pane. lookup is supplied per-tab so only the Movies/Series
// (FlixHQ) views opt into TMDB enrichment; other tabs keep their own posters.
func fetchPosterForItemCmd(item media.SearchResult, width, height int, lookup func(title, year string, isTV bool) string) tea.Cmd {
	return func() tea.Msg {
		url := posterURLForItem(item, lookup)
		msg := renderPoster(item.ID, url, width, height)
		msg.fromTMDB = isTMDBImage(url)
		return msg
	}
}

func renderPoster(id, url string, width, height int) posterFetchedMsg {
	if url == "" {
		return posterFetchedMsg{id: id, inline: poster.IsInlineImage()}
	}
	if poster.IsInlineImage() {
		b64, w, h, err := poster.FetchInlineImage(url)
		if err != nil {
			return posterFetchedMsg{id: id, inline: true} // empty -> placeholder box
		}
		return posterFetchedMsg{id: id, inline: true, b64: b64, imgW: w, imgH: h}
	}
	return posterFetchedMsg{id: id, poster: poster.RenderTUI(url, width, height)}
}

// liveRow is one displayable Live TV item plus its description override.
type liveRow struct {
	result media.SearchResult
	desc   string
}

// fetchCategoriesCmd loads the Live TV category list.
func fetchCategoriesCmd(p *provider.LiveTV, gen int) tea.Cmd {
	return func() tea.Msg {
		cats, err := p.Categories()
		if err != nil {
			return errMsg{err}
		}
		rows := make([]liveRow, len(cats))
		for i, c := range cats {
			rows[i] = liveRow{result: c, desc: fmt.Sprintf("%d channels", c.Episodes)}
		}
		return liveItemsFetchedMsg{rows: rows, level: 0, title: "Live TV", gen: gen}
	}
}

// fetchChannelsCmd loads the channels in a Live TV category.
func fetchChannelsCmd(p *provider.LiveTV, category string, gen int) tea.Cmd {
	return func() tea.Msg {
		chans, err := p.Channels(category)
		if err != nil {
			return errMsg{err}
		}
		rows := make([]liveRow, len(chans))
		for i, c := range chans {
			rows[i] = liveRow{result: c, desc: category}
		}
		return liveItemsFetchedMsg{rows: rows, level: 1, title: category, gen: gen}
	}
}

// filterLiveRows returns rows whose title contains q (case-insensitive); an
// empty query returns the full slice.
func filterLiveRows(master []liveRow, q string) []liveRow {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return master
	}
	var out []liveRow
	for _, r := range master {
		if strings.Contains(strings.ToLower(r.result.Title), q) {
			out = append(out, r)
		}
	}
	return out
}

// listenProgressCmd reads one progress update from the manager and returns it.
// The TUI re-invokes this after each message to keep listening.
func listenProgressCmd(mgr *dlmanager.Manager) tea.Cmd {
	return func() tea.Msg {
		update, ok := <-mgr.Progress()
		if !ok {
			return nil // Channel closed, manager stopped.
		}
		return downloadProgressMsg(update)
	}
}
