package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func vrSingleEntry(t *testing.T, name, typ, path, ctype, body string) *Vidrock {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Fprint(w, vrJSON([]vrSrv{{Name: name, Enc: vrSeal(t, vrKey(t), srv.URL+path), Lang: "English", Type: typ}}))
			return
		}
		w.Header().Set("Content-Type", ctype)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	v := NewVidrock()
	v.base, v.client, v.allowLocal = srv.URL, srv.Client(), true
	return v
}

func TestVidrockWatchMarksAnHLSEntryAsHLSWhenItsURLCarriesNoMarker(t *testing.T) {
	v := vrSingleEntry(t, "Orion", "hls", "/stream/abc", "application/octet-stream", "#EXTM3U\n#EXTINF:5,\nseg.ts\n")
	stream, err := v.Watch("tv/1", "1:1:1", "Default", "1080")
	if err != nil {
		t.Fatal(err)
	}
	if !stream.HLS {
		t.Fatalf("stream %+v: HLS = false for a type=hls entry", stream)
	}
}

func TestVidrockWatchLeavesAnMP4EntryNotHLSAndNotDeobfuscated(t *testing.T) {
	for _, name := range []string{"Orion", "Nova"} {
		v := vrSingleEntry(t, name, "mp4", "/p/direct.mp4", "video/mp4", "\x00\x00\x00\x18ftypmp42")
		stream, err := v.Watch("tv/1", "1:1:1", "Default", "1080")
		if err != nil {
			t.Fatal(err)
		}
		if stream.HLS || stream.Deobfuscate {
			t.Fatalf("%s mp4: HLS %v Deobfuscate %v, want both false", name, stream.HLS, stream.Deobfuscate)
		}
	}
}
