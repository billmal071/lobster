package download

import (
	"strings"
	"testing"
)

func TestInputLogReadsALineHoweverItIsWritten(t *testing.T) {
	const line = "[http @ 0x1] Stream ends prematurely at 10, should be 30"
	for name, writes := range map[string][]string{
		"in one write":             {line + "\n"},
		"a byte at a time":         strings.Split(line+"\n", ""),
		"after a carriage return":  {"frame=1\r" + line + "\r\n"},
		"after an oversized line":  {strings.Repeat("x", 3*maxLogLineBytes), "y\n" + line + "\n"},
		"with empty lines between": {"\n\n", line, "\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			l := &inputLog{}
			for _, w := range writes {
				if n, err := l.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write = %d, %v, want %d", n, err, len(w))
				}
				if len(l.line) > maxLogLineBytes {
					t.Fatalf("holds %d bytes of one line", len(l.line))
				}
			}
			if !l.short {
				t.Fatal("the line was not read")
			}
		})
	}
}

func TestPacketsAreUnbrokenOnlyWithoutAGapInVideoOrAudio(t *testing.T) {
	steady := func() []packet {
		return []packet{{0, "a"}, {1, "b"}, {2, "c"}, {3, "d"}, {4, "e"}}
	}
	captions := &packetStream{kind: "subtitle", packets: []packet{{3, "hello"}}}
	for name, tt := range map[string]struct {
		packets packetIndex
		want    bool
	}{
		"video and audio":      {indexOf(video(steady()...), audio(steady()...)), true},
		"sparse captions":      {indexOf(video(steady()...), captions), true},
		"reordered frames":     {indexOf(video(packet{0, "a"}, packet{0.8, "b"}, packet{0.4, "c"}, packet{1.2, "d"}, packet{2, "e"}, packet{3, "f"}, packet{4, "g"})), true},
		"a gap in the video":   {indexOf(video(packet{0, "a"}, packet{1, "b"}, packet{3, "d"}, packet{4, "e"}), audio(steady()...)), false},
		"a gap in the audio":   {indexOf(video(steady()...), audio(packet{0, "a"}, packet{2, "c"}, packet{3, "d"}, packet{4, "e"})), false},
		"the start is missing": {indexOf(video(steady()[2:]...)), false},
		"audio with no packet": {packetIndex{streams: map[int]*packetStream{0: video(steady()...), 1: audio()}}, false},
		"no stream":            {packetIndex{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tt.packets.unbroken(5); got != tt.want {
				t.Fatalf("unbroken = %v, want %v", got, tt.want)
			}
		})
	}
}
