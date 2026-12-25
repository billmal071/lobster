package dlmanager

import (
	"path/filepath"
	"strings"
	"testing"

	"lobster/internal/dlmanager/engine"
)

func TestNoLibraryPathIsOrLiesInsideAStagingDirectory(t *testing.T) {
	const root = "/downloads"
	years := []string{"", "1995", "TBA"}
	seeds := append([]string{
		"Heat",
		"Heat (1995).mkv",
		"Heat (1995).mkv.parts",
		"Heat.mkv..parts",
		"Heat.mkv.\x00.parts",
		"Heat (1995).mkv.\x00.parts",
		"Heat\x00.mkv.\x00\x00.parts\x00",
		".\x00.",
		".\x00.parts",
		"./.parts",
		".\\.parts",
		".:.parts",
		".*.parts",
		".?.parts",
		".\".parts",
		".<.parts",
		".>.parts",
		".|.parts",
		". .parts",
		".\x01.parts",
		"S01E01.mkv",
		"Season 01",
		"..parts",
		".parts",
		"parts",
		"a..b",
		"...",
		"....",
		"trailing.",
		"trailing..",
		"trailing. ",
		strings.Repeat(".", 5000),
		strings.Repeat("a", 5000),
		strings.Repeat("a", 240) + "..parts",
	}, hostileTitles...)

	titles := append([]string{}, seeds...)
	for _, seed := range seeds {
		for _, year := range years {
			movie := filepath.Base(MovieOutputPath(root, seed, year))
			episode := filepath.Base(EpisodeOutputPath(root, "Show", year, 1, 1, seed))
			titles = append(titles, movie+engine.StagingSuffix, episode+engine.StagingSuffix, seed+engine.StagingSuffix)
			for _, between := range []string{"\x00", "/", `\`, ":", "*", "?", `"`, "<", ">", "|", " ", "\x01"} {
				titles = append(titles, movie+"."+between+".parts", episode+"."+between+".parts")
			}
		}
	}

	var outputs []string
	for _, title := range titles {
		for _, year := range years {
			outputs = append(outputs, MovieOutputPath(root, title, year))
			for _, season := range []int{-1, 0, 1, 100} {
				outputs = append(outputs,
					EpisodeOutputPath(root, title, year, season, 1, ""),
					EpisodeOutputPath(root, title, year, season, 1, title),
					EpisodeOutputPath(root, "Show", year, season, 1, title))
			}
		}
	}

	staging := make(map[string]string, len(outputs))
	for _, out := range outputs {
		dir := engine.StagingDir(out)
		if filepath.Dir(dir) != filepath.Dir(out) {
			t.Fatalf("staging directory %q is not beside %q", dir, out)
		}
		if n := len(filepath.Base(dir)); n > 255 {
			t.Errorf("staging name of %q is %d bytes, over 255", out, n)
		}
		staging[dir] = out
	}

	for _, out := range outputs {
		for p := out; p != root && p != filepath.Dir(p); p = filepath.Dir(p) {
			if owner, ok := staging[p]; ok {
				delete(staging, p)
				t.Errorf("library path %q is or lies inside %q, the staging directory of %q", out, p, owner)
			}
		}
	}
}
