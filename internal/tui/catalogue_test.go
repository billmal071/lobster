package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"lobster/internal/catalog"
	"lobster/internal/config"
	"lobster/internal/media"
	"lobster/internal/provider"
)

type stubProvider struct {
	provider.Provider
	rows []media.SearchResult
	err  error
}

func (s stubProvider) Trending(media.MediaType) ([]media.SearchResult, error) { return s.rows, s.err }

type noticingProvider struct {
	stubProvider
	notice string
}

func (n *noticingProvider) TakeNotice() string {
	out := n.notice
	n.notice = ""
	return out
}

func flatten(msg tea.Msg) []tea.Msg {
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			out = append(out, flatten(c())...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func TestFetchTabWithoutNoticeIsUnchanged(t *testing.T) {
	rows := []media.SearchResult{{ID: "movie/1", Title: "A"}}
	msg := fetchTabCmd(stubProvider{rows: rows}, tabMovies, 0)()
	got, ok := msg.(resultsFetchedMsg)
	if !ok || len(got.results) != 1 {
		t.Fatalf("msg = %#v, want a plain resultsFetchedMsg", msg)
	}
}

func TestFetchTabForwardsProviderNotice(t *testing.T) {
	p := &noticingProvider{stubProvider: stubProvider{rows: []media.SearchResult{{ID: "movie/1", Title: "A"}}}, notice: "tmdb_api_key rejected"}
	var results, notices int
	var text string
	for _, m := range flatten(fetchTabCmd(p, tabMovies, 3)()) {
		switch v := m.(type) {
		case resultsFetchedMsg:
			results++
		case noticeMsg:
			notices++
			text = v.text
			if v.tab != tabMovies || v.gen != 3 {
				t.Errorf("notice origin = tab %v gen %d, want the request's", v.tab, v.gen)
			}
		}
	}
	if results != 1 || notices != 1 || text != "tmdb_api_key rejected" {
		t.Errorf("results=%d notices=%d text=%q", results, notices, text)
	}
}

func TestFetchTabErrorStaysAnError(t *testing.T) {
	p := &noticingProvider{stubProvider: stubProvider{err: assertErr("boom")}, notice: "x"}
	msg := fetchTabCmd(p, tabMovies, 3)()
	if _, ok := msg.(fetchErrMsg); !ok {
		t.Fatalf("msg = %#v, want fetchErrMsg", msg)
	}
}

type taggedProvider struct {
	stubProvider
	notice string
}

func (n *taggedProvider) TrendingWithNotice(media.MediaType) ([]media.SearchResult, string, error) {
	return n.rows, n.notice, nil
}

func (n *taggedProvider) TakeNotice() string { return "another fetch's notice" }

func TestFetchTabUsesTheNoticeReturnedWithItsOwnFetch(t *testing.T) {
	p := &taggedProvider{stubProvider: stubProvider{rows: []media.SearchResult{{ID: "movie/1", Title: "A"}}}, notice: "this fetch's notice"}
	var text string
	for _, m := range flatten(fetchTabCmd(p, tabMovies, 3)()) {
		if v, ok := m.(noticeMsg); ok {
			text = v.text
			if v.tab != tabMovies || v.gen != 3 {
				t.Errorf("notice origin = tab %v gen %d, want the request's", v.tab, v.gen)
			}
		}
	}
	if text != "this fetch's notice" {
		t.Fatalf("notice = %q, want the one returned with the fetch", text)
	}
}

type assertErr string

func (e assertErr) Error() string { return string(e) }

func TestNoticeMsgSetsNoticeAndTabSwitchClearsIt(t *testing.T) {
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies}
	updated, _ := m.Update(noticeMsg{text: "hello", tab: tabMovies})
	m = updated.(AppModel)
	if m.notice != "hello" {
		t.Fatalf("notice = %q", m.notice)
	}
	m.switchTab(tabSeries)
	if m.notice != "" {
		t.Errorf("notice = %q after a tab switch, want cleared", m.notice)
	}
}

func TestNoticeFromAnEarlierTabRequestIsIgnored(t *testing.T) {
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies}
	m.switchTab(tabAnime)
	updated, _ := m.Update(noticeMsg{text: "movies notice", tab: tabMovies, gen: 0})
	m = updated.(AppModel)
	if m.notice != "" {
		t.Fatalf("notice = %q, a late Movies notice must not show on Anime", m.notice)
	}
	updated, _ = m.Update(noticeMsg{text: "anime notice", tab: tabAnime, gen: m.tabReqGen})
	m = updated.(AppModel)
	if m.notice != "anime notice" {
		t.Fatalf("notice = %q, want the current request's notice", m.notice)
	}
}

func TestSeriesRowWithUnknownSeasonsOmitsCount(t *testing.T) {
	unknown := listItem{result: media.SearchResult{Type: media.TV, Year: "2011"}}
	if d := unknown.Description(); strings.Contains(d, "Seasons") {
		t.Errorf("description = %q, must not claim 0 seasons", d)
	}
	known := listItem{result: media.SearchResult{Type: media.TV, Year: "2011", Seasons: 8}}
	if d := known.Description(); !strings.Contains(d, "8 Seasons") {
		t.Errorf("description = %q, want the season count", d)
	}
}

func TestWrapProvidersAndUnwrap(t *testing.T) {
	inner := &stubProvider{}
	general, anime, _ := wrapProviders(inner, provider.NewAnimeOnsen(), &config.Config{TMDBAPIKey: "abc"})
	if _, ok := general.(*catalog.Provider); !ok {
		t.Errorf("general = %T, want *catalog.Provider", general)
	}
	if _, ok := anime.(*catalog.Provider); !ok {
		t.Errorf("anime = %T, want *catalog.Provider", anime)
	}
	if got := unwrapProvider(general); got != provider.Provider(inner) {
		t.Errorf("unwrap = %T, want the inner provider", got)
	}
	if got := unwrapProvider(inner); got != provider.Provider(inner) {
		t.Errorf("unwrap of a plain provider changed it: %T", got)
	}
}

func TestWrapProvidersWithNilConfig(t *testing.T) {
	general, _, _ := wrapProviders(&stubProvider{}, provider.NewAnimeOnsen(), nil)
	if general == nil {
		t.Fatal("nil general provider")
	}
}

type tvSearchStub struct {
	stubProvider
}

func (tvSearchStub) Search(string) ([]media.SearchResult, error) {
	return []media.SearchResult{{ID: "tv/one-piece-100", Title: "One Piece", Type: media.TV, Year: "1999"}}, nil
}

func TestSelectionResolvesCatalogueTVRowForThePlaybackProvider(t *testing.T) {
	inner := &tvSearchStub{}
	general, _, _ := wrapProviders(inner, provider.NewAnimeOnsen(), &config.Config{TMDBAPIKey: "abc"})
	row := &media.SearchResult{ID: "tv/37854", Title: "One Piece", Type: media.TV, Year: "1999", FromCatalogue: true}
	gotRow, gotProv := finishSelection(row, general)
	if gotRow.ID != "tv/37854" || gotRow.ProviderID != "tv/one-piece-100" {
		t.Errorf("row = %+v, want the catalogue id kept and the provider's id named", gotRow)
	}
	if gotProv != provider.Provider(inner) {
		t.Errorf("provider = %T, want the inner provider", gotProv)
	}
	if r, _ := finishSelection(nil, inner); r != nil {
		t.Errorf("nil selection became %+v", r)
	}
}

func TestSelectionKeepsANativeProviderRowUnresolved(t *testing.T) {
	inner := &tvSearchStub{}
	general, _, _ := wrapProviders(inner, provider.NewAnimeOnsen(), &config.Config{})
	row := &media.SearchResult{ID: "movie/550", Title: "Not Listed Here", Type: media.Movie}
	want := *row
	got, _ := finishSelection(row, general)
	if *got != want {
		t.Fatalf("native row = %+v, want it unchanged", *got)
	}
}

func TestNoticeDoesNotReplaceTheShortcutFooter(t *testing.T) {
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 120, height: 40, notice: "tip: set tmdb_api_key"}
	view := m.View()
	for _, want := range []string{"tip: set tmdb_api_key", "[ENTER] Play", "[S] Search"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q", want)
		}
	}
}

func browseView(rows []media.SearchResult) string {
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 160, height: 40, results: rows}
	return m.View()
}

func TestCatalogueListingShowsTheTMDBAttribution(t *testing.T) {
	view := browseView([]media.SearchResult{{ID: "movie/603", Title: "The Matrix", FromCatalogue: true}})
	for _, want := range []string{catalog.Attribution, "[ENTER] Play"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q", want)
		}
	}
}

func TestProviderListingShowsNoTMDBAttribution(t *testing.T) {
	if view := browseView([]media.SearchResult{{ID: "movie/slug-1", Title: "From Provider"}}); strings.Contains(view, catalog.Attribution) {
		t.Error("a provider's own listing carries the TMDB attribution")
	}
}

func TestAttributionStaysVisibleBesideAToastOrError(t *testing.T) {
	rows := []media.SearchResult{{ID: "movie/603", Title: "The Matrix", FromCatalogue: true}}
	cases := map[string]func(*AppModel){
		"toast": func(m *AppModel) { m.toast = "Queued: The Matrix" },
		"error": func(m *AppModel) { m.err = errors.New("boom") },
	}
	for name, set := range cases {
		m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 160, height: 40, results: rows}
		set(&m)
		view := m.View()
		if !strings.Contains(view, catalog.Attribution) {
			t.Errorf("%s: view lacks the TMDB attribution", name)
		}
		if name == "toast" && !strings.Contains(view, "Queued: The Matrix") {
			t.Error("toast no longer shown")
		}
		if name == "error" && !strings.Contains(view, "boom") {
			t.Error("error no longer shown")
		}
	}
}

func TestSearchClearsTheShownRowsSoTheAttributionLeavesWithThem(t *testing.T) {
	m := browseModel(tabMovies, searchStub{found: oneRow("hit")})
	row := media.SearchResult{ID: "movie/603", Title: "The Matrix", FromCatalogue: true}
	m.results = []media.SearchResult{row}
	m.list.SetItems([]list.Item{listItem{result: row}})

	m, _ = submitSearch(t, m, "hit")
	if n := len(m.list.Items()); n != 0 {
		t.Fatalf("list still holds %d rows while the search is pending", n)
	}
}

func TestNativeRowWithTMDBDetailsShowsTheAttribution(t *testing.T) {
	row := media.SearchResult{ID: "movie/550", Title: "Fight Club", Type: media.Movie}
	m := AppModel{
		list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 160, height: 40,
		results: []media.SearchResult{row}, currentItem: &row, currentDetail: &media.ContentDetail{},
		provider: catalog.Wrap(stubProvider{}, catalog.New("k"), catalog.General), tmdb: catalog.New("k"),
	}
	if !strings.Contains(m.View(), catalog.Attribution) {
		t.Error("TMDB-sourced details are shown without the attribution")
	}
	m.provider, m.tmdb = catalog.Wrap(stubProvider{}, nil, catalog.General), nil
	if strings.Contains(m.View(), catalog.Attribution) {
		t.Error("attribution shown with no TMDB key")
	}
}

func TestNoticeStaysVisibleBesideAToastOrError(t *testing.T) {
	cases := map[string]func(*AppModel){
		"toast": func(m *AppModel) { m.toast = "Queued: The Matrix" },
		"error": func(m *AppModel) { m.err = errors.New("boom") },
	}
	for name, set := range cases {
		m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 160, height: 40, notice: "TMDB key rejected; showing the provider's list instead"}
		set(&m)
		if !strings.Contains(m.View(), "TMDB key rejected") {
			t.Errorf("%s: the fallback notice is hidden", name)
		}
	}
}

func narrowView(fromCatalogue bool) (AppModel, []string) {
	rows := []media.SearchResult{{ID: "movie/603", Title: "The Matrix", FromCatalogue: fromCatalogue}}
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 60, height: 30, results: rows}
	return m, strings.Split(ansi.Strip(m.View()), "\n")
}

func TestAttributionWrapsWithinANarrowTerminal(t *testing.T) {
	m, lines := narrowView(true)
	var words []string
	for _, l := range lines {
		if strings.Contains(l, "TMDB") {
			if w := ansi.StringWidth(strings.TrimRight(l, " ")); w > m.width+2*docMarginH {
				t.Errorf("attribution line is %d columns in a %d-column terminal: %q", w, m.width+2*docMarginH, l)
			}
			words = append(words, strings.Fields(l)...)
		}
	}
	if got := strings.Join(words, " "); got != catalog.Attribution {
		t.Fatalf("attribution reads %q, want %q", got, catalog.Attribution)
	}
}

func TestWrappedAttributionTakesItsRowsFromTheBrowseArea(t *testing.T) {
	_, plain := narrowView(false)
	_, attributed := narrowView(true)
	if len(attributed) != len(plain) {
		t.Fatalf("view is %d rows with the attribution and %d without", len(attributed), len(plain))
	}
}

func noticeView(notice string, set func(*AppModel)) []string {
	m := AppModel{list: list.New(nil, list.NewDefaultDelegate(), 10, 10), activeTab: tabMovies, width: 76, height: 30, notice: notice}
	set(&m)
	return strings.Split(ansi.Strip(m.View()), "\n")
}

func TestNoticeFitsTheTerminalAndKeepsTheViewHeight(t *testing.T) {
	cases := map[string]func(*AppModel){
		"plain": func(*AppModel) {},
		"error": func(m *AppModel) { m.err = errors.New("boom") },
		"toast": func(m *AppModel) { m.toast = "Queued: The Matrix" },
		"attribution": func(m *AppModel) {
			m.results = []media.SearchResult{{ID: "movie/603", Title: "The Matrix", FromCatalogue: true}}
		},
	}
	for name, set := range cases {
		plain := noticeView("", set)
		noticed := noticeView(catalog.Hint, set)
		for _, l := range noticed {
			if w := ansi.StringWidth(l); w > 76+2*docMarginH {
				t.Errorf("%s: line is %d columns in an 80-column terminal: %q", name, w, l)
			}
		}
		if len(noticed) != len(plain) {
			t.Errorf("%s: view is %d rows with the notice and %d without", name, len(noticed), len(plain))
		}
	}
}

func TestPosterKeyChangesWhenANoticeOrToastShrinksTheClampedPoster(t *testing.T) {
	item := &media.SearchResult{ID: "movie/603", Poster: "https://img/a.jpg"}
	rows := []media.SearchResult{{ID: "movie/603", Title: "The Matrix", FromCatalogue: true}}
	variants := map[string]func(*AppModel){
		"notice":             func(m *AppModel) { m.notice = catalog.Hint },
		"notice and toast":   func(m *AppModel) { m.notice = catalog.Hint; m.toast = "Queued: The Matrix" },
		"attribution":        func(m *AppModel) { m.results = rows },
		"attribution+notice": func(m *AppModel) { m.results = rows; m.notice = catalog.Hint },
	}
	geometry := func(m AppModel) layoutMetrics {
		hs, ts := m.buildHeaderTab()
		return m.layout(lipgloss.Height(hs), lipgloss.Height(ts))
	}
	shrunk := 0
	for h := 26; h <= 34; h++ {
		base := AppModel{
			activeTab: tabMovies, posterReady: true, currentItem: item, posterB64: "abc",
			posterImgW: 2, posterImgH: 3, width: 80, height: h,
		}
		for name, set := range variants {
			m := base
			set(&m)
			b, v := geometry(base), geometry(m)
			if b.posterRows == v.posterRows && b.posterCols == v.posterCols {
				continue
			}
			shrunk++
			if m.posterKey() == base.posterKey() {
				t.Errorf("height %d, %s: poster box %dx%d -> %dx%d but posterKey unchanged",
					h, name, b.posterCols, b.posterRows, v.posterCols, v.posterRows)
			}
		}
	}
	if shrunk == 0 {
		t.Fatal("no variant changed the poster box; the test no longer exercises a clamped poster")
	}
}

func TestUnmatchedCatalogueRowReachesThePlaybackProviderWithNoCallID(t *testing.T) {
	inner := &tvSearchStub{}
	general, _, _ := wrapProviders(inner, provider.NewAnimeOnsen(), &config.Config{TMDBAPIKey: "abc"})
	row := &media.SearchResult{ID: "tv/99", Title: "Not On This Provider", Type: media.TV, Year: "2001", FromCatalogue: true}

	got, prov := finishSelection(row, general)

	if got.CallID() != "" || got.ID != "tv/99" {
		t.Fatalf("row = %+v, want the catalogue ID kept and no call ID, so playback re-resolves", got)
	}
	if prov != provider.Provider(inner) {
		t.Fatalf("provider = %T, want the inner provider", prov)
	}
}

func TestFetchTabKeepsTheNoKeyTipWhenTheProviderListFails(t *testing.T) {
	p := catalog.Wrap(stubProvider{err: assertErr("boom")}, nil, catalog.General)
	var errs, notices int
	for _, m := range flatten(fetchTabCmd(p, tabSeries, 7)()) {
		switch v := m.(type) {
		case fetchErrMsg:
			errs++
			if v.tab != tabSeries || v.gen != 7 || v.err == nil || v.err.Error() != "boom" {
				t.Errorf("error = %#v, want boom stamped tab %v gen 7", v, tabSeries)
			}
		case noticeMsg:
			notices++
			if v.text != catalog.Hint || v.tab != tabSeries || v.gen != 7 {
				t.Errorf("notice = %#v, want the hint stamped tab %v gen 7", v, tabSeries)
			}
		}
	}
	if errs != 1 || notices != 1 {
		t.Fatalf("errors=%d notices=%d, want one of each", errs, notices)
	}
}
