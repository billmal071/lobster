package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"lobster/internal/media"
)

func TestStreamJSONIncludesOriginOnlyWhenSet(t *testing.T) {
	b, err := json.Marshal(streamJSON(&media.Stream{URL: "https://cdn.example/a.m3u8", Origin: "https://vidrock.to/x"}, "T"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"origin":"https://vidrock.to"`) {
		t.Fatalf("json = %s, want the normalised origin", b)
	}
	for _, o := range []string{"", "https://a.example\r\nX: 1"} {
		b, _ := json.Marshal(streamJSON(&media.Stream{URL: "https://cdn.example/a.m3u8", Origin: o}, "T"))
		if strings.Contains(string(b), "origin") {
			t.Errorf("origin %q: json = %s, want no origin key", o, b)
		}
		for _, k := range []string{`"title":"T"`, `"url":`, `"quality":`, `"subtitles":`} {
			if !strings.Contains(string(b), k) {
				t.Errorf("json = %s, missing %s", b, k)
			}
		}
	}
}

func TestStreamToResultCarriesTheNormalisedOrigin(t *testing.T) {
	res, err := streamToResultChecked(&media.Stream{URL: "https://cdn.example.com/a.m3u8", Referer: "https://vidrock.to/", Origin: "https://vidrock.to/"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "https://vidrock.to" {
		t.Fatalf("result origin = %q, want https://vidrock.to", res.Origin)
	}
	res, _ = streamToResultChecked(&media.Stream{URL: "https://cdn.example.com/a.m3u8", Origin: "https://a.example\r\nX: 1"})
	if res.Origin != "" {
		t.Fatalf("result origin = %q, want an unsafe origin dropped", res.Origin)
	}
}
