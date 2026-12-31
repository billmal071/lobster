package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/subtitle"
)

type subtitleRecordingPlayer struct {
	stubPlayerImpl
	played  []media.Subtitle
	subLang string
	setLang bool
}

func (p *subtitleRecordingPlayer) Play(s *media.Stream, title string, pos float64, files []string) (player.PlayResult, error) {
	p.played = s.Subtitles
	return p.stubPlayerImpl.Play(s, title, pos, files)
}

func (p *subtitleRecordingPlayer) SetSubtitleLanguage(pref string) {
	p.subLang, p.setLang = pref, true
}

func vidzee127(t *testing.T) []media.Subtitle {
	t.Helper()
	raw, err := os.ReadFile("../internal/subtitle/testdata/vidzee_127.json")
	if err != nil {
		t.Fatal(err)
	}
	var subs []media.Subtitle
	if err := json.Unmarshal(raw, &subs); err != nil {
		t.Fatal(err)
	}
	return subs
}

func subtitleHarness(t *testing.T, rec *subtitleRecordingPlayer, noSubs bool) {
	t.Helper()
	playStreamHarness(t, rec)
	cfg.SubsLanguage = "english"
	flagNoSubs = noSubs

	prevDL, prevExt := subtitleDownload, externalSubs
	subtitleDownload = func(*subtitle.TempDir, media.Subtitle, int, int) (string, error) {
		return "", errors.New("subtitle download returned status 403")
	}
	externalSubs = func(string, int, int) ([]media.Subtitle, []subSourceOutcome) { return nil, nil }
	t.Cleanup(func() { subtitleDownload, externalSubs = prevDL, prevExt })
}

func assertOnlyEnglish(t *testing.T, got []media.Subtitle) {
	t.Helper()
	if len(got) != subtitle.MaxPlayerSubtitles {
		t.Fatalf("player was handed %d subtitles, want %d", len(got), subtitle.MaxPlayerSubtitles)
	}
	for _, s := range got {
		if s.Language != "English" || !strings.Contains(s.URL, "/english") {
			t.Errorf("player was handed a non-English subtitle: %+v", s)
		}
	}
}

func TestPlayStreamHandsPlayerOnlyPreferredLanguageWhenDownloadsFail(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, false)

	all := vidzee127(t)
	stream := &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: all}
	sel := media.SearchResult{ID: "tv/x", Title: "X", Type: media.TV}
	if err := playStream(stream, "X", sel, 1, 2); err != nil {
		t.Fatalf("playStream: %v", err)
	}

	assertOnlyEnglish(t, rec.played)
	if len(stream.Subtitles) != 127 {
		t.Errorf("playStream changed the provider's stream: %d subtitles left", len(stream.Subtitles))
	}
	if !rec.setLang || rec.subLang != "english" {
		t.Errorf("subtitle language set = %v %q, want english", rec.setLang, rec.subLang)
	}
}

func TestPlayStreamNoSubsHandsPlayerNoSubtitles(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, true)

	stream := &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: vidzee127(t)}
	sel := media.SearchResult{ID: "tv/x", Title: "X", Type: media.TV}
	if err := playStream(stream, "X", sel, 1, 2); err != nil {
		t.Fatalf("playStream: %v", err)
	}

	if len(rec.played) != 0 {
		t.Errorf("--no-subs still handed the player %d subtitles", len(rec.played))
	}
	if rec.setLang {
		t.Errorf("--no-subs still set subtitle language %q", rec.subLang)
	}
}

func TestPlayCurrentEpisodeHandsPlayerOnlyPreferredLanguageWhenDownloadsFail(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, false)

	prov := &stubStreamProvider{stream: &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: vidzee127(t)}}
	if err := playCurrentEpisode(sessionForTest(prov)); err != nil {
		t.Fatalf("playCurrentEpisode: %v", err)
	}

	assertOnlyEnglish(t, rec.played)
	if !rec.setLang || rec.subLang != "english" {
		t.Errorf("subtitle language set = %v %q, want english", rec.setLang, rec.subLang)
	}
}

func TestPlayCurrentEpisodeNoSubsHandsPlayerNoSubtitles(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, true)

	prov := &stubStreamProvider{stream: &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: vidzee127(t)}}
	if err := playCurrentEpisode(sessionForTest(prov)); err != nil {
		t.Fatalf("playCurrentEpisode: %v", err)
	}

	if len(rec.played) != 0 {
		t.Errorf("--no-subs still handed the player %d subtitles", len(rec.played))
	}
	if rec.setLang {
		t.Errorf("--no-subs still set subtitle language %q", rec.subLang)
	}
}

func tracksForOtherEpisodesFirst(episode int) []media.Subtitle {
	var subs []media.Subtitle
	for i := 1; i <= subtitle.MaxPlayerSubtitles; i++ {
		subs = append(subs, media.Subtitle{Language: "English", URL: fmt.Sprintf("https://subs.example/show.S01E09.en-%d.vtt", i)})
	}
	return append(subs, media.Subtitle{Language: "English", URL: fmt.Sprintf("https://subs.example/show.S01E%02d.en.vtt", episode)})
}

func assertOnlyEpisode(t *testing.T, got []media.Subtitle, episode int) {
	t.Helper()
	want := fmt.Sprintf("S01E%02d", episode)
	if len(got) != 1 || !strings.Contains(got[0].URL, want) {
		t.Errorf("player was handed %+v, want only the %s track", got, want)
	}
}

func TestPlayStreamHandsPlayerOnlyTracksForThePlayingEpisode(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, false)

	stream := &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: tracksForOtherEpisodesFirst(2)}
	sel := media.SearchResult{ID: "tv/x", Title: "X", Type: media.TV}
	if err := playStream(stream, "X", sel, 1, 2); err != nil {
		t.Fatalf("playStream: %v", err)
	}

	assertOnlyEpisode(t, rec.played, 2)
}

func TestPlayCurrentEpisodeHandsPlayerOnlyTracksForThePlayingEpisode(t *testing.T) {
	rec := &subtitleRecordingPlayer{}
	subtitleHarness(t, rec, false)

	prov := &stubStreamProvider{stream: &media.Stream{URL: "http://127.0.0.1:1/x.m3u8", Subtitles: tracksForOtherEpisodesFirst(3)}}
	if err := playCurrentEpisode(sessionForTest(prov)); err != nil {
		t.Fatalf("playCurrentEpisode: %v", err)
	}

	assertOnlyEpisode(t, rec.played, 3)
}
