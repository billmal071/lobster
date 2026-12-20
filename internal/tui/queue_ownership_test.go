package tui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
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
	e, ok := msg.(queueErrMsg)
	if !ok || !errors.Is(e.err, store.ErrDestinationOwned) {
		t.Fatalf("msg = %#v, want queueErrMsg with ErrDestinationOwned", msg)
	}
}

func TestAllRefusedSeasonReplacesTheEarlierQueuedToast(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	dir := t.TempDir()
	season := func() []*store.Download { return []*store.Download{episode(dir, "E01"), episode(dir, "E02")} }

	var m tea.Model = AppModel{activeTab: tabDownloads}
	m, _ = m.Update(queueSeasonCmd(mgr, season())())
	if !strings.Contains(m.(AppModel).toast, "Queued 2 episodes") {
		t.Fatalf("first toast = %q", m.(AppModel).toast)
	}

	m, _ = m.Update(queueSeasonCmd(mgr, season())())
	got := m.(AppModel)
	if got.toast != "" || !errors.Is(got.queueErr, store.ErrDestinationOwned) {
		t.Fatalf("toast = %q, queueErr = %v; want the refusal shown instead of the earlier toast", got.toast, got.queueErr)
	}
}

func TestQueueSeasonReportsTheSkippedCountWhenEveryEpisodeIsRefused(t *testing.T) {
	mgr := newQueueOnlyManager(t)
	dir := t.TempDir()
	for _, label := range []string{"E01", "E02"} {
		if _, err := mgr.Queue(episode(dir, label)); err != nil {
			t.Fatal(err)
		}
	}
	msg := queueSeasonCmd(mgr, []*store.Download{episode(dir, "E01"), episode(dir, "E02")})()
	e, ok := msg.(queueErrMsg)
	if !ok || !errors.Is(e.err, store.ErrDestinationOwned) || !strings.Contains(e.err.Error(), "skipped 2") {
		t.Fatalf("msg = %#v, want queueErrMsg reporting 2 skipped with ErrDestinationOwned", msg)
	}
}
