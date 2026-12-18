package extract

import "testing"

func TestByseChooseSourceReportsTheChosenSourcesHeight(t *testing.T) {
	ladder := []byseSource{
		{URL: "https://cdn.example/1080.m3u8", Height: 1080},
		{URL: "https://cdn.example/720.m3u8", Height: 720},
		{URL: "https://cdn.example/480.m3u8", Height: 480},
	}
	cases := []struct {
		name, quality  string
		sources        []byseSource
		wantURL, wantQ string
	}{
		{"request met", "1080", ladder, "https://cdn.example/1080.m3u8", "1080"},
		{"no exact height keeps a taller first source", "900", ladder, "https://cdn.example/1080.m3u8", "1080"},
		{"ladder tops out under the request", "1080", ladder[1:], "https://cdn.example/720.m3u8", "720"},
		{"best", "best", ladder[1:], "https://cdn.example/720.m3u8", "720"},
		{"no height on the source", "1080", []byseSource{{URL: "https://cdn.example/master.m3u8"}}, "https://cdn.example/master.m3u8", ""},
		{"empty quality keeps the first", "", ladder[1:], "https://cdn.example/720.m3u8", "720"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotQ := byseChooseSource(tc.sources, tc.quality)
			if gotURL != tc.wantURL || gotQ != tc.wantQ {
				t.Fatalf("byseChooseSource = (%q, %q), want (%q, %q)", gotURL, gotQ, tc.wantURL, tc.wantQ)
			}
		})
	}
}
