package hlsvariant

import (
	"strings"
	"testing"
)

func TestHeightReadsTheResolutionAttribute(t *testing.T) {
	cases := []struct {
		name, line string
		want       int
	}{
		{"typical", `#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS="avc1.640028"`, 1080},
		{"last attribute", `#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=852x480`, 480},
		{"first attribute", `#EXT-X-STREAM-INF:RESOLUTION=1280x720,BANDWIDTH=2000000`, 720},
		{"carriage return", "#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=640x360\r", 360},
		{"duplicate attribute keeps the first", `#EXT-X-STREAM-INF:RESOLUTION=1280x720,RESOLUTION=1920x1080`, 720},
		{"empty line", ``, 0},
		{"bandwidth only", `#EXT-X-STREAM-INF:BANDWIDTH=5000000,CODECS="avc1.640028"`, 0},
		{"no height", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1920x`, 0},
		{"no width", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=x1080`, 0},
		{"no separator", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1080`, 0},
		{"non-numeric", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=widexhigh`, 0},
		{"trailing junk", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1920x1080abc`, 0},
		{"zero height", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1920x0`, 0},
		{"oversized height", `#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1x` + strings.Repeat("9", 40), 0},
		{"another attribute ending in RESOLUTION", `#EXT-X-STREAM-INF:BANDWIDTH=1,MAX-RESOLUTION=1920x1080`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Height(tc.line); got != tc.want {
				t.Fatalf("Height(%q) = %d, want %d", tc.line, got, tc.want)
			}
		})
	}
}

func TestParseLabelReadsAHeightFromAQualityLabel(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"1080", 1080},
		{"720p", 720},
		{" 480P ", 480},
		{"2160p", 2160},
		{"", 0},
		{"best", 0},
		{"auto", 0},
		{"SD", 0},
		{"3D", 0},
		{"unknown", 0},
		{"p", 0},
		{"0", 0},
		{"-720", 0},
		{"+720", 0},
		{"720pp", 0},
		{"1080p60", 0},
		{strings.Repeat("9", 40), 0},
	}
	for _, tc := range cases {
		if got := ParseLabel(tc.in); got != tc.want {
			t.Errorf("ParseLabel(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestLabelRendersAKnownHeightAndNothingForAnUnknownOne(t *testing.T) {
	for h, want := range map[int]string{1080: "1080", 480: "480", 0: "", -1: ""} {
		if got := Label(h); got != want {
			t.Errorf("Label(%d) = %q, want %q", h, got, want)
		}
	}
}
