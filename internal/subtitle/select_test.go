package subtitle

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"lobster/internal/media"
)

func loadVidzee127(t *testing.T) []media.Subtitle {
	t.Helper()
	raw, err := os.ReadFile("testdata/vidzee_127.json")
	if err != nil {
		t.Fatal(err)
	}
	var subs []media.Subtitle
	if err := json.Unmarshal(raw, &subs); err != nil {
		t.Fatal(err)
	}
	if len(subs) != 127 {
		t.Fatalf("fixture has %d subtitles, want 127", len(subs))
	}
	return subs
}

func urls(subs []media.Subtitle) []string {
	out := make([]string, len(subs))
	for i, s := range subs {
		out[i] = s.URL
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

const rezeBase = "https://rezesubs.com/subs/tv/f22xwKwI4JG5fVPM7o660g/"

func TestForPlayerRealVidzeeListKeepsFirstEnglishTracksOnly(t *testing.T) {
	want := []string{rezeBase + "english.vtt", rezeBase + "english_1.vtt", rezeBase + "english_10.vtt"}
	for _, pref := range []string{"english", "English", " ENGLISH ", "en", "eng", "EN"} {
		got := urls(ForPlayer(loadVidzee127(t), pref))
		if !equalStrings(got, want) {
			t.Errorf("ForPlayer(127 tracks, %q) = %v, want %v", pref, got, want)
		}
	}
}

func TestForPlayerRealVidzeeListFrench(t *testing.T) {
	want := []string{rezeBase + "french.vtt", rezeBase + "french_1.vtt", rezeBase + "french_2.vtt"}
	for _, pref := range []string{"french", "fr", "fre", "fra"} {
		got := urls(ForPlayer(loadVidzee127(t), pref))
		if !equalStrings(got, want) {
			t.Errorf("ForPlayer(127 tracks, %q) = %v, want %v", pref, got, want)
		}
	}
}

func TestForPlayerLanguageOutsideAliasTableMatchesByName(t *testing.T) {
	got := ForPlayer(loadVidzee127(t), "romanian")
	if len(got) != MaxPlayerSubtitles {
		t.Fatalf("ForPlayer(romanian) kept %d, want %d", len(got), MaxPlayerSubtitles)
	}
	for _, s := range got {
		if s.Language != "Romanian" {
			t.Errorf("ForPlayer(romanian) kept %+v", s)
		}
	}
}

func TestForPlayerPassesNoneWithoutAMatch(t *testing.T) {
	for _, pref := range []string{"   ", "japanese", "klingon"} {
		if got := ForPlayer(loadVidzee127(t), pref); len(got) != 0 {
			t.Errorf("ForPlayer(127 tracks, %q) = %v, want none", pref, urls(got))
		}
	}
}

func TestForPlayerEmptyInput(t *testing.T) {
	if got := ForPlayer(nil, "english"); len(got) != 0 {
		t.Errorf("ForPlayer(nil) = %v", got)
	}
}

func TestForPlayerDropsDuplicateURLs(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "English", URL: "https://x/a.vtt"},
		{Language: "English", Label: "English - SDH", URL: "https://x/a.vtt"},
		{Language: "English", URL: "https://x/b.vtt"},
	}
	got := urls(ForPlayer(subs, "english"))
	if !equalStrings(got, []string{"https://x/a.vtt", "https://x/b.vtt"}) {
		t.Errorf("ForPlayer duplicates = %v", got)
	}
}

func TestForPlayerKeepsProviderOrder(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "Spanish", URL: "https://x/1.vtt"},
		{Language: "English", URL: "https://x/2.vtt"},
		{Language: "German", URL: "https://x/3.vtt"},
		{Language: "en", URL: "https://x/4.vtt"},
	}
	got := urls(ForPlayer(subs, "english"))
	if !equalStrings(got, []string{"https://x/2.vtt", "https://x/4.vtt"}) {
		t.Errorf("ForPlayer order = %v", got)
	}
}

func TestForPlayerLabelForms(t *testing.T) {
	for _, s := range []media.Subtitle{
		{Label: "English - SDH", URL: "https://x/a.vtt"},
		{Label: "English (Forced)", URL: "https://x/a.vtt"},
		{Label: "English[CC]", URL: "https://x/a.vtt"},
		{Language: "en-US", URL: "https://x/a.vtt"},
		{Language: "en_GB", URL: "https://x/a.vtt"},
		{Language: "ENG", URL: "https://x/a.vtt"},
	} {
		if got := ForPlayer([]media.Subtitle{s}, "english"); len(got) != 1 {
			t.Errorf("ForPlayer(%+v, english) dropped it", s)
		}
	}
	pt := []media.Subtitle{{Language: "Portuguese-br", URL: "https://x/a.vtt"}}
	if got := ForPlayer(pt, "portuguese"); len(got) != 1 {
		t.Errorf("ForPlayer(Portuguese-br, portuguese) dropped it")
	}
}

func TestForPlayerCodeDoesNotMatchInsideAnotherName(t *testing.T) {
	for _, lang := range []string{"French", "Bengali", "Slovenian", "Armenian"} {
		subs := []media.Subtitle{{Language: lang, Label: lang, URL: "https://x/" + strings.ToLower(lang) + ".vtt"}}
		if got := ForPlayer(subs, "en"); len(got) != 0 {
			t.Errorf("ForPlayer(%s, en) kept it", lang)
		}
	}
}

func TestForPlayerFallsBackToFileNameWithoutLanguage(t *testing.T) {
	subs := []media.Subtitle{
		{Label: "Subtitle", URL: "https://x/subs/english_1.vtt?token=abc"},
		{Label: "Subtitle", URL: "https://x/subs/track1.vtt"},
		{Label: "Subtitle", URL: "https://x/subs/track2.vtt?name=english.vtt"},
		{URL: "https://x/subs/en.vtt"},
		{Label: "Subtitle", URL: "https://x/subs/The.Magicians.S01E02.en.vtt"},
	}
	got := urls(ForPlayer(subs, "english"))
	want := []string{"https://x/subs/english_1.vtt?token=abc", "https://x/subs/en.vtt", "https://x/subs/The.Magicians.S01E02.en.vtt"}
	if !equalStrings(got, want) {
		t.Errorf("ForPlayer by file name = %v, want %v", got, want)
	}
}

func TestForPlayerLanguageFieldOutranksFileName(t *testing.T) {
	subs := []media.Subtitle{{Language: "Arabic", Label: "Arabic", URL: "https://x/english.vtt"}}
	if got := ForPlayer(subs, "english"); len(got) != 0 {
		t.Errorf("ForPlayer kept an Arabic track because its file is named english: %v", urls(got))
	}
}

func TestForPlayerDropsUnusableURLs(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "English", URL: ""},
		{Language: "English", URL: "https://x/a.vtt\n--script=/tmp/evil.lua"},
		{Language: "English", URL: "https://x/b.vtt\r"},
		{Language: "English", URL: "https://x/c\x00.vtt"},
		{Language: "English", URL: "https://x/ok.vtt"},
	}
	got := urls(ForPlayer(subs, "english"))
	if !equalStrings(got, []string{"https://x/ok.vtt"}) {
		t.Errorf("ForPlayer kept unusable URLs: %q", got)
	}
}

func TestForPlayerDoesNotModifyInput(t *testing.T) {
	subs := loadVidzee127(t)
	before := urls(subs)
	_ = ForPlayer(subs, "english")
	if !equalStrings(urls(subs), before) {
		t.Error("ForPlayer reordered or changed its input")
	}
}

func TestFilterCodeDoesNotMatchInsideAnotherName(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "French", Label: "French"},
		{Language: "Bengali", Label: "Bengali"},
		{Language: "English", Label: "English"},
	}
	got := Filter(subs, "en")
	if len(got) != 1 || got[0].Language != "English" {
		t.Errorf("Filter(en) = %+v, want only English", got)
	}
}

func TestRegionSubtagIsNotALanguage(t *testing.T) {
	for _, s := range []media.Subtitle{
		{Language: "es-AR", URL: "https://x/a.vtt"},
		{Language: "es_AR", URL: "https://x/a.vtt"},
		{Label: "es-AR", URL: "https://x/a.vtt"},
		{URL: "https://x/subs/es-AR.vtt"},
	} {
		for _, pref := range []string{"arabic", "ar", "ara"} {
			if got := ForPlayer([]media.Subtitle{s}, pref); len(got) != 0 {
				t.Errorf("ForPlayer(%+v, %s) kept it", s, pref)
			}
			if got := Filter([]media.Subtitle{s}, pref); len(got) != 0 {
				t.Errorf("Filter(%+v, %s) kept it", s, pref)
			}
		}
		for _, pref := range []string{"spanish", "es", "spa"} {
			if got := ForPlayer([]media.Subtitle{s}, pref); len(got) != 1 {
				t.Errorf("ForPlayer(%+v, %s) dropped it", s, pref)
			}
			if got := Filter([]media.Subtitle{s}, pref); len(got) != 1 {
				t.Errorf("Filter(%+v, %s) dropped it", s, pref)
			}
		}
	}
}

func TestRegionalTagMatchesItsOwnSpelling(t *testing.T) {
	subs := []media.Subtitle{{Language: "Portuguese-br", URL: "https://x/a.vtt"}}
	for _, pref := range []string{"portuguese-br", "Portuguese-BR", "portuguese", "pt"} {
		if got := ForPlayer(subs, pref); len(got) != 1 {
			t.Errorf("ForPlayer(Portuguese-br, %s) dropped it", pref)
		}
		if got := Filter(subs, pref); len(got) != 1 {
			t.Errorf("Filter(Portuguese-br, %s) dropped it", pref)
		}
	}
	if got := ForPlayer([]media.Subtitle{{Language: "Portuguese", URL: "https://x/a.vtt"}}, "portuguese-br"); len(got) != 0 {
		t.Errorf("ForPlayer(Portuguese, portuguese-br) kept a track not tagged Brazilian")
	}
}

func TestLanguageNameAfterAHyphenStillMatches(t *testing.T) {
	for _, s := range []media.Subtitle{
		{Label: "SDH-English", URL: "https://x/a.vtt"},
		{URL: "https://x/subs/movie-english.vtt"},
		{Language: "English (SDH)", URL: "https://x/a.vtt"},
	} {
		if got := ForPlayer([]media.Subtitle{s}, "english"); len(got) != 1 {
			t.Errorf("ForPlayer(%+v, english) dropped it", s)
		}
	}
}

func TestForPlayerWithoutPreferenceKeepsFirstUsableTracks(t *testing.T) {
	got := urls(ForPlayer(loadVidzee127(t), ""))
	want := []string{rezeBase + "arabic.vtt", rezeBase + "arabic_1.vtt", rezeBase + "arabic_2.vtt"}
	if !equalStrings(got, want) {
		t.Errorf("ForPlayer(127 tracks, \"\") = %v, want %v", got, want)
	}
	subs := []media.Subtitle{
		{Language: "English", URL: "http://x/a.vtt"},
		{Language: "English", URL: "https://x/a.vtt"},
		{Language: "English", URL: "https://x/a.vtt"},
		{Language: "German", URL: "https://x/b.vtt"},
	}
	if got := urls(ForPlayer(subs, "")); !equalStrings(got, []string{"https://x/a.vtt", "https://x/b.vtt"}) {
		t.Errorf("ForPlayer(no preference) = %v, want the usable, distinct tracks", got)
	}
}

func TestForPlayerKeepsOnlyURLsTheDownloaderAccepts(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "English", URL: "http://x/plain.vtt"},
		{Language: "English", URL: "ftp://x/a.vtt"},
		{Language: "English", URL: "/subs/relative.vtt"},
		{Language: "English", URL: "https:///nohost.vtt"},
		{Language: "English", URL: "file:///etc/passwd"},
		{Language: "English", URL: "https://x/ok.vtt"},
	}
	got := urls(ForPlayer(subs, "english"))
	if !equalStrings(got, []string{"https://x/ok.vtt"}) {
		t.Errorf("ForPlayer kept URLs the downloader refuses: %q", got)
	}
}

func TestMapLanguageCodeAcceptsISOCodes(t *testing.T) {
	for in, want := range map[string]string{
		"english": "en", "English": "en", "en": "en", "eng": "en",
		"fra": "fr", "fre": "fr", "FR": "fr", "spa": "es", "deu": "de", "ger": "de",
		"tam": "ta", "ta": "ta", "swedish": "sv", "xx": "xx", "klingon": "en", "": "en",
	} {
		if got := mapLanguageCode(in); got != want {
			t.Errorf("mapLanguageCode(%q) = %q, want %q", in, got, want)
		}
	}
}
