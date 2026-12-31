package download

import (
	"errors"
	"reflect"
	"testing"
)

func video(packets ...packet) *packetStream { return &packetStream{kind: "video", packets: packets} }
func audio(packets ...packet) *packetStream { return &packetStream{kind: "audio", packets: packets} }

func indexOf(streams ...*packetStream) packetIndex {
	x := packetIndex{start: streams[0].packets[0].at, streams: map[int]*packetStream{}}
	for i, s := range streams {
		x.streams[i] = s
		for _, p := range s.packets {
			x.start = min(x.start, p.at)
		}
	}
	return x
}

func basePackets() packetIndex {
	return indexOf(
		video(packet{1, "v0"}, packet{2, "v1"}, packet{3, "v2"}, packet{4, "v3"}),
		audio(packet{0.5, "a0"}, packet{1.5, "a1"}, packet{2.5, "a2"}),
	)
}

func restPackets() packetIndex {
	return indexOf(
		video(packet{1.9, "v1"}, packet{2.9, "v2"}, packet{3.9, "v3"}, packet{4.9, "v4"}),
		audio(packet{1.4, "a1"}, packet{2.4, "a2"}, packet{3.4, "a3"}),
	)
}

func TestPlanJoinDropsWhatBothPartsHold(t *testing.T) {
	plan, err := planJoin(basePackets(), restPackets())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int]packetRange{0: {3, 5}, 1: {2, 3}}; !reflect.DeepEqual(plan.drop, want) {
		t.Fatalf("drop = %v, want %v", plan.drop, want)
	}
	want := []string{"-bsf:0", "noise=drop='between(n,3,5)'", "-bsf:1", "noise=drop='between(n,2,3)'"}
	if got := plan.filterArgs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("filterArgs = %q, want %q", got, want)
	}
	if d := plan.restStart - 1; d > 1e-9 || d < -1e-9 {
		t.Fatalf("restStart = %v, want 1", plan.restStart)
	}
	joined := indexOf(
		video(packet{1.02, "v0"}, packet{2.02, "v1"}, packet{3.02, "v2"}, packet{4.02, "v3"}, packet{5.02, "v4"}),
		audio(packet{0.52, "a0"}, packet{1.52, "a1"}, packet{2.52, "a2"}, packet{3.52, "a3"}),
	)
	if err := plan.check(joined); err != nil {
		t.Fatalf("check refused the wanted packets: %v", err)
	}

	for name, spoil := range map[string]func(packetIndex){
		"a packet is missing": func(x packetIndex) { x.streams[0].packets = x.streams[0].packets[:4] },
		"a packet differs":    func(x packetIndex) { x.streams[1].packets[3].hash = "other" },
		"a packet is late":    func(x packetIndex) { x.streams[0].packets[3].at += 0.04 },
		"the audio is out of sync": func(x packetIndex) {
			for i := range x.streams[1].packets {
				x.streams[1].packets[i].at += 0.04
			}
		},
		"a stream is missing": func(x packetIndex) { delete(x.streams, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			x := indexOf(video(append([]packet(nil), joined.streams[0].packets...)...), audio(append([]packet(nil), joined.streams[1].packets...)...))
			spoil(x)
			if err := plan.check(x); !errors.Is(err, errCannotJoin) {
				t.Fatalf("check = %v, want errCannotJoin", err)
			}
		})
	}
}

func TestPlanJoinTakesTheCopyInTheRemainderOfACutShortLastPacket(t *testing.T) {
	base := basePackets()
	base.streams[0].packets[3].hash = "short"
	plan, err := planJoin(base, restPackets())
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.want.streams[0].packets[3].hash; got != "v3" {
		t.Fatalf("packet 3 = %q, want v3", got)
	}
}

func TestPlanJoinRefusesPartsItCannotLineUp(t *testing.T) {
	for name, spoil := range map[string]func(base, rest *packetIndex){
		"the video restarts after the partial ends": func(_, rest *packetIndex) {
			rest.streams[0].packets = []packet{{4.9, "v4"}, {5.9, "v5"}}
		},
		"the audio restarts after the partial ends": func(_, rest *packetIndex) {
			rest.streams[1].packets = []packet{{3.4, "a3"}}
		},
		"the packets differ": func(_, rest *packetIndex) { rest.streams[0].packets[1].hash = "other" },
		"the only common packet differs": func(_, rest *packetIndex) {
			rest.streams[0].packets = []packet{{3.9, "other"}, {4.9, "v4"}}
		},
		"the same packets at another time": func(_, rest *packetIndex) {
			for i := range rest.streams[0].packets {
				rest.streams[0].packets[i].at += 1
			}
		},
		"the video drifts inside the overlap": func(_, rest *packetIndex) {
			for i := range rest.streams[0].packets[1:] {
				rest.streams[0].packets[i+1].at += 0.4
			}
		},
		"the last repeated packet is late": func(_, rest *packetIndex) { rest.streams[0].packets[2].at += 0.04 },
		"the audio matches at another time": func(_, rest *packetIndex) {
			for i := range rest.streams[1].packets {
				rest.streams[1].packets[i].at += 0.02
			}
		},
		"the remainder ends before the partial": func(_, rest *packetIndex) {
			rest.streams[0].packets = rest.streams[0].packets[:2]
		},
		"two places match": func(base, rest *packetIndex) {
			base.streams[0] = video(packet{1, "v"}, packet{1.1, "v"}, packet{1.2, "v"})
			rest.streams[0] = video(packet{1.1, "v"}, packet{1.2, "v"}, packet{1.3, "v"}, packet{1.4, "v"})
		},
		"the remainder has no audio":  func(_, rest *packetIndex) { delete(rest.streams, 1) },
		"the audio has no packets":    func(base, _ *packetIndex) { base.streams[1].packets = nil },
		"a stream changes kind":       func(_, rest *packetIndex) { rest.streams[1].kind = "video" },
		"a subtitle stream":           func(base, rest *packetIndex) { base.streams[1].kind = "subtitle"; rest.streams[1].kind = "subtitle" },
		"the partial has no packets":  func(base, _ *packetIndex) { *base = packetIndex{} },
		"the remainder has no stream": func(_, rest *packetIndex) { *rest = packetIndex{} },
	} {
		t.Run(name, func(t *testing.T) {
			base, rest := basePackets(), restPackets()
			spoil(&base, &rest)
			if plan, err := planJoin(base, rest); !errors.Is(err, errCannotJoin) {
				t.Fatalf("planJoin = %v, %v, want errCannotJoin", plan.drop, err)
			}
		})
	}
}
