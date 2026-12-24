package player

import (
	"strings"

	"lobster/internal/lang"
)

// SubtitleLanguageSetter is a player that can prefer a subtitle language.
type SubtitleLanguageSetter interface {
	SetSubtitleLanguage(pref string)
}

// SetSubtitleLanguage sets the language passed to mpv as --slang. Must be called before Play.
func (m *MPV) SetSubtitleLanguage(pref string) { m.subLang = pref }

func subLangArgs(pref string) []string {
	list := lang.Aliases(lang.Canonical(pref))
	if len(list) == 0 {
		return nil
	}
	return []string{"--slang=" + strings.Join(list, ",")}
}
