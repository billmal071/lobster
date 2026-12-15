package resolver

import (
	"testing"

	"lobster/internal/media"
)

func TestSameWorkWithYearRequired(t *testing.T) {
	dated := media.SearchResult{ID: "x1", Title: "Some Show", Type: media.TV, Year: "2020"}
	yearless := media.SearchResult{ID: "x1", Title: "Some Show", Type: media.TV}
	for _, tc := range []struct {
		name string
		c    media.SearchResult
		req  Request
		want bool
	}{
		{"yearless request, dated title match", dated, Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV, YearRequired: true}, false},
		{"yearless request, yearless title match", yearless, Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV, YearRequired: true}, false},
		{"yearless request without an ID", dated, Request{Title: "Some Show", MediaType: media.TV, YearRequired: true}, false},
		{"empty title, yearless request", media.SearchResult{ID: "x1", Type: media.TV, Year: "2020"}, Request{ID: "tv/1", MediaType: media.TV, YearRequired: true}, false},
		{"request year not a number", dated, Request{ID: "tv/1", Title: "Some Show", Year: "TBA", MediaType: media.TV, YearRequired: true}, false},
		{"request year 0", dated, Request{ID: "tv/1", Title: "Some Show", Year: "0", MediaType: media.TV, YearRequired: true}, false},
		{"same title, two years apart", dated, Request{ID: "tv/1", Title: "Some Show", Year: "2018", MediaType: media.TV, YearRequired: true}, false},
		{"same ID, yearless request", media.SearchResult{ID: "tv/1"}, Request{ID: "tv/1", YearRequired: true}, true},
		{"dated request, same-year title match", dated, Request{ID: "tv/1", Title: "Some Show", Year: "2020", MediaType: media.TV, YearRequired: true}, true},
		{"dated request, title match one year off", dated, Request{ID: "tv/1", Title: "Some Show", Year: "2021", MediaType: media.TV, YearRequired: true}, true},
		{"dated request, yearless title match", yearless, Request{ID: "tv/1", Title: "Some Show", Year: "2020", MediaType: media.TV, YearRequired: true}, true},
		{"not required, yearless request, dated title match", dated, Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV}, true},
		{"not required, request year not a number", dated, Request{ID: "tv/1", Title: "Some Show", Year: "TBA", MediaType: media.TV}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameWork(tc.c, tc.req); got != tc.want {
				t.Fatalf("SameWork(%+v, %+v) = %v, want %v", tc.c, tc.req, got, tc.want)
			}
		})
	}
}

func TestResolveWithProviderRefusesDuplicatedTitleMatchesForAYearlessRequiredYearRequest(t *testing.T) {
	row := media.SearchResult{ID: "tv/other", Title: "Some Show", Type: media.TV, Year: "2020"}
	p := &watchCountingSP{fakeSP: &fakeSP{searchResults: []media.SearchResult{row, row, {ID: "tv/other2", Title: "Some Show", Type: media.TV}}, stream: &media.Stream{URL: "https://cdn/x.m3u8"}}}
	req := Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV, Season: 1, Episode: 1, YearRequired: true}

	got, stage, err := resolveWithProvider(p, req, func(string, ...any) {})
	if got != nil || err == nil || stage != "match" {
		t.Fatalf("got %v stage=%q err=%v, want a match-stage refusal", got, stage, err)
	}
	if p.watched != 0 {
		t.Fatalf("Watch called %d times for a title-only match", p.watched)
	}
}

func TestResolveWithProviderStreamsTheSameIDAmongTitleMatchesForAYearlessRequiredYearRequest(t *testing.T) {
	rows := []media.SearchResult{
		{ID: "tv/other", Title: "Some Show", Type: media.TV, Year: "2020"},
		{ID: "tv/1", Title: "Some Show", Type: media.TV},
		{ID: "tv/1", Title: "Some Show", Type: media.TV},
	}
	p := &perIDSP{fakeSP: &fakeSP{searchResults: rows}, streams: map[string]*media.Stream{
		"tv/other": {URL: "https://cdn/other.m3u8"},
		"tv/1":     {URL: "https://cdn/right.m3u8"},
	}}
	req := Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV, Season: 1, Episode: 1, YearRequired: true}

	got, _, err := resolveWithProvider(p, req, func(string, ...any) {})
	if err != nil || got == nil || got.URL != "https://cdn/right.m3u8" {
		t.Fatalf("got %v / %v, want the stream of tv/1", got, err)
	}
}
