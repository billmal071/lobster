package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"lobster/internal/config"
	"lobster/internal/dlmanager/engine"
)

func TestQueueHLSEngineRefusesALoopbackPlaylist(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4,\nseg0.ts\n"))
	}))
	defer srv.Close()

	_, hlsEng := newQueueEngines(&config.Config{MaxRetries: 1}, nil)
	out := filepath.Join(t.TempDir(), "out.mp4")
	if err := hlsEng.Download(context.Background(), srv.URL+"/m.m3u8", out, engine.Headers{}, nil); err == nil {
		t.Fatal("the queue's HLS engine fetched a loopback playlist")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("loopback server reached %d times", n)
	}
}
