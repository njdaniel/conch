package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"
)

// What the measurements with the coded signal (issue #3400) share: who is
// where, what was said and what was caught of it, and which of it belongs
// together. voice/conch-voice/examples/support/marker.rs says what a report of
// the signal is worth, and coded.rs beside it what the probe writes down.

const (
	// defaultTrials is how many utterances a row has.
	defaultTrials = 60
	slotTime      = 100 * time.Millisecond
	// A report belongs to an utterance if it was heard this long after it was
	// sent, at most. The probe's frames of 10 ms let it seem a little too early.
	latestHeard   = time.Second
	earliestHeard = -20 * time.Millisecond
	// betweenUtterances is the pause that the signal needs between two
	// utterances of one speaker (400 ms), and some more.
	betweenUtterances = 600 * time.Millisecond
	// reportWait is how long after an utterance the probe reports it at the
	// latest: 2.3 s, and some more.
	reportWait = 3 * time.Second
	// defaultBitrate is what the SDK sends a microphone at when it is not asked
	// for another rate, in kbit/s. The probe says what it asked for.
	defaultBitrate = 48
	// The code tells apart so many speakers, and so many utterances of each.
	codeSpeakers, codeUtterances = 32, 1024
)

// place is one client's connection to one room, both by index.
type place struct{ client, room int }

// spoken is an utterance as it was sent.
type spoken struct {
	place
	who          string // the client's identity
	code, number int    // the speaker and the utterance, as the signal says them
	slots        int
	from, to     time.Time // to is zero when it was cut off
	wait         float64   // the longest time between two of its frames, ms
	notSent      float64   // frames that were not handed to the SDK
}

// caught is an utterance that a client recognised in a received track.
type caught struct {
	place
	who          string // whose track it was in
	code, number int
	first, last  int // slots
	missing      int // slots between those
	twice        int
	copyMS       float64   // how much later it came a second time; NaN if it did not
	from         time.Time // zero when the probe did not know any more
	lastAt       time.Time // when its last slot ended; zero as well
}

func (c caught) slots() int { return c.last - c.first + 1 - c.missing }

// noise is a stretch of a received track that was loud, whatever it was.
type noise struct {
	place
	who      string
	from, to time.Time
}

func (e event) clock(name string) time.Time {
	us := e.num(name + "_unix_us")
	if math.IsNaN(us) {
		return time.Time{}
	}
	return time.UnixMicro(int64(us))
}

func (e event) count(key string) int {
	list, _ := e.Fields[key].([]any)
	return len(list)
}

// spokenIn is every utterance that a client's events say it sent.
func spokenIn(client int, who string, events []event) []spoken {
	var all []spoken
	for _, e := range events {
		at := place{client, int(e.num("room"))}
		switch e.Ev {
		case "saying":
			all = append(all, spoken{place: at, who: who, code: int(e.num("code")), number: int(e.num("utterance")), slots: int(e.num("slots")), from: e.clock("first")})
		case "said":
			for i := range all {
				if s := &all[i]; s.place == at && s.code == int(e.num("code")) && s.number == int(e.num("utterance")) && s.to.IsZero() {
					s.to, s.wait, s.notSent = e.clock("last"), e.num("longest_wait_ms"), e.num("frames_not_sent")
				}
			}
		}
	}
	return all
}

func caughtIn(client int, events []event) []caught {
	var all []caught
	for _, e := range events {
		if e.Ev == "utterance" {
			all = append(all, caught{
				place: place{client, int(e.num("room"))}, who: e.str("speaker"),
				code: int(e.num("code")), number: int(e.num("utterance")),
				first: int(e.num("first_slot")), last: int(e.num("last_slot")),
				missing: e.count("missing"), twice: e.count("twice"), copyMS: e.num("duplicate_ms"),
				from: e.clock("first"), lastAt: e.clock("last"),
			})
		}
	}
	return all
}

func noisesIn(client int, events []event) []noise {
	var all []noise
	for _, e := range events {
		if e.Ev == "sound" {
			all = append(all, noise{place: place{client, int(e.num("room"))}, who: e.str("speaker"), from: e.clock("first"), to: e.clock("last")})
		}
	}
	return all
}

// delay is how long the caught part was on its way, in milliseconds.
func (s spoken) delay(c caught) float64 {
	return msBetween(s.from.Add(time.Duration(c.first)*slotTime), c.from)
}

// source is the utterance that a report is about: one with that name that was
// being sent just before. ok is false when nobody sent it at that time, or not
// those slots of it, or when nobody knows when it was heard: then the report is
// a reading error.
func source(c caught, log []spoken) (s spoken, ok bool) {
	for _, s := range log {
		if s.code != c.code || s.number != c.number || c.last >= s.slots {
			continue
		}
		if ms := s.delay(c); ms >= float64(earliestHeard.Milliseconds()) && ms <= float64(latestHeard.Milliseconds()) {
			return s, true
		}
	}
	return spoken{}, false
}

// ------------------------------------------------------------------- people

// person is one client, and the rooms it belongs in.
type person struct {
	who string // its identity in every room
	in  []int
	// alsoIn is rooms it joins although it does not belong there, on purpose,
	// so that the measurement has something to find.
	alsoIn []int
	// hidden keeps what it publishes and says out of the evidence, on purpose:
	// to the others it is then sound that nobody in their room sent.
	hidden bool
}

// stage is some clients in their rooms.
type stage struct {
	r      *run
	names  []string // of the rooms: never printed
	people []person
	probes []*probe
	codes  []int               // by client: the speaker it is in the signal
	until  map[place]time.Time // when somebody ceased to belong in a room
	// removed is when the server was asked to remove somebody; zero if never.
	removed time.Time
}

// newStage makes the rooms and takes everybody into theirs, one after another.
// An error means that the stage is not as it should be, and that nothing can
// be measured on it.
func (r *run) newStage(rooms int, people []person) (*stage, error) {
	s := &stage{r: r, names: make([]string, rooms), people: people, until: map[place]time.Time{}}
	for _, who := range people {
		p, err := r.codedProbe(who.who)
		if err != nil {
			return s, err
		}
		s.probes = append(s.probes, p)
		s.codes = append(s.codes, r.nextCode)
		r.nextCode = (r.nextCode + 1) % codeSpeakers
	}
	for room := range rooms {
		for client := range people {
			if !slices.Contains(slices.Concat(people[client].in, people[client].alsoIn), room) {
				continue
			}
			if err := s.join(place{client, room}); err != nil {
				return s, err
			}
		}
	}
	return s, s.connected()
}

// codedProbe starts a client that is in no room yet.
func (r *run) codedProbe(who string) (*probe, error) {
	// Longer than any measurement: the longest is return, with its -return-for.
	most := fmt.Sprintf("--max-secs=%.0f", (2*time.Hour + r.returnFor).Seconds())
	p, err := r.launch("coded-"+who, r.roomBin, []string{"--coded", most}, "ROOM_PROBE_URL="+r.srv.wsURL)
	if err != nil {
		return nil, err
	}
	_, err = p.wait(0, 10*time.Second, "stats_at_start")
	return p, err
}

// end stops every client, which then report what they had not yet, and
// deletes the rooms. It may be called twice.
func (s *stage) end() {
	s.r.stopProbes()
	for i, name := range s.names {
		if name != "" {
			s.r.deleteRoom(name)
			s.names[i] = ""
		}
	}
}

// join takes a client into a room, which is made if there is none yet, and
// waits until it is in and publishes.
func (s *stage) join(at place) error {
	_, err := s.joinFor(at, tokenLifetime)
	return err
}

// joinFor is join with a token of another lifetime. It returns the number of
// this join of the room.
func (s *stage) joinFor(at place, lifetime time.Duration) (session int, err error) {
	if s.names[at.room] == "" {
		// Now, because LiveKit deletes a room that stays empty, soon or late (server.go).
		name, err := s.r.newRoom(true)
		if err != nil {
			return 0, err
		}
		s.names[at.room] = name
	}
	p, who := s.probes[at.client], s.people[at.client].who
	tok, err := s.r.tokenFor(who, s.names[at.room], lifetime)
	if err != nil {
		return 0, err
	}
	from := p.mark()
	command := fmt.Sprintf("join %d coded %s %s", at.room, s.names[at.room], tok)
	if err := p.sendSecret(command, fmt.Sprintf("join %d", at.room)); err != nil {
		return 0, err
	}
	e, err := p.next(from, settleWait, "join", inRoom(at.room, "room_joined", "room_over"))
	if err != nil {
		return 0, err
	}
	if e.Ev == "room_over" {
		return 0, fmt.Errorf("%s did not get into room %d: %s", p.name, at.room, e.str("how"))
	}
	return int(e.num("session")), nil
}

// connected waits until everybody receives a track from everybody else in each
// room.
func (s *stage) connected() error {
	missing := ""
	ok, err := untilAll(s.probes, settleWait, func(p *probe) bool {
		client := slices.Index(s.probes, p)
		for _, room := range s.people[client].in {
			for other := range s.people {
				if other == client || !slices.Contains(s.people[other].in, room) {
					continue
				}
				who := s.people[other].who
				if _, ok := p.first(0, func(e event) bool { return inRoom(room, "track_subscribed")(e) && e.str("who") == who }); !ok {
					missing = fmt.Sprintf("%s receives no track from %s in room %d", p.name, who, room)
					return false
				}
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s after %s", missing, settleWait)
	}
	// The first packets of a new track are on their way.
	return pause(time.Second)
}

// belongs is whether a client should be in a room at that time.
func (s *stage) belongs(at place, when time.Time) bool {
	until, ended := s.until[at]
	return slices.Contains(s.people[at.client].in, at.room) && (!ended || when.Before(until))
}

// remove has the server take somebody out of a room, says how that went, and
// waits before it can be measured who still hears what.
func (s *stage) remove(at place) error {
	p, who := s.probes[at.client], s.people[at.client].who
	from := p.mark()
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	asked := time.Now()
	if err := s.r.api.RemoveParticipant(ctx, s.names[at.room], who); err != nil {
		return fmt.Errorf("RemoveParticipant: %w", err)
	}
	s.removed, s.until[at] = asked, time.Now().Add(removedAfter)
	over, err := p.next(from, 10*time.Second, "end of the room", inRoom(at.room, "room_over"))
	if err != nil {
		return err
	}
	s.r.say("  removed; the client's room was over %s ms after the request (%s)", short(msBetween(asked, over.At)), over.str("how"))
	return pause(2 * removedAfter)
}

// listed is who LiveKit says is in a room, sorted.
func (s *stage) listed(room int) ([]string, error) {
	ctx, cancel := context.WithTimeout(stopCtx, 2*time.Second)
	defer cancel()
	people, err := s.r.api.ListParticipants(ctx, s.names[room])
	if err != nil {
		return nil, err
	}
	who := make([]string, 0, len(people))
	for _, p := range people {
		who = append(who, p.Identity)
	}
	slices.Sort(who)
	return who, nil
}

// speech is something to say in a room.
type speech struct {
	place
	slots  int
	copyMS int
	repeat bool // say it under the name of the first of those said at the same time
}

// name is what the signal calls one utterance.
type name struct{ code, number int }

// nextName is a name of its own for a client's next utterance.
func (s *stage) nextName(client int) name {
	code := s.codes[client]
	n := name{code, s.r.nextNumber[code]}
	s.r.nextNumber[code] = (n.number + 1) % codeUtterances
	return n
}

// say asks for one utterance under this name.
func (s *stage) say(l speech, n name) error {
	command := fmt.Sprintf("say %d %d %d %d", l.room, n.code, n.number, l.slots)
	if l.copyMS > 0 {
		command += fmt.Sprintf(" copy=%d", l.copyMS)
	}
	return s.probes[l.client].send(command)
}

// over waits until a client has sent an utterance to its end, or the room it
// speaks in is lost: what was sent is in the events.
func (s *stage) over(l speech, n name, from int) error {
	within := time.Duration(l.slots)*slotTime + 5*time.Second
	_, err := s.probes[l.client].next(from, within, "end of an utterance", func(e event) bool {
		return inRoom(l.room, "room_over")(e) || (inRoom(l.room, "said")(e) && e.num("code") == float64(n.code) && e.num("utterance") == float64(n.number))
	})
	return err
}

// sayNamed says all of these at the same time, waits until the last one is
// over and makes the pause that must follow. It returns their names.
func (s *stage) sayNamed(all []speech) ([]name, error) {
	names, marks := make([]name, len(all)), make([]int, len(all))
	for i, l := range all {
		marks[i] = s.probes[l.client].mark()
	}
	for i, l := range all {
		if l.repeat {
			names[i] = names[0]
		} else {
			names[i] = s.nextName(l.client)
		}
		if err := s.say(l, names[i]); err != nil {
			return nil, err
		}
	}
	for i, l := range all {
		if err := s.over(l, names[i], marks[i]); err != nil {
			return nil, err
		}
	}
	return names, pause(betweenUtterances)
}

func (s *stage) sayAll(all []speech) error {
	_, err := s.sayNamed(all)
	return err
}

// iceNames is what a client says its last connection to a room is called.
func (s *stage) iceNames(at place) []string {
	var names []string
	for _, e := range s.probes[at.client].since(0) {
		if inRoom(at.room, "connection")(e) {
			names = iceNamesIn(e)
		}
	}
	return names
}

func iceNamesIn(e event) []string {
	var names []string
	list, _ := e.Fields["ice_names"].([]any)
	for _, n := range list {
		if n, _ := n.(string); n != "" {
			names = append(names, n)
		}
	}
	return names
}

// reports asks every client for its process's statistics and what it sent and
// received in the rooms it belongs in by now.
func (s *stage) reports() ([]roomReport, error) {
	var all []roomReport
	for client, p := range s.probes {
		var rooms []int
		for _, room := range s.people[client].in {
			if s.belongs(place{client, room}, time.Now()) {
				rooms = append(rooms, room)
			}
		}
		one, err := p.report(rooms)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, nil
}

// ----------------------------------------------------------------- evidence

// connection is what went to one client for one join of one room.
type connection struct {
	place
	who     string
	packets []packet // RTP, all streams
	dropped int      // more of them, lost by the relay on purpose
	seen    bool     // whether the relay carried it at all
}

// announcement is LiveKit telling a client that somebody has a track.
type announcement struct {
	place
	who, sid string
}

// trackPackets is WebRTC's word on one received track, as the probe read it.
type trackPackets struct {
	place
	ssrc        uint32
	count       int
	first, last time.Time
}

// evidence is everything the clients and the relay wrote down, but what a
// hidden client published and said.
type evidence struct {
	spoken      []spoken
	caught      []caught
	noises      []noise
	connections []connection
	announced   []announcement
	tracks      []trackPackets              // of the tracks that are over
	published   map[string]place            // by track: who sends it, and where
	streams     map[place]map[uint32]string // the track that a client says a stream is of
	rates       []bitrate                   // of every coded track, also a hidden client's
}

// bitrate is how a client sent its track in one room, in kbit/s. NaN is not known.
type bitrate struct {
	place
	asked  float64 // what the SDK was asked for
	target float64 // what the encoder aimed at, by WebRTC, when a report was last asked for
}

// evidence reads the events of every client. sent is the relay's account.
func (s *stage) evidence(sent func(names []string) ([]packet, int, bool)) evidence {
	ev := evidence{published: map[string]place{}, streams: map[place]map[uint32]string{}}
	for client, p := range s.probes {
		events, who := p.since(0), s.people[client].who
		hidden := s.people[client].hidden
		if !hidden {
			ev.spoken = append(ev.spoken, spokenIn(client, who, events)...)
		}
		ev.caught = append(ev.caught, caughtIn(client, events)...)
		ev.noises = append(ev.noises, noisesIn(client, events)...)
		for _, e := range events {
			at := place{client, int(e.num("room"))}
			switch e.Ev {
			case "connected":
				// Known by its names only if "connection" follows.
				ev.connections = append(ev.connections, connection{place: at, who: who})
			case "connection":
				if i := slices.IndexFunc(ev.connections, func(c connection) bool { return c.place == at && !c.seen }); i >= 0 {
					c := &ev.connections[i]
					c.packets, c.dropped, c.seen = sent(iceNamesIn(e))
				}
			case "track_over":
				packets, _ := e.Fields["packets"].(map[string]any)
				if p := (event{Fields: packets}); p.num("packets") > 0 {
					ev.tracks = append(ev.tracks, trackPackets{place: at, ssrc: uint32(p.num("ssrc")), count: int(p.num("packets")), first: p.clock("first_packet"), last: p.clock("last_packet")})
				}
			case "published":
				ev.rates = append(ev.rates, bitrate{at, e.num("max_bitrate") / 1000, math.NaN()})
				if !hidden {
					ev.published[e.str("sid")] = at
				}
			case "rtp":
				sent, _ := e.Fields["sent"].(map[string]any)
				for i := range ev.rates {
					if ev.rates[i].place == at {
						ev.rates[i].target = event{Fields: sent}.num("target_bitrate") / 1000
					}
				}
			case "track_announced":
				a := announcement{place: at, who: e.str("who"), sid: e.str("sid")}
				if !slices.Contains(ev.announced, a) {
					ev.announced = append(ev.announced, a)
				}
			case "first_packet":
				if ev.streams[at] == nil {
					ev.streams[at] = map[uint32]string{}
				}
				ev.streams[at][uint32(e.num("ssrc"))] = e.str("sid")
			}
		}
	}
	return ev
}

// strayPacket is an RTP packet that went to a client and should not have.
type strayPacket struct {
	place
	who string
	at  time.Time
}

// strayPackets is every packet to a client that was not in the room, or on a
// stream that is not a track of somebody in that room. A stream that a client
// never took for a track is one of these, whatever it carried.
func (ev evidence) strayPackets(belongs func(place, time.Time) bool) []strayPacket {
	var strays []strayPacket
	for _, c := range ev.connections {
		for _, p := range c.packets {
			from, known := ev.published[ev.streams[c.place][p.ssrc]]
			if !known || from.room != c.room || !belongs(c.place, p.at) {
				strays = append(strays, strayPacket{place: c.place, who: c.who, at: p.at})
			}
		}
	}
	return strays
}

// strayAnnouncements is every track that a client was told of and that is not
// one of that room, or that it was told of in a room where it never belonged.
func (ev evidence) strayAnnouncements(belonged func(place) bool) []announcement {
	var strays []announcement
	for _, a := range ev.announced {
		if from, known := ev.published[a.sid]; !known || from.room != a.room || !belonged(a.place) {
			strays = append(strays, a)
		}
	}
	return strays
}

func (ev evidence) packets() (n, dropped int) {
	for _, c := range ev.connections {
		n, dropped = n+len(c.packets), dropped+c.dropped
	}
	return n, dropped
}

// compared sets what WebRTC says of every track that is over beside what the
// relay saw of its stream: how many packets each counted, and by how many
// milliseconds WebRTC's first and last packet are later than the relay's.
func (ev evidence) compared() (webrtc, relay int, first, last []float64) {
	for _, t := range ev.tracks {
		webrtc += t.count
		var onTheWay []packet
		for _, c := range ev.connections {
			if c.place == t.place {
				onTheWay = append(onTheWay, slices.DeleteFunc(slices.Clone(c.packets), func(p packet) bool { return p.ssrc != t.ssrc })...)
			}
		}
		if n := len(onTheWay); n > 0 {
			relay += n
			first = append(first, msBetween(onTheWay[0].at, t.first))
			last = append(last, msBetween(onTheWay[n-1].at, t.last))
		}
	}
	return webrtc, relay, first, last
}

// saidRate is the bit rate that the coded tracks were to be sent at, in words,
// and what their encoders aimed at.
func (ev evidence) saidRate() (rate, measured string) {
	var asked, target []float64
	for _, b := range ev.rates {
		target = append(target, b.target)
		if !slices.Contains(asked, b.asked) && !math.IsNaN(b.asked) {
			asked = append(asked, b.asked)
		}
	}
	rate = "it is not known at what bit rate the coded tracks were sent"
	if len(asked) == 1 {
		rate = fmt.Sprintf("coded tracks are sent at %s kbit/s; the SDK's default is %d", short(asked[0]), defaultBitrate)
	} else if len(asked) > 1 {
		rate = fmt.Sprintf("the coded tracks were sent at different bit rates, %s", spread(asked, "kbit/s"))
	}
	return rate, "their encoders aimed at " + spread(target, "kbit/s") + ", by WebRTC's statistics"
}

// unseen is the connections that the relay did not carry, so that it cannot
// say what went to them.
func (ev evidence) unseen() int {
	n := 0
	for _, c := range ev.connections {
		if !c.seen || len(c.packets) == 0 && c.dropped == 0 {
			n++
		}
	}
	return n
}
