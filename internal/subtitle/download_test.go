package subtitle

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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

func serveZip(t *testing.T, name, body string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/pack.zip"
}

func TestDownloadAndExtractKeepsArchivesThatShareAnEntryName(t *testing.T) {
	td := &TempDir{path: t.TempDir()}
	client := NewSubDL("stub-key")
	first, err := client.DownloadAndExtract(serveZip(t, "Movie.2020.srt", "first"), td, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.DownloadAndExtract(serveZip(t, "Movie.2020.srt", "second"), td, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatalf("both archives were extracted to %s", first)
	}
	for path, want := range map[string]string{first: "first", second: "second"} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s holds %q, want %q", path, got, want)
		}
		if filepath.Ext(path) != ".srt" || filepath.Dir(path) != td.path {
			t.Errorf("%s is not a .srt file in the staging directory", path)
		}
	}
}

func TestDownloadAndExtractStagesAnEntryWithALongName(t *testing.T) {
	td := &TempDir{path: t.TempDir()}
	path, err := NewSubDL("stub-key").DownloadAndExtract(serveZip(t, strings.Repeat("a", 251)+".srt", "body"), td, 0, 0)
	if err != nil {
		t.Fatalf("DownloadAndExtract: %v", err)
	}
	if base := filepath.Base(path); len(base) > 255 || filepath.Ext(base) != ".srt" {
		t.Errorf("staged as %q (%d bytes), want a .srt name of at most %d bytes", base, len(base), 255)
	}
}

func TestDownloadStagesNamesOfAnyLength(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("WEBVTT"))
	}))
	defer srv.Close()
	prev := newDownloadClient
	newDownloadClient = srv.Client
	t.Cleanup(func() { newDownloadClient = prev })

	for name, segment := range map[string]string{
		"246 ASCII bytes": strings.Repeat("a", 246) + ".vtt",
		"multibyte":       strings.Repeat("é", 130) + ".vtt",
		"multibyte cut":   "a" + strings.Repeat("日", 90) + ".vtt",
		"empty":           "",
		"short":           "english.vtt",
	} {
		t.Run(name, func(t *testing.T) {
			td := &TempDir{path: t.TempDir()}
			path, err := td.Download(media.Subtitle{URL: srv.URL + "/" + segment})
			if err != nil {
				t.Fatalf("Download: %v", err)
			}
			base := filepath.Base(path)
			if len(base) > 255 || !utf8.ValidString(base) || filepath.Ext(base) != ".vtt" {
				t.Errorf("staged as %q (%d bytes), want valid UTF-8 ending .vtt within %d bytes", base, len(base), 255)
			}
		})
	}
}

func TestCapFileNameEdges(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		limit    int
		want     string
	}{
		{"at the limit", "abcd.vtt", 8, "abcd.vtt"},
		{"one over", "abcde.vtt", 8, "abcd.vtt"},
		{"extension as long as the limit", "a." + strings.Repeat("x", 9), 10, "a.xxxxxxxx"},
		{"no extension", strings.Repeat("b", 12), 10, strings.Repeat("b", 10)},
		{"rune at the cut", "aé.vtt", 6, "a.vtt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := capFileName(tc.in, tc.limit)
			if got != tc.want || len(got) > tc.limit || !utf8.ValidString(got) {
				t.Errorf("capFileName(%q, %d) = %q, want %q", tc.in, tc.limit, got, tc.want)
			}
		})
	}
}
