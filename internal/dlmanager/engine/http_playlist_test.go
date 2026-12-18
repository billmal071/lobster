package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPDownloadRefusesAnHLSPlaylistBody(t *testing.T) {
	for name, body := range map[string]string{
		"plain":              "#EXTM3U\n#EXTINF:5,\nseg0.ts\n",
		"bom and whitespace": "\ufeff \r\n#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv.m3u8\n",
	} {
		t.Run(name, func(t *testing.T) {
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			out := filepath.Join(t.TempDir(), "output.mkv")
			e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond}
			err := e.Download(context.Background(), srv.URL+"/stream/abc", out, Headers{}, nil)
			if !errors.Is(err, errPlaylistBody) || !strings.Contains(err.Error(), "HLS playlist") {
				t.Fatalf("err = %v, want the playlist refusal", err)
			}
			if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
				t.Fatalf("output file exists (%v); a playlist must not be saved as the video", statErr)
			}
			if _, statErr := os.Stat(out + ".part"); !os.IsNotExist(statErr) {
				t.Fatalf("part file exists (%v)", statErr)
			}
			if n := atomic.LoadInt32(&hits); n != 1 {
				t.Fatalf("server hit %d times; a playlist body is not a transient failure", n)
			}
		})
	}
}

func TestHTTPDownloadKeepsABodyThatOnlyMentionsEXTM3ULater(t *testing.T) {
	const body = "\x00\x00\x00\x18ftypmp42 #EXTM3U"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "output.mkv")
	e := &HTTPEngine{Client: srv.Client()}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != body {
		t.Fatalf("saved %q, want %q", got, body)
	}
}

func TestHTTPDownloadFailsWhenTheBodyErrorSurfacesOnlyDuringThePlaylistCheck(t *testing.T) {
	out := filepath.Join(t.TempDir(), "output.mkv")
	e := &HTTPEngine{Client: &http.Client{Transport: errOnceTransport{}}, RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), "https://cdn.example/video.mp4", out, Headers{}, nil); err == nil {
		got, _ := os.ReadFile(out)
		t.Fatalf("a read error seen only by the playlist check was dropped and %d bytes saved as the video", len(got))
	}
}
