package cmd

import (
	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/subtitle"
)

func subtitlesForPlayer(p player.Player, stream *media.Stream) *media.Stream {
	s := *stream
	if flagNoSubs {
		s.Subtitles = nil
		return &s
	}
	s.Subtitles = subtitle.ForPlayer(stream.Subtitles, cfg.SubsLanguage)
	if ls, ok := p.(player.SubtitleLanguageSetter); ok {
		ls.SetSubtitleLanguage(cfg.SubsLanguage)
	}
	return &s
}
