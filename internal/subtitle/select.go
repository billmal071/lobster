package subtitle

import (
	"path"
	"strings"
	"unicode"

	"lobster/internal/lang"
	"lobster/internal/media"
)

// MaxPlayerSubtitles bounds the URLs a player is given: mpv fetches each one before the first frame.
const MaxPlayerSubtitles = 3

// ForPlayer returns the subtitles in the preferred language that a player should load.
func ForPlayer(subtitles []media.Subtitle, language string) []media.Subtitle {
	var out []media.Subtitle
	seen := make(map[string]bool)
	for _, sub := range subtitles {
		if len(out) == MaxPlayerSubtitles {
			break
		}
		if !usableURL(sub.URL) || seen[sub.URL] || !matchesLanguage(sub, language) {
			continue
		}
		seen[sub.URL] = true
		out = append(out, sub)
	}
	return out
}

func matchesLanguage(sub media.Subtitle, language string) bool {
	if words := languageWords(sub.Language); len(words) > 0 {
		return anyWordMatches(words, language)
	}
	return anyWordMatches(languageWords(sub.Label), language) ||
		anyWordMatches(languageWords(urlStem(sub.URL)), language)
}

func anyWordMatches(words []string, language string) bool {
	language = lang.Canonical(language)
	for _, w := range words {
		if lang.Matches(w, language) {
			return true
		}
	}
	return false
}

func languageWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
}

func urlStem(rawURL string) string {
	if i := strings.IndexAny(rawURL, "?#"); i >= 0 {
		rawURL = rawURL[:i]
	}
	base := path.Base(rawURL)
	return strings.TrimSuffix(base, path.Ext(base))
}

func usableURL(u string) bool {
	if u == "" {
		return false
	}
	return !strings.ContainsFunc(u, unicode.IsControl)
}
