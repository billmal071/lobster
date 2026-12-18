package extract

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func megacloudPlaylistServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func megacloudLadder(heights ...int) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, h := range heights {
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d\n%dp/index.m3u8\n", h*3000, h*16/9, h, h)
	}
	return b.String()
}

func TestMegaCloudSelectStreamReportsTheVariantItPicks(t *testing.T) {
	cases := []struct {
		name, quality, body, wantSuffix, wantQuality string
	}{
		{"request met", "1080", megacloudLadder(1080, 720, 480), "/1080p/index.m3u8", "1080"},
		{"ladder tops out under the request", "1080", megacloudLadder(720, 480), "/720p/index.m3u8", "720"},
		{"best", "best", megacloudLadder(480, 1080, 720), "/1080p/index.m3u8", "1080"},
		{"duplicate heights", "720", megacloudLadder(720, 720, 480), "/720p/index.m3u8", "720"},
		{"single media playlist", "1080", "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6,\nseg0.ts\n", "/master.m3u8", ""},
		{"bandwidth-only ladder", "1080", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=9000\nhi.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nlo.m3u8\n", "/master.m3u8", ""},
		{"resolution without height", "1080", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=9000,RESOLUTION=1920x\nhi.m3u8\n", "/master.m3u8", ""},
		{"not a playlist", "1080", "<html>blocked</html>", "/master.m3u8", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := megacloudPlaylistServer(t, tc.body)
			m := &MegaCloudExtractor{client: srv.Client()}
			gotURL, gotQuality := m.selectStream([]source{{File: srv.URL + "/master.m3u8"}}, tc.quality, "")
			if !strings.HasSuffix(gotURL, tc.wantSuffix) {
				t.Fatalf("URL = %q, want suffix %q", gotURL, tc.wantSuffix)
			}
			if gotQuality != tc.wantQuality {
				t.Fatalf("quality = %q, want %q", gotQuality, tc.wantQuality)
			}
		})
	}
}

func TestMegaCloudSelectStreamReportsNothingForADirectFile(t *testing.T) {
	m := &MegaCloudExtractor{client: http.DefaultClient}
	gotURL, gotQuality := m.selectStream([]source{{File: "https://cdn.example/1080/video.mp4"}}, "1080", "")
	if gotURL != "https://cdn.example/1080/video.mp4" || gotQuality != "" {
		t.Fatalf("got (%q, %q), want the file with no quality: a 1080 in the URL is not a measured height", gotURL, gotQuality)
	}
}
