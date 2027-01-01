package subtitle

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"lobster/internal/lang"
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

func TestForPlayerRealVidzeeListRomanian(t *testing.T) {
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
		{Language: "French", Label: "French", URL: "https://x/fr.vtt"},
		{Language: "Bengali", Label: "Bengali", URL: "https://x/bn.vtt"},
		{Language: "English", Label: "English", URL: "https://x/en.vtt"},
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

func TestUppercaseRegionAfterAnUnknownLanguageIsNotALanguage(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		pref string
		want bool
	}{
		{"ro-AR", "arabic", false},
		{"ro-AR", "ar", false},
		{"ro_TR", "turkish", false},
		{"es-AR", "spanish", true},
		{"pt-BR", "portuguese", true},
		{"SDH-en", "en", true},
		{"SDH-en", "english", true},
	} {
		for _, sub := range []media.Subtitle{
			{Language: tc.tag, URL: "https://x/a.vtt"},
			{Label: tc.tag, URL: "https://x/a.vtt"},
			{URL: "https://x/subs/movie." + tc.tag + ".vtt"},
		} {
			fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
			if fp != tc.want || f != tc.want {
				t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", sub, tc.pref, fp, f, tc.want)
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

func keptBy(subs []media.Subtitle, pref string) (forPlayer, filter bool) {
	return len(ForPlayer(subs, pref)) == 1, len(Filter(subs, pref)) == 1
}

func TestLabelOrFileNameSubWordMatchesEveryAlias(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
	}{
		{media.Subtitle{Label: "SDH-en", URL: "https://x/a.vtt"}, "en"},
		{media.Subtitle{Label: "SDH-en", URL: "https://x/a.vtt"}, "english"},
		{media.Subtitle{Label: "EnglishSDH", URL: "https://x/a.vtt"}, "english"},
		{media.Subtitle{Label: "EnglishSDH", URL: "https://x/a.vtt"}, "eng"},
		{media.Subtitle{URL: "https://x/subs/movie.SDH-en.vtt"}, "english"},
		{media.Subtitle{URL: "https://x/subs/EnglishSDH.vtt"}, "en"},
	} {
		fp, f := keptBy([]media.Subtitle{tc.sub}, tc.pref)
		if !fp || !f {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want both kept", tc.sub, tc.pref, fp, f)
		}
	}
}

func TestLabelReadsACodeOnlyAsItsFirstWord(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
		want bool
	}{
		{media.Subtitle{Label: "English [HI]"}, "hindi", false},
		{media.Subtitle{Label: "English TR"}, "turkish", false},
		{media.Subtitle{Label: "Spanish (AR)"}, "arabic", false},
		{media.Subtitle{Label: "Spanish (AR)"}, "ar", false},
		{media.Subtitle{Label: "English TR"}, "tr", false},
		{media.Subtitle{Label: "Portuguese Portuguese-br"}, "portuguese-br", true},
		{media.Subtitle{Label: "Use it"}, "italian", false},
		{media.Subtitle{Language: "Spanish (AR)"}, "arabic", false},
		{media.Subtitle{Label: "Subtitle en"}, "english", false},
		{media.Subtitle{Label: ""}, "english", false},
		{media.Subtitle{Label: "English"}, "english", true},
		{media.Subtitle{Label: "English - SDH"}, "english", true},
		{media.Subtitle{Label: "en"}, "english", true},
		{media.Subtitle{Label: "eng"}, "english", true},
		{media.Subtitle{Label: "1 - en"}, "english", true},
		{media.Subtitle{Label: "TR English"}, "turkish", true},
		{media.Subtitle{Label: "Forced (English)"}, "english", true},
		{media.Subtitle{URL: "https://x/subs/english_1.vtt"}, "english", true},
	} {
		sub := tc.sub
		if sub.URL == "" {
			sub.URL = "https://x/a.vtt"
		}
		fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, tc.pref, fp, f, tc.want)
		}
	}
}

func TestFirstLanguageWithinATagDecides(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
		want bool
	}{
		{media.Subtitle{Language: "eng-Spanish"}, "spanish", false},
		{media.Subtitle{Language: "en-Spanish"}, "spanish", false},
		{media.Subtitle{Label: "eng-Spanish"}, "spanish", false},
		{media.Subtitle{Label: "en-Spanish"}, "spanish", false},
		{media.Subtitle{Language: "eng-Spanish"}, "english", true},
		{media.Subtitle{Language: "SDH-English"}, "english", true},
		{media.Subtitle{Label: "SDH-English"}, "english", true},
		{media.Subtitle{Language: "Forced English"}, "english", true},
		{media.Subtitle{Label: "Forced English"}, "english", true},
		{media.Subtitle{Language: "Swedish-English"}, "en", false},
		{media.Subtitle{Label: "Swedish-English"}, "en", false},
		{media.Subtitle{Language: "Swedish-English"}, "swedish", true},
		{media.Subtitle{Language: "English-Swedish"}, "en", true},
		{media.Subtitle{Language: "sv-English"}, "en", false},
	} {
		sub := tc.sub
		sub.URL = "https://x/a.vtt"
		fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, tc.pref, fp, f, tc.want)
		}
	}
}

func TestUnrecognisedLanguageFallsBackToLabelAndFileName(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		want bool
	}{
		{media.Subtitle{Language: "und", Label: "English", URL: "https://x/a.vtt"}, true},
		{media.Subtitle{Language: "Unknown", Label: "English", URL: "https://x/a.vtt"}, true},
		{media.Subtitle{Language: "1", Label: "English", URL: "https://x/a.vtt"}, true},
		{media.Subtitle{Language: "UND", Label: "Subtitle", URL: "https://x/subs/english.vtt"}, true},
		{media.Subtitle{Language: "und", Label: "Spanish", URL: "https://x/subs/spanish.vtt"}, false},
		{media.Subtitle{Language: "Romanian", Label: "English", URL: "https://x/a.vtt"}, false},
	} {
		fp, f := keptBy([]media.Subtitle{tc.sub}, "english")
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with english: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, fp, f, tc.want)
		}
	}
}

func TestLanguageNamingNoKnownLanguageFallsBackToLabelAndFileName(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
		want bool
	}{
		{media.Subtitle{Language: "xyz", Label: "English"}, "english", true},
		{media.Subtitle{Language: "xyz", URL: "https://x/subs/english.vtt"}, "english", true},
		{media.Subtitle{Language: "Track 2", Label: "en"}, "en", true},
		{media.Subtitle{Language: "xyz", Label: "Spanish"}, "english", false},
		{media.Subtitle{Language: "Klingon", Label: "Subtitle"}, "klingon", true},
		{media.Subtitle{Language: "eng-sdh", Label: "Spanish"}, "spanish", false},
		{media.Subtitle{Language: "eng-sdh", Label: "Spanish"}, "english", true},
		{media.Subtitle{Language: "Swedish", Label: "English"}, "english", false},
		{media.Subtitle{Language: "sv", Label: "English"}, "english", false},
		{media.Subtitle{Language: "Forced English", Label: "Spanish"}, "spanish", false},
	} {
		sub := tc.sub
		if sub.URL == "" {
			sub.URL = "https://x/a.vtt"
		}
		fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, tc.pref, fp, f, tc.want)
		}
	}
}

func TestFilterSkipsURLsTheDownloaderRefuses(t *testing.T) {
	subs := []media.Subtitle{
		{Language: "English", URL: "http://x/1.vtt"},
		{Language: "English", URL: "http://x/2.vtt"},
		{Language: "English", URL: "http://x/3.vtt"},
		{Language: "English", URL: "https://x/ok.vtt"},
	}
	for _, pref := range []string{"english", ""} {
		if got := urls(Filter(subs, pref)); !equalStrings(got, []string{"https://x/ok.vtt"}) {
			t.Errorf("Filter(%q) = %v, want only the https track", pref, got)
		}
	}
}

func TestMapLanguageCodeKeepsTwoLetterCodesOutsideTheTable(t *testing.T) {
	for _, code := range []string{"ro", "sv", "hu", "ta"} {
		if got := mapLanguageCode(code); got != code {
			t.Errorf("mapLanguageCode(%q) = %q, want it unchanged", code, got)
		}
	}
}

func TestLabelNamingAnotherLanguageOutranksFileName(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
		want bool
	}{
		{media.Subtitle{Label: "English", URL: "https://host/x/es.vtt"}, "spanish", false},
		{media.Subtitle{Language: "und", Label: "English", URL: "https://host/x/spanish.vtt"}, "spanish", false},
		{media.Subtitle{Label: "English [HI]", URL: "https://host/x/hi.vtt"}, "hindi", false},
		{media.Subtitle{Label: "English", URL: "https://host/x/english.vtt"}, "english", true},
		{media.Subtitle{Label: "Subtitle", URL: "https://host/x/es.vtt"}, "spanish", true},
	} {
		fp, f := keptBy([]media.Subtitle{tc.sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, tc.pref, fp, f, tc.want)
		}
	}
}

func TestCodeAndLanguageNameMatchEachOther(t *testing.T) {
	for _, tc := range []struct {
		sub  media.Subtitle
		pref string
		want bool
	}{
		{media.Subtitle{Language: "Swedish"}, "sv", true},
		{media.Subtitle{Label: "Swedish"}, "sv", true},
		{media.Subtitle{URL: "https://x/subs/movie.swedish.vtt"}, "sv", true},
		{media.Subtitle{Language: "sv"}, "swedish", true},
		{media.Subtitle{Label: "sv"}, "swedish", true},
		{media.Subtitle{URL: "https://x/subs/movie.sv.vtt"}, "swedish", true},
		{media.Subtitle{Language: "Romanian"}, "ro", true},
		{media.Subtitle{Language: "Norwegian"}, "sv", false},
		{media.Subtitle{Language: "English"}, "sv", false},
		{media.Subtitle{Language: "Swedish"}, "no", false},
	} {
		sub := tc.sub
		if sub.URL == "" {
			sub.URL = "https://x/a.vtt"
		}
		fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%+v with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.sub, tc.pref, fp, f, tc.want)
		}
	}
}

func TestFileNameLanguageIsItsLastKnownLanguage(t *testing.T) {
	for _, tc := range []struct {
		stem string
		pref string
		want bool
	}{
		{"English.Subs.Spanish", "english", false},
		{"English.Subs.Spanish", "spanish", true},
		{"Movie.en.es", "en", false},
		{"Movie.en.es", "es", true},
		{"Movie.Spanish.Forced.English", "english", true},
		{"Movie.English.SDH", "english", true},
		{"Movie.English.2023", "english", true},
		{"movie.Swedish-English", "en", false},
		{"movie.Swedish-English", "swedish", true},
		{"movie.eng-Spanish", "spanish", false},
		{"movie.eng-Spanish", "english", true},
		{"movie.ro-AR", "arabic", false},
		{"movie.SDH-en", "en", true},
		{"english.english", "english", true},
		{"track1", "english", false},
		{"", "english", false},
	} {
		sub := media.Subtitle{URL: "https://x/subs/" + tc.stem + ".srt"}
		fp, f := keptBy([]media.Subtitle{sub}, tc.pref)
		if fp != tc.want || f != tc.want {
			t.Errorf("%q with %q: ForPlayer kept=%v Filter kept=%v, want %v", tc.stem, tc.pref, fp, f, tc.want)
		}
	}
}

func TestFileNameIsTheLastURLPathSegmentDecoded(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://english.example.com", false},
		{"https://english.example.com/", false},
		{"https://english.example.com/?lang=english", false},
		{"https://cdn.example.com/movie%5Fen.vtt", true},
		{"https://cdn.example.com/movie%2Den.vtt", true},
		{"https://cdn.example.com/English/movie_fr.vtt", false},
		{"https://cdn.example.com/subs/english/", false},
		{"https://cdn.example.com/subs/english//", false},
		{"https://cdn.example.com/x/english%2Fmovie.vtt", true},
		{"https://cdn.example.com/english/movie%2Ffr.vtt", false},
		{"https://cdn.example.com/movie.vtt?lang=english#english", false},
		{"https://cdn.example.com/english/..", false},
		{"https://cdn.example.com/english/../movie.vtt", false},
		{"https://cdn.example.com/x/película_en.vtt", true},
		{"https://cdn.example.com/x/pel%C3%ADcula_en.vtt", true},
		{"https://cdn.example.com/x/%zz_en.vtt", false},
	} {
		got := matchesLanguage(media.Subtitle{URL: tc.url}, "en")
		if got != tc.want {
			t.Errorf("matchesLanguage(%q, en) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestEverySearchLanguageIsInTheLangTable(t *testing.T) {
	for name, code := range openSubtitlesCodes {
		if got := lang.Canonical(code); got != name {
			t.Errorf("lang.Canonical(%q) = %q, want %q", code, got, name)
		}
	}
}
