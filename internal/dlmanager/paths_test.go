package dlmanager

import (
	"path/filepath"
	"strings"
	"testing"
)

var hostileTitles = []string{
	"../x",
	"../../../../etc/passwd",
	"a/b",
	`..\x`,
	"/etc/passwd",
	`C:\Windows\x`,
	"",
	".",
	"..",
	"CON",
	"Title.",
	"nul\x00byte",
	strings.Repeat("a", 5000),
	strings.Repeat("語", 5000),
	"Amélie",
}

func assertDirectChild(t *testing.T, parent, path string) {
	t.Helper()
	if got := filepath.Dir(path); got != parent {
		t.Errorf("%q: parent = %q, want %q", path, got, parent)
	}
	base := filepath.Base(path)
	if base == ".." || base == "." || len(base) > 255 || strings.ContainsRune(base, 0) {
		t.Errorf("unsafe file name %q", base)
	}
}

func TestMovieOutputPathStaysInDownloadDir(t *testing.T) {
	dir := t.TempDir()
	for _, title := range hostileTitles {
		for _, year := range []string{"", "2019", "../.."} {
			assertDirectChild(t, dir, MovieOutputPath(dir, title, year))
		}
	}
}

func TestEpisodeOutputPathStaysInShowSeasonDir(t *testing.T) {
	dir := t.TempDir()
	for _, show := range hostileTitles {
		for _, epTitle := range hostileTitles {
			path := EpisodeOutputPath(dir, show, "2019", 1, 2, epTitle)
			seasonDir := filepath.Dir(path)
			showDir := filepath.Dir(seasonDir)
			if filepath.Base(seasonDir) != "Season 01" {
				t.Errorf("%q: season folder = %q, want Season 01", path, filepath.Base(seasonDir))
			}
			assertDirectChild(t, dir, showDir)
			assertDirectChild(t, seasonDir, path)
		}
	}
}

func TestMovieOutputPathSeparatesSameTitleByYear(t *testing.T) {
	dir := "/downloads"
	a := MovieOutputPath(dir, "Dune", "1984")
	b := MovieOutputPath(dir, "Dune", "2021")
	if a == b {
		t.Fatalf("same-title works share %q", a)
	}
	if want := filepath.Join(dir, "Dune (2021).mkv"); b != want {
		t.Errorf("got %q, want %q", b, want)
	}
}

func TestMovieOutputPathWithoutUsableYear(t *testing.T) {
	for _, year := range []string{"", "TBA", "N/A", "19", "20199", " 2019"} {
		if got, want := MovieOutputPath("/downloads", "Dune", year), filepath.Join("/downloads", "Dune.mkv"); got != want {
			t.Errorf("year %q: got %q, want %q", year, got, want)
		}
	}
}

func TestEpisodeOutputPathSeparatesSameTitleShowsByYear(t *testing.T) {
	a := EpisodeOutputPath("/downloads", "Shogun", "1980", 1, 1, "Anjin")
	b := EpisodeOutputPath("/downloads", "Shogun", "2024", 1, 1, "Anjin")
	if filepath.Dir(filepath.Dir(a)) == filepath.Dir(filepath.Dir(b)) {
		t.Fatalf("same-title shows share folder %q", filepath.Dir(filepath.Dir(a)))
	}
	if want := filepath.Join("/downloads", "Shogun (2024)", "Season 01", "S01E01 - Anjin.mkv"); b != want {
		t.Errorf("got %q, want %q", b, want)
	}
}

func TestEpisodeOutputPathWithoutEpisodeTitle(t *testing.T) {
	got := EpisodeOutputPath("/downloads", "Show", "", 2, 10, "")
	if want := filepath.Join("/downloads", "Show", "Season 02", "S02E10.mkv"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMovieOutputPathKeepsYearOnOverlongTitles(t *testing.T) {
	long := strings.Repeat("a", 5000)
	if MovieOutputPath("/downloads", long, "1984") == MovieOutputPath("/downloads", long, "2021") {
		t.Fatal("overlong same-title works share a path")
	}
}

func TestEpisodeOutputPathKeepsEpisodeNumberWhenTitleHasSlash(t *testing.T) {
	a := EpisodeOutputPath("/downloads", "Show", "", 1, 1, "Part 1/2")
	b := EpisodeOutputPath("/downloads", "Show", "", 1, 2, "Part 2/2")
	if a == b {
		t.Fatalf("two episodes share %q", a)
	}
	if !strings.HasPrefix(filepath.Base(a), "S01E01") {
		t.Errorf("%q lost its episode number", a)
	}
}

func TestMovieOutputPathKeepsTextBeforeSlash(t *testing.T) {
	for _, title := range []string{"Face/Off", `Face\Off`} {
		if got, want := MovieOutputPath("/downloads", title, "1997"), filepath.Join("/downloads", "Face_Off (1997).mkv"); got != want {
			t.Errorf("%q: got %q, want %q", title, got, want)
		}
	}
}

func TestMovieOutputPathSeparatesTitlesSharingTextAfterSlash(t *testing.T) {
	for _, slashed := range []string{"Fate/Zero", `Fate\Zero`} {
		if a, b := MovieOutputPath("/downloads", slashed, "2011"), MovieOutputPath("/downloads", "Zero", "2011"); a == b {
			t.Errorf("%q and Zero share %q", slashed, a)
		}
	}
}

func TestEpisodeOutputPathSeparatesShowsSharingTextAfterSlash(t *testing.T) {
	for _, slashed := range []string{"Fate/Zero", `Fate\Zero`} {
		a := EpisodeOutputPath("/downloads", slashed, "2011", 1, 1, "Beginning")
		b := EpisodeOutputPath("/downloads", "Zero", "2011", 1, 1, "Beginning")
		if a == b {
			t.Errorf("%q and Zero share %q", slashed, a)
		}
		if want := filepath.Join("/downloads", "Fate_Zero (2011)", "Season 01", "S01E01 - Beginning.mkv"); a != want {
			t.Errorf("got %q, want %q", a, want)
		}
	}
}

func TestEpisodeOutputPathKeepsEpisodeTitleTextBeforeSlash(t *testing.T) {
	for _, sep := range []string{"/", `\`} {
		a := EpisodeOutputPath("/downloads", "Show", "", 1, 1, "Part 1"+sep+"2")
		b := EpisodeOutputPath("/downloads", "Show", "", 1, 1, "Part 2"+sep+"2")
		if a == b {
			t.Errorf("separator %q: episode titles share %q", sep, a)
		}
		if want := filepath.Join("/downloads", "Show", "Season 01", "S01E01 - Part 1_2.mkv"); a != want {
			t.Errorf("got %q, want %q", a, want)
		}
	}
}
