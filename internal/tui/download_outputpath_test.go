package tui

import (
	"path/filepath"
	"testing"

	"lobster/internal/config"
	"lobster/internal/dlmanager"
	"lobster/internal/dlmanager/store"
	"lobster/internal/media"
)

func absTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newQueueOnlyManager(t *testing.T) *dlmanager.Manager {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return dlmanager.New(s, nil, nil, 0, 0)
}

func queuedPaths(t *testing.T, mgr *dlmanager.Manager) map[int]string {
	t.Helper()
	dls, err := mgr.Store().ListDownloads()
	if err != nil {
		t.Fatalf("listing downloads: %v", err)
	}
	paths := make(map[int]string, len(dls))
	for _, d := range dls {
		paths[d.Episode] = d.OutputPath
	}
	return paths
}

func TestQueueCurrentDownloadUsesSafeMoviePath(t *testing.T) {
	dir := absTempDir(t)
	mgr := newQueueOnlyManager(t)
	cfg := config.Default()
	cfg.DownloadDir = dir
	item := media.SearchResult{ID: "m/1", Title: "../../escape", Year: "2021", Type: media.Movie}
	m := &AppModel{config: cfg, dlManager: mgr, currentItem: &item}

	m.queueCurrentDownload()()

	paths := queuedPaths(t, mgr)
	if want := dlmanager.MovieOutputPath(dir, item.Title, item.Year); len(paths) != 1 || paths[0] != want {
		t.Fatalf("queued %v, want [%q]", paths, want)
	}
	if filepath.Dir(paths[0]) != dir {
		t.Errorf("%q is not directly in %q", paths[0], dir)
	}
}

func TestQueueEpisodesUsesSafeEpisodePaths(t *testing.T) {
	dir := absTempDir(t)
	mgr := newQueueOnlyManager(t)
	d := &downloadDialog{
		item:      media.SearchResult{ID: "tv/1", Title: "../../escape", Year: "2024", Type: media.TV},
		manager:   mgr,
		outputDir: dir,
		seasons:   []media.Season{{ID: "1", Number: 1}},
	}
	eps := []media.Episode{{ID: "e1", Number: 1, Title: "a/../../b"}, {ID: "e2", Number: 2}}

	d.queueEpisodes(eps)()

	paths := queuedPaths(t, mgr)
	if len(paths) != 2 {
		t.Fatalf("queued %d downloads, want 2", len(paths))
	}
	for _, ep := range eps {
		if want := dlmanager.EpisodeOutputPath(dir, d.item.Title, d.item.Year, 1, ep.Number, ep.Title); paths[ep.Number] != want {
			t.Errorf("episode %d queued at %q, want %q", ep.Number, paths[ep.Number], want)
		}
	}
}
