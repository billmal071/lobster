package httputil

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFilenameFromTitle(t *testing.T) {
	tests := []struct {
		name, title, want string
	}{
		{"slash", "Face/Off", "Face_Off"},
		{"backslash", `Face\Off`, "Face_Off"},
		{"episode title with slash", "Part 1/2", "Part 1_2"},
		{"leading and trailing slashes", "/Face/Off/", "_Face_Off_"},
		{"leading and trailing backslashes", `\Face\Off\`, "_Face_Off_"},
		{"only slashes", "///", "___"},
		{"only backslashes", `\\\`, "___"},
		{"unicode", "Amélie/天気の子", "Amélie_天気の子"},
		{"clean title", "BoJack Horseman", "BoJack Horseman"},
		{"clean title with other characters", "Spider-Man: No Way Home", "Spider-Man_ No Way Home"},
		{"empty", "", "untitled"},
		{"dot dot", "..", "_"},
		{"traversal", "../../etc/passwd", "____etc_passwd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FilenameFromTitle(tt.title); got != tt.want {
				t.Errorf("FilenameFromTitle(%q) = %q, want %q", tt.title, got, tt.want)
			}
		})
	}
}

func TestFilenameFromTitleKeepsTitlesSharingTextAfterSlashApart(t *testing.T) {
	for _, slashed := range []string{"Fate/Zero", `Fate\Zero`} {
		if a, b := FilenameFromTitle(slashed), FilenameFromTitle("Zero"); a == b {
			t.Errorf("%q and %q both become %q", slashed, "Zero", a)
		}
	}
}

func TestFilenameFromTitleLongTitleIsOneElement(t *testing.T) {
	title := strings.Repeat("a/", 1000) + strings.Repeat("語", 1000)
	got := FilenameFromTitle(title)
	if strings.ContainsAny(got, `/\`) || filepath.Base(got) != got {
		t.Fatalf("got %d-byte name with a separator", len(got))
	}
	if !strings.HasPrefix(got, "a_a_") {
		t.Errorf("text before the first slash was lost: starts %q", got[:8])
	}
}
