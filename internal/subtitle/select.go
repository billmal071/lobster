package subtitle

import (
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"

	"lobster/internal/httputil"
	"lobster/internal/lang"
	"lobster/internal/media"
)

// MaxPlayerSubtitles bounds the URLs a player is given: mpv fetches each one before the first frame.
const MaxPlayerSubtitles = 3

// ForPlayer returns the subtitles in the preferred language that a player should load; an empty preference keeps every language.
func ForPlayer(subtitles []media.Subtitle, language string) []media.Subtitle {
	var out []media.Subtitle
	seen := make(map[string]bool)
	for _, sub := range subtitles {
		if len(out) == MaxPlayerSubtitles {
			break
		}
		if !usableURL(sub.URL) || seen[sub.URL] {
			continue
		}
		if language != "" && !matchesLanguage(sub, language) {
			continue
		}
		seen[sub.URL] = true
		out = append(out, sub)
	}
	return out
}

// matchesLanguage decides on the first of Language, Label and the URL file name that matches the preference or names a language lobster knows.
func matchesLanguage(sub media.Subtitle, language string) bool {
	want := wantedLanguage(language)
	if want.inFreeText(sub.Language) {
		return true
	}
	if namesKnownLanguage(sub.Language) {
		return false
	}
	if want.inFreeText(sub.Label) {
		return true
	}
	if namesKnownLanguage(sub.Label) {
		return false
	}
	return want.inFileName(urlStem(sub.URL))
}

type preference struct {
	whole   string
	aliases map[string]bool
	names   map[string]bool
}

func wantedLanguage(language string) preference {
	p := preference{
		whole:   strings.ToLower(strings.TrimSpace(language)),
		aliases: make(map[string]bool),
		names:   make(map[string]bool),
	}
	canonical := lang.Canonical(language)
	spellings := lang.Aliases(canonical)
	for name, code := range openSubtitlesCodes {
		if name == canonical || code == canonical {
			spellings = append(spellings, name, code)
		}
	}
	for _, a := range spellings {
		p.aliases[a] = true
		if len(a) > 3 {
			p.names[a] = true
		}
	}
	return p
}

func (p preference) inFreeText(text string) bool {
	tags := languageTags(text)
	if len(tags) > 0 && p.namesTag(tags[0]) {
		return true
	}
	for _, tag := range tags {
		lower := strings.ToLower(tag)
		if lower == p.whole && strings.ContainsFunc(lower, isSubtagSeparator) {
			return true
		}
		for _, word := range subWords(tag) {
			if p.names[word] {
				return true
			}
			if isKnownLanguage(word) {
				break
			}
		}
	}
	return false
}

func (p preference) inFileName(stem string) bool {
	tags := languageTags(stem)
	for i := len(tags) - 1; i >= 0; i-- {
		if p.namesTag(tags[i]) {
			return true
		}
		if slices.ContainsFunc(subWords(tags[i]), isKnownLanguage) {
			return false
		}
	}
	return false
}

func (p preference) namesTag(tag string) bool {
	if strings.ToLower(tag) == p.whole {
		return true
	}
	for _, word := range subWords(tag) {
		if p.aliases[word] {
			return true
		}
		if isKnownLanguage(word) {
			return false
		}
	}
	return false
}

func isLanguageWord(word string) bool {
	return len(lang.Aliases(lang.Canonical(word))) > 1
}

func namesKnownLanguage(text string) bool {
	for i, tag := range languageTags(text) {
		for _, word := range subWords(tag) {
			if (i == 0 || len(word) > 3) && isKnownLanguage(word) {
				return true
			}
		}
	}
	return false
}

func isKnownLanguage(word string) bool {
	if isLanguageWord(word) || openSubtitlesCodes[word] != "" {
		return true
	}
	for _, code := range openSubtitlesCodes {
		if code == word {
			return true
		}
	}
	return false
}

func languageTags(s string) []string {
	var out []string
	for _, tag := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !isSubtagSeparator(r) }) {
		if strings.ContainsFunc(tag, unicode.IsLetter) {
			out = append(out, tag)
		}
	}
	return out
}

func subWords(tag string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(tag, isSubtagSeparator) {
		start := 0
		runes := []rune(part)
		for i := 1; i < len(runes); i++ {
			if unicode.IsLower(runes[i-1]) && unicode.IsUpper(runes[i]) {
				out = append(out, strings.ToLower(string(runes[start:i])))
				start = i
			}
		}
		if len(out) > 0 && isRegionSubtag(runes[start:]) {
			continue
		}
		out = append(out, strings.ToLower(string(runes[start:])))
	}
	return out
}

func isRegionSubtag(r []rune) bool {
	return len(r) == 2 && unicode.IsUpper(r[0]) && unicode.IsUpper(r[1])
}

func isSubtagSeparator(r rune) bool { return r == '-' || r == '_' }

func urlStem(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	escaped := u.EscapedPath()
	name, err := url.PathUnescape(escaped[strings.LastIndex(escaped, "/")+1:])
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(name, path.Ext(name))
}

func usableURL(u string) bool {
	if strings.ContainsFunc(u, unicode.IsControl) {
		return false
	}
	return httputil.ValidateURL(u) == nil
}
