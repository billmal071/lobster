package dlmanager

import (
	"fmt"
	"path/filepath"
	"regexp"

	"lobster/internal/httputil"
)

var releaseYear = regexp.MustCompile(`^[0-9]{4}$`)

// MovieOutputPath returns where a queued movie is saved: one file directly in
// dir, named "Title (Year).mkv", or "Title.mkv" when year is not a four-digit year.
func MovieOutputPath(dir, title, year string) string {
	return filepath.Join(dir, withYear(httputil.SanitizeFilename(title), year)+".mkv")
}

// EpisodeOutputPath returns where a queued episode is saved:
// dir/"Show (Year)"/"Season NN"/"SNNEMM - Episode Title.mkv".
func EpisodeOutputPath(dir, show, year string, season, episode int, episodeTitle string) string {
	label := fmt.Sprintf("S%02dE%02d", season, episode)
	if episodeTitle != "" {
		label += " - " + episodeTitle
	}
	return filepath.Join(dir,
		withYear(httputil.SanitizeFilename(show), year),
		fmt.Sprintf("Season %02d", season),
		httputil.SanitizeFilename(label)+".mkv")
}

func withYear(title, year string) string {
	if !releaseYear.MatchString(year) {
		return title
	}
	return fmt.Sprintf("%s (%s)", title, year)
}
