package download

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

var errCannotJoin = errors.New("the remainder cannot be joined to the partial without a repeat or a gap")

var errNoHash = errors.New("packet without a hash")

// Both measured in seconds. Matroska rounds every timestamp to a
// millisecond; the partial as a whole can be shifted by the encoder delay.
const (
	maxTimelineShift = 0.5
	timestampError   = 0.005
)

type packet struct {
	at   float64
	hash string
}

type packetStream struct {
	kind    string
	packets []packet
}

type packetIndex struct {
	start   float64
	streams map[int]*packetStream
}

// joinPlan says how to play rest after base: the seconds after the start of
// base at which rest starts, and for each stream the packets of the two files
// played in a row, counted from 0, that are left out.
type joinPlan struct {
	restStart float64
	drop      map[int]packetRange
	want      packetIndex
}

type packetRange struct{ first, last int }

func (p joinPlan) filterArgs() []string {
	var ids []int
	for id := range p.drop {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var args []string
	for _, id := range ids {
		args = append(args, fmt.Sprintf("-bsf:%d", id),
			fmt.Sprintf("noise=drop='between(n,%d,%d)'", p.drop[id].first, p.drop[id].last))
	}
	return args
}

// readJoinable reads the packets of base, or returns errCannotJoin when no
// remainder could be joined to it.
func readJoinable(ffmpegPath, base string) (packetIndex, error) {
	out, err := exec.Command(ffmpegPath, "-hide_banner", "-h", "bsf=noise").Output()
	var exited *exec.ExitError
	if err != nil && !errors.As(err, &exited) {
		return packetIndex{}, fmt.Errorf("starting ffmpeg: %w", err)
	}
	// Before ffmpeg 5.0 the noise filter cannot leave out packets by number.
	if !strings.Contains(string(out), "-drop ") {
		return packetIndex{}, fmt.Errorf("%w: ffmpeg 5.0 or later is needed", errCannotJoin)
	}
	packets, err := readPackets(base)
	if err != nil {
		return packetIndex{}, fmt.Errorf("%w: %w", errCannotJoin, err)
	}
	if _, ok := packets.video(); !ok {
		return packetIndex{}, errCannotJoin
	}
	return packets, nil
}

func readPackets(path string) (packetIndex, error) {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return packetIndex{}, err
	}
	cmd := exec.Command(ffprobePath,
		"-v", "error",
		"-show_data_hash", "MD5",
		"-show_entries", "packet=stream_index,pts_time,data_hash:stream=index,codec_type:format=start_time",
		"-of", "compact=p=0",
		path,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return packetIndex{}, err
	}
	if err := cmd.Start(); err != nil {
		return packetIndex{}, err
	}
	index, err := parsePackets(stdout)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return packetIndex{}, fmt.Errorf("reading the packets of %s: %w", path, err)
	}
	if err := cmd.Wait(); err != nil {
		return packetIndex{}, fmt.Errorf("reading the packets of %s: %w", path, err)
	}
	return index, nil
}

func parsePackets(r io.Reader) (packetIndex, error) {
	index := packetIndex{start: math.NaN(), streams: map[int]*packetStream{}}
	stream := func(id string) (*packetStream, error) {
		n, err := strconv.Atoi(id)
		if err != nil {
			return nil, err
		}
		if index.streams[n] == nil {
			index.streams[n] = &packetStream{}
		}
		return index.streams[n], nil
	}
	parse := func(line string) error {
		field := map[string]string{}
		for _, kv := range strings.Split(line, "|") {
			key, value, _ := strings.Cut(kv, "=")
			field[key] = value
		}
		if id, ok := field["stream_index"]; ok {
			s, err := stream(id)
			if err != nil {
				return err
			}
			at, err := strconv.ParseFloat(field["pts_time"], 64)
			if err != nil {
				return err
			}
			if field["data_hash"] == "" {
				return errNoHash
			}
			s.packets = append(s.packets, packet{at: at, hash: field["data_hash"]})
		} else if id, ok := field["index"]; ok {
			s, err := stream(id)
			if err != nil {
				return err
			}
			s.kind = field["codec_type"]
		} else if start, ok := field["start_time"]; ok {
			var err error
			index.start, err = strconv.ParseFloat(start, 64)
			return err
		}
		return nil
	}
	scanner := bufio.NewScanner(r)
	var unhashed string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		// ffprobe before 6.0 ends the line after a packet's side data and prints the hash on the next.
		isHash := strings.HasPrefix(line, "|data_hash=")
		if isHash != (unhashed != "") {
			return packetIndex{}, errNoHash
		}
		line = unhashed + line
		unhashed = ""
		if strings.HasPrefix(line, "stream_index=") && !strings.Contains(line, "|data_hash=") {
			unhashed = line
			continue
		}
		if err := parse(line); err != nil {
			return packetIndex{}, err
		}
	}
	if unhashed != "" {
		return packetIndex{}, errNoHash
	}
	return index, scanner.Err()
}

// video returns the index of the only video stream, or false when the file
// is not made of one video stream and audio streams, all with packets.
func (x packetIndex) video() (int, bool) {
	video, found := 0, false
	for id, s := range x.streams {
		if len(s.packets) == 0 || s.kind != "video" && s.kind != "audio" {
			return 0, false
		}
		if s.kind == "video" {
			if found {
				return 0, false
			}
			video, found = id, true
		}
	}
	return video, found && !math.IsNaN(x.start)
}

// firstStreamEnd returns the time of the last packet of the stream that ends
// first. Streams delivered in separate fragments can end a segment apart.
func (x packetIndex) firstStreamEnd() float64 {
	end := math.Inf(1)
	for _, s := range x.streams {
		end = min(end, s.packets[len(s.packets)-1].at)
	}
	return end
}

// planJoin finds where rest begins in base by comparing the packets
// themselves. It fails unless every stream has exactly one place where rest
// repeats the end of base.
func planJoin(base, rest packetIndex) (joinPlan, error) {
	video, ok := base.video()
	restVideo, restOK := rest.video()
	if !ok || !restOK || video != restVideo || len(base.streams) != len(rest.streams) {
		return joinPlan{}, errCannotJoin
	}
	at, ok := repeatedFrom(base.streams[video].packets, rest.streams[video].packets, 0, maxTimelineShift)
	if !ok {
		return joinPlan{}, errCannotJoin
	}
	shift := base.streams[video].packets[at].at - rest.streams[video].packets[0].at

	plan := joinPlan{
		restStart: rest.start + shift - base.start,
		drop:      map[int]packetRange{},
		want:      packetIndex{streams: map[int]*packetStream{}},
	}
	for id, b := range base.streams {
		r := rest.streams[id]
		if r == nil {
			return joinPlan{}, errCannotJoin
		}
		from := at
		if id != video {
			if from, ok = repeatedFrom(b.packets, r.packets, shift, timestampError); !ok {
				return joinPlan{}, errCannotJoin
			}
		}
		// The last packet of base can be cut short, so rest's copy is played.
		last := len(b.packets) - 1
		repeated := last - from
		plan.drop[id] = packetRange{first: last, last: last + repeated}
		want := append([]packet(nil), b.packets[:last]...)
		for _, p := range r.packets[repeated:] {
			want = append(want, packet{at: p.at + shift, hash: p.hash})
		}
		plan.want.streams[id] = &packetStream{kind: b.kind, packets: want}
	}
	return plan, nil
}

// repeatedFrom returns the one index of base from which rest repeats base up
// to its end with the same spacing, starting at a time that differs by shift
// give or take tolerance. The data of the last packet of base may differ when
// others match.
func repeatedFrom(base, rest []packet, shift, tolerance float64) (int, bool) {
	found := -1
	for i := range base {
		n := len(base) - i
		if n > len(rest) || math.Abs(base[i].at-rest[0].at-shift) > tolerance {
			continue
		}
		if !samePackets(base[i:], rest[:n]) {
			continue
		}
		if found >= 0 {
			return 0, false
		}
		found = i
	}
	return found, found >= 0
}

func samePackets(base, rest []packet) bool {
	for i := range base {
		if base[i].hash != rest[i].hash && (i == 0 || i < len(base)-1) {
			return false
		}
		if math.Abs((base[i].at-base[0].at)-(rest[i].at-rest[0].at)) > timestampError {
			return false
		}
	}
	return true
}

// check fails unless joined holds exactly the packets the plan wants, at
// the wanted times up to one shift shared by all streams.
func (p joinPlan) check(joined packetIndex) error {
	video, ok := joined.video()
	want := p.want.streams[video]
	if !ok || want == nil || len(joined.streams) != len(p.want.streams) {
		return errCannotJoin
	}
	shift := joined.streams[video].packets[0].at - want.packets[0].at
	for id, want := range p.want.streams {
		got := joined.streams[id]
		if got == nil || len(got.packets) != len(want.packets) {
			return errCannotJoin
		}
		for i, w := range want.packets {
			g := got.packets[i]
			if g.hash != w.hash || math.Abs(g.at-w.at-shift) > timestampError {
				return errCannotJoin
			}
		}
	}
	return nil
}
