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

func TestAdmitsWithYearRequired(t *testing.T) {
	sequelRow := media.SearchResult{ID: "nyaa/Some%20Show?s=2", Title: "Some Show S2", Type: media.TV, Year: "2015"}
	sequelReq := func(year string, required bool) Request {
		return Request{ID: "tv/1", Title: "Some Show", Year: year, MediaType: media.TV, Season: 2, YearRequired: required}
	}
	titledReq := func(year string, required bool) Request {
		return Request{ID: "tv/1", Title: "Some Show Season 2", Year: year, MediaType: media.TV, Season: 1, YearRequired: required}
	}
	for _, tc := range []struct {
		name string
		c    media.SearchResult
		req  Request
		want bool
	}{
		{"empty year, sequel row for the requested season", sequelRow, sequelReq("", true), false},
		{"year TBA, sequel row for the requested season", sequelRow, sequelReq("TBA", true), false},
		{"whitespace year, sequel row for the requested season", sequelRow, sequelReq(" ", true), false},
		{"padded year, sequel row for the requested season", sequelRow, sequelReq(" 2013 ", true), false},
		{"empty year, sequel row named by the title", sequelRow, titledReq("", true), false},
		{"year TBA, sequel row named by the title", sequelRow, titledReq("TBA", true), false},
		{"empty year, the requested ID itself", media.SearchResult{ID: "tv/1", Type: media.TV}, sequelReq("", true), true},
		{"dated, sequel row for the requested season", sequelRow, sequelReq("2013", true), true},
		{"dated, sequel row named by the title", sequelRow, titledReq("2013", true), true},
		{"year 0, sequel row for the requested season", sequelRow, sequelReq("0", true), true},
		{"far-future year, sequel row for the requested season", sequelRow, sequelReq("9999", true), true},
		{"not required, empty year, sequel row for the requested season", sequelRow, sequelReq("", false), true},
		{"not required, empty year, sequel row named by the title", sequelRow, titledReq("", false), true},
		{"empty year, sequel row for another season", sequelRow, Request{ID: "tv/1", Title: "Some Show", MediaType: media.TV, Season: 3}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Admits(tc.c, tc.req); got != tc.want {
				t.Fatalf("Admits(%+v, %+v) = %v, want %v", tc.c, tc.req, got, tc.want)
			}
		})
	}
}

func TestResolveWithProviderNeverStreamsANyaaSequelRowForAYearlessRequiredYearRequest(t *testing.T) {
	p := &watchCountingSP{fakeSP: &fakeSP{searchResults: []media.SearchResult{{ID: "nyaa/Some%20Show?s=2", Title: "Some Show S2", Type: media.TV}}, stream: &media.Stream{URL: "https://cdn/x.m3u8"}}}
	req := Request{ID: "tv/1", Title: "Some Show", Year: "TBA", MediaType: media.TV, Season: 2, Episode: 1, YearRequired: true}

	got, stage, err := resolveWithProvider(p, req, func(string, ...any) {})
	if got != nil || err == nil || stage != "match" {
		t.Fatalf("got %v stage=%q err=%v, want a match-stage refusal", got, stage, err)
	}
	if p.watched != 0 {
		t.Fatalf("Watch called %d times for a Nyaa row whose year could not be checked", p.watched)
	}
}
