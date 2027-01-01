//go:build !windows

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHLSDownloadSucceedsAndLogsWhenItsStagedFilesCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	srv := makeHLSServer(t, 1)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	t.Cleanup(func() { os.Chmod(StagingDir(out), 0o755) })

	var logged []string
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, Logf: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		if err := os.Chmod(StagingDir(out), 0o555); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatalf("a finished download failed because its cleanup did: %v", err)
	}

	assertOutput(t, out, "FAKE_TS_SEGMENT_DATA_1234567890")
	if len(logged) != 1 || !strings.Contains(logged[0], "seg_00000.ts") {
		t.Errorf("logged %q, want one line naming the segment", logged)
	}
}
