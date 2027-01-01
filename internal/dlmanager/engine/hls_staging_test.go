package engine

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/dlmanager/store"
	"lobster/internal/httputil"
)

const threeSegments = "FAKE_TS_SEGMENT_DATA_1234567890FAKE_TS_SEGMENT_DATA_1234567890FAKE_TS_SEGMENT_DATA_1234567890"

func writeStaged(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s still exists: lstat err = %v", path, err)
	}
}

func downloadThreeSegments(t *testing.T, out string) (logged []string) {
	t.Helper()
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, Logf: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err != nil {
		t.Fatalf("download: %v", err)
	}
	assertOutput(t, out, threeSegments)
	return logged
}

func TestHLSDownloadKeepsForeignEntriesInTheStagingDirectory(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Heat (1995).mkv")
	staging := StagingDir(out)
	foreign := []string{
		filepath.Join(staging, "Season 01", "S01E01 - Pilot.mkv"),
		filepath.Join(staging, "seg_1.ts"),
		filepath.Join(staging, "my seg_00001.ts"),
		filepath.Join(staging, "seg_00001.ts.bak"),
		filepath.Join(staging, ".notes.txt.0123456789abcdef.stage"),
		filepath.Join(staging, "seg_00009.ts", "inside.txt"),
	}
	for _, path := range foreign {
		writeStaged(t, path, "foreign")
	}
	emptySegmentNamedDir := filepath.Join(staging, "seg_00008.ts")
	if err := os.Mkdir(emptySegmentNamedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	logged := downloadThreeSegments(t, out)

	for _, path := range foreign {
		assertOutput(t, path, "foreign")
	}
	if fi, err := os.Stat(emptySegmentNamedDir); err != nil || !fi.IsDir() {
		t.Errorf("foreign directory named like a segment not preserved: %v", err)
	}
	for i := range 3 {
		assertGone(t, filepath.Join(staging, fmt.Sprintf("seg_%05d.ts", i)))
	}
	if len(logged) != 0 {
		t.Errorf("a directory kept for its foreign entries was logged as a failure: %q", logged)
	}
}

func TestHLSDownloadRemovesItsOwnFilesLeftByAnEarlierRun(t *testing.T) {
	for _, name := range []string{
		"seg_00004.ts",
		"seg_123456.ts",
		"concat.txt",
		".seg_00001.ts.0123456789abcdef.stage",
		".concat.txt.0123456789abcdef.stage",
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out.mkv")
			writeStaged(t, filepath.Join(StagingDir(out), name), "left over")

			downloadThreeSegments(t, out)

			assertGone(t, StagingDir(out))
		})
	}
}

func TestHLSCleanupRemovesALinkNamedLikeASegmentAndNotItsTarget(t *testing.T) {
	dir := t.TempDir()
	out, victim := filepath.Join(dir, "out.mkv"), plantVictim(t, dir)
	if err := os.Mkdir(StagingDir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(StagingDir(out), "seg_00004.ts"))

	downloadThreeSegments(t, out)

	assertGone(t, StagingDir(out))
	assertVictimIntact(t, victim)
}

func TestHLSCleanupTouchesNothingInADirectorySwappedInDuringTheDownload(t *testing.T) {
	srv := makeHLSServer(t, 1)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	staging := StagingDir(out)
	foreign := filepath.Join(staging, "seg_00007.ts")

	var logged []string
	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, Logf: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}}
	err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		if err := os.Rename(staging, staging+".moved"); err != nil {
			t.Error(err)
		}
		writeStaged(t, filepath.Join(staging, "seg_00000.ts"), "swapped")
		writeStaged(t, foreign, "foreign")
	})
	if err != nil {
		t.Fatalf("download: %v", err)
	}

	assertOutput(t, foreign, "foreign")
	if len(logged) != 1 || !strings.Contains(logged[0], "replaced during the download") {
		t.Errorf("logged %q, want one line saying the directory was replaced", logged)
	}
}

func TestHLSDownloadLeavesAnOlderBuildsPartsDirectoryUntouched(t *testing.T) {
	out := filepath.Join(t.TempDir(), "Heat (1995).mkv")
	older := []string{
		filepath.Join(out+".parts", "seg_00000.ts"),
		filepath.Join(out+".parts", "Season 01", "S01E01 - Pilot.mkv"),
	}
	for _, path := range older {
		writeStaged(t, path, "older")
	}

	downloadThreeSegments(t, out)

	for _, path := range older {
		assertOutput(t, path, "older")
	}
	assertGone(t, StagingDir(out))
}

func TestNoSanitisedFolderNameIsAStagingDirectory(t *testing.T) {
	for _, file := range []string{"Heat (1995).mkv", "S01E01.mkv", strings.Repeat("a", 251) + ".mkv"} {
		staging := filepath.Base(StagingDir(filepath.Join("downloads", file)))
		if got := httputil.SanitizeFilename(staging); got == staging {
			t.Errorf("a show titled %q is saved in a folder of that name, the staging directory of %q", staging, file)
		}
	}
}

func TestHLSDownloadStagesAnOutputWhoseNameLeavesNoRoomForTheSuffix(t *testing.T) {
	for _, n := range []int{248, 249, 255} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			out := filepath.Join(t.TempDir(), strings.Repeat("a", n-len(".mkv"))+".mkv")

			downloadThreeSegments(t, out)

			assertGone(t, StagingDir(out))
		})
	}
}

func TestHLSResumeFetchesASegmentRecordedDoneWhoseFileIsMissing(t *testing.T) {
	srv := makeHLSServer(t, 3)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "out.mkv")
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.InsertDownload(&store.Download{
		Title: "T", MediaTitle: "T", MediaType: "movie", OutputPath: out,
		StreamURL: srv.URL + "/playlist.m3u8", StreamType: "hls", Status: "downloading",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSegments(id, []store.Segment{{Idx: 0, URL: "a"}, {Idx: 1, URL: "b"}, {Idx: 2, URL: "c"}}); err != nil {
		t.Fatal(err)
	}
	for _, idx := range []int{0, 1} {
		if err := s.MarkSegmentDone(id, idx); err != nil {
			t.Fatal(err)
		}
	}
	writeStaged(t, filepath.Join(StagingDir(out), "seg_00000.ts"), "FAKE_TS_SEGMENT_DATA_1234567890")

	var fetched int32
	var lastDone int64
	client := &http.Client{Transport: &countingRoundTripper{inner: srv.Client().Transport, fetched: &fetched}}
	e := &HLSEngine{Client: client, Store: s, RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.ResumeWithID(context.Background(), id, srv.URL+"/playlist.m3u8", out, Headers{}, func(done, total int64) {
		lastDone = done
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}

	assertOutput(t, out, threeSegments)
	if got := atomic.LoadInt32(&fetched); got != 3 {
		t.Errorf("requests = %d, want 3: the playlist, the missing segment and the one never fetched", got)
	}
	if lastDone != 3 {
		t.Errorf("last progress report = %d segments, want 3", lastDone)
	}
}
