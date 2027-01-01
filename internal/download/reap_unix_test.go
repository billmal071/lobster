//go:build unix

package download

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestDownloadReapsFFmpegWhenItsProgressCannotBeRead(t *testing.T) {
	installFakeTools(t)
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FAKE_PIDS", pidFile)
	replaceFFmpeg(t, `#!/bin/sh
echo $$ >> "$FAKE_PIDS"
exec awk 'BEGIN { for (i = 0; i < 20000; i++) printf "0123456789"; print "" }'
`)

	if _, err := Download(testStream(), "Title", t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "reading ffmpeg progress") {
		t.Fatalf("err %v, want a progress read failure", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(raw))
	if len(pids) != maxDownloadRetries {
		t.Fatalf("ffmpeg ran %d times, want %d", len(pids), maxDownloadRetries)
	}
	for _, field := range pids {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("ffmpeg process %d was not reaped: %v", pid, err)
		}
	}
}
