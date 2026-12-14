package provider

import (
	"fmt"
	"testing"
)

func TestIsCatalogueGapNeedsBothSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"both", fmt.Errorf("%w: %w", ErrIncompleteEpisodeList, ErrNotCarried), true},
		{"gap error from the walk", eztvGapError{"x"}, true},
		{"probe-failure prefix", fmt.Errorf("%w: probe 429", ErrIncompleteEpisodeList), false},
		{"not carried alone", ErrNotCarried, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsCatalogueGap(c.err); got != c.want {
				t.Fatalf("IsCatalogueGap = %v, want %v", got, c.want)
			}
		})
	}
}

func TestListedWithCatalogueGapNeedsEpisodesAndAGap(t *testing.T) {
	cases := []struct {
		name   string
		listed int
		err    error
		want   bool
	}{
		{"episodes with a gap", 2, eztvGapError{"x"}, true},
		{"no episodes with a gap", 0, eztvGapError{"x"}, false},
		{"episodes with a probe-failure prefix", 2, fmt.Errorf("%w: probe 429", ErrIncompleteEpisodeList), false},
		{"episodes with no error", 2, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ListedWithCatalogueGap(c.listed, c.err); got != c.want {
				t.Fatalf("ListedWithCatalogueGap(%d, %v) = %v, want %v", c.listed, c.err, got, c.want)
			}
		})
	}
}

func TestIsCatalogueSourceOnlyForEZTV(t *testing.T) {
	if !IsCatalogueSource(NewEZTV()) {
		t.Error("EZTV holds only part of what exists and must say so")
	}
	if IsCatalogueSource(NewVidrock()) {
		t.Error("a provider without the marker is not a catalogue source")
	}
	if IsCatalogueSource(completeSource{NewVidrock()}) {
		t.Error("a provider whose marker answers false is not a catalogue source")
	}
}

type completeSource struct{ *Vidrock }

func (completeSource) CatalogueSource() bool { return false }
