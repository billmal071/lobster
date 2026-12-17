package cmd

import (
	"fmt"

	"lobster/internal/hlsvariant"
	"lobster/internal/media"
)

// qualityWarning says how the stream falls short of the requested quality, or
// "" when it does not or no specific height was requested.
func qualityWarning(requested, reported string) string {
	want := hlsvariant.ParseLabel(requested)
	if want == 0 {
		return ""
	}
	got := hlsvariant.ParseLabel(reported)
	switch {
	case got >= want:
		return ""
	case got == 0:
		return fmt.Sprintf("requested %dp, this source does not report its resolution", want)
	default:
		return fmt.Sprintf("requested %dp, this source only has %dp", want, got)
	}
}

// requestedQuality is the quality chosen with --quality or in the config file;
// the built-in default is not a request.
func requestedQuality() string {
	if cfg == nil || (flagQuality == "" && !cfg.QualitySet) {
		return ""
	}
	return cfg.Quality
}

func warnQuality(stream *media.Stream) {
	if w := qualityWarning(requestedQuality(), stream.Quality); w != "" {
		warnf("%s", w)
	}
}
