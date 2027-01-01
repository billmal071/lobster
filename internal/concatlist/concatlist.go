// Package concatlist writes the lines of a list file for ffmpeg's concat
// demuxer.
package concatlist

import (
	"fmt"
	"strings"
)

// Entry returns the "file" line for path, without a line end. The path is
// put in single quotes, where ffmpeg takes every character literally,
// backslash included; a quote in it is written by closing the quotes,
// escaping the quote and opening them again. A path with a line break or a
// NUL cannot be written on one line and is refused.
func Entry(path string) (string, error) {
	if strings.ContainsAny(path, "\n\r\x00") {
		return "", fmt.Errorf("concat list: %q cannot be written on one line", path)
	}
	return "file '" + strings.ReplaceAll(path, "'", `'\''`) + "'", nil
}
