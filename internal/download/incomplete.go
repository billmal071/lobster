package download

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	errIncomplete = errors.New("the source stopped before the end of the video")
	errHole       = errors.New("the download is missing a segment of the video")
)

const (
	maxLogLineBytes = 4096

	// unknownLength is the size ffmpeg logs for a response that gives none.
	unknownLength = "18446744073709551615"

	maxShortfallSeconds = 1.0
)

var (
	logContext      = regexp.MustCompile(`^(?:\[[^\]]+ @ [^\]]+\] )+`)
	segmentedInput  = regexp.MustCompile(`^Input #0, (?:hls|dash),`)
	inputDuration   = regexp.MustCompile(`^  Duration: (\d+):(\d\d):(\d\d\.\d+),`)
	program         = regexp.MustCompile(`^  Program \d+ `)
	shortResponse   = regexp.MustCompile(`^Stream ends prematurely at \d+, should be (\d+)$`)
	shortContainer  = regexp.MustCompile(`^(?:stream \d+, offset 0x[0-9a-f]+: partial file|File ended prematurely.*)$`)
	skippedSegment  = regexp.MustCompile(`^(?:Segment \d+ of playlist \d+ failed too many times, skipping|Failed to open an initialization section in playlist \d+)$`)
	unopenedSegment = regexp.MustCompile(`^Failed to open segment \d+ of playlist \d+$`)
)

// inputLog reads ffmpeg's log: ffmpeg exits 0 when its input is cut short and when it skips an HLS segment.
type inputLog struct {
	line   []byte
	inputs int

	segmented       bool
	programs        int
	duration        float64
	endedUnmeasured bool
	short           bool
	skipped         bool
	unopened        bool
}

func (l *inputLog) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		i := bytes.IndexAny(rest, "\r\n")
		text := rest
		if i >= 0 {
			text = rest[:i]
		}
		l.line = append(l.line, text[:min(len(text), maxLogLineBytes-len(l.line))]...)
		if i < 0 {
			break
		}
		l.read(string(l.line))
		l.line = l.line[:0]
		rest = rest[i+1:]
	}
	return len(p), nil
}

func (l *inputLog) read(line string) {
	if strings.HasPrefix(line, "Input #") {
		l.inputs++
		l.segmented = l.segmented || segmentedInput.MatchString(line)
		return
	}
	if m := inputDuration.FindStringSubmatch(line); m != nil && l.inputs == 1 {
		hours, _ := strconv.ParseFloat(m[1], 64)
		minutes, _ := strconv.ParseFloat(m[2], 64)
		seconds, _ := strconv.ParseFloat(m[3], 64)
		l.duration = hours*3600 + minutes*60 + seconds
		return
	}
	if program.MatchString(line) {
		l.programs++
		return
	}
	message := logContext.ReplaceAllString(line, "")
	if message == line {
		return
	}
	if m := shortResponse.FindStringSubmatch(message); m != nil {
		if m[1] == unknownLength {
			l.endedUnmeasured = true
		} else {
			l.short = true
		}
		return
	}
	l.short = l.short || shortContainer.MatchString(message)
	l.skipped = l.skipped || skippedSegment.MatchString(message)
	l.unopened = l.unopened || unopenedSegment.MatchString(message)
}

func (l *inputLog) check(ffmpegPath, downloaded string) error {
	if l.segmented {
		skipped := l.skipped || l.unopened && !retriesSegments(ffmpegPath)
		// A master playlist's skipped segment can be of a variant that is not saved.
		if l.short || skipped && (l.programs < 2 || !unbroken(downloaded, l.duration)) {
			return errHole
		}
		return nil
	}
	if l.short {
		return errIncomplete
	}
	if l.endedUnmeasured && l.duration > 0 {
		if got := probeDuration(downloaded); got > 0 && got < l.duration-maxShortfallSeconds {
			return fmt.Errorf("%w: got %.0f of %.0f seconds", errIncomplete, got, l.duration)
		}
	}
	return nil
}

func unbroken(path string, duration float64) bool {
	index, err := readPackets(path)
	if err != nil {
		return false
	}
	for _, s := range index.streams {
		if s.kind != "video" && s.kind != "audio" {
			continue
		}
		var times []float64
		for _, p := range s.packets {
			times = append(times, p.at)
		}
		sort.Float64s(times)
		if len(times) == 0 || times[len(times)-1]-times[0] < duration-maxShortfallSeconds {
			return false
		}
		for i := range times[1:] {
			if times[i+1]-times[i] > maxShortfallSeconds {
				return false
			}
		}
	}
	return len(index.streams) > 0
}

// Before 6.0 ffmpeg does not retry segments, nor log that it gave up on one.
func retriesSegments(ffmpegPath string) bool {
	out, _ := exec.Command(ffmpegPath, "-hide_banner", "-h", "demuxer=hls").Output()
	return strings.Contains(string(out), "-seg_max_retry ")
}
