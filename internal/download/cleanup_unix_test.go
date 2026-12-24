//go:build !windows

package download

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDownloadPublishesWithTheUmaskMode(t *testing.T) {
	installFakeTools(t)
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)

	for _, resume := range []bool{false, true} {
		dir := t.TempDir()
		out := filepath.Join(dir, "Title.mkv")
		t.Setenv("FAKE_FFMPEG_WRITE", "bytes")
		t.Setenv("FAKE_FFPROBE_DURATION", "")
		if resume {
			if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FAKE_FFPROBE_DURATION", "30")
		}
		if _, err := Download(testStream, "Title", dir, ""); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(out)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf("resume=%v: output mode = %v, want 0644", resume, got)
		}
	}
}

func TestDownloadPublishesUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only files")
	}
	installFakeTools(t)
	dir := t.TempDir()
	old := syscall.Umask(0o222)
	defer syscall.Umask(old)
	t.Setenv("FAKE_FFMPEG_WRITE", "bytes")

	got, err := Download(testStream, "Title", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(got)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o444 {
		t.Errorf("output mode = %v, want 0444", mode)
	}
}

func TestDownloadSignalExitsWithItsCodeAndRemovesOnlyItsOwnTempFiles(t *testing.T) {
	for _, tc := range []struct {
		sig  os.Signal
		code int
	}{{os.Interrupt, 130}, {syscall.SIGTERM, 143}} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			installFakeTools(t)
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			out := filepath.Join(dir, "Title.mkv")
			if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(t.TempDir(), "ready")
			t.Setenv("FAKE_FFPROBE_DURATION", "30")
			t.Setenv("FAKE_FFMPEG_WRITE", "attempt bytes")
			t.Setenv("FAKE_FFMPEG_READY", ready)
			t.Setenv("LOBSTER_TEST_DOWNLOAD_INTO", dir)

			cmd := exec.Command(self)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			waitForFile(t, ready)
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			err = cmd.Wait()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.code {
				t.Fatalf("runner exit = %v, want exit status %d", err, tc.code)
			}
			if got := readFile(t, out); got != "earlier bytes" {
				t.Fatalf("partial file = %q, want it untouched", got)
			}
			assertOnlyFile(t, dir, "Title.mkv")
		})
	}
}
