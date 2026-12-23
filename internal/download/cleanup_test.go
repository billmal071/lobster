package download

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"lobster/internal/media"
)

func TestMain(m *testing.M) {
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case "ffmpeg":
		os.Exit(fakeFFmpeg(os.Args[1:]))
	case "ffprobe":
		os.Exit(fakeFFprobe())
	}
	if dir := os.Getenv("LOBSTER_TEST_DOWNLOAD_INTO"); dir != "" {
		if _, err := Download(testStream, "Title", dir, ""); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeFFmpeg(args []string) int {
	target := args[len(args)-1]
	isConcat := slices.Contains(args, "concat")
	if err := os.WriteFile(target, []byte(os.Getenv("FAKE_FFMPEG_WRITE")), 0o644); err != nil {
		return 2
	}
	if publish := os.Getenv("FAKE_FFMPEG_PUBLISH"); publish != "" && !isConcat {
		if err := os.WriteFile(publish, []byte("other run"), 0o644); err != nil {
			return 2
		}
	}
	if ready := os.Getenv("FAKE_FFMPEG_READY"); ready != "" && !isConcat {
		held, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return 2
		}
		defer held.Close()
		if err := os.WriteFile(ready, nil, 0o644); err != nil {
			return 2
		}
		time.Sleep(30 * time.Second)
		return 1
	}
	envKey := "FAKE_FFMPEG_EXIT"
	if isConcat {
		envKey = "FAKE_FFMPEG_CONCAT_EXIT"
	}
	code, _ := strconv.Atoi(os.Getenv(envKey))
	return code
}

func fakeFFprobe() int {
	if ready := os.Getenv("FAKE_FFPROBE_READY"); ready != "" {
		if err := os.WriteFile(ready, nil, 0o644); err != nil {
			return 2
		}
		time.Sleep(30 * time.Second)
		return 1
	}
	d := os.Getenv("FAKE_FFPROBE_DURATION")
	if d == "" {
		return 1
	}
	_, _ = os.Stdout.WriteString(d + "\n")
	return 0
}

func installFakeTools(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		copyFile(t, self, filepath.Join(bin, name+ext))
	}
	t.Setenv("PATH", bin)
	for _, k := range []string{"FAKE_FFMPEG_WRITE", "FAKE_FFMPEG_PUBLISH", "FAKE_FFMPEG_EXIT", "FAKE_FFMPEG_CONCAT_EXIT", "FAKE_FFMPEG_READY", "FAKE_FFPROBE_READY", "FAKE_FFPROBE_DURATION", "LOBSTER_TEST_DOWNLOAD_INTO"} {
		t.Setenv(k, "")
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != name {
		t.Fatalf("directory holds %v, want only %s", names, name)
	}
}

var testStream = &media.Stream{URL: "https://example.com/v.m3u8"}

func TestDownloadKeepsExistingPartialWhenEveryAttemptFails(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "attempt bytes")
	t.Setenv("FAKE_FFMPEG_EXIT", "1")

	if _, err := Download(testStream, "Title", dir, ""); err == nil {
		t.Fatal("Download succeeded, want error")
	}
	if got := readFile(t, out); got != "earlier bytes" {
		t.Fatalf("partial file = %q, want it untouched", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadFailureLeavesFileAnotherRunPublished(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	t.Setenv("FAKE_FFMPEG_WRITE", "attempt bytes")
	t.Setenv("FAKE_FFMPEG_PUBLISH", out)
	t.Setenv("FAKE_FFMPEG_EXIT", "1")

	if _, err := Download(testStream, "Title", dir, ""); err == nil {
		t.Fatal("Download succeeded, want error")
	}
	if got := readFile(t, out); got != "other run" {
		t.Fatalf("output = %q, want the other run's file", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadFreshSuccessPublishesOutput(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	t.Setenv("FAKE_FFMPEG_WRITE", "new bytes")

	got, err := Download(testStream, "Title", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "Title.mkv"); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
	if c := readFile(t, got); c != "new bytes" {
		t.Fatalf("output = %q, want %q", c, "new bytes")
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadResumeSuccessReplacesPartialWithMerged(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "merged bytes")

	if _, err := Download(testStream, "Title", dir, ""); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, out); got != "merged bytes" {
		t.Fatalf("output = %q, want the merged file", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadConcatFailureKeepsExistingPartial(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "resumed tail")
	t.Setenv("FAKE_FFMPEG_CONCAT_EXIT", "1")

	if _, err := Download(testStream, "Title", dir, ""); err == nil {
		t.Fatal("Download succeeded, want error")
	}
	if got := readFile(t, out); got != "earlier bytes" {
		t.Fatalf("partial file = %q, want it untouched", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadPublishesATitleNearTheFilenameLimit(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	title := strings.Repeat("a", 240)
	t.Setenv("FAKE_FFMPEG_WRITE", "new bytes")

	got, err := Download(testStream, title, dir, "")
	if err != nil {
		t.Fatalf("Download with a %d-byte title: %v", len(title), err)
	}
	if c := readFile(t, got); c != "new bytes" {
		t.Fatalf("output = %q, want %q", c, "new bytes")
	}
	assertOnlyFile(t, dir, title+".mkv")
}

func TestDownloadResumesATitleNearTheFilenameLimit(t *testing.T) {
	installFakeTools(t)
	dir := t.TempDir()
	title := strings.Repeat("b", 240)
	out := filepath.Join(dir, title+".mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "merged bytes")

	if _, err := Download(testStream, title, dir, ""); err != nil {
		t.Fatalf("Download with a %d-byte title: %v", len(title), err)
	}
	if got := readFile(t, out); got != "merged bytes" {
		t.Fatalf("output = %q, want the merged file", got)
	}
	assertOnlyFile(t, dir, title+".mkv")
}

func TestOwnedTempTruncatesAMultibyteStemOnARuneBoundary(t *testing.T) {
	dir := t.TempDir()
	stem := "a" + strings.Repeat("é", 120)
	tmp, err := createOwnedTemp(filepath.Join(dir, stem+".mkv"), ".part.mkv")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.discard()
	name := filepath.Base(tmp.f.Name())
	if !utf8.ValidString(name) {
		t.Fatalf("temp name %q is not valid UTF-8", name)
	}
	if !strings.HasPrefix(stem, strings.SplitN(name, ".", 2)[0]) {
		t.Fatalf("temp name %q does not start with a prefix of the stem", name)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
	}
}

func TestDownloadInterruptStopsFFmpegAndRemovesItsTemp(t *testing.T) {
	installFakeTools(t)
	exitCode := -1
	exitProcess = func(code int) { exitCode = code }
	t.Cleanup(func() { exitProcess = os.Exit })
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "attempt bytes")
	t.Setenv("FAKE_FFMPEG_READY", ready)
	var starts atomic.Int32
	beforeStart = func(cmd *exec.Cmd) {
		if isFFmpeg(cmd) {
			starts.Add(1)
		}
	}
	t.Cleanup(func() { beforeStart = func(*exec.Cmd) {} })

	errc := make(chan error, 1)
	go func() {
		_, err := Download(testStream, "Title", dir, "")
		errc <- err
	}()
	waitForFile(t, ready)
	interruptDownload(os.Interrupt)

	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("Download succeeded, want error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Download kept running after the interrupt")
	}
	if exitCode != 130 {
		t.Fatalf("exit code = %d, want 130", exitCode)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("ffmpeg start attempts = %d, want only the interrupted one", n)
	}
	if got := readFile(t, out); got != "earlier bytes" {
		t.Fatalf("partial file = %q, want it untouched", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestDownloadInterruptBeforeConcatKeepsThePartial(t *testing.T) {
	installFakeTools(t)
	exitCode := -1
	exitProcess = func(code int) { exitCode = code }
	beforeStart = func(cmd *exec.Cmd) {
		if isFFmpeg(cmd) && slices.Contains(cmd.Args, "concat") {
			interruptDownload(os.Interrupt)
		}
	}
	t.Cleanup(func() {
		exitProcess = os.Exit
		beforeStart = func(*exec.Cmd) {}
	})
	dir := t.TempDir()
	out := filepath.Join(dir, "Title.mkv")
	if err := os.WriteFile(out, []byte("earlier bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_FFPROBE_DURATION", "30")
	t.Setenv("FAKE_FFMPEG_WRITE", "merged bytes")

	if _, err := Download(testStream, "Title", dir, ""); err == nil {
		t.Fatal("Download succeeded, want error")
	}
	if exitCode != 130 {
		t.Fatalf("exit code = %d, want 130", exitCode)
	}
	if got := readFile(t, out); got != "earlier bytes" {
		t.Fatalf("partial file = %q, want it untouched", got)
	}
	assertOnlyFile(t, dir, "Title.mkv")
}

func TestFinishSignalsHandlesASignalStillQueued(t *testing.T) {
	exitCode := -1
	exitProcess = func(code int) { exitCode = code }
	t.Cleanup(func() { exitProcess = os.Exit })
	sigs := make(chan os.Signal, 1)
	sigs <- os.Interrupt

	finishSignals(sigs)

	if exitCode != 130 {
		t.Fatalf("exit code = %d, want 130", exitCode)
	}
}

func TestOwnedTempDiscardAfterPublishRemovesNothing(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "Title.mkv")
	tmp, err := createOwnedTemp(dst, ".part.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if err := tmp.publish(dst); err != nil {
		t.Fatal(err)
	}
	reused := tmp.f.Name()
	if err := os.WriteFile(reused, []byte("someone else"), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp.discard()
	if got := readFile(t, reused); got != "someone else" {
		t.Fatalf("file at the old temp name = %q, want it untouched", got)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("published file: %v", err)
	}
}

func TestDownloadInterruptStopsARunningProbe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		partial []byte
	}{
		{"resume probe", []byte("earlier bytes")},
		{"completeness probe", bytes.Repeat([]byte("x"), 1<<20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeTools(t)
			exitCode := -1
			exitProcess = func(code int) { exitCode = code }
			t.Cleanup(func() { exitProcess = os.Exit })
			dir := t.TempDir()
			out := filepath.Join(dir, "Title.mkv")
			if err := os.WriteFile(out, tc.partial, 0o644); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(t.TempDir(), "ready")
			t.Setenv("FAKE_FFPROBE_READY", ready)

			errc := make(chan error, 1)
			go func() {
				_, err := Download(testStream, "Title", dir, "")
				errc <- err
			}()
			waitForFile(t, ready)
			interruptDownload(os.Interrupt)

			select {
			case err := <-errc:
				if err == nil {
					t.Fatal("Download succeeded, want error")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Download kept running after the interrupt")
			}
			if exitCode != 130 {
				t.Fatalf("exit code = %d, want 130", exitCode)
			}
			if got := readFile(t, out); got != string(tc.partial) {
				t.Fatal("partial file changed, want it untouched")
			}
			assertOnlyFile(t, dir, "Title.mkv")
		})
	}
}

func isFFmpeg(cmd *exec.Cmd) bool {
	return strings.TrimSuffix(filepath.Base(cmd.Path), ".exe") == "ffmpeg"
}
