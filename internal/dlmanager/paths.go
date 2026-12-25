package dlmanager

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"lobster/internal/dlmanager/engine"
	"lobster/internal/httputil"
)

var releaseYear = regexp.MustCompile(`^[0-9]{4}$`)

const (
	fileExt          = ".mkv"
	maxFileNameBytes = 255 - len(engine.StagingSuffix)
)

// MovieOutputPath returns where a queued movie is saved: one file directly in
// dir, named "Title (Year).mkv", or "Title.mkv" when year is not a four-digit year.
func MovieOutputPath(dir, title, year string) string {
	suffix := yearSuffix(year) + fileExt
	return filepath.Join(dir, nameFromTitle(title, maxFileNameBytes-len(suffix))+suffix)
}

// EpisodeOutputPath returns where a queued episode is saved:
// dir/"Show (Year)"/"Season NN"/"SNNEMM - Episode Title.mkv".
func EpisodeOutputPath(dir, show, year string, season, episode int, episodeTitle string) string {
	name := fmt.Sprintf("S%02dE%02d", season, episode)
	if episodeTitle != "" {
		name += " - "
		name += nameFromTitle(episodeTitle, maxFileNameBytes-len(name)-len(fileExt))
	}
	return filepath.Join(dir,
		nameFromTitle(show, maxFileNameBytes-len(yearSuffix(year)))+yearSuffix(year),
		fmt.Sprintf("Season %02d", season),
		name+fileExt)
}

var pathSeparators = strings.NewReplacer("/", "_", `\`, "_")

func nameFromTitle(title string, maxBytes int) string {
	return httputil.SanitizeFilenameWithin(pathSeparators.Replace(title), maxBytes)
}

func yearSuffix(year string) string {
	if !releaseYear.MatchString(year) {
		return ""
	}
	return " (" + year + ")"
}
