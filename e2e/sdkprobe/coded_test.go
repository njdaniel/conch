package main

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// sec is a moment, in seconds.
func sec(s float64) time.Time { return time.UnixMicro(int64(math.Round(s * 1e6))) }

func TestCodedEvents(t *testing.T) {
	p := feed(t,
		`{"ev":"start","t_ms":0,"unix_us":0}`,
		`{"ev":"connected","t_ms":1,"room":0,"session":1}`,
		`{"ev":"connection","t_ms":2,"room":0,"session":1,"ice_names":["ab","", "cd"]}`,
		`{"ev":"published","t_ms":3,"room":0,"session":1,"sid":"TR_mine","max_bitrate":64000}`,
		`{"ev":"rtp","t_ms":4,"room":0,"session":1,"sent":{"packets":1,"bytes":1,"target_bitrate":32000}}`,
		`{"ev":"rtp","t_ms":4,"room":0,"session":1,"sent":{"packets":2,"bytes":2,"target_bitrate":63000}}`,
		`{"ev":"track_announced","t_ms":3,"room":0,"session":1,"who":"b","sid":"TR_other"}`,
		`{"ev":"track_announced","t_ms":4,"room":0,"session":1,"who":"b","sid":"TR_other"}`,
		`{"ev":"first_packet","t_ms":5,"room":0,"session":1,"speaker":"b","sid":"TR_other","ssrc":4294967295}`,
		`{"ev":"saying","t_ms":10,"room":0,"code":3,"utterance":7,"slots":20,"copy_ms":null,"first_ms":10,"first_unix_us":1000000}`,
		`{"ev":"said","t_ms":20,"room":0,"code":3,"utterance":7,"slots":20,"copy_ms":null,"first_ms":10,"first_unix_us":1000000,"last_ms":20,"last_unix_us":2990000,"longest_wait_ms":11.5,"frames_not_sent":0}`,
		`{"ev":"saying","t_ms":30,"room":0,"code":3,"utterance":8,"slots":20,"copy_ms":null,"first_ms":30,"first_unix_us":4000000}`,
		`{"ev":"sound","t_ms":35,"room":0,"speaker":"b","peak":9000,"first_unix_us":3000000,"last_unix_us":3500000}`,
		`{"ev":"utterance","t_ms":40,"room":0,"speaker":"b","code":4,"utterance":9,"first_slot":2,"last_slot":11,"missing":[4,5],"twice":[6],"duplicate_ms":49.9,"first_unix_us":3000000,"last_unix_us":4000000}`,
		`{"ev":"utterance","t_ms":41,"room":0,"speaker":"b","code":4,"utterance":10,"first_slot":0,"last_slot":9,"missing":[],"twice":[],"duplicate_ms":null,"first_unix_us":null,"last_unix_us":null}`,
		`{"ev":"track_over","t_ms":50,"room":0,"speaker":"b","packets":{"ssrc":4294967295,"packets":3,"packets_at_first":1,"first_packet_unix_us":1000000,"last_packet_unix_us":1040000}}`,
		`{"ev":"track_over","t_ms":51,"room":0,"speaker":"b","packets":{"ssrc":null,"packets":0,"first_packet_unix_us":null,"last_packet_unix_us":null}}`,
	)
	s := &stage{people: []person{{who: "a", in: []int{0}}}, probes: []*probe{p}}
	packets := []packet{{at: sec(0.999), ssrc: 4294967295}, {at: sec(1), ssrc: 77}, {at: sec(1.5), ssrc: 4294967295}}
	var asked []string
	ev := s.evidence(func(names []string) ([]packet, int, bool) {
		asked = names
		return packets, 2, true
	})
	at := place{0, 0}
	want := evidence{
		spoken: []spoken{
			{place: at, who: "a", code: 3, number: 7, slots: 20, from: sec(1), to: sec(2.99), wait: 11.5},
			{place: at, who: "a", code: 3, number: 8, slots: 20, from: sec(4)}, // cut off
		},
		noises:      []noise{{place: at, who: "b", from: sec(3), to: sec(3.5)}},
		connections: []connection{{place: at, who: "a", packets: packets, dropped: 2, seen: true}},
		announced:   []announcement{{place: at, who: "b", sid: "TR_other"}},
		tracks:      []trackPackets{{place: at, ssrc: 4294967295, count: 3, first: sec(1), last: sec(1.04)}},
		published:   map[string]place{"TR_mine": at},
		streams:     map[place]map[uint32]string{at: {4294967295: "TR_other"}},
		rates:       []bitrate{{place: at, asked: 64, target: 63}},
	}
	if len(ev.caught) != 2 {
		t.Fatalf("caught %+v", ev.caught)
	}
	first := ev.caught[0]
	if !math.IsNaN(ev.caught[1].copyMS) || !ev.caught[1].from.IsZero() || first.slots() != 8 {
		t.Errorf("caught %+v", ev.caught)
	}
	if want := (caught{place: at, who: "b", code: 4, number: 9, first: 2, last: 11, missing: 2, twice: 1, copyMS: 49.9, from: sec(3), lastAt: sec(4)}); first != want {
		t.Errorf("caught %+v, want %+v", first, want)
	}
	ev.caught = nil
	if !reflect.DeepEqual(ev, want) {
		t.Errorf("read %+v,\nwant %+v", ev, want)
	}
	if !slices.Equal(asked, []string{"ab", "cd"}) {
		t.Errorf("asked the relay for %q", asked)
	}
	webrtc, relay, early, late := ev.compared()
	if webrtc != 3 || relay != 2 || len(early) != 1 || math.Abs(early[0]-1) > 1e-6 || math.Abs(late[0]+460) > 1e-6 {
		t.Errorf("compared: %d and %d packets, %v and %v ms", webrtc, relay, early, late)
	}
	if n, dropped := ev.packets(); n != 3 || dropped != 2 || ev.unseen() != 0 {
		t.Errorf("%d packets, %d dropped, %d connections unseen", n, dropped, ev.unseen())
	}
	ev.connections = append(ev.connections, connection{place: at}, connection{place: at, seen: true})
	if ev.unseen() != 2 {
		t.Errorf("%d connections unseen, want the one the relay does not know and the one it saw nothing on", ev.unseen())
	}
}

func TestSaidRate(t *testing.T) {
	nan := math.NaN()
	for _, tc := range []struct {
		rates          []bitrate
		rate, measured string
	}{
		{[]bitrate{{asked: 64, target: 64}, {asked: 64, target: nan}}, "coded tracks are sent at 64 kbit/s; the SDK's default is 48", "64 / 64 / 64 kbit/s (n=1)"},
		{[]bitrate{{asked: 64, target: 64}, {asked: 32, target: 32}}, "the coded tracks were sent at different bit rates, 32 / 48 / 64 kbit/s (n=2)", "32 / 48 / 64 kbit/s (n=2)"},
		{[]bitrate{{asked: nan, target: 48}}, "it is not known at what bit rate the coded tracks were sent", "48 / 48 / 48 kbit/s (n=1)"},
		{nil, "it is not known at what bit rate the coded tracks were sent", "no samples"},
	} {
		if rate, measured := (evidence{rates: tc.rates}).saidRate(); rate != tc.rate || !strings.Contains(measured, tc.measured) {
			t.Errorf("%+v: %q, %q", tc.rates, rate, measured)
		}
	}
}

func TestSource(t *testing.T) {
	log := []spoken{
		{place: place{0, 0}, code: 3, number: 7, slots: 20, from: sec(10)},
		{place: place{0, 1}, code: 3, number: 7, slots: 20, from: sec(500)}, // the numbers have gone round
	}
	for _, tc := range []struct {
		what string
		c    caught
		room int // -1: a reading error
	}{
		{"just after it was sent", caught{code: 3, number: 7, last: 19, from: sec(10.05)}, 0},
		{"as early as frames allow", caught{code: 3, number: 7, last: 19, from: sec(9.98)}, 0},
		{"before it was sent", caught{code: 3, number: 7, last: 19, from: sec(9.97)}, -1},
		{"its later part", caught{code: 3, number: 7, first: 8, last: 19, from: sec(10.85)}, 0},
		{"its later part, too early", caught{code: 3, number: 7, first: 8, last: 19, from: sec(10.05)}, -1},
		{"a second late", caught{code: 3, number: 7, last: 19, from: sec(11)}, 0},
		{"later than that", caught{code: 3, number: 7, last: 19, from: sec(11.01)}, -1},
		{"the same name, much later", caught{code: 3, number: 7, last: 19, from: sec(500.1)}, 1},
		{"a slot it did not have", caught{code: 3, number: 7, last: 20, from: sec(10.05)}, -1},
		{"another speaker", caught{code: 4, number: 7, last: 19, from: sec(10.05)}, -1},
		{"another utterance", caught{code: 3, number: 8, last: 19, from: sec(10.05)}, -1},
		{"nobody knows when", caught{code: 3, number: 7, last: 19}, -1},
	} {
		s, ok := source(tc.c, log)
		if ok != (tc.room >= 0) || ok && s.room != tc.room {
			t.Errorf("%s: %+v, %v", tc.what, s, ok)
		}
	}
}

func TestQuantiles(t *testing.T) {
	upTo := func(n int) []float64 {
		var xs []float64
		for i := n; i > 0; i-- {
			xs = append(xs, float64(i))
		}
		return xs
	}
	for _, tc := range []struct {
		values []float64
		want   string
	}{
		{nil, "no samples"},
		{[]float64{math.NaN()}, "no samples"},
		{[]float64{7}, "p50 7, p95 7, worst 7 ms (n=1)"},
		{append(upTo(60), math.NaN()), "p50 30, p95 57, worst 60 ms (n=60)"},
		{upTo(99), "p50 50, p95 95, worst 99 ms (n=99)"},
		{upTo(200), "p50 100, p95 190, p99 198, worst 200 ms (n=200)"},
	} {
		before := slices.Clone(tc.values)
		if got := quantiles(tc.values); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
		if fmt.Sprint(before) != fmt.Sprint(tc.values) {
			t.Errorf("the values were changed")
		}
	}
}

// arrivals is n utterances of 20 slots, and what a listener caught of them.
func arrivals(n int, change func(i int, c *caught) (heard bool)) arrival {
	var sent []spoken
	var got []caught
	for i := range n {
		s := spoken{place: place{0, 0}, who: "a", code: 1, number: i, slots: 20, from: sec(float64(3 * i)), to: sec(float64(3*i + 2))}
		sent = append(sent, s)
		c := caught{place: place{1, 0}, who: "a", code: 1, number: i, last: 19, copyMS: math.NaN(), from: s.from.Add(50 * time.Millisecond)}
		if change(i, &c) {
			got = append(got, c)
		}
	}
	return arrived(n, sent, got)
}

func TestCleanLine(t *testing.T) {
	for _, tc := range []struct {
		what              string
		change            func(i int, c *caught) bool
		recognised, slots int
		misread           int
		want              string
	}{
		{"all", func(int, *caught) bool { return true }, 100, 2000, 0, "target met"},
		{"exactly 99% of the slots", func(i int, c *caught) bool {
			if i < 20 {
				c.missing = 1
			}
			return true
		}, 100, 1980, 0, "target met"},
		{"a slot less", func(i int, c *caught) bool {
			if i < 20 {
				c.missing = 1
			} else if i == 20 {
				c.first, c.from = 1, c.from.Add(slotTime)
			}
			return true
		}, 100, 1979, 0, "TARGET MISSED"},
		{"an utterance that is not recognised has lost its slots", func(i int, _ *caught) bool { return i > 1 }, 98, 1960, 0, "TARGET MISSED"},
		{"a wrong name is no arrival", func(i int, c *caught) bool {
			if i < 2 {
				c.number = 900
			}
			return true
		}, 98, 1960, 2, "TARGET MISSED"},
		{"nothing", func(int, *caught) bool { return false }, 0, 0, 0, "TARGET MISSED"},
	} {
		a := arrivals(100, tc.change)
		if a.recognised != tc.recognised || a.slots != tc.slots || a.slotsSent != 2000 || a.misread != tc.misread || a.clean() != tc.want {
			t.Errorf("%s: %d recognised, %d of %d slots, %d misread: %s; want %d, %d, %d: %s", tc.what, a.recognised, a.slots, a.slotsSent, a.misread, a.clean(), tc.recognised, tc.slots, tc.misread, tc.want)
		}
		if len(a.delays) != tc.recognised {
			t.Errorf("%s: %d delays", tc.what, len(a.delays))
		}
	}
	// The utterances have a limit of their own, whatever the slots say.
	few := arrivals(100, func(int, *caught) bool { return true })
	few.recognised = 94
	if few.clean() != "TARGET MISSED" {
		t.Error("94 of 100 utterances met the target of 95%")
	}
	lost := arrivals(3, func(int, *caught) bool { return true })
	lost.asked = 4
	if got := lost.clean(); got != "NOT MEASURED: 3 of 4 utterances were sent" {
		t.Errorf("with one never sent: %q", got)
	}
	if got := arrived(0, nil, nil).clean(); !strings.HasPrefix(got, "NOT MEASURED") {
		t.Errorf("with nothing asked for: %q", got)
	}
}

func TestCopied(t *testing.T) {
	for _, tc := range []struct {
		what  string
		asked int
		ms    []float64
		right int
		want  string
	}{
		{"all right", 3, []float64{45, 50, 55}, 3, "target met"},
		{"one too far", 3, []float64{50, 50, 55.1}, 2, "TARGET MISSED"},
		{"one not found", 3, []float64{50, 50, math.NaN()}, 2, "TARGET MISSED"},
		{"one never sent", 3, []float64{50, 50}, 2, "NOT MEASURED: 2 of 3 utterances were sent"},
		{"none", 0, nil, 0, "NOT MEASURED: 0 of 0 utterances were sent"},
	} {
		a := arrival{asked: tc.asked, copies: tc.ms, sent: make([]spoken, len(tc.ms))}
		if right, got := a.copied(); right != tc.right || got != tc.want {
			t.Errorf("%s: %d, %q; want %d, %q", tc.what, right, got, tc.right, tc.want)
		}
	}
	a := arrivals(2, func(i int, c *caught) bool { c.copyMS = 50; return i == 0 })
	if a.twice != 1 || len(a.copies) != 2 || !math.IsNaN(a.copies[1]) {
		t.Errorf("copies %v, %d twice", a.copies, a.twice)
	}
}

func TestApartBy(t *testing.T) {
	ev := evidence{
		spoken: []spoken{
			{place: place{0, 0}, code: 1, number: 0, slots: 20, from: sec(1)}, {place: place{0, 1}, code: 1, number: 1, slots: 20, from: sec(1.001)},
			{place: place{0, 0}, code: 1, number: 2, slots: 20, from: sec(4)}, {place: place{0, 1}, code: 1, number: 3, slots: 20, from: sec(4)},
		},
		caught: []caught{
			{place: place{1, 0}, code: 1, number: 0, last: 19, from: sec(1.05)}, {place: place{1, 1}, code: 1, number: 1, last: 19, from: sec(1.111)},
			{place: place{1, 0}, code: 1, number: 2, last: 19, from: sec(4.05)}, // its other half was not recognised
		},
	}
	got := apartBy([]name{{1, 0}, {1, 1}, {1, 2}, {1, 3}}, ev)
	if len(got) != 1 || math.Abs(got[0]-60) > 1e-6 {
		t.Errorf("apart by %v, want one pair, 60 ms", got)
	}
}
