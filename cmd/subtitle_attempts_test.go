package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/subtitle"
)

type subtitleFilesPlayer struct {
	stubPlayerImpl
	files []string
}

func (p *subtitleFilesPlayer) Play(s *media.Stream, title string, pos float64, files []string) (player.PlayResult, error) {
	p.files = files
	return p.stubPlayerImpl.Play(s, title, pos, files)
}

func englishTracks(n int) []media.Subtitle {
	subs := make([]media.Subtitle, n)
	for i := range subs {
		subs[i] = media.Subtitle{Language: "English", Label: "English", URL: fmt.Sprintf("https://x.invalid/%d/english.vtt", i)}
	}
	return subs
}

func failingFirstDownloads(t *testing.T, failures int) *[]string {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "Videos"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	prevDL, prevExt := subtitleDownload, externalSubs
	t.Cleanup(func() { subtitleDownload, externalSubs = prevDL, prevExt })
	externalSubs = func(string, int, int) ([]media.Subtitle, []subSourceOutcome) { return nil, nil }

	var tried []string
	subtitleDownload = func(td *subtitle.TempDir, sub media.Subtitle, _, _ int) (string, error) {
		tried = append(tried, sub.URL)
		if len(tried) <= failures {
			return "", errors.New("subtitle download returned status 404")
		}
		path := filepath.Join(td.Path(), fmt.Sprintf("%d.vtt", len(tried)))
		return path, os.WriteFile(path, []byte("WEBVTT\n"), 0o600)
	}
	return &tried
}

type stagingRun struct{ tried, staged []string }

func stagedByBothFunnels(t *testing.T, failures int) map[string]stagingRun {
	t.Helper()
	out := make(map[string]stagingRun)

	t.Run("playStream", func(t *testing.T) {
		rec := &subtitleFilesPlayer{}
		playStreamHarness(t, rec)
		cfg.SubsLanguage = "english"
		flagNoSubs = false
		tried := failingFirstDownloads(t, failures)
		stream := &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: englishTracks(10)}
		sel := media.SearchResult{ID: "movie/x", Title: "X", Type: media.Movie}
		if err := playStream(stream, "X", sel, 0, 0); err != nil {
			t.Fatalf("playStream: %v", err)
		}
		out["playStream"] = stagingRun{*tried, rec.files}
	})

	t.Run("resolveSubtitles", func(t *testing.T) {
		playStreamHarness(t, &stubPlayerImpl{})
		cfg.SubsLanguage = "english"
		flagNoSubs = false
		tried := failingFirstDownloads(t, failures)
		stream := &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: englishTracks(10)}
		files, cleanup := resolveSubtitles(stream, "X", 0, 0)
		defer cleanup()
		out["resolveSubtitles"] = stagingRun{*tried, files}
	})
	return out
}

func TestSubtitleStagingTriesPastFailedDownloads(t *testing.T) {
	for funnel, got := range stagedByBothFunnels(t, 3) {
		if len(got.staged) != 3 {
			t.Errorf("%s staged %v, want 3 files after the first 3 downloads failed", funnel, got.staged)
		}
		if len(got.tried) != 6 || got.tried[3] != "https://x.invalid/3/english.vtt" {
			t.Errorf("%s tried %v, want tracks 0-5 in order", funnel, got.tried)
		}
	}
}

func TestSubtitleStagingStopsAfterSixAttempts(t *testing.T) {
	for funnel, got := range stagedByBothFunnels(t, 7) {
		if len(got.tried) != 6 {
			t.Errorf("%s made %d download attempts, want 6", funnel, len(got.tried))
		}
		if len(got.staged) != 0 {
			t.Errorf("%s staged %v, want none", funnel, got.staged)
		}
	}
}

func TestSubtitleStagingStopsAtThreeFiles(t *testing.T) {
	for funnel, got := range stagedByBothFunnels(t, 0) {
		if len(got.tried) != 3 || len(got.staged) != 3 {
			t.Errorf("%s tried %d and staged %v, want 3 of each", funnel, len(got.tried), got.staged)
		}
	}
}
