package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/catalog"
	"lobster/internal/media"
	"lobster/internal/provider"
)

func noKeyMovies(inner provider.Provider) (AppModel, tea.Cmd) {
	m := browseModel(tabMovies, catalog.Wrap(inner, nil, catalog.General))
	return m, fetchTabCmd(m.providerForActiveTab(), m.activeTab, m.tabReqGen)
}

func deliver(t *testing.T, m AppModel, cmd tea.Cmd) AppModel {
	t.Helper()
	for _, msg := range flatten(cmd()) {
		m = apply(t, m, msg)
	}
	return m
}

func TestNoKeyTipThatLandsOnAnimeShowsOnReturnToMovies(t *testing.T) {
	m, fetch := noKeyMovies(stubProvider{rows: oneRow("A")})
	m.switchTab(tabAnime)

	m = deliver(t, m, fetch)
	if m.notice != "" {
		t.Fatalf("notice on Anime = %q, want the tip held back", m.notice)
	}
	m.switchTab(tabMovies)
	if m.notice != catalog.Hint {
		t.Fatalf("notice back on Movies = %q, want the held tip", m.notice)
	}
}

func TestNoKeyTipWaitsThroughLiveTVAndShowsOnSeries(t *testing.T) {
	m, fetch := noKeyMovies(stubProvider{rows: oneRow("A")})
	m.switchTab(tabAnime)
	m = deliver(t, m, fetch)
	m.switchTab(tabLiveTV)
	if m.notice != "" {
		t.Fatalf("notice on Live TV = %q, want the tip held back", m.notice)
	}
	m.switchTab(tabSeries)
	if m.notice != catalog.Hint {
		t.Fatalf("notice on Series = %q, want the held tip", m.notice)
	}
}

func TestNoKeyTipSurvivesASearchSubmittedBeforeItLands(t *testing.T) {
	m, fetch := noKeyMovies(searchStub{stubProvider: stubProvider{rows: oneRow("A")}, found: oneRow("hit")})
	m, _ = submitSearch(t, m, "hit")

	m = deliver(t, m, fetch)
	if m.notice != catalog.Hint {
		t.Fatalf("notice = %q, want the tip shown on Movies after the search superseded its listing", m.notice)
	}
	if got := shownTitles(m); len(got) != 0 {
		t.Fatalf("rows = %v, the superseded listing must still be dropped", got)
	}
}

func TestNoKeyTipBesideAFailedListingSurvivesATabSwitch(t *testing.T) {
	m, fetch := noKeyMovies(stubProvider{err: assertErr("boom")})
	m.switchTab(tabAnime)

	m = deliver(t, m, fetch)
	if m.err != nil {
		t.Fatalf("err = %v, the superseded error must still be dropped", m.err)
	}
	m.switchTab(tabMovies)
	if m.notice != catalog.Hint {
		t.Fatalf("notice = %q, want the tip that came with the failed listing", m.notice)
	}
}

func TestNoKeyTipShowsOnlyOnce(t *testing.T) {
	m, fetch := noKeyMovies(stubProvider{rows: oneRow("A")})
	m = deliver(t, m, fetch)
	if m.notice != catalog.Hint {
		t.Fatalf("notice = %q, want the tip", m.notice)
	}

	m.switchTab(tabAnime)
	m.switchTab(tabMovies)
	if m.notice != "" {
		t.Fatalf("notice = %q after returning to Movies, the tip was already shown", m.notice)
	}
	m = apply(t, m, noticeMsg{text: catalog.Hint, tab: tabMovies, gen: m.tabReqGen})
	if m.notice != "" {
		t.Fatalf("notice = %q, a second tip must not show", m.notice)
	}
}

func TestStaleNoticeOtherThanTheTipIsNotHeld(t *testing.T) {
	m := browseModel(tabMovies, stubProvider{rows: []media.SearchResult{}})
	m.switchTab(tabAnime)
	m = apply(t, m, noticeMsg{text: "TMDB unavailable", tab: tabMovies, gen: 0})
	m.switchTab(tabMovies)
	if m.notice != "" {
		t.Fatalf("notice = %q, a stale notice other than the tip must be dropped", m.notice)
	}
}
