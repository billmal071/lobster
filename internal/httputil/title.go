package httputil

import "strings"

var titlePathSeparators = strings.NewReplacer("/", "_", `\`, "_")

func FilenameFromTitle(title string) string {
	return SanitizeFilename(titlePathSeparators.Replace(title))
}
