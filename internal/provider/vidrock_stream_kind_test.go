package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVidrockWatchMarksOnlyAnHLSEntryAsHLS(t *testing.T) {
	const capped = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2,RESOLUTION=1920x1080\n/stream/tall\n#EXT-X-STREAM-INF:BANDWIDTH=1,RESOLUTION=1280x720\n/stream/short\n"
	for _, tc := range []struct {
		name, typ, body, wantPath string
		want                      bool
	}{
		{"markerless media playlist", "hls", "#EXTM3U\n#EXTINF:5,\nseg.ts\n", "/stream/abc", true},
		{"markerless capped variant", "HLS", capped, "/stream/short", true},
		{"direct file", "mp4", "\x00\x00\x00\x18ftypmp42", "/stream/abc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/") {
					fmt.Fprint(w, vrJSON([]vrSrv{{Name: "Orion", Enc: vrSeal(t, vrKey(t), srv.URL+"/stream/abc"), Lang: "English", Type: tc.typ}}))
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			v := NewVidrock()
			v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true

			stream, err := v.Watch("tv/1", "1:1:1", "Default", "720")
			if err != nil {
				t.Fatal(err)
			}
			if stream.URL != srv.URL+tc.wantPath || stream.HLS != tc.want {
				t.Fatalf("stream URL %q HLS %v, want path %q HLS %v", stream.URL, stream.HLS, tc.wantPath, tc.want)
			}
		})
	}
}
