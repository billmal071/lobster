package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
	"lobster/internal/tui/downloads"
)

func downloadsTab(t *testing.T, mgr *dlmanager.Manager) tea.Model {
	t.Helper()
	m := AppModel{activeTab: tabDownloads, dlManager: mgr, downloadsModel: downloads.New(mgr.Store(), mgr), width: 120, height: 40}
	m.downloadsModel.SetFocused(true)
	updated, _ := m.Update(m.downloadsModel.Init()())
	return updated
}

func press(m tea.Model, key tea.KeyMsg) tea.Model {
	m, cmd := m.Update(key)
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	return m
}

var (
	backspace = tea.KeyMsg{Type: tea.KeyBackspace}
	retryKey  = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}
	cancelKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}
	down      = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")}
)

func TestRemoveThatFailsShowsItsErrorInTheStatusLine(t *testing.T) {
	if os.Getuid() == 0 || filepath.Separator == '\\' {
		t.Skip("needs POSIX permissions enforced")
	}
	mgr := newQueueOnlyManager(t)
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	id, err := mgr.Queue(&store.Download{Title: "Movie", MediaTitle: "Movie", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	staged := engine.StagingDir(out, engine.Job{Queue: mgr.Store().InstanceID(), ID: id})
	if err := os.MkdirAll(staged, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "download.part"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staged, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(staged, 0755) })

	m := press(downloadsTab(t, mgr), backspace)
	if view := m.View(); !strings.Contains(view, "removing staged data") {
		t.Fatalf("view after a failed Remove does not show the error:\n%s", view)
	}

	if err := os.Chmod(staged, 0755); err != nil {
		t.Fatal(err)
	}
	m = press(m, backspace)
	if view := m.View(); strings.Contains(view, "removing staged data") {
		t.Fatalf("error still shown after Remove succeeded:\n%s", view)
	}
}

func TestRetryRefusedForAnOwnedDestinationShowsWhy(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	out := filepath.Join(t.TempDir(), "Movie.mkv")
	a, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: out})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Store().UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Queue(&store.Download{Title: "B", MediaTitle: "B", MediaType: "movie", OutputPath: out}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Store().UpdateStatus(a, "failed", "cancelled by user"); err != nil {
		t.Fatal(err)
	}

	m, _ := downloadsTab(t, mgr).Update(downloadQueuedMsg{title: "B"})
	list, err := mgr.Store().ListDownloads()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.ID == a {
			break
		}
		m = press(m, down)
	}
	m = press(m, retryKey)
	if view := m.View(); !strings.Contains(view, "already in the download queue") {
		t.Fatalf("view after a refused Retry does not say why:\n%s", view)
	}
}

func TestCancelOfACompletedDownloadShowsWhyNothingChanged(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	a, err := mgr.Queue(&store.Download{Title: "A", MediaTitle: "A", MediaType: "movie", OutputPath: filepath.Join(t.TempDir(), "Movie.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Store().UpdateStatus(a, "completed", ""); err != nil {
		t.Fatal(err)
	}

	m := press(downloadsTab(t, mgr), cancelKey)
	if view := m.View(); !strings.Contains(view, "not active") {
		t.Fatalf("view after cancelling a completed download does not say why:\n%s", view)
	}
}
