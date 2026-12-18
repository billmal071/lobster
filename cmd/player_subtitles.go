package cmd

import (
	"lobster/internal/media"
	"lobster/internal/player"
	"lobster/internal/subtitle"
)

func subtitlesForPlayer(p player.Player, stream *media.Stream, season, episode int) *media.Stream {
	s := *stream
	if flagNoSubs {
		s.Subtitles = nil
		return &s
	}
	s.Subtitles = subtitle.ForPlayer(subtitle.FilterByEpisode(stream.Subtitles, season, episode), cfg.SubsLanguage)
	if ls, ok := p.(player.SubtitleLanguageSetter); ok {
		ls.SetSubtitleLanguage(cfg.SubsLanguage)
	}
	return &s
}
