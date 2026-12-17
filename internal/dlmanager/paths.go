package dlmanager

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"lobster/internal/httputil"
)

var releaseYear = regexp.MustCompile(`^[0-9]{4}$`)

// MovieOutputPath returns where a queued movie is saved: one file directly in
// dir, named "Title (Year).mkv", or "Title.mkv" when year is not a four-digit year.
func MovieOutputPath(dir, title, year string) string {
	return filepath.Join(dir, withYear(nameFromTitle(title), year)+".mkv")
}

// EpisodeOutputPath returns where a queued episode is saved:
// dir/"Show (Year)"/"Season NN"/"SNNEMM - Episode Title.mkv".
func EpisodeOutputPath(dir, show, year string, season, episode int, episodeTitle string) string {
	name := fmt.Sprintf("S%02dE%02d", season, episode)
	if episodeTitle != "" {
		name += " - " + nameFromTitle(episodeTitle)
	}
	return filepath.Join(dir,
		withYear(nameFromTitle(show), year),
		fmt.Sprintf("Season %02d", season),
		name+".mkv")
}

var pathSeparators = strings.NewReplacer("/", "_", `\`, "_")

func nameFromTitle(title string) string {
	return httputil.SanitizeFilename(pathSeparators.Replace(title))
}

func withYear(title, year string) string {
	if !releaseYear.MatchString(year) {
		return title
	}
	return fmt.Sprintf("%s (%s)", title, year)
}
