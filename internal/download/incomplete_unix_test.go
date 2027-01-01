//go:build unix

package download

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lobster/internal/hlsproxy"
	"lobster/internal/media"
	"lobster/internal/safefile"
)

type cdn struct {
	*httptest.Server
	mu       sync.Mutex
	requests map[string]int
}

type reply func(w http.ResponseWriter, r *http.Request, body []byte, nth int)

func serve(t *testing.T, dir string, answer reply) *cdn {
	t.Helper()
	c := &cdn{requests: map[string]int{}}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := os.ReadFile(filepath.Join(dir, filepath.Base(r.URL.Path)))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		c.mu.Lock()
		c.requests[r.URL.Path]++
		nth := c.requests[r.URL.Path]
		c.mu.Unlock()
		answer(w, r, body, nth)
	}))
	t.Cleanup(c.Close)
	return c
}

func whole(w http.ResponseWriter, r *http.Request, body []byte, _ int) {
	sendUpTo(w, r, body, len(body))
}

func sendUpTo(w http.ResponseWriter, r *http.Request, body []byte, end int) {
	start := 0
	if from, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		start, _ = strconv.Atoi(strings.TrimSuffix(from, "-"))
		start = min(start, len(body))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)-start))
	if start > 0 {
		w.WriteHeader(http.StatusPartialContent)
	}
	if end > start {
		_, _ = w.Write(body[start:end])
	}
	if end < len(body) {
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

type ending struct {
	name    string
	chunked bool
	reset   bool
}

var endings = []ending{
	{name: "with a length, closed"},
	{name: "with a length, reset", reset: true},
	{name: "chunked, closed", chunked: true},
	{name: "chunked, reset", chunked: true, reset: true},
}

func (e ending) cut(w http.ResponseWriter, body []byte) {
	e.cutRange(w, body, 0, len(body)*2/3)
}

func (e ending) cutRange(w http.ResponseWriter, body []byte, start, end int) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	if start == 0 {
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\n")
	} else {
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-%d/%d\r\n", start, len(body)-1, len(body))
	}
	if e.chunked {
		_, _ = fmt.Fprintf(buf, "Transfer-Encoding: chunked\r\n\r\n%x\r\n", len(body)-start)
	} else {
		_, _ = fmt.Fprintf(buf, "Content-Length: %d\r\n\r\n", len(body)-start)
	}
	_, _ = buf.Write(body[start:end])
	_ = buf.Flush()
	if e.reset {
		time.Sleep(100 * time.Millisecond) // a reset discards what the peer has not read yet
		_ = conn.(*net.TCPConn).SetLinger(0)
	}
	_ = conn.Close()
}

func sendUntilClose(w http.ResponseWriter, body []byte) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n")
	_, _ = buf.Write(body)
	_ = buf.Flush()
}

func (f realFFmpeg) onPath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(f.path)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (f realFFmpeg) attempts(t *testing.T) int {
	t.Helper()
	return f.countRuns(t, "-progress pipe:1")
}

func (f realFFmpeg) resumes(t *testing.T) int {
	t.Helper()
	return f.countRuns(t, "-output_ts_offset")
}

func (f realFFmpeg) forgetRuns(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f realFFmpeg) uninterrupted(t *testing.T, src string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "whole.mkv")
	f.run(t, "-i", src, "-c:v", "copy", "-c:a", "copy", "-f", "matroska", out)
	return out
}

func directClips(t *testing.T, f realFFmpeg) map[string]string {
	return map[string]string{
		"MP4":            f.clip(t, "a.mp4", 50, "-movflags", "+faststart"),
		"fragmented MP4": f.clip(t, "a.mp4", 50, "-movflags", "+frag_keyframe+empty_moov"),
		"Matroska":       f.clip(t, "a.mkv", 50),
		"MPEG-TS":        f.clip(t, "a.ts", 50),
	}
}

func hlsClips(t *testing.T, f realFFmpeg) map[string]string {
	hls := []string{"-hls_time", "4", "-hls_list_size", "0"}
	return map[string]string{
		"MPEG-TS segments":        f.clip(t, "a.m3u8", 100, hls...),
		"fragmented MP4 segments": f.clip(t, "a.m3u8", 100, append([]string{"-hls_segment_type", "fmp4"}, hls...)...),
	}
}

func isSegment(path string, n int) bool {
	name := filepath.Base(path)
	return strings.TrimSuffix(name, filepath.Ext(name)) == fmt.Sprintf("a%d", n)
}

func TestDownloadFailsWhenAnHLSSegmentIsGone(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range hlsClips(t, f) {
		t.Run(name, func(t *testing.T) {
			c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
				if isSegment(r.URL.Path, 3) {
					http.NotFound(w, r)
					return
				}
				whole(w, r, body, nth)
			})
			dir := t.TempDir()
			if _, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", dir, ""); err == nil {
				t.Fatal("published a video without one of its segments")
			}
			assertOnly(t, dir)
		})
	}
}

func TestDownloadFailsWhenAnHLSSegmentUnderASecondLongIsGone(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	src := f.clip(t, "a.m3u8", 10, "-hls_time", "0.4", "-hls_list_size", "0")
	c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
		if isSegment(r.URL.Path, 30) {
			http.NotFound(w, r)
			return
		}
		whole(w, r, body, nth)
	})
	if _, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", t.TempDir(), ""); err == nil {
		t.Fatal("published a video without one of its segments")
	}
}

func TestDownloadResumesAFileThatWasCutPartWay(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range directClips(t, f) {
		for _, e := range endings {
			t.Run(name+" "+e.name, func(t *testing.T) {
				want := f.uninterrupted(t, src)
				f.forgetRuns(t)
				c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
					if f.attempts(t) < 2 {
						e.cut(w, body)
						return
					}
					whole(w, r, body, nth)
				})
				dir := t.TempDir()

				out, err := Download(&media.Stream{URL: c.URL + "/" + filepath.Base(src)}, "Film", dir, "")
				if err != nil {
					t.Fatal(err)
				}
				assertSamePlayback(t, out, want)
				if f.attempts(t) != 2 || f.resumes(t) != 1 {
					t.Fatalf("%d downloads, %d of them resumed, want the cut one and its remainder", f.attempts(t), f.resumes(t))
				}
				assertOnly(t, dir, "Film.mkv")
			})
		}
	}
}

func TestDownloadNeverPublishesAFileThatIsAlwaysCut(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range directClips(t, f) {
		for _, e := range endings {
			t.Run(name+" "+e.name, func(t *testing.T) {
				c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, _ *http.Request, body []byte, _ int) { e.cut(w, body) })
				dir := t.TempDir()
				if err := os.Rename(plantVictim(t, dir), filepath.Join(dir, "Film.mkv")); err != nil {
					t.Fatal(err)
				}
				if out, err := Download(&media.Stream{URL: c.URL + "/" + filepath.Base(src)}, "Film", dir, ""); err == nil {
					t.Fatalf("published %d packets of a cut video", len(packetsOf(t, out)["0"]))
				}
				assertIntact(t, filepath.Join(dir, "Film.mkv"))
				assertOnly(t, dir, "Film.mkv")
			})
		}
	}
}

func TestDownloadStartsOverWhenAnHLSSegmentWasLost(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	losses := map[string]func(http.ResponseWriter, *http.Request, []byte){
		"missing": func(w http.ResponseWriter, r *http.Request, _ []byte) { http.NotFound(w, r) },
		"out of range": func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		},
		"an error in JSON": func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			_, _ = w.Write([]byte(`{"error": "blocked"}`))
		},
		"empty": func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.Header().Set("Content-Length", "0") },
		"a web page": func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			_, _ = w.Write([]byte("\n<!DOCTYPE html><html><body>blocked</body></html>"))
		},
	}
	for _, e := range endings {
		losses[e.name] = func(w http.ResponseWriter, _ *http.Request, body []byte) { e.cut(w, body) }
	}
	for name, src := range hlsClips(t, f) {
		want := f.uninterrupted(t, src)
		for _, segment := range []int{0, 3, 7} {
			for how, lose := range losses {
				t.Run(fmt.Sprintf("%s, segment %d %s", name, segment, how), func(t *testing.T) {
					f.forgetRuns(t)
					c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
						if isSegment(r.URL.Path, segment) && f.attempts(t) < 2 {
							lose(w, r, body)
							return
						}
						whole(w, r, body, nth)
					})
					dir := t.TempDir()

					out, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", dir, "")
					if err != nil {
						t.Fatal(err)
					}
					assertSamePlayback(t, out, want)
					if f.attempts(t) != 2 || f.resumes(t) != 0 {
						t.Fatalf("%d downloads, %d of them resumed, want the one with the hole and then the whole video", f.attempts(t), f.resumes(t))
					}
					assertOnly(t, dir, "Film.mkv")
				})
			}
		}
	}
}

func TestDownloadAcceptsAnHLSSegmentThatOpensOnASecondTry(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	src := hlsClips(t, f)["MPEG-TS segments"]
	want := f.uninterrupted(t, src)
	f.forgetRuns(t)
	c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
		if isSegment(r.URL.Path, 3) && nth == 1 {
			http.NotFound(w, r)
			return
		}
		whole(w, r, body, nth)
	})
	out, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	assertSamePlayback(t, out, want)
	if n := f.attempts(t); n != 1 {
		t.Fatalf("%d downloads, want 1", n)
	}
}

func TestDownloadAcceptsACompleteVideoOnTheFirstAttempt(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	clips := directClips(t, f)
	for name, src := range hlsClips(t, f) {
		clips[name] = src
	}
	longer := filepath.Join(t.TempDir(), "a.mkv")
	f.run(t, "-i", clips["Matroska"], "-f", "lavfi", "-i", "sine=f=300:d=40", "-map", "0", "-map", "1:a", "-c:v", "copy", "-c:a", "aac", longer)
	clips["Matroska with a longer track that is not saved"] = longer
	for name, src := range clips {
		want := f.uninterrupted(t, src)
		for how, answer := range map[string]reply{
			"with a length": whole,
			"chunked": func(w http.ResponseWriter, _ *http.Request, body []byte, _ int) {
				_ = http.NewResponseController(w).Flush()
				_, _ = w.Write(body)
			},
			"until the connection closes": func(w http.ResponseWriter, _ *http.Request, body []byte, _ int) {
				sendUntilClose(w, body)
			},
		} {
			t.Run(name+" "+how, func(t *testing.T) {
				f.forgetRuns(t)
				c := serve(t, filepath.Dir(src), answer)
				out, err := Download(&media.Stream{URL: c.URL + "/" + filepath.Base(src)}, "Film", t.TempDir(), "")
				if err != nil {
					t.Fatal(err)
				}
				assertSamePlayback(t, out, want)
				if n := f.attempts(t); n != 1 {
					t.Fatalf("%d downloads, want 1", n)
				}
			})
		}
	}
}

func TestDownloadOfAMasterPlaylistCountsOnlySegmentsOfTheStreamsItSaves(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	hls := []string{"-hls_time", "2", "-hls_list_size", "0"}
	full := f.clip(t, "a.m3u8", 50, hls...)
	dir := filepath.Dir(full)
	make := func(name string, args ...string) {
		f.runIn(t, dir, append(append([]string{"-i", full}, args...), append(hls, name+".m3u8")...)...)
	}
	make("low", "-an", "-vf", "scale=80:46", "-c:v", "libx264", "-preset", "ultrafast", "-g", "50")
	make("picture", "-an", "-c", "copy")
	make("english", "-vn", "-c:a", "aac", "-ac", "2")
	make("french", "-vn", "-c:a", "aac", "-ac", "1")
	variants := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=90000,RESOLUTION=80x46\nlow.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=160x90\na.m3u8\n"
	renditions := "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"g\",NAME=\"en\",DEFAULT=YES,URI=\"english.m3u8\"\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"g\",NAME=\"fr\",URI=\"french.m3u8\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=160x90,AUDIO=\"g\"\npicture.m3u8\n"
	for _, tt := range []struct {
		master, lost string
		want         int
	}{
		{variants, "", 1},
		{variants, "low0.ts", 1},
		{variants, "low1.ts", 1},
		{variants, "a0.ts", 2},
		{variants, "a1.ts", 2},
		{variants, "a5.ts", 2},
		{renditions, "", 1},
		{renditions, "french0.ts", 1},
		{renditions, "french1.ts", 1},
		{renditions, "english0.ts", 2},
		{renditions, "english5.ts", 2},
		{renditions, "picture5.ts", 2},
	} {
		for how, lose := range map[string]func(http.ResponseWriter, *http.Request, []byte){
			"missing": func(w http.ResponseWriter, r *http.Request, _ []byte) { http.NotFound(w, r) },
			"cut":     func(w http.ResponseWriter, _ *http.Request, body []byte) { ending{}.cut(w, body) },
			"reset":   func(w http.ResponseWriter, _ *http.Request, body []byte) { ending{reset: true}.cut(w, body) },
		} {
			t.Run(tt.lost+" "+how, func(t *testing.T) {
				if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte(tt.master), 0o600); err != nil {
					t.Fatal(err)
				}
				want := f.uninterrupted(t, filepath.Join(dir, "master.m3u8"))
				f.forgetRuns(t)
				c := serve(t, dir, func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
					if filepath.Base(r.URL.Path) == tt.lost && f.attempts(t) < 2 {
						lose(w, r, body)
						return
					}
					whole(w, r, body, nth)
				})
				out, err := Download(&media.Stream{URL: c.URL + "/master.m3u8"}, "Film", t.TempDir(), "")
				if err != nil {
					t.Fatal(err)
				}
				assertSamePlayback(t, out, want)
				if n := f.attempts(t); n != tt.want {
					t.Fatalf("%d downloads, want %d", n, tt.want)
				}
			})
		}
	}
}

func TestDownloadReachesItsRelayWhenAnHTTPProxyIsSet(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	src := f.clip(t, "a.mkv", 50)
	want := f.uninterrupted(t, src)
	c := serve(t, filepath.Dir(src), whole)
	t.Setenv("http_proxy", "http://127.0.0.1:9")
	t.Setenv("no_proxy", "example.invalid")
	out, err := Download(&media.Stream{URL: c.URL + "/a.mkv"}, "Film", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	assertSamePlayback(t, out, want)
}

func TestDownloadReportsAllThatFFmpegPrintsBeforeItEnds(t *testing.T) {
	installFakeTools(t)
	replaceFFmpeg(t, `#!/bin/sh
exec 1>&-
i=0
while [ $i -lt 200 ]; do i=$((i+1)); echo "a line of the log, number $i" >&2; done
echo "the reason" >&2
exit 1
`)
	for range 100 {
		stage, _, err := safefile.ResumeAs(filepath.Join(t.TempDir(), "Film.mkv"), partSuffix, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		err = runFFmpeg(mustLookPath(t, "ffmpeg"), stage, testStream(), "Film", "", 0)
		stage.Abort()
		if err == nil || !strings.Contains(err.Error(), "the reason") {
			t.Fatalf("runFFmpeg = %v, want ffmpeg's last line", err)
		}
	}
}

func TestDownloadReadsEncryptedAndByteRangeHLS(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	hls := []string{"-hls_time", "4", "-hls_list_size", "0"}
	info := filepath.Join(t.TempDir(), "keyinfo")
	key := filepath.Join(filepath.Dir(info), "key")
	if err := os.WriteFile(key, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(info, []byte("secret.key\n"+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := f.clip(t, "a.m3u8", 100, hls...)
	encrypted := f.clip(t, "a.m3u8", 100, append([]string{"-hls_key_info_file", info}, hls...)...)
	if err := os.Link(key, filepath.Join(filepath.Dir(encrypted), "secret.key")); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		src, part string
		ranges    bool
	}{
		"encrypted":                 {encrypted, "secret.key", false},
		"byte ranges":               {f.clip(t, "a.m3u8", 100, append([]string{"-hls_flags", "single_file"}, hls...)...), "a.ts", true},
		"byte ranges of an fMP4":    {f.clip(t, "a.m3u8", 100, append([]string{"-hls_flags", "single_file", "-hls_segment_type", "fmp4"}, hls...)...), "a.m4s", true},
		"an initialization segment": {f.clip(t, "a.m3u8", 100, append([]string{"-hls_segment_type", "fmp4"}, hls...)...), "init.mp4", false},
	} {
		like := tt.src
		if like == encrypted {
			like = plain
		}
		want := f.uninterrupted(t, like)
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, lost %v", name, lost), func(t *testing.T) {
				f.forgetRuns(t)
				c := serve(t, filepath.Dir(tt.src), func(w http.ResponseWriter, r *http.Request, body []byte, _ int) {
					first := tt.ranges && strings.HasPrefix(r.Header.Get("Range"), "bytes=0-")
					if lost && filepath.Base(r.URL.Path) == tt.part && !first && f.attempts(t) < 2 {
						http.Error(w, "gone", http.StatusGone)
						return
					}
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
				})
				out, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", t.TempDir(), "")
				if err != nil {
					t.Fatal(err)
				}
				assertSamePlayback(t, out, want)
				if n := f.attempts(t); (n == 1) == lost {
					t.Fatalf("%d downloads", n)
				}
			})
		}
	}
}

func TestDownloadReportsALostSegmentWhenFFmpegItselfFails(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	installFakeTools(t)
	replaceFFmpeg(t, `#!/bin/sh
while [ "$1" != -i ]; do shift; done
links() { curl -s "$1" | grep -v '^#'; }
set -- $(links "$2")
for segment in $(links "$1") $(links "$2" | head -n 1); do curl -s -o /dev/null "$segment"; done
exit 1
`)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"master.m3u8": "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\na.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2\nb.m3u8\n",
		"a.m3u8":      "#EXTM3U\n#EXTINF:1,\na.ts\n",
		"b.m3u8":      "#EXTM3U\n#EXTINF:1,\ngone.ts\n#EXTINF:1,\na.ts\n",
		"a.ts":        "video",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := serve(t, dir, whole)
	stage, _, err := safefile.ResumeAs(filepath.Join(t.TempDir(), "Film.mkv"), partSuffix, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Abort()
	err = runFFmpeg(mustLookPath(t, "ffmpeg"), stage, &media.Stream{URL: c.URL + "/master.m3u8"}, "Film", "", 0)
	if !errors.Is(err, hlsproxy.ErrHole) {
		t.Fatalf("runFFmpeg = %v, want %v", err, hlsproxy.ErrHole)
	}
}

func TestDownloadStartsOverWhenFFmpegReadOnPastACut(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	src := f.clipOf(t, "a.mp4", "testsrc2=s=320x180:r=25:d=30,noise=alls=40:allf=t", "sine=d=30", 50,
		"-qp", "30", "-chunk_duration", "60000000", "-max_interleave_delta", "0")
	want := f.uninterrupted(t, src)
	for _, e := range endings {
		t.Run(e.name, func(t *testing.T) {
			f.forgetRuns(t)
			var lost atomic.Bool
			c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
				from, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"))
				if nth > 20 && from < len(body)*9/10 && lost.CompareAndSwap(false, true) {
					e.cutRange(w, body, from, from+2000)
					return
				}
				whole(w, r, body, nth)
			})
			out, err := Download(&media.Stream{URL: c.URL + "/a.mp4"}, "Film", t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			assertSamePlayback(t, out, want)
			if !lost.Load() || f.attempts(t) != 2 || f.resumes(t) != 0 {
				t.Fatalf("lost %v, %d downloads, %d of them resumed, want the one with the hole and then the whole video", lost.Load(), f.attempts(t), f.resumes(t))
			}
		})
	}
}

func TestDownloadNeverPublishesAGrowingPlaylistThatDisappears(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	src := f.clip(t, "a.m3u8", 50, "-hls_time", "2", "-hls_list_size", "0")
	c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
		if filepath.Base(r.URL.Path) != "a.m3u8" {
			whole(w, r, body, nth)
			return
		}
		if f.attempts(t) < nth {
			http.NotFound(w, r)
			return
		}
		lines := strings.SplitAfter(string(body), "\n")
		_, _ = w.Write([]byte(strings.Join(lines[:12], "")))
	})
	if out, err := Download(&media.Stream{URL: c.URL + "/a.m3u8"}, "Film", t.TempDir(), ""); err == nil {
		t.Fatalf("published %d packets of a video that was still growing", len(packetsOf(t, out)["0"]))
	}
}
