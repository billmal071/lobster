//go:build unix

package download

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"lobster/internal/media"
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

func (f realFFmpeg) downloads(t *testing.T, url string) int {
	t.Helper()
	return f.countRuns(t, "-i "+url+" -c:v copy")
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

func TestDownloadResumesAFileWhoseConnectionDroppedPartWay(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range directClips(t, f) {
		t.Run(name, func(t *testing.T) {
			var url string
			c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, _ int) {
				end := len(body)
				if f.downloads(t, url) < 2 {
					end = len(body) * 2 / 3
				}
				sendUpTo(w, r, body, end)
			})
			url = c.URL + "/" + filepath.Base(src)
			dir := t.TempDir()

			out, err := Download(&media.Stream{URL: url}, "Film", dir, "")
			if err != nil {
				t.Fatal(err)
			}
			assertSamePlayback(t, out, f.uninterrupted(t, src))
			if f.countRuns(t, "-i "+url) != 2 || f.countRuns(t, "-i "+url+" -c:v copy -c:a copy -output_ts_offset") != 1 {
				t.Fatal("want the cut download and then only its remainder")
			}
			assertOnly(t, dir, "Film.mkv")
		})
	}
}

func TestDownloadNeverPublishesAFileWhoseConnectionAlwaysDrops(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range directClips(t, f) {
		for how, answer := range map[string]reply{
			"with a length": func(w http.ResponseWriter, r *http.Request, body []byte, _ int) {
				sendUpTo(w, r, body, len(body)/3)
			},
			"chunked": func(w http.ResponseWriter, _ *http.Request, body []byte, _ int) {
				_, _ = w.Write(body[:len(body)/3])
				_ = http.NewResponseController(w).Flush()
				panic(http.ErrAbortHandler)
			},
			"until the connection closes": func(w http.ResponseWriter, _ *http.Request, body []byte, _ int) {
				sendUntilClose(w, body[:len(body)/3])
			},
		} {
			if name == "MPEG-TS" && how != "with a length" {
				continue
			}
			t.Run(name+" "+how, func(t *testing.T) {
				c := serve(t, filepath.Dir(src), answer)
				dir := t.TempDir()
				previous := plantVictim(t, dir)
				if err := os.Rename(previous, filepath.Join(dir, "Film.mkv")); err != nil {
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

func TestDownloadStartsOverWhenAnHLSSegmentWasLost(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	for name, src := range hlsClips(t, f) {
		for _, segment := range []int{0, 3, 7} {
			for how, lose := range map[string]reply{
				"cut short": func(w http.ResponseWriter, r *http.Request, body []byte, _ int) {
					sendUpTo(w, r, body, len(body)*2/3)
				},
				"missing": func(w http.ResponseWriter, r *http.Request, _ []byte, _ int) { http.NotFound(w, r) },
			} {
				t.Run(fmt.Sprintf("%s, segment %d %s", name, segment, how), func(t *testing.T) {
					var url string
					c := serve(t, filepath.Dir(src), func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
						if isSegment(r.URL.Path, segment) && f.countRuns(t, "-i "+url) < 2 {
							lose(w, r, body, nth)
							return
						}
						whole(w, r, body, nth)
					})
					url = c.URL + "/a.m3u8"
					dir := t.TempDir()

					out, err := Download(&media.Stream{URL: url}, "Film", dir, "")
					if err != nil {
						t.Fatal(err)
					}
					assertSamePlayback(t, out, f.uninterrupted(t, src))
					if f.downloads(t, url) != 2 {
						t.Fatal("want the download with the hole and then the whole video")
					}
					assertOnly(t, dir, "Film.mkv")
				})
			}
		}
	}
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

func TestDownloadAcceptsACompleteVideoOnTheFirstAttempt(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	clips := directClips(t, f)
	for name, src := range hlsClips(t, f) {
		clips[name] = src
	}
	for name, src := range clips {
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
				c := serve(t, filepath.Dir(src), answer)
				url := c.URL + "/" + filepath.Base(src)
				out, err := Download(&media.Stream{URL: url}, "Film", t.TempDir(), "")
				if err != nil {
					t.Fatal(err)
				}
				assertSamePlayback(t, out, f.uninterrupted(t, src))
				if n := f.countRuns(t, "-i "+url); n != 1 {
					t.Fatalf("ffmpeg ran %d times", n)
				}
			})
		}
	}
}

func TestDownloadAcceptsAnHLSSegmentThatOpensOnASecondTry(t *testing.T) {
	f := requireFFmpeg(t)
	if !retriesSegments(f.path) {
		t.Skip("this ffmpeg does not log which segments it gave up on")
	}
	f.onPath(t)
	src := hlsClips(t, f)["MPEG-TS segments"]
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
	assertSamePlayback(t, out, f.uninterrupted(t, src))
	if n := f.countRuns(t, "-i "+c.URL); n != 1 {
		t.Fatalf("ffmpeg ran %d times", n)
	}
}

func TestDownloadActsOnWhatFFmpegLogsAboutItsInput(t *testing.T) {
	const (
		direct = "Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'http://h/a.mp4':\n  Duration: 00:00:30.00, start: 0.000000, bitrate: 649 kb/s\n"
		hls    = "Input #0, hls, from 'http://h/a.m3u8':\n  Duration: 00:00:30.00, start: 1.456778, bitrate: 0 kb/s\n"
		short  = "[https @ 0x1] Stream ends prematurely at 10, should be 30\n"
		closed = "[https @ 0x1] Stream ends prematurely at 10, should be 18446744073709551615\n"
		failed = "[hls @ 0x1] Failed to open segment 3 of playlist 0\n"
	)
	const accepts, resumes, startsOver = 1, 3, 2
	for name, tt := range map[string]struct {
		log, exit, help, duration string
		runs                      int
	}{
		"nothing wrong":    {log: direct, runs: accepts},
		"a short response": {log: direct + short, runs: resumes},
		"a short response before the input is open": {log: short + direct, runs: resumes},
		"a short response and a failure":            {log: direct + short, exit: "1", runs: resumes},
		"an MP4 shorter than its index":             {log: direct + "[mov,mp4,m4a,3gp,3g2,mj2 @ 0x1] stream 1, offset 0xd060f: partial file\n", runs: resumes},
		"a Matroska file cut in a cluster":          {log: direct + "[in#0/matroska,webm @ 0x1] [matroska @ 0x2] File ended prematurely\n", runs: resumes},
		"no length, and less than the duration":     {log: direct + closed, duration: "12", runs: resumes},
		"no length, and the whole duration":         {log: direct + closed, duration: "29.5", runs: accepts},
		"no length and no duration":                 {log: "Input #0, mpegts, from 'http://h/a.ts':\n  Duration: N/A, start: 1.4, bitrate: N/A\n" + closed, duration: "12", runs: accepts},
		"only the subtitle has a duration":          {log: "Input #0, mpegts, from 'http://h/a.ts':\n  Duration: N/A, start: 1.4, bitrate: N/A\nInput #1, srt, from 'a.srt':\n  Duration: 00:00:30.00, bitrate: N/A\n" + closed, duration: "12", runs: accepts},
		"less than the duration, and no sign of it": {log: direct, duration: "12", runs: accepts},
		"HLS segments with no length":               {log: hls + closed, duration: "12", runs: accepts},
		"a short HLS segment":                       {log: hls + short, runs: startsOver},
		"a short HLS segment and a failure":         {log: hls + short, exit: "1", runs: startsOver},
		"a short DASH segment":                      {log: "Input #0, dash, from 'http://h/a.mpd':\n" + short, runs: startsOver},
		"a skipped HLS segment":                     {log: hls + "[hls @ 0x1] Segment 3 of playlist 0 failed too many times, skipping\n", runs: startsOver},
		"an HLS init section that did not open":     {log: hls + "[hls @ 0x1] Failed to open an initialization section in playlist 0\n", runs: startsOver},
		"an unopened segment, ffmpeg before 6.0":    {log: hls + failed, runs: startsOver},
		"an unopened segment, ffmpeg 6.0 or later":  {log: hls + failed, help: "-drop <string> -seg_max_retry <int>", runs: accepts},
		"a title that reads like the log":           {log: direct + "  Metadata:\n    title           : Stream ends prematurely at 10, should be 30\nStream ends prematurely at 10, should be 30\n", runs: accepts},
		"a last line without an end":                {log: direct + "[https @ 0x1] Stream ends prema", runs: accepts},
	} {
		t.Run(name, func(t *testing.T) {
			tools := installFakeTools(t)
			ffmpeg := mustLookPath(t, "ffmpeg")
			if err := os.Rename(ffmpeg, ffmpeg+".fake"); err != nil {
				t.Fatal(err)
			}
			replaceLogging(t, ffmpeg)
			t.Setenv("FIRST_LOG", tt.log)
			t.Setenv("FIRST_EXIT", tt.exit)
			t.Setenv("FIRST_DONE", filepath.Join(t.TempDir(), "done"))
			t.Setenv("FAKE_NOISE_HELP", tt.help)
			t.Setenv("FAKE_PART_DURATION", "12")
			if tt.duration != "" {
				t.Setenv("FAKE_PART_DURATION", tt.duration)
			}
			dir := t.TempDir()

			if _, err := Download(testStream(), "Film", dir, ""); err != nil {
				t.Fatal(err)
			}
			calls := tools.calls(t)
			if len(calls) != tt.runs {
				t.Fatalf("ffmpeg ran %d times, want %d: %q", len(calls), tt.runs, calls)
			}
			if resumed := len(calls) > 1 && argAfter(calls[1], "-ss") != ""; resumed != (tt.runs == resumes) {
				t.Fatalf("resumed = %v: %q", resumed, calls)
			}
			assertOnly(t, dir, "Film.mkv")
		})
	}
}

func replaceLogging(t *testing.T, ffmpeg string) {
	t.Helper()
	script := `#!/bin/sh
case " $* " in *" -h "*) exec "$0.fake" "$@" ;; esac
if [ -e "$FIRST_DONE" ]; then exec "$0.fake" "$@"; fi
: > "$FIRST_DONE"
printf '%s' "$FIRST_LOG" >&2
"$0.fake" "$@"
exit ${FIRST_EXIT:-0}
`
	if err := os.WriteFile(ffmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadOfAMasterPlaylistCountsOnlySegmentsOfTheStreamsItSaves(t *testing.T) {
	f := requireFFmpeg(t)
	f.onPath(t)
	hls := []string{"-hls_time", "2", "-hls_list_size", "0"}
	saved := f.clip(t, "a.m3u8", 50, hls...)
	dir := filepath.Dir(saved)
	f.runIn(t, dir, append([]string{"-i", saved, "-an", "-vf", "scale=80:46", "-c:v", "libx264", "-preset", "ultrafast", "-g", "50"}, append(hls, "b.m3u8")...)...)
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=90000,RESOLUTION=80x46\nb.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=160x90\na.m3u8\n"
	if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte(master), 0o600); err != nil {
		t.Fatal(err)
	}
	for missing, want := range map[string]int{"b0.ts": 1, "b1.ts": 1, "a0.ts": 2, "a1.ts": 2, "a5.ts": 2} {
		t.Run(missing, func(t *testing.T) {
			var url string
			c := serve(t, dir, func(w http.ResponseWriter, r *http.Request, body []byte, nth int) {
				if filepath.Base(r.URL.Path) == missing && f.countRuns(t, "-i "+url) < 2 {
					http.NotFound(w, r)
					return
				}
				whole(w, r, body, nth)
			})
			url = c.URL + "/master.m3u8"
			out, err := Download(&media.Stream{URL: url}, "Film", t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			assertSamePlayback(t, out, f.uninterrupted(t, saved))
			if n := f.countRuns(t, "-i "+url); n != want {
				t.Fatalf("ffmpeg ran %d times, want %d", n, want)
			}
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
