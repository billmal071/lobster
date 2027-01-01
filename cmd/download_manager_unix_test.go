//go:build !windows

package cmd

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lobster/internal/config"
	"lobster/internal/dlmanager/engine"
	"lobster/internal/dlmanager/store"
)

func TestDebugLogNamesAStagedFileTheDownloadQueueCouldNotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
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

	dbPath, err := config.DownloadsDBPath()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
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
	s.Close()

	oldCfg := cfg
	cfg = config.Default()
	cfg.Debug = true
	cfg.APIURL = srv.URL
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { cfg = oldCfg; log.SetOutput(os.Stderr) })

	mgr, stop, err := initDownloadManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for status := ""; status != "completed"; {
		select {
		case p := <-mgr.Progress():
			if status = p.Status; status == "failed" {
				stop()
				t.Fatalf("download failed: %s", p.Error)
			}
		case <-deadline:
			t.Fatal("the download did not complete")
		}
	}
	stop()

	if got := logged.String(); !strings.Contains(got, "removing staged files") || !strings.Contains(got, "seg_00000.ts") {
		t.Errorf("debug log = %q, want the staged file that could not be removed", got)
	}
}
