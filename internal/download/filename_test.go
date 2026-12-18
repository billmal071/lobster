package download

import "testing"

func TestOutputFilenameKeepsWholeTitle(t *testing.T) {
	for title, want := range map[string]string{
		"Face/Off":                 "Face_Off.mkv",
		`Face\Off`:                 "Face_Off.mkv",
		"Show - S01E01 - Part 1/2": "Show - S01E01 - Part 1_2.mkv",
		"The Matrix":               "The Matrix.mkv",
	} {
		if got := outputFilename(title); got != want {
			t.Errorf("outputFilename(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestOutputFilenameKeepsSlashedTitlesApart(t *testing.T) {
	for _, pair := range [][2]string{
		{"Fate/Zero", "Zero"},
		{`Fate\Zero`, "Zero"},
		{"Show - S01E01 - Part 1/2", "Show - S01E01 - Part 2/2"},
		{`Show - S01E01 - Part 1\2`, `Show - S01E01 - Part 2\2`},
	} {
		if a, b := outputFilename(pair[0]), outputFilename(pair[1]); a == b {
			t.Errorf("%q and %q both become %q", pair[0], pair[1], a)
		}
	}
}
