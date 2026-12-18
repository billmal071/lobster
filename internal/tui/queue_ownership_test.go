package tui

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/config"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
)

func newQueueOnlyManager(t *testing.T) *dlmanager.Manager {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return dlmanager.New(s, &engine.HTTPEngine{}, &engine.HLSEngine{Store: s}, 1, 0)
}

func episode(dir, label string) *store.Download {
	return &store.Download{Title: label, MediaTitle: "Show", MediaType: "tv", OutputPath: filepath.Join(dir, label+".mkv")}
}

func TestQueueSeasonSkipsOwnedEpisodesAndQueuesTheRest(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	dir := t.TempDir()
	if _, err := mgr.Queue(episode(dir, "E02")); err != nil {
		t.Fatal(err)
	}

	msg := queueSeasonCmd(mgr, []*store.Download{episode(dir, "E01"), episode(dir, "E02"), episode(dir, "E03")})()
	batch, ok := msg.(downloadBatchQueuedMsg)
	if !ok {
		t.Fatalf("msg = %#v, want downloadBatchQueuedMsg", msg)
	}
	if batch.count != 2 || len(batch.skipped) != 1 || !errors.Is(batch.skipped[0], store.ErrDestinationOwned) {
		t.Fatalf("batch = %+v, want 2 queued and E02 skipped as owned", batch)
	}
	list, _ := mgr.Store().ListDownloads()
	if len(list) != 3 {
		t.Fatalf("queue has %d downloads, want E02 once plus E01 and E03", len(list))
	}

	m := AppModel{activeTab: tabDownloads}
	updated, _ := m.Update(batch)
	toast := updated.(AppModel).toast
	if !strings.Contains(toast, "Queued 2 episodes") || !strings.Contains(toast, "skipped 1") || !strings.Contains(toast, "already in the download queue") {
		t.Fatalf("toast = %q", toast)
	}
}

func TestQueueSeasonReportsAnErrorWhenNothingQueued(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	dir := t.TempDir()
	if _, err := mgr.Queue(episode(dir, "E01")); err != nil {
		t.Fatal(err)
	}
	msg := queueSeasonCmd(mgr, []*store.Download{episode(dir, "E01")})()
	e, ok := msg.(errMsg)
	if !ok || !errors.Is(e.err, store.ErrDestinationOwned) {
		t.Fatalf("msg = %#v, want errMsg with ErrDestinationOwned", msg)
	}
}

func TestRefusedQueueAfterASuccessfulOneShowsTheRefusal(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	d := episode(t.TempDir(), "Movie")
	var m tea.Model = AppModel{activeTab: tabDownloads, width: 120, height: 40}
	id, err := mgr.Queue(d)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = m.Update(downloadQueuedMsg{downloadID: id, title: "Movie"})
	if !strings.Contains(m.View(), "Queued: Movie") {
		t.Fatal("first queue shows no confirmation")
	}

	_, err = mgr.Queue(episode(filepath.Dir(d.OutputPath), "Movie"))
	if !errors.Is(err, store.ErrDestinationOwned) {
		t.Fatalf("second Queue = %v, want ErrDestinationOwned", err)
	}
	m, _ = m.Update(errMsg{err})
	if view := m.View(); !strings.Contains(view, "already in the download queue") {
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
		dlManager:   newQueueOnlyManager(t),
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
