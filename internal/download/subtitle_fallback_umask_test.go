//go:build !windows

package download

import (
	"os"
	"syscall"
	"testing"

	"lobster/internal/media"
)

func TestDownloadWithoutSubtitleWritesTheVideoUnderAUmaskThatDropsOwnerWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only files")
	}
	logPath := installFakeFFmpeg(t, "")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sub := writeUnreadableSubtitle(t)
	stream := &media.Stream{URL: "https://cdn.example/v.m3u8"}

	old := syscall.Umask(0o222)
	defer syscall.Umask(old)

	ordinary, err := Download(stream, "Ordinary", dir, "")
	if err != nil {
		t.Fatalf("ordinary Download: %v", err)
	}
	fallback, err := Download(stream, "Fallback", dir, sub)
	if err != nil {
		t.Fatalf("fallback Download under umask 0222: %v", err)
	}
	if body, err := os.ReadFile(fallback); err != nil || string(body) != "video" {
		t.Fatalf("output %s = %q, %v; want the video", fallback, body, err)
	}
	want, err := os.Stat(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(fallback)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode().Perm() != want.Mode().Perm() {
		t.Errorf("fallback video mode = %v, want %v like an ordinary download", got.Mode().Perm(), want.Mode().Perm())
	}
}
