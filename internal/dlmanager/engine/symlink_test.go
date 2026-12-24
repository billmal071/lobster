package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func plantSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func plantVictim(t *testing.T, dir string) string {
	t.Helper()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	return victim
}

func assertVictimIntact(t *testing.T, victim string) {
	t.Helper()
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep me" {
		t.Fatalf("victim = %q, the download wrote through a link", got)
	}
}

func rangeServer(data []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rh := r.Header.Get("Range"); rh != "" {
			var start int64
			fmt.Sscanf(rh, "bytes=%d-", &start)
			if start > int64(len(data)) {
				start = int64(len(data))
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", int64(len(data))-start))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[start:])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Write(data)
	}))
}

func TestHTTPDownloadRefusesSymlinkAtPart(t *testing.T) {
	srv := rangeServer([]byte("0123456789"))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out+".part")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked .part")
	}
	assertVictimIntact(t, victim)
}

func TestHTTPResumeRefusesSymlinkAtPart(t *testing.T) {
	srv := rangeServer([]byte("0123456789abcdef"))
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out+".part")

	e := &HTTPEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Resume(context.Background(), srv.URL, out, Headers{}, nil); err == nil {
		t.Fatal("resume succeeded through a symlinked .part")
	}
	assertVictimIntact(t, victim)
}

func TestHLSRefusesSymlinkedPartsDir(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victimDir := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(victimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victimDir, out+".parts")

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked .parts directory")
	}
	entries, err := os.ReadDir(victimDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the download wrote %d entries into the link's target", len(entries))
	}
}

func TestHLSRefusesSymlinkedSegment(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(out+".parts", 0o755); err != nil {
		t.Fatal(err)
	}
	plantSymlink(t, victim, filepath.Join(out+".parts", "seg_00000.ts"))

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked segment")
	}
	assertVictimIntact(t, victim)
}

func TestHLSRefusesSymlinkAtOutput(t *testing.T) {
	srv := makeHLSServer(t, 2)
	defer srv.Close()
	dir := t.TempDir()
	victim := plantVictim(t, dir)
	out := filepath.Join(dir, "out.mkv")
	plantSymlink(t, victim, out)

	e := &HLSEngine{Client: srv.Client(), RetryDelay: time.Millisecond, MaxRetries: 1}
	if err := e.Download(context.Background(), srv.URL+"/playlist.m3u8", out, Headers{}, nil); err == nil {
		t.Fatal("download succeeded through a symlinked output")
	}
	assertVictimIntact(t, victim)
}
