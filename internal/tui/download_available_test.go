package tui

import (
	"fmt"
	"strings"
	"testing"

	"lobster/internal/media"
)

func episodesNumbered(nums ...int) []media.Episode {
	eps := make([]media.Episode, len(nums))
	for i, n := range nums {
		eps[i] = media.Episode{ID: fmt.Sprint("e", i), Number: n}
	}
	return eps
}

func TestAvailableEpisodesLabel(t *testing.T) {
	cases := []struct {
		name     string
		nums     []int
		maxWidth int
		want     string
	}{
		{"gap", []int{1, 3}, 40, "1, 3"},
		{"contiguous", []int{1, 2, 3}, 40, "1-3"},
		{"starts above one with gap", []int{2, 4, 5}, 40, "2, 4-5"},
		{"run then single", []int{1, 2, 3, 4, 6}, 40, "1-4, 6"},
		{"single episode", []int{7}, 40, "7"},
		{"empty", nil, 40, ""},
		{"starts above one", []int{3, 4, 5}, 40, "3-5"},
		{"unsorted and duplicated", []int{3, 1, 2, 2, 5}, 40, "1-3, 5"},
		{"truncated at a run boundary", []int{1, 3, 5, 7, 9, 11, 13, 15, 17, 19}, 25, "1, 3, 5, 7, 9, 11, 13, …"},
		{"exactly fits", []int{1, 3, 5, 7, 9, 11, 13, 15}, 25, "1, 3, 5, 7, 9, 11, 13, 15"},
		{"nothing fits", []int{1, 3}, 3, "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := availableEpisodesLabel(episodesNumbered(tc.nums...), tc.maxWidth); got != tc.want {
				t.Fatalf("availableEpisodesLabel(%v, %d) = %q, want %q", tc.nums, tc.maxWidth, got, tc.want)
			}
		})
	}
}

func TestAvailableEpisodesLabelSelectsExactlyTheListedEpisodes(t *testing.T) {
	for _, nums := range [][]int{{1, 3}, {2, 4, 5}, {1, 2, 3, 4, 6}, {3, 1, 2, 2, 5}} {
		eps := episodesNumbered(nums...)
		matched, err := parseEpisodeRange(availableEpisodesLabel(eps, 40), eps)
		if err != nil {
			t.Fatalf("%v: %v", nums, err)
		}
		want := map[int]bool{}
		for _, n := range nums {
			want[n] = true
		}
		if len(matched) != len(want) {
			t.Fatalf("%v: label selects %d episodes, want %d", nums, len(matched), len(want))
		}
	}
}

func rangeDialogView(nums ...int) string {
	d := newDownloadDialog()
	d.active = true
	d.step = dlStepRangeInput
	d.episodes = episodesNumbered(nums...)
	return d.View(80, 40)
}

func boxLineCount(view string) int {
	n := 0
	for _, line := range strings.Split(view, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func TestRangeDialogNeverAdvertisesAMissingEpisode(t *testing.T) {
	view := rangeDialogView(1, 3)
	if !strings.Contains(view, "Available: 1, 3") || strings.Contains(view, "1-3") {
		t.Fatalf("range dialog for episodes [1 3] should list 1, 3:\n%s", view)
	}
}

func TestRangeDialogContiguousListUnchanged(t *testing.T) {
	if view := rangeDialogView(1, 2, 3); !strings.Contains(view, "Available: 1-3") {
		t.Fatalf("range dialog for episodes [1 2 3] should show 1-3:\n%s", view)
	}
}

func TestRangeDialogLongGappyListKeepsItsHeight(t *testing.T) {
	var odd []int
	for n := 1; n < 200; n += 2 {
		odd = append(odd, n)
	}
	got, want := boxLineCount(rangeDialogView(odd...)), boxLineCount(rangeDialogView(1, 2, 3))
	if got != want {
		t.Fatalf("long gappy list renders %d lines, want %d:\n%s", got, want, rangeDialogView(odd...))
	}
}

func TestRangeDialogLabelFillsTheLineWithoutWrapping(t *testing.T) {
	want := boxLineCount(rangeDialogView(1, 2, 3))
	fits := rangeDialogView(1, 3, 5, 7, 9, 11, 13, 99)
	if !strings.Contains(fits, "Available: 1, 3, 5, 7, 9, 11, 13, 99") || boxLineCount(fits) != want {
		t.Fatalf("a label that exactly fills the line should show in full on one line:\n%s", fits)
	}
	if over := rangeDialogView(1, 3, 5, 7, 9, 11, 13, 100); boxLineCount(over) != want {
		t.Fatalf("a label one cell too wide should be truncated, not wrapped:\n%s", over)
	}
}

func TestRangeDialogWithNoEpisodesShowsNoAvailableLine(t *testing.T) {
	if view := rangeDialogView(); strings.Contains(view, "Available:") {
		t.Fatalf("range dialog with no episodes should not show an Available line:\n%s", view)
	}
}
