package dlmanager

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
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

const longestStagingName = 255 - len(".parts")

func assertFitsStagingBudget(t *testing.T, path string) {
	t.Helper()
	base := filepath.Base(path)
	if len(base) > longestStagingName {
		t.Errorf("%d-byte name %q leaves no room for the staging suffix", len(base), base)
	}
	if !utf8.ValidString(base) {
		t.Errorf("name %q is not valid UTF-8", base)
	}
}

const cutMarker = `~[0-9a-f]{8}`

func assertBaseMatches(t *testing.T, path, pattern string) {
	t.Helper()
	if base := filepath.Base(path); !regexp.MustCompile(pattern).MatchString(base) {
		t.Errorf("got %d-byte name %q, want %s", len(base), base, pattern)
	}
}

func TestMovieOutputPathTitleBudget(t *testing.T) {
	const fits = longestStagingName - len(" (1997).mkv")
	const cut = fits - len("~01234567")
	for _, tc := range []struct {
		name, title, want string
	}{
		{"at limit", strings.Repeat("a", fits), fmt.Sprintf(`^a{%d} \(1997\)\.mkv$`, fits)},
		{"one over", strings.Repeat("a", fits+1), fmt.Sprintf(`^a{%d}%s \(1997\)\.mkv$`, cut, cutMarker)},
		{"multi-byte across the cut", strings.Repeat("a", cut-1) + strings.Repeat("語", 10), fmt.Sprintf(`^a{%d}%s \(1997\)\.mkv$`, cut-1, cutMarker)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MovieOutputPath("/downloads", tc.title, "1997")
			assertFitsStagingBudget(t, got)
			assertBaseMatches(t, got, tc.want)
		})
	}
}

func TestEpisodeOutputPathTitleBudget(t *testing.T) {
	const fits = longestStagingName - len("S01E02 - .mkv")
	const cut = fits - len("~01234567")
	for _, tc := range []struct {
		name, title, want string
	}{
		{"at limit", strings.Repeat("a", fits), fmt.Sprintf(`^S01E02 - a{%d}\.mkv$`, fits)},
		{"one over", strings.Repeat("a", fits+1), fmt.Sprintf(`^S01E02 - a{%d}%s\.mkv$`, cut, cutMarker)},
		{"multi-byte across the cut", strings.Repeat("a", cut-1) + strings.Repeat("語", 10), fmt.Sprintf(`^S01E02 - a{%d}%s\.mkv$`, cut-1, cutMarker)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EpisodeOutputPath("/downloads", "Show", "", 1, 2, tc.title)
			assertFitsStagingBudget(t, got)
			if filepath.Dir(got) != filepath.Join("/downloads", "Show", "Season 01") {
				t.Errorf("got %q, want it in /downloads/Show/Season 01", got)
			}
			assertBaseMatches(t, got, tc.want)
		})
	}
}

func TestLongestOutputPathsCanHoldStagingFiles(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("a", 5000)
	for _, path := range []string{
		MovieOutputPath(dir, long, "1997"),
		EpisodeOutputPath(dir, long, "1997", 1, 2, long),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating parent of %q: %v", path, err)
		}
		f, err := os.Create(path + ".part")
		if err != nil {
			t.Fatalf("creating .part: %v", err)
		}
		f.Close()
		if err := os.Mkdir(path+".parts", 0o755); err != nil {
			t.Fatalf("creating staging directory: %v", err)
		}
	}
}

func TestOutputPathsKeepLongTitlesSharingAPrefixApart(t *testing.T) {
	for _, n := range []int{238, 239, 240, 241, 245, 5000} {
		for _, unit := range []string{"a", "語"} {
			prefix := strings.Repeat(unit, n/len(unit))
			a, b := prefix+"A", prefix+"B"
			for _, year := range []string{"", "2021"} {
				pa, pb := MovieOutputPath("/downloads", a, year), MovieOutputPath("/downloads", b, year)
				if pa == pb {
					t.Errorf("movie %d×%q year %q: both titles map to %q", n, unit, year, filepath.Base(pa))
				}
				assertFitsStagingBudget(t, pa)
				assertFitsStagingBudget(t, pb)
				if year != "" && !strings.HasSuffix(pa, " (2021).mkv") {
					t.Errorf("movie %d×%q: year lost from %q", n, unit, filepath.Base(pa))
				}
			}
			ea := EpisodeOutputPath("/downloads", "Show", "", 1, 2, a)
			eb := EpisodeOutputPath("/downloads", "Show", "", 1, 2, b)
			if ea == eb {
				t.Errorf("episode %d×%q: both titles map to %q", n, unit, filepath.Base(ea))
			}
			if !strings.HasPrefix(filepath.Base(ea), "S01E02 - ") {
				t.Errorf("episode %d×%q: episode number lost from %q", n, unit, filepath.Base(ea))
			}
			assertFitsStagingBudget(t, ea)
			sa := filepath.Dir(filepath.Dir(EpisodeOutputPath("/downloads", a, "2021", 1, 2, "")))
			sb := filepath.Dir(filepath.Dir(EpisodeOutputPath("/downloads", b, "2021", 1, 2, "")))
			if sa == sb {
				t.Errorf("show %d×%q: both shows share folder %q", n, unit, filepath.Base(sa))
			}
			if !strings.HasSuffix(sa, " (2021)") || len(filepath.Base(sa)) > 255 {
				t.Errorf("show %d×%q: folder %d bytes, year kept %v", n, unit, len(filepath.Base(sa)), strings.HasSuffix(sa, " (2021)"))
			}
		}
	}
}

func TestOutputPathsKeepTitlesDifferingOnlyFarAfterTheCutApart(t *testing.T) {
	a := strings.Repeat("a", 4000) + "A" + strings.Repeat("a", 999)
	b := strings.Repeat("a", 4000) + "B" + strings.Repeat("a", 999)
	if MovieOutputPath("/downloads", a, "2021") == MovieOutputPath("/downloads", b, "2021") {
		t.Error("movies differing only after the cut share a path")
	}
}

func TestShortenedOutputPathIsStable(t *testing.T) {
	long := strings.Repeat("語", 2000)
	if MovieOutputPath("/downloads", long, "2021") != MovieOutputPath("/downloads", long, "2021") {
		t.Error("the same title maps to two paths")
	}
}

func TestTitlesThatSanitiseAlikeShareAPath(t *testing.T) {
	long := strings.Repeat("a", 300)
	for _, pair := range [][2]string{{"Mission: Impossible", "Mission? Impossible"}, {long + ":", long + "?"}} {
		if a, b := MovieOutputPath("/downloads", pair[0], "2021"), MovieOutputPath("/downloads", pair[1], "2021"); a != b {
			t.Errorf("%d-byte titles that sanitise alike got %q and %q", len(pair[0]), filepath.Base(a), filepath.Base(b))
		}
	}
}

func TestEmptyTitleOutputPaths(t *testing.T) {
	if got, want := MovieOutputPath("/downloads", "", "2021"), filepath.Join("/downloads", "untitled (2021).mkv"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := EpisodeOutputPath("/downloads", "", "", 1, 2, ""), filepath.Join("/downloads", "untitled", "Season 01", "S01E02.mkv"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOutputPathFoldersHaveNoTwoDotsInARowAndFilesEndInMkv(t *testing.T) {
	titles := append([]string{
		"Heat.mkv..parts",
		"Heat.mkv.\x00.parts",
		".\x00.",
		"./.parts",
		".\\.parts",
		".:.parts",
		". .parts",
		".\x01.parts",
		"a..b",
		"...",
		"trailing..",
		"trailing. ",
		strings.Repeat(".", 5000),
		strings.Repeat(".\x00", 5000),
		strings.Repeat("a", 240) + "..parts",
	}, hostileTitles...)
	for _, title := range titles {
		for _, year := range []string{"", "1995", "TBA"} {
			for _, path := range []string{
				MovieOutputPath("/downloads", title, year),
				EpisodeOutputPath("/downloads", title, year, 1, 1, ""),
				EpisodeOutputPath("/downloads", "Show", year, 1, 1, title),
			} {
				if dir := filepath.Dir(path); strings.Contains(dir, "..") {
					t.Errorf("title %.40q year %q: folder %.80q contains \"..\"", title, year, dir)
				}
				if !strings.HasSuffix(path, ".mkv") {
					t.Errorf("title %.40q year %q: file %.80q does not end in .mkv", title, year, filepath.Base(path))
				}
			}
		}
	}
}
