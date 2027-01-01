//go:build !windows

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lobster/internal/config"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

func TestDebugLogNamesAStagedFileTheDownloadQueueCouldNotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:10.0,\nseg.ts\n#EXT-X-ENDLIST\n")
	}))
	defer srv.Close()

	out := filepath.Join(dir, "out.mkv")
	staging := engine.StagingDir(out)
	if err := os.Mkdir(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "seg_00000.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staging, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(staging, 0o755) })

	s, err := store.Open(filepath.Join(dir, "downloads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id, err := s.InsertDownload(&store.Download{
		Title: "T", MediaTitle: "T", MediaType: "movie", OutputPath: out,
		StreamURL: srv.URL + "/playlist.m3u8", StreamType: "hls", Status: "queued",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSegments(id, []store.Segment{{Idx: 0, URL: srv.URL + "/seg.ts"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSegmentDone(id, 0); err != nil {
		t.Fatal(err)
	}

	oldCfg := cfg
	cfg = config.Default()
	cfg.Debug = true
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { cfg = oldCfg; log.SetOutput(os.Stderr) })

	_, hlsEng := newQueueEngines(cfg, s)
	hlsEng.Client = srv.Client()
	if err := hlsEng.ResumeWithID(context.Background(), id, srv.URL+"/playlist.m3u8", out, engine.Headers{}, nil); err != nil {
		t.Fatalf("download failed: %v", err)
	}

	if got := logged.String(); !strings.Contains(got, "removing staged files") || !strings.Contains(got, "seg_00000.ts") {
		t.Errorf("debug log = %q, want the staged file that could not be removed", got)
	}
}
