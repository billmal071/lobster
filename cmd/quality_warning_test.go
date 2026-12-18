package cmd

import (
	"encoding/json"
	"testing"

	"lobster/internal/config"
	"lobster/internal/media"
	"lobster/internal/playlist"
)

func TestQualityWarningComparesTheRequestWithWhatPlays(t *testing.T) {
	cases := []struct {
		requested, reported, want string
	}{
		{"1080", "1080", ""},
		{"1080", "1080p", ""},
		{"720", "1080p", ""},
		{"1080", "720", "requested 1080p, this source only has 720p"},
		{"1080", "480p", "requested 1080p, this source only has 480p"},
		{"1080", "", "requested 1080p, this source does not report its resolution"},
		{"1080", "SD", "requested 1080p, this source does not report its resolution"},
		{"1080", "auto", "requested 1080p, this source does not report its resolution"},
		{"best", "480", ""},
		{"best", "", ""},
		{"", "480", ""},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := qualityWarning(tc.requested, tc.reported); got != tc.want {
			t.Errorf("qualityWarning(%q, %q) = %q, want %q", tc.requested, tc.reported, got, tc.want)
		}
	}
}

func TestRequestedQualityIsOnlyAnExplicitChoice(t *testing.T) {
	saveFlagGlobals(t)
	prev := cfg
	t.Cleanup(func() { cfg = prev })

	cases := []struct {
		name       string
		flag       string
		qualitySet bool
		want       string
	}{
		{"built-in default", "", false, ""},
		{"config file", "", true, "1080"},
		{"flag", "1080", false, "1080"},
	}
	for _, tc := range cases {
		flagQuality = tc.flag
		cfg = &config.Config{Quality: "1080", QualitySet: tc.qualitySet}
		if got := requestedQuality(); got != tc.want {
			t.Errorf("%s: requestedQuality() = %q, want %q", tc.name, got, tc.want)
		}
	}
	cfg = nil
	if got := requestedQuality(); got != "" {
		t.Errorf("nil config: requestedQuality() = %q, want empty", got)
	}
}

type streamJSONOutput struct {
	Quality        string  `json:"quality"`
	QualityWarning *string `json:"quality_warning"`
}

func decodeStreamJSON(t *testing.T, raw string) streamJSONOutput {
	t.Helper()
	var out streamJSONOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("--json output is not valid JSON: %v (%q)", err, raw)
	}
	return out
}

func TestResolveAndPlayJSONReportsTheSourcesQualityAndWarns(t *testing.T) {
	cases := []struct {
		name, flag, reported string
		wantWarning          string
	}{
		{"source below the request", "1080", "480", "requested 1080p, this source only has 480p"},
		{"source of unknown height", "1080", "", "requested 1080p, this source does not report its resolution"},
		{"request met", "1080", "1080", ""},
		{"best", "best", "480", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			playStreamHarness(t, &recordingPlayer{})
			saveFlagGlobals(t)
			cfg.Quality = tc.flag
			flagQuality = tc.flag
			flagJSON = true
			warned := captureWarnings(t)
			read := captureStdout(t)

			stub := &scraperStreamStub{stream: &media.Stream{URL: "http://127.0.0.1:1/s.m3u8", Quality: tc.reported}}
			sel := media.SearchResult{ID: "x/1", Title: "Film", Type: media.Movie}
			if err := resolveAndPlay(stub, sel, 0, 0); err != nil {
				t.Fatalf("resolveAndPlay: %v", err)
			}
			out := decodeStreamJSON(t, read())
			if out.Quality != tc.reported {
				t.Fatalf("quality = %q, want the source's %q", out.Quality, tc.reported)
			}
			assertQualityWarning(t, out, *warned, tc.wantWarning)
		})
	}
}

func assertQualityWarning(t *testing.T, out streamJSONOutput, warned []string, want string) {
	t.Helper()
	if want == "" {
		if out.QualityWarning != nil {
			t.Fatalf("quality_warning = %q, want the field absent", *out.QualityWarning)
		}
		if len(warned) != 0 {
			t.Fatalf("warned %q, want nothing", warned)
		}
		return
	}
	if out.QualityWarning == nil || *out.QualityWarning != want {
		t.Fatalf("quality_warning = %v, want %q", out.QualityWarning, want)
	}
	if len(warned) != 1 || warned[0] != want {
		t.Fatalf("warned %q, want exactly [%q]", warned, want)
	}
}

func TestResolveAndPlayWarnsOnceBeforePlayback(t *testing.T) {
	rec := &recordingPlayer{}
	playStreamHarness(t, rec)
	saveFlagGlobals(t)
	cfg.Quality, flagQuality = "1080", "1080"
	warned := captureWarnings(t)

	stub := &scraperStreamStub{stream: &media.Stream{URL: "http://127.0.0.1:1/s.m3u8", Quality: "720"}}
	sel := media.SearchResult{ID: "x/1", Title: "Film", Type: media.Movie}
	if err := resolveAndPlay(stub, sel, 0, 0); err != nil {
		t.Fatalf("resolveAndPlay: %v", err)
	}
	if rec.url == "" {
		t.Fatal("the stream was not played; a quality warning must never block playback")
	}
	if len(*warned) != 1 || (*warned)[0] != "requested 1080p, this source only has 720p" {
		t.Fatalf("warned %q, want one line naming 720p", *warned)
	}
}

func sessionWithStream(st *media.Stream) *playlist.Session {
	return playlist.New(&stubStreamProvider{stream: st}, chainTestContent(),
		[]media.Season{{Number: 1, ID: "s1"}}, []media.Episode{{Number: 2, ID: "e2"}}, 0, 0)
}

func TestPlayCurrentEpisodeJSONReportsTheSourcesQualityAndWarns(t *testing.T) {
	chainTestConfig(t, true)
	saveFlagGlobals(t)
	flagJSON, flagQuality = true, "1080"
	warned := captureWarnings(t)
	read := captureStdout(t)

	if err := playCurrentEpisode(sessionWithStream(&media.Stream{URL: "http://127.0.0.1:1/e.m3u8"})); err != nil {
		t.Fatalf("playCurrentEpisode: %v", err)
	}
	out := decodeStreamJSON(t, read())
	if out.Quality != "" {
		t.Fatalf("quality = %q, want empty", out.Quality)
	}
	assertQualityWarning(t, out, *warned, "requested 1080p, this source does not report its resolution")
}

func TestPlayCurrentEpisodeWarnsBeforePlayback(t *testing.T) {
	rec := &recordingPlayer{}
	playStreamHarness(t, rec)
	saveFlagGlobals(t)
	cfg.Quality, flagQuality = "1080", "1080"
	cfg.History = false
	warned := captureWarnings(t)

	if err := playCurrentEpisode(sessionWithStream(&media.Stream{URL: "http://127.0.0.1:1/e.m3u8", Quality: "480"})); err != nil {
		t.Fatalf("playCurrentEpisode: %v", err)
	}
	if rec.url == "" {
		t.Fatal("the stream was not played")
	}
	if len(*warned) != 1 || (*warned)[0] != "requested 1080p, this source only has 480p" {
		t.Fatalf("warned %q, want one line naming 480p", *warned)
	}
}

func TestPlayCurrentEpisodeWarnsBeforeADownload(t *testing.T) {
	playStreamHarness(t, &recordingPlayer{})
	saveFlagGlobals(t)
	cfg.Quality, flagQuality = "1080", "1080"
	flagDownload = t.TempDir()
	warned := captureWarnings(t)

	_ = playCurrentEpisode(sessionWithStream(&media.Stream{URL: "http://127.0.0.1:1/e.m3u8", Quality: "480"}))
	if len(*warned) != 1 || (*warned)[0] != "requested 1080p, this source only has 480p" {
		t.Fatalf("warned %q, want one line naming 480p", *warned)
	}
}
