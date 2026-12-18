package subtitle

import (
	"path"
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

func matchesLanguage(sub media.Subtitle, language string) bool {
	if strings.TrimSpace(sub.Language) != "" {
		return textNamesLanguage(sub.Language, language)
	}
	return textNamesLanguage(sub.Label, language) || textNamesLanguage(urlStem(sub.URL), language)
}

func textNamesLanguage(text, language string) bool {
	pref := strings.ToLower(strings.TrimSpace(language))
	name := lang.Canonical(language)
	for _, tag := range languageTags(text) {
		if strings.ToLower(tag) == pref || lang.Matches(tag, name) {
			return true
		}
		for _, word := range strings.FieldsFunc(tag, isSubtagSeparator) {
			if strings.ToLower(word) == name {
				return true
			}
		}
	}
	return false
}

func languageTags(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !isSubtagSeparator(r) })
}

func isSubtagSeparator(r rune) bool { return r == '-' || r == '_' }

func urlStem(rawURL string) string {
	if i := strings.IndexAny(rawURL, "?#"); i >= 0 {
		rawURL = rawURL[:i]
	}
	base := path.Base(rawURL)
	return strings.TrimSuffix(base, path.Ext(base))
}

func usableURL(u string) bool {
	if strings.ContainsFunc(u, unicode.IsControl) {
		return false
	}
	return httputil.ValidateURL(u) == nil
}
