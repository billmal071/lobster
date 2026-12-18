// Package hlsvariant reads video heights from HLS variant attributes and
// quality labels.
package hlsvariant

import (
	"regexp"
	"strconv"
	"strings"
)

var resolutionRe = regexp.MustCompile(`(?:^|[:,])RESOLUTION=\d+x(\d+)(?:,|\s*$)`)

// Height returns the height in an EXT-X-STREAM-INF line's RESOLUTION
// attribute, or 0 when the line has none or it is malformed.
func Height(streamInf string) int {
	m := resolutionRe.FindStringSubmatch(streamInf)
	if m == nil {
		return 0
	}
	return positive(m[1])
}

// ParseLabel reads a quality label such as "1080", "720p" or "480P" as a
// height, or 0 when it names none ("best", "auto", "SD", "").
func ParseLabel(label string) int {
	return positive(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(label)), "p"))
}

// Label renders a height as a quality label, or "" when it is unknown.
func Label(height int) string {
	if height <= 0 {
		return ""
	}
	return strconv.Itoa(height)
}

func positive(digits string) int {
	if digits == "" || strings.TrimLeft(digits, "0123456789") != "" {
		return 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return n
}
