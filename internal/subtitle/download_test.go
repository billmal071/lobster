package subtitle

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"lobster/internal/media"
)

func TestDownloadKeepsTracksThatShareAFileName(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("WEBVTT " + r.URL.Path))
	}))
	defer srv.Close()
	prev := newDownloadClient
	newDownloadClient = srv.Client
	t.Cleanup(func() { newDownloadClient = prev })

	td := &TempDir{path: t.TempDir()}
	first, err := td.Download(media.Subtitle{URL: srv.URL + "/en/sub.vtt"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := td.Download(media.Subtitle{URL: srv.URL + "/es/sub.vtt"})
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatalf("both downloads were written to %s", first)
	}
	for path, want := range map[string]string{first: "WEBVTT /en/sub.vtt", second: "WEBVTT /es/sub.vtt"} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s holds %q, want %q", path, got, want)
		}
		if filepath.Ext(path) != ".vtt" || filepath.Dir(path) != td.path {
			t.Errorf("%s is not a .vtt file in the staging directory", path)
		}
	}
}
