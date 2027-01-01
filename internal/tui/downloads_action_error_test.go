package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/config"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
	"lobster/internal/tui/downloads"
)

func newIdleManager(t *testing.T) *dlmanager.Manager {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return dlmanager.New(s, nil, nil, 1, 0)
}

func queueDownload(t *testing.T, mgr *dlmanager.Manager, title string) int {
	t.Helper()
	id, err := mgr.Queue(&store.Download{Title: title, MediaTitle: title, MediaType: "movie", OutputPath: filepath.Join(t.TempDir(), title+".mkv")})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func downloadsTab(t *testing.T, mgr *dlmanager.Manager) tea.Model {
	t.Helper()
	m := AppModel{
		activeTab:      tabDownloads,
		dlManager:      mgr,
		downloadsModel: downloads.New(mgr.Store(), mgr),
		list:           list.New(nil, list.NewDefaultDelegate(), 0, 0),
		width:          120,
		height:         40,
	}
	m.downloadsModel.SetFocused(true)
	updated, _ := m.Update(m.downloadsModel.Init()())
	return updated
}

func press(m tea.Model, key string) tea.Model {
	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	if key == "backspace" {
		msg = tea.KeyMsg{Type: tea.KeyBackspace}
	}
	m, cmd := m.Update(msg)
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	return m
}

func vanish(t *testing.T, mgr *dlmanager.Manager, id int) string {
	t.Helper()
	if err := mgr.Store().DeleteDownload(id); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("download %d not found", id)
}

func TestRefusedDownloadActionShowsItsErrorInTheStatusLine(t *testing.T) {
	for _, tc := range []struct {
		name, key, status string
	}{
		{"pause", "p", "queued"},
		{"resume", "p", "paused"},
		{"cancel", "x", "queued"},
		{"retry", "r", "failed"},
		{"remove", "backspace", "queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := newIdleManager(t)
			id := queueDownload(t, mgr, "Movie")
			if err := mgr.Store().UpdateStatus(id, tc.status, ""); err != nil {
				t.Fatal(err)
			}
			m := downloadsTab(t, mgr)
			want := vanish(t, mgr, id)

			m = press(m, tc.key)
			if view := m.View(); !strings.Contains(view, want) {
				t.Fatalf("view after a refused %s does not show %q:\n%s", tc.name, want, view)
			}
		})
	}
}

func TestSuccessfulDownloadActionClearsTheActionError(t *testing.T) {
	mgr := newIdleManager(t)
	queueDownload(t, mgr, "A")
	queueDownload(t, mgr, "B")
	m := downloadsTab(t, mgr)
	shown, err := mgr.Store().ListDownloads()
	if err != nil {
		t.Fatal(err)
	}
	want := vanish(t, mgr, shown[0].ID)

	m = press(m, "backspace")
	if !strings.Contains(m.View(), want) {
		t.Fatalf("refused Remove shows no error:\n%s", m.View())
	}
	m = press(m, "backspace")
	if view := m.View(); strings.Contains(view, want) {
		t.Fatalf("error still shown after Remove succeeded:\n%s", view)
	}
}

func TestBrowseResponseKeepsTheDownloadActionError(t *testing.T) {
	mgr := newIdleManager(t)
	a := queueDownload(t, mgr, "A")
	m := downloadsTab(t, mgr)
	want := vanish(t, mgr, a)
	m = press(m, "backspace")

	m, _ = m.Update(resultsFetchedMsg(nil))
	m, _ = m.Update(detailFetchedMsg{id: "x"})
	if view := m.View(); !strings.Contains(view, want) {
		t.Fatalf("a late browse response hid the download action error %q:\n%s", want, view)
	}
}

func TestDownloadActionErrorReplacesAToast(t *testing.T) {
	mgr := newIdleManager(t)
	a := queueDownload(t, mgr, "A")
	m := downloadsTab(t, mgr)
	m, _ = m.Update(downloadQueuedMsg{downloadID: a, title: "A"})
	if !strings.Contains(m.View(), "Queued: A") {
		t.Fatal("queue shows no confirmation")
	}
	want := vanish(t, mgr, a)

	m = press(m, "backspace")
	if view := m.View(); !strings.Contains(view, want) {
		t.Fatalf("toast hid the download action error %q:\n%s", want, view)
	}
}

func TestDownloadActionErrorIsNotShownInBrowseTabs(t *testing.T) {
	mgr := newIdleManager(t)
	a := queueDownload(t, mgr, "A")
	m := downloadsTab(t, mgr)
	want := vanish(t, mgr, a)
	m, remove := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	m, _ = m.Update(remove())
	if view := m.View(); strings.Contains(view, want) {
		t.Fatalf("browse tab shows the download action error:\n%s", view)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")})
	if view := m.View(); strings.Contains(view, want) {
		t.Fatalf("download action error survived leaving and reopening the tab:\n%s", view)
	}
}

func TestRefusedQueueAfterASuccessfulOneShowsTheRefusal(t *testing.T) {
	var m tea.Model = AppModel{activeTab: tabMovies, list: list.New(nil, list.NewDefaultDelegate(), 0, 0), width: 120, height: 40}
	m, _ = m.Update(downloadQueuedMsg{downloadID: 1, title: "Movie"})
	if !strings.Contains(m.View(), "Queued: Movie") {
		t.Fatal("first queue shows no confirmation")
	}

	m, _ = m.Update(errMsg{errors.New("queue refused Movie")})
	if view := m.View(); !strings.Contains(view, "queue refused Movie") {
		t.Fatalf("view after the refusal does not show it:\n%s", view)
	}
}

func TestDownloadDirErrorAfterASuccessfulQueueShowsTheError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("home lookup reads USERPROFILE on Windows")
	}
	t.Setenv("HOME", "")
	var m tea.Model = AppModel{
		activeTab:   tabSeries,
		dlManager:   newIdleManager(t),
		currentItem: &media.SearchResult{Title: "Show", Type: media.TV},
		config:      &config.Config{DownloadDir: "~/Videos"},
		toast:       "Queued: Movie",
		list:        list.New(nil, list.NewDefaultDelegate(), 0, 0),
		width:       120,
		height:      40,
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	if view := m.View(); !strings.Contains(view, "expanding home dir") {
		t.Fatalf("view after the download dir failed does not show it:\n%s", view)
	}
}

func TestDownloadActionErrorAfterLeavingTheTabKeepsTheBrowseToast(t *testing.T) {
	mgr := newIdleManager(t)
	a := queueDownload(t, mgr, "A")
	m := downloadsTab(t, mgr)
	vanish(t, mgr, a)
	m, remove := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	m, _ = m.Update(downloadQueuedMsg{downloadID: 2, title: "Movie"})
	m, _ = m.Update(remove())
	if view := m.View(); !strings.Contains(view, "Queued: Movie") {
		t.Fatalf("a download action failing in the background cleared the browse toast:\n%s", view)
	}
}

func TestLateQueueConfirmationKeepsTheDownloadActionError(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  tea.Msg
	}{
		{"single", downloadQueuedMsg{downloadID: 9, title: "Movie"}},
		{"season", downloadBatchQueuedMsg{count: 3, title: "Show"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := newIdleManager(t)
			a := queueDownload(t, mgr, "A")
			m := downloadsTab(t, mgr)
			want := vanish(t, mgr, a)
			m = press(m, "backspace")

			m, _ = m.Update(tc.msg)
			if view := m.View(); !strings.Contains(view, want) {
				t.Fatalf("a late queue confirmation hid the download action error %q:\n%s", want, view)
			}
		})
	}
}

func TestPauseOnAFinishedRowKeepsTheDownloadActionError(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			mgr := newIdleManager(t)
			queueDownload(t, mgr, "A")
			queueDownload(t, mgr, "B")
			m := downloadsTab(t, mgr)
			shown, err := mgr.Store().ListDownloads()
			if err != nil {
				t.Fatal(err)
			}
			if err := mgr.Store().UpdateStatus(shown[1].ID, status, ""); err != nil {
				t.Fatal(err)
			}
			want := vanish(t, mgr, shown[0].ID)
			m = press(m, "backspace")

			if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")}); cmd != nil {
				t.Fatalf("pause on a %s row returned a command", status)
			}
			m = press(m, "p")
			if view := m.View(); !strings.Contains(view, want) {
				t.Fatalf("pause on a %s row cleared the download action error %q:\n%s", status, want, view)
			}
		})
	}
}

func TestDownloadActionResultFromAnEarlierVisitShowsNoError(t *testing.T) {
	mgr := newIdleManager(t)
	a := queueDownload(t, mgr, "A")
	m := downloadsTab(t, mgr)
	stale := vanish(t, mgr, a)
	m, remove := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")})
	m, _ = m.Update(remove())
	if view := m.View(); strings.Contains(view, stale) {
		t.Fatalf("a result from an earlier Downloads visit brought back its error %q:\n%s", stale, view)
	}

	b := queueDownload(t, mgr, "B")
	m, _ = m.Update(m.(AppModel).downloadsModel.Init()())
	current := vanish(t, mgr, b)
	m = press(m, "backspace")
	if view := m.View(); !strings.Contains(view, current) {
		t.Fatalf("a result from the current visit does not show its error %q:\n%s", current, view)
	}
}
