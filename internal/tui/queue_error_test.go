package tui

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/config"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
)

const refusedQueue = "database is closed"

func refusingManager(t *testing.T) *dlmanager.Manager {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dlmanager.New(s, nil, nil, 1, 0)
}

func browseTab() AppModel {
	return AppModel{
		activeTab: tabMovies,
		list:      list.New(nil, list.NewDefaultDelegate(), 80, 30),
		width:     120,
		height:    40,
	}
}

func withResults(m tea.Model, titles ...string) tea.Model {
	results := make([]media.SearchResult, len(titles))
	for i, title := range titles {
		results[i] = media.SearchResult{ID: title, Title: title, Type: media.Movie}
	}
	m, _ = m.Update(resultsFetchedMsg(results))
	return m
}

func refuseQueue(t *testing.T, m tea.Model) tea.Model {
	t.Helper()
	msg := queueDownloadCmd(refusingManager(t), &store.Download{Title: "Movie", MediaTitle: "Movie", MediaType: "movie", OutputPath: "/tmp/Movie.mkv"})()
	m, _ = m.Update(msg)
	if view := m.View(); !strings.Contains(view, refusedQueue) {
		t.Fatalf("view after the refused queue does not show it:\n%s", view)
	}
	return m
}

func TestQueueErrorSurvivesLateDetailAndResultsResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  tea.Msg
	}{
		{"detail", detailFetchedMsg{id: "late"}},
		{"results", resultsFetchedMsg(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := refuseQueue(t, browseTab())
			m, _ = m.Update(tc.msg)
			if view := m.View(); !strings.Contains(view, refusedQueue) {
				t.Fatalf("a late %s response cleared the queue error:\n%s", tc.name, view)
			}
		})
	}
}

func TestLateFetchFailureDoesNotReplaceAQueueError(t *testing.T) {
	m := refuseQueue(t, browseTab())
	m, _ = m.Update(errMsg{errors.New("details failed")})
	if view := m.View(); !strings.Contains(view, refusedQueue) {
		t.Fatalf("a late fetch failure replaced the queue error:\n%s", view)
	}
}

func TestQueueErrorDoesNotReportTheDetailsAsFailed(t *testing.T) {
	m := withResults(browseTab(), "A")
	m = refuseQueue(t, m)
	if view := m.View(); strings.Contains(view, "Failed to load details") {
		t.Fatalf("a queue error is reported as a details failure:\n%s", view)
	}
}

func TestSubmittingASearchClearsTheQueueError(t *testing.T) {
	m := refuseQueue(t, browseTab())
	am := m.(AppModel)
	am.isSearching = true
	am.searchInput.SetValue("dune")
	m, _ = am.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if view := m.View(); strings.Contains(view, refusedQueue) {
		t.Fatalf("queue error still shown after submitting a search:\n%s", view)
	}
}

func TestQueueErrorIsClearedByMovingTheCursor(t *testing.T) {
	m := withResults(browseTab(), "A", "B")
	m = refuseQueue(t, m)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.(AppModel).currentItem.ID != "B" {
		t.Fatalf("cursor did not move: current item %q", m.(AppModel).currentItem.ID)
	}
	if view := m.View(); strings.Contains(view, refusedQueue) {
		t.Fatalf("queue error still shown after moving the cursor:\n%s", view)
	}
}

func TestQueueErrorIsClearedBySwitchingTab(t *testing.T) {
	m := refuseQueue(t, browseTab())
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if view := m.View(); strings.Contains(view, refusedQueue) {
		t.Fatalf("queue error still shown after switching tab:\n%s", view)
	}
}

func TestQueueErrorIsClearedByALaterSuccessfulQueue(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  tea.Msg
	}{
		{"single", downloadQueuedMsg{downloadID: 1, title: "Other"}},
		{"season", downloadBatchQueuedMsg{count: 2, title: "Show"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := refuseQueue(t, browseTab())
			m, _ = m.Update(tc.msg)
			m, _ = m.Update(errMsg{errors.New("details failed")})
			if view := m.View(); strings.Contains(view, refusedQueue) || !strings.Contains(view, "details failed") {
				t.Fatalf("want the later fetch failure, not the queue error a successful queue replaced:\n%s", view)
			}
		})
	}
}

func TestFetchErrorIsStillClearedByALaterDetailResponse(t *testing.T) {
	var m tea.Model = browseTab()
	m, _ = m.Update(errMsg{errors.New("trending failed")})
	m, _ = m.Update(detailFetchedMsg{id: "x"})
	if view := m.View(); strings.Contains(view, "trending failed") {
		t.Fatalf("a fetch error survived the next detail response:\n%s", view)
	}
}

func TestDownloadDirErrorOnDSurvivesALateDetailResponseUntilTheCursorMoves(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("home lookup reads USERPROFILE on Windows")
	}
	t.Setenv("HOME", "")
	for _, kind := range []media.MediaType{media.TV, media.Movie} {
		t.Run(kind.String(), func(t *testing.T) {
			am := browseTab()
			am.dlManager = refusingManager(t)
			am.config = &config.Config{DownloadDir: "~/Videos"}
			var m tea.Model = am
			m = withResults(m, "A", "B")
			am = m.(AppModel)
			am.results[0].Type = kind
			am.currentItem = &am.results[0]

			m, cmd := am.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
			if cmd != nil {
				m, _ = m.Update(cmd())
			}
			m, _ = m.Update(detailFetchedMsg{id: "A"})
			if view := m.View(); !strings.Contains(view, "expanding home dir") {
				t.Fatalf("download dir error did not survive a late detail response:\n%s", view)
			}

			m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
			if view := m.View(); strings.Contains(view, "expanding home dir") {
				t.Fatalf("download dir error still shown after moving the cursor:\n%s", view)
			}
		})
	}
}

func TestRefusedSeasonQueueSurvivesALateDetailResponse(t *testing.T) {
	var m tea.Model = browseTab()
	m, _ = m.Update(queueSeasonCmd(refusingManager(t), []*store.Download{{Title: "E01", MediaTitle: "Show", MediaType: "tv", OutputPath: "/tmp/E01.mkv"}})())
	m, _ = m.Update(detailFetchedMsg{id: "late"})
	if view := m.View(); !strings.Contains(view, refusedQueue) {
		t.Fatalf("a late detail response cleared the season queue error:\n%s", view)
	}
}
