//go:build unix

package download

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lobster/internal/media"
	"lobster/internal/safefile"
)

func TestDownloadRefusesAnOutputAnotherDownloadHoldsAndKeepsItsWorkFiles(t *testing.T) {
	tools := installFakeTools(t)
	dir := t.TempDir()
	output := filepath.Join(dir, "Show.mkv")
	if err := os.WriteFile(output+partSuffix, []byte("theirs"), 0o644); err != nil {
		t.Fatal(err)
	}
	other, err := safefile.LockOutput(output)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Unlock()

	if _, err := Download(testStream(), "Show", dir, ""); !errors.Is(err, safefile.ErrInUse) {
		t.Errorf("Download = %v, want ErrInUse", err)
	}
	assertContent(t, output+partSuffix, "theirs")
	assertGone(t, output)
	if calls := tools.calls(t); len(calls) != 0 {
		t.Errorf("ffmpeg ran %d times, want none", len(calls))
	}
}

func TestDownloadHoldsItsOutputWhileFFmpegRunsAndReleasesIt(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
	}{{"finished", ""}, {"failed", "1"}} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeTools(t)
			t.Setenv("FAKE_FAIL", tc.fail)
			dir := t.TempDir()
			output := filepath.Join(dir, "Show.mkv")
			attempt := runAttempt
			t.Cleanup(func() { runAttempt = attempt })
			attempts := 0
			runAttempt = func(ffmpegPath string, stream *media.Stream, title, subFile, outputPath string) (*unpublished, error) {
				attempts++
				if l, err := safefile.LockOutput(outputPath); !errors.Is(err, safefile.ErrInUse) {
					t.Errorf("lock during an attempt = %v, %v, want ErrInUse", l, err)
				}
				return attempt(ffmpegPath, stream, title, subFile, outputPath)
			}

			_, err := Download(testStream(), "Show", dir, "")
			if failed := err != nil; failed != (tc.fail != "") {
				t.Fatalf("Download = %v", err)
			}
			if attempts == 0 {
				t.Fatal("no attempt ran")
			}
			assertGone(t, output+".lock")
			l, err := safefile.LockOutput(output)
			if err != nil {
				t.Fatal(err)
			}
			l.Unlock()
		})
	}
}

func TestDownloadSkipsACompleteVideoInADirectoryItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to any directory")
	}
	installFakeTools(t)
	t.Setenv("FAKE_DURATION", "60")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Show.mkv"), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	if _, err := Download(testStream(), "Show", dir, ""); err != nil {
		t.Fatalf("Download = %v, want the complete video skipped", err)
	}
}

func TestDownloadKeepsASecondOneOutWhileItResumesJoinsAndStartsOver(t *testing.T) {
	tools := installFakeTools(t)
	failFirstAttempt(t)
	t.Setenv("FAKE_JOINED", "8=other")
	dir := t.TempDir()
	path := childPath
	t.Cleanup(func() { childPath = path })
	var during []string
	childPath = func(s *safefile.Stage, cmd *exec.Cmd) (string, error) {
		during = append(during, strings.TrimPrefix(filepath.Base(s.File().Name()), "Show.mkv"))
		if _, err := Download(testStream(), "Show", dir, ""); !errors.Is(err, safefile.ErrInUse) {
			t.Errorf("second Download during %v = %v, want ErrInUse", during, err)
		}
		return path(s, cmd)
	}

	out, err := Download(testStream(), "Show", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{partSuffix, restSuffix, joinSuffix, partSuffix}
	if !slices.Equal(during, want) {
		t.Fatalf("ffmpeg wrote %v, want %v", during, want)
	}
	if n := len(tools.calls(t)); n != len(want) {
		t.Fatalf("ffmpeg ran %d times, want %d", n, len(want))
	}
	assertContent(t, out, "video")
	assertOnly(t, dir, "Show.mkv")
}
