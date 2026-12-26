package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxRooms = 7 // what the probe holds at most
	// The signal is looked at, and the process's cost read, over this many
	// intervals of this length.
	roomIntervals = 6
	roomInterval  = 2 * time.Second
	// After joining everywhere at once: long enough for a dropout that comes
	// with the joins, and short, because every repetition does it.
	atOnceIntervals = 3
	// analysisWindow is what support/signal.rs looks for the tones in.
	analysisWindow = 50 * time.Millisecond
	// heardShare is the part of the windows a tone must be found in to count
	// as heard. A tone that should not be there may be in none.
	heardShare = 0.9
	// changeQuiet is how long each step of the second part goes on after what
	// it did, so that a disturbance which comes late still falls into it.
	changeQuiet = time.Second
	settleWait  = 30 * time.Second
	// slowConnect is how long the SDK waits for a peer connection before it
	// tries again: a connect that took longer needed a second attempt.
	slowConnect = 15 * time.Second
)

var roomArms = []int{1, 3, 5, 7}

// roomClients are the two clients' identities. The first is in every room
// before the second joins.
var roomClients = [2]string{"a", "b"}

// ------------------------------------------------------------------- tones

// tonePlan says which client sends which tones in which room. Every tone but
// the unused one is sent by one client in one room, and in no other.
type tonePlan struct {
	voice [2][]int // by client, then by room: the tone whose arrival is asked about
	// The control: one more tone from each client, in one room only. The
	// analyser proves with it that it hears what is there and does not hear
	// what is not.
	control     [2]int
	controlRoom [2]int
	unused      int // sent by nobody
}

// planTones spaces the tones 150 Hz apart from 400 Hz up, inside the band
// speech has. The controls change rooms from one repetition to the next.
func planTones(rooms, rep int) tonePlan {
	p := tonePlan{control: [2]int{2500, 2650}, unused: 2800}
	for c := range roomClients {
		for i := range rooms {
			p.voice[c] = append(p.voice[c], 400+150*c+300*i)
		}
		p.controlRoom[c] = (rep + c) % rooms
	}
	return p
}

// sent is what client sends in room.
func (p tonePlan) sent(client, room int) []int {
	tones := []int{p.voice[client][room]}
	if p.controlRoom[client] == room {
		tones = append(tones, p.control[client])
	}
	return tones
}

// all is every tone of the plan: what each received track is searched for.
func (p tonePlan) all() []int {
	return slices.Concat(p.voice[0], p.voice[1], p.control[:], []int{p.unused})
}

func plus(tones []int) string {
	parts := make([]string, len(tones))
	for i, hz := range tones {
		parts[i] = strconv.Itoa(hz)
	}
	return strings.Join(parts, "+")
}

// ----------------------------------------------------------------- verdict

// roomHearing is what a listener got from one speaker in one room while it
// was listened to.
type roomHearing struct {
	due      float64         // windows there should have been in that time
	windows  float64         // windows of audio that were analysed
	tones    map[int]float64 // in how many of them each tone was found
	replaced bool            // the track is not the one it was at the start
}

// of is what a tone's windows are a share of: those there should have been,
// so that a track which came late, or stopped, does not pass on what little
// it had.
func (h roomHearing) of() float64 { return math.Round(math.Max(h.windows, h.due)) }

func (h roomHearing) heard(hz int) bool {
	return h.windows > 0 && h.tones[hz] >= heardShare*h.of()
}

type verdict string

const (
	verdictHeard    verdict = "heard in every room"
	verdictNotHeard verdict = "NOT heard in every room"
	verdictVoid     verdict = "VOID"
)

// judgement is the answer to "was this speaker heard in every room?".
type judgement struct {
	verdict verdict
	missing []int  // the rooms in which the speaker's tone was not heard, whatever the verdict
	why     string // for anything but verdictHeard
}

// judgeRooms decides whether a listener heard the speaker in every room from
// what it got there, by room, and from the tones it found anywhere in the
// lives of the speaker's tracks though somebody sends them somewhere else.
// The control comes first: when its tone is not found in its room, or such a
// tone is found, the answer is void. (Or audio really crossed from one room to
// another, which is no pass either.) A tone nobody sends at all cannot have
// crossed: it is an artefact, reported and not judged (unsentTones).
// A void answer still names the rooms in which the speaker was missing.
func judgeRooms(plan tonePlan, speaker int, got []roomHearing, strays []stray) judgement {
	j := judgement{verdict: verdictHeard}
	var why, silent []string
	where := plan.controlRoom[speaker]
	if h := got[where]; !h.heard(plan.control[speaker]) {
		why = append(why, fmt.Sprintf("the control was not heard in its room %d (%s of %s windows)", where, short(h.tones[plan.control[speaker]]), short(h.of())))
	}
	for room, h := range got {
		if h.replaced {
			why = append(why, fmt.Sprintf("the track in room %d ended or was replaced while it was listened to", room))
		}
		if hz := plan.voice[speaker][room]; !h.heard(hz) {
			j.missing = append(j.missing, room)
			silent = append(silent, fmt.Sprintf("%d (%s of %s windows)", room, short(h.tones[hz]), short(h.of())))
		}
	}
	for _, s := range strays {
		why = append(why, s.String())
	}
	switch {
	case len(why) > 0:
		j.verdict = verdictVoid
	case len(silent) > 0:
		j.verdict = verdictNotHeard
	}
	if len(silent) > 0 {
		why = append(why, "missing in room "+strings.Join(silent, ", "))
	}
	j.why = strings.Join(why, "; ")
	return j
}

// heardCell counts the verdicts against the repetitions that were asked for,
// so that one which could not be made is seen. A repetition can be void and
// miss rooms: it is counted as both.
func heardCell(rooms, asked int, judged []judgement) string {
	passed, voids, short := 0, 0, 0
	var missing []int
	for _, j := range judged {
		switch j.verdict {
		case verdictHeard:
			passed++
		case verdictVoid:
			voids++
		}
		if len(j.missing) > 0 {
			short++
			missing = append(missing, j.missing...)
		}
	}
	cell := fmt.Sprintf("all %d in %d of %d", rooms, passed, asked)
	if voids > 0 {
		cell += fmt.Sprintf("; void %d", voids)
	}
	if short > 0 {
		slices.Sort(missing)
		cell += fmt.Sprintf("; missing %d (room %s)", short, strings.Trim(strings.Join(strings.Fields(fmt.Sprint(slices.Compact(missing))), ","), "[]"))
	}
	if left := asked - len(judged); left > 0 {
		cell += fmt.Sprintf("; not measured %d", left)
	}
	return cell
}

// ------------------------------------------- tones where they were not sent

// trackLife is what one received track yielded from its first frame to its
// last, or to the last report.
type trackLife struct {
	room, session int
	speaker       string
	windows       float64
	found, peak   map[int]float64 // by tone: windows it was found in, and its largest peak in any
}

// livesOf reads every track's life from a listener's events: a track that is
// over says so once ("track_over"); of the others the last report counts.
func livesOf(events []event) []trackLife {
	var over []trackLife
	running := map[int][]trackLife{}
	read := func(e event, track map[string]any) trackLife {
		signal, _ := track["signal"].(map[string]any)
		life := trackLife{room: int(e.num("room")), session: int(e.num("session")), windows: number(signal, "windows"), found: byTone(signal, "heard"), peak: byTone(signal, "max_peak")}
		life.speaker, _ = track["speaker"].(string)
		return life
	}
	for _, e := range events {
		room := int(e.num("room"))
		switch e.Ev {
		case "audio":
			running[room] = nil
			tracks, _ := e.Fields["tracks"].([]any)
			for _, raw := range tracks {
				if track, ok := raw.(map[string]any); ok {
					running[room] = append(running[room], read(e, track))
				}
			}
		case "track_over":
			life := read(e, e.Fields)
			over = append(over, life)
			running[room] = slices.DeleteFunc(running[room], func(l trackLife) bool { return l.speaker == life.speaker })
		}
	}
	for room := range maxRooms {
		over = append(over, running[room]...)
	}
	return over
}

// stray is a tone that was found in a track whose speaker did not send it.
type stray struct {
	listener string
	track    trackLife
	hz       int
	sentBy   string
}

func (s stray) String() string {
	return fmt.Sprintf("%s in room %d (join %d) found %d Hz from %s, which %s, in %s of %s windows, largest peak %s",
		s.listener, s.track.room, s.track.session, s.hz, s.track.speaker, s.sentBy, short(s.track.found[s.hz]), short(s.track.windows), short(s.track.peak[s.hz]))
}

// unsentTones is what was looked for and not sent in some tracks.
type unsentTones struct {
	tracks int
	strays []stray // of the tones that somebody sends in another room, or the other client in this one
	// artefacts are of the tone that nobody sends: probably the voice codec, or
	// audio made up to fill a gap, neither proven (support/signal.rs).
	artefacts []stray
	peak      float64 // the largest of any such tone in any window, found or not
	where     string
}

func (u unsentTones) and(more unsentTones) unsentTones {
	u.tracks += more.tracks
	u.strays = slices.Concat(u.strays, more.strays)
	u.artefacts = slices.Concat(u.artefacts, more.artefacts)
	if more.peak > u.peak {
		u.peak, u.where = more.peak, more.where
	}
	return u
}

func (u unsentTones) String() string {
	if u.tracks == 0 {
		return "not known: no track was reported"
	}
	text := fmt.Sprintf("found %d times in %d tracks", len(u.strays), u.tracks)
	if u.peak > 0 {
		text += fmt.Sprintf("; the largest peak was %s (%s)", short(u.peak), u.where)
	}
	return text
}

// artefactLines is a line for each time that the tone nobody sends was found.
func (u unsentTones) artefactLines() []string {
	var lines []string
	for _, s := range u.artefacts {
		lines = append(lines, "artefact, not judged: "+s.String())
	}
	return lines
}

// source says who sends a tone, and where.
func (p tonePlan) source(hz int) string {
	for c, who := range roomClients {
		for room := range p.voice[c] {
			if slices.Contains(p.sent(c, room), hz) {
				return fmt.Sprintf("%s sends in room %d", who, room)
			}
		}
	}
	return "nobody sends"
}

// unsent looks through the whole life of every track among a listener's events.
func (p tonePlan) unsent(listener int, events []event) unsentTones {
	var u unsentTones
	speaker := 1 - listener
	for _, track := range livesOf(events) {
		if track.speaker != roomClients[speaker] {
			continue
		}
		u.tracks++
		for _, hz := range p.all() {
			if slices.Contains(p.sent(speaker, track.room), hz) {
				continue
			}
			if track.found[hz] > 0 {
				found := stray{listener: roomClients[listener], track: track, hz: hz, sentBy: p.source(hz)}
				if hz == p.unused {
					u.artefacts = append(u.artefacts, found)
				} else {
					u.strays = append(u.strays, found)
				}
			}
			if track.peak[hz] > u.peak {
				u.peak, u.where = track.peak[hz], fmt.Sprintf("%d Hz, %s in room %d", hz, roomClients[listener], track.room)
			}
		}
	}
	return u
}

// ------------------------------------------------------ reading the events

// inRoom accepts an event of one room by its name.
func inRoom(room int, names ...string) func(event) bool {
	return func(e event) bool { return e.num("room") == float64(room) && slices.Contains(names, e.Ev) }
}

// tracksFrom is the lines of an "audio" or "rtp" event about one speaker.
func tracksFrom(e event, speaker string) []map[string]any {
	var lines []map[string]any
	tracks, _ := e.Fields["tracks"].([]any)
	for _, raw := range tracks {
		if m, _ := raw.(map[string]any); m["speaker"] == speaker {
			lines = append(lines, m)
		}
	}
	return lines
}

func number(m map[string]any, key string) float64 {
	f, _ := m[key].(float64)
	return f
}

// byTone reads a field of a track's "signal" that holds one number per tone.
func byTone(signal map[string]any, key string) map[int]float64 {
	values := map[int]float64{}
	found, _ := signal[key].(map[string]any)
	for hz := range found {
		if n, err := strconv.Atoi(hz); err == nil {
			values[n] = number(found, hz)
		}
	}
	return values
}

// hearingFrom is what an "audio" event says about one speaker, since the
// speaker's track began.
func hearingFrom(e event, speaker string) roomHearing {
	h := roomHearing{tones: map[int]float64{}}
	for _, track := range tracksFrom(e, speaker) {
		signal, _ := track["signal"].(map[string]any)
		h.windows += number(signal, "windows")
		for hz, n := range byTone(signal, "heard") {
			h.tones[hz] += n
		}
	}
	return h
}

// since is what was added after an earlier reading. When anything is less
// than it was, another track is counted: then it is what that one has.
func (h roomHearing) since(before roomHearing) roomHearing {
	d := roomHearing{windows: h.windows - before.windows, tones: map[int]float64{}}
	fell := d.windows < 0
	for hz, n := range h.tones {
		d.tones[hz] = n - before.tones[hz]
		fell = fell || d.tones[hz] < 0
	}
	if fell {
		h.replaced = true
		return h
	}
	return d
}

// received is WebRTC's count of what arrived from one speaker in one room.
type received struct{ packets, bytes, lost, samples, concealed float64 }

func receivedFrom(e event, speaker string) received {
	var got received
	for _, track := range tracksFrom(e, speaker) {
		got.packets += number(track, "packets")
		got.bytes += number(track, "bytes")
		got.lost += number(track, "lost")
		got.samples += number(track, "samples")
		got.concealed += number(track, "concealed_samples")
	}
	return got
}

// madeUp is the percentage of the samples since an earlier count that WebRTC
// made up; NaN when the counts cannot be compared.
func (got received) madeUp(before received) float64 {
	if got.samples <= before.samples || got.concealed < before.concealed {
		return math.NaN()
	}
	return 100 * (got.concealed - before.concealed) / (got.samples - before.samples)
}

// longestGap is the longest stretch between from and to, in milliseconds, in
// which a listener did not hear the speaker's tone in room, to within one
// window of the analyser (50 ms). events are the listener's, all of them.
func longestGap(events []event, room int, speaker string, hz int, from, to time.Time) float64 {
	hearing, stalled := false, false
	open := from // when the current gap began, while there is one
	longest := 0.0
	for _, e := range events {
		if e.num("room") != float64(room) || (e.str("speaker") != speaker && e.Ev != "room_over") {
			continue
		}
		at := e.At
		if at.After(to) {
			break
		}
		if at.Before(from) {
			at = from
		}
		was := hearing && !stalled
		switch e.Ev {
		case "tone_heard", "tone_lost":
			if e.num("hz") == float64(hz) {
				hearing = e.Ev == "tone_heard"
			}
		case "stall":
			stalled = true
		case "frames_resume":
			stalled = false
		case "stream_end", "track_over", "room_over":
			hearing, stalled = false, false
		}
		switch is := hearing && !stalled; {
		case was && !is:
			open = at
		case !was && is:
			longest = math.Max(longest, msBetween(open, at))
		}
	}
	if !hearing || stalled {
		longest = math.Max(longest, msBetween(open, to))
	}
	return longest
}

// ------------------------------------------------------------- the clients

// roomPair is the two clients and the rooms they share.
type roomPair struct {
	r       *run
	plan    tonePlan
	clients [2]*probe
	names   []string // the rooms' names, by index: never printed. Empty until the room exists.
}

// newRoomPair starts the clients, which are in no room yet; there is none.
func (r *run) newRoomPair(rooms, rep int) (*roomPair, error) {
	pair := &roomPair{r: r, plan: planTones(rooms, rep), names: make([]string, rooms)}
	for c, who := range roomClients {
		p, err := r.launch("rooms-"+who, r.roomBin, []string{"--listen-for=" + plus(pair.plan.all())}, "ROOM_PROBE_URL="+r.srv.wsURL)
		if err != nil {
			return nil, err
		}
		pair.clients[c] = p
		if _, err := p.wait(0, 10*time.Second, "stats_at_start"); err != nil {
			return nil, err
		}
	}
	return pair, nil
}

// end stops both clients and deletes the rooms.
func (pair *roomPair) end() {
	pair.r.stopProbes()
	for _, name := range pair.names {
		if name != "" {
			pair.r.deleteRoom(name)
		}
	}
}

// ask mints a token as conchd does, now, because it lives 15 s, and hands it
// to a client with the command to join. It returns when it began to.
func (pair *roomPair) ask(client, room int) (time.Time, error) {
	asked := time.Now()
	tok, err := pair.r.token(roomClients[client], pair.names[room])
	if err != nil {
		return asked, err
	}
	return asked, pair.join(client, room, tok)
}

func (pair *roomPair) join(client, room int, tok string) error {
	command := fmt.Sprintf("join %d publish=%s %s %s", room, plus(pair.plan.sent(client, room)), pair.names[room], tok)
	return pair.clients[client].sendSecret(command, fmt.Sprintf("join %d", room))
}

// joinEach takes a client into one room after another, waiting for each, and
// returns when each was asked for. A join that fails is a result, not an error.
//
// Rooms are created here, just before the first client goes in, because
// LiveKit deletes one that stays empty for five seconds.
func (pair *roomPair) joinEach(client int) ([]time.Time, error) {
	var asked []time.Time
	for room := range pair.names {
		if pair.names[room] == "" {
			name, err := pair.r.newRoom(true)
			if err != nil {
				return nil, err
			}
			pair.names[room] = name
		}
		from := pair.clients[client].mark()
		at, err := pair.ask(client, room)
		if err != nil {
			return nil, err
		}
		asked = append(asked, at)
		if err := pair.settled(client, from, room, room+1); err != nil {
			return nil, err
		}
	}
	return asked, nil
}

// joinAtOnce asks for every room without waiting for any, and then waits until
// each is joined or has failed.
func (pair *roomPair) joinAtOnce(client int) ([]time.Time, error) {
	var asked []time.Time
	from := pair.clients[client].mark()
	for room := range pair.names {
		at, err := pair.ask(client, room)
		if err != nil {
			return nil, err
		}
		asked = append(asked, at)
	}
	return asked, pair.settled(client, from, 0, len(pair.names))
}

// settled waits until the client, since index from of its events, has joined
// each of the rooms from first up to but not including end, or has failed to.
// The SDK tries a join up to four times and may take 15 s for each; one that
// takes longer than settleWait has not joined.
func (pair *roomPair) settled(client, from, first, end int) error {
	p := pair.clients[client]
	_, err := untilAll([]*probe{p}, settleWait, func(p *probe) bool {
		for room := first; room < end; room++ {
			if _, ok := p.first(from, inRoom(room, "room_joined", "room_over")); !ok {
				return false
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	return p.alive()
}

// failures is every join of a client that failed and every room it lost among
// its events since index from, one line for each.
func (pair *roomPair) failures(client, from int) []string {
	var lines []string
	for _, e := range pair.clients[client].since(from) {
		switch how := e.str("how"); {
		case e.Ev == "connect_failed" || e.Ev == "publish_failed":
			lines = append(lines, fmt.Sprintf("%s: %s: %s", roomClients[client], e.Ev, e.str("error")))
		// The others are over because a join failed, or were left.
		case e.Ev == "room_over" && (strings.HasPrefix(how, "lost") || strings.Contains(how, "panicked")):
			lines = append(lines, fmt.Sprintf("%s: room %s: %s", roomClients[client], short(e.num("room")), how))
		}
	}
	return lines
}

// unsettled is the rooms a client was asked to join since index from and has
// neither joined nor failed to.
func (pair *roomPair) unsettled(client, from int) []string {
	var lines []string
	for room := range pair.names {
		if _, ok := pair.clients[client].first(from, inRoom(room, "room_joined", "room_over")); !ok {
			lines = append(lines, fmt.Sprintf("%s: room %d: neither joined nor failed after %s", roomClients[client], room, settleWait))
		}
	}
	return lines
}

// alive is an error when the process has ended.
func (p *probe) alive() error {
	select {
	case <-p.done:
		return fmt.Errorf("%s: %w", p.name, errNoProbe)
	default:
		return nil
	}
}

// inRooms is the rooms a client is in now.
func (pair *roomPair) inRooms(client int) []int {
	return pair.notOver(client, "room_joined")
}

// notOut is those and the ones it is still joining or leaving.
func (pair *roomPair) notOut(client int) []int {
	return pair.notOver(client, "connect_call")
}

// notOver is the rooms in which a client's join got as far as that event and
// is not over.
func (pair *roomPair) notOver(client int, since string) []int {
	in := map[int]bool{}
	for _, e := range pair.clients[client].since(0) {
		switch e.Ev {
		case since:
			in[int(e.num("room"))] = true
		case "room_over":
			delete(in, int(e.num("room")))
		}
	}
	var rooms []int
	for room := range pair.names {
		if in[room] {
			rooms = append(rooms, room)
		}
	}
	return rooms
}

// firstTone is the first event since index from in which the listener hears
// the other client's own tone in room.
func (pair *roomPair) firstTone(listener, room, from int) (event, bool) {
	hz := float64(pair.plan.voice[1-listener][room])
	return pair.clients[listener].first(from, func(e event) bool {
		return inRoom(room, "tone_heard")(e) && e.num("hz") == hz
	})
}

// roomReport is one answer to "report": the process's statistics, and what
// each joined room says, by room.
type roomReport struct {
	stats      event
	audio, rtp map[int]event
}

func (pair *roomPair) report(client int) (roomReport, error) {
	return pair.clients[client].report(pair.inRooms(client))
}

// report asks for one, and waits for the answer of each of these rooms.
func (p *probe) report(rooms []int) (roomReport, error) {
	rep := roomReport{audio: map[int]event{}, rtp: map[int]event{}}
	from := p.mark()
	if err := p.send("report"); err != nil {
		return rep, err
	}
	var err error
	if rep.stats, err = p.wait(from, 5*time.Second, "stats"); err != nil {
		return rep, err
	}
	for _, room := range rooms {
		// A room that is lost meanwhile does not answer any more: that is a
		// result, and it is missing here.
		for _, answer := range []struct {
			name string
			to   map[int]event
		}{{"audio", rep.audio}, {"rtp", rep.rtp}} {
			e, err := p.next(from, 10*time.Second, answer.name+" report", inRoom(room, answer.name, "room_over"))
			if err != nil {
				return rep, err
			}
			if e.Ev == "room_over" {
				break
			}
			answer.to[room] = e
		}
	}
	return rep, nil
}

// reports is report from both clients.
func (pair *roomPair) reports() ([2]roomReport, error) {
	var both [2]roomReport
	for c := range pair.clients {
		var err error
		if both[c], err = pair.report(c); err != nil {
			return both, err
		}
	}
	return both, nil
}

// listening is a stretch of time in which both clients were listened to.
type listening struct {
	before, last [2]roomReport
	from, to     time.Time
}

// listen takes a reading, and another one after each of some intervals; each
// is told of every two that follow each other.
func (pair *roomPair) listen(intervals int, each func(last, now [2]roomReport)) (listening, error) {
	var l listening
	var err error
	if l.before, err = pair.reports(); err != nil {
		return l, err
	}
	l.from, l.last = time.Now(), l.before
	for range intervals {
		if err := pause(roomInterval); err != nil {
			return l, err
		}
		now, err := pair.reports()
		if err != nil {
			return l, err
		}
		each(l.last, now)
		l.last = now
	}
	l.to = time.Now()
	return l, nil
}

// hearings is what a listener got from the other client, by room.
func (l listening) hearings(listener, rooms int) []roomHearing {
	speaker := roomClients[1-listener]
	got := make([]roomHearing, rooms)
	for room := range got {
		a, ok := l.before[listener].audio[room]
		b, still := l.last[listener].audio[room]
		ms := msBetween(l.from, l.to)
		if still {
			got[room] = hearingFrom(b, speaker)
			if ok {
				got[room] = got[room].since(hearingFrom(a, speaker))
				ms = b.T - a.T
			}
		}
		got[room].due = ms / float64(analysisWindow.Milliseconds())
	}
	return got
}

// ---------------------------------------------------------- the first part

// roomsRun is one repetition of an arm. What is by client is what that client
// did or heard; its other one is the speaker.
type roomsRun struct {
	joined   [2]int
	failures []string
	heard    [2]judgement
	// The next six are by room, in the order they were joined, and NaN where it did not happen.
	connect    [2][]float64 // request -> Room::connect returned, ms
	published  [2][]float64 // request -> publish_track returned
	subscribed []float64    // the second client's request -> it is subscribed to the first
	firstFrame []float64    // ... -> its first audio frame from the first
	firstTone  []float64    // ... -> it recognises the first's tone
	heardBack  []float64    // the second client's request -> the first recognises its tone
	gaps       [2][]float64 // the longest gap in each room, ms
	stalls     float64
	packets    []float64 // RTP packets a second, each received track
	bytes      []float64 // payload bytes a second
	lost       float64
	concealed  []float64 // percent of samples made up because audio was late or missing
	cpuPercent []float64 // of one core, both clients, per interval
	rssStartMB []float64 // when the process had just started
	rssMB      []float64 // at the end
	threads    []float64
	modes      []string    // how each room is connected, for both clients
	unsent     unsentTones // until the second client has left every room
	again      *atOnce     // the second client once more, all rooms at once; nil when that could not be measured
}

// measureRooms asks whether one process can be and publish in several rooms
// at once (issue #3392), and what that costs; then whether one room can come,
// go and fail without the others noticing.
func (r *run) measureRooms() error {
	r.say("")
	r.say("== 7: one process in several rooms at once (issue #3392) ==")
	r.say("two clients, each one process, in the same rooms. Each publishes one track in every room, all unmuted, and listens to the")
	r.say("other's. Each track carries a tone of its own, which no other room has. Client a joins one room after another, waiting for each,")
	r.say("and then client b does. A token is minted for each join. %d repetitions per arm; %d x %s of listening each. After that b", r.reps, roomIntervals, roomInterval)
	r.say("leaves every room and asks for all of them at once; then %d x %s of listening again.", atOnceIntervals, roomInterval)
	r.say("Heard is a tone in %.0f%% of the windows of 50 ms that the listening should have had.", 100*heardShare)
	r.say("Control: one more tone from each client in one room only must be heard there, and no tone that somebody sends may ever be")
	r.say("found where it was not sent (from the first join to the last leave); if not, the repetition is void. One more tone is looked for that")
	r.say("nobody sends: it cannot have come from another room, and finding it is reported as an artefact and not judged.")
	arms, err := measureArms(r.reps, r.roomsOnce, r.reportRooms)
	r.sayTables(arms)
	if errors.Is(err, errInterrupted) {
		return err
	}
	return errors.Join(err, r.roomChanges())
}

// roomArm is the repetitions that were made with one number of rooms, of
// those that were asked for.
type roomArm struct {
	rooms, asked int
	runs         []roomsRun
	cut          bool // a signal ended the run before the arm was finished or begun
}

// measureArms makes every arm. once returns nil when a repetition gave no
// result, and a result with an error when only its first part could be
// measured: that is kept. An arm ends with its first error, the next ones are
// still made, and the error names each that failed. After a signal no arm is
// made any more, and the one it ended and the ones it prevented are cut.
func measureArms(reps int, once func(rooms, rep int) (*roomsRun, error), report func(rooms int, runs []roomsRun)) ([]roomArm, error) {
	var arms []roomArm
	var failed []error
	for i, n := range roomArms {
		arm := roomArm{rooms: n, asked: reps}
		for rep := range reps {
			one, err := once(n, rep)
			if errors.Is(err, errInterrupted) {
				arm.cut = true
				arms = append(arms, arm)
				for _, later := range roomArms[i+1:] {
					arms = append(arms, roomArm{rooms: later, asked: reps, cut: true})
				}
				return arms, err
			}
			if one != nil {
				arm.runs = append(arm.runs, *one)
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("%d rooms, repetition %d: %w", n, rep+1, err))
				break
			}
		}
		if len(arm.runs) > 0 {
			report(n, arm.runs)
		}
		arms = append(arms, arm)
	}
	return arms, errors.Join(failed...)
}

func (r *run) sayTables(arms []roomArm) {
	r.say("")
	r.say("one room after another (medians, but the longest gap of all; milliseconds from b's request, the process's first room / its others; CPU in %% of one core,")
	r.say("with making and analysing the signal; resident memory in MB. Unsent peak: the largest peak of any tone in a track that it was not sent in; from")
	r.say("1000 on a tone counts as found, and one that is sent has about 5000; - when no track was reported)")
	r.say("%s", tableHead)
	for _, a := range arms {
		r.say("%s", roomsRow(a))
	}
	r.say("")
	r.say("b asks for all rooms at once (milliseconds from the request; the longest gap is after a tone was first heard; unsent peak as above, of this part)")
	r.say("%s", atOnceHead)
	for _, a := range arms {
		r.say("%s", atOnceRow(a))
	}
	if note := cutNote(arms); note != "" {
		r.say("%s", note)
	}
}

// cutNote says which arms a signal cut off, so that a row with less in it is
// not taken for a result. "" when it cut none.
func cutNote(arms []roomArm) string {
	var cut []string
	for _, a := range arms {
		if a.cut {
			cut = append(cut, fmt.Sprintf("%d rooms after %d of %d repetitions", a.rooms, len(a.runs), a.asked))
		}
	}
	if len(cut) == 0 {
		return ""
	}
	return "INTERRUPTED: these arms were cut off by a signal, and their rows are not complete: " + strings.Join(cut, ", ")
}

// peakCell is the largest peak of a tone where it was not sent, or a dash when
// no track was reported: then none was looked for, and 0 would say otherwise.
func (u unsentTones) peakCell() string {
	if u.tracks == 0 {
		return "-"
	}
	return short(u.peak)
}

// roomsOnce is one repetition of an arm: see measureArms for what it returns.
func (r *run) roomsOnce(rooms, rep int) (*roomsRun, error) {
	var out roomsRun
	pair, err := r.newRoomPair(rooms, rep)
	if err != nil {
		return nil, err
	}
	defer pair.end()

	var asked [2][]time.Time
	for c := range pair.clients {
		if asked[c], err = pair.joinEach(c); err != nil {
			return nil, err
		}
		out.joined[c] = len(pair.inRooms(c))
		out.failures = append(out.failures, pair.unsettled(c, 0)...)
	}
	// Whoever is not heard by then is not heard: that is a result.
	if _, err := pair.bothHear([2]int{}); err != nil {
		return nil, err
	}
	pair.times(&out, asked)

	l, err := pair.listen(roomIntervals, func(last, now [2]roomReport) {
		for c := range now {
			out.cpuPercent = append(out.cpuPercent, r.cpuPercent(last[c].stats, now[c].stats))
		}
	})
	if err != nil {
		return nil, err
	}
	for c, p := range pair.clients {
		out.rssMB = append(out.rssMB, l.last[c].stats.num("rss_kb")/1024)
		out.threads = append(out.threads, l.last[c].stats.num("threads"))
		if e, ok := p.first(0, func(e event) bool { return e.Ev == "stats_at_start" }); ok {
			out.rssStartMB = append(out.rssStartMB, e.num("rss_kb")/1024)
		}
		speaker := roomClients[1-c]
		for room := range rooms {
			out.gaps[c] = append(out.gaps[c], longestGap(p.since(0), room, speaker, pair.plan.voice[1-c][room], l.from, l.to))
		}
		for room, e := range l.last[c].rtp {
			out.modes = append(out.modes, connectionMode(e))
			a, b := receivedFrom(l.before[c].rtp[room], speaker), receivedFrom(e, speaker)
			if a.packets == 0 || b.packets < a.packets {
				continue // no track, or not the same one, to compare
			}
			seconds := (e.T - l.before[c].rtp[room].T) / 1000
			out.packets = append(out.packets, (b.packets-a.packets)/seconds)
			out.bytes = append(out.bytes, (b.bytes-a.bytes)/seconds)
			out.lost += b.lost - a.lost
			out.concealed = append(out.concealed, b.madeUp(a))
		}
		out.stalls += float64(countEvents(p.since(0), "stall"))
		out.failures = append(out.failures, pair.failures(c, 0)...)
	}

	// The tracks are looked at for what does not belong there until they end.
	left := pair.leaveAll(1)
	marks := [2]int{pair.clients[0].mark(), pair.clients[1].mark()}
	for c, p := range pair.clients {
		unsent := pair.plan.unsent(c, p.since(0)[:marks[c]])
		out.heard[c] = judgeRooms(pair.plan, 1-c, l.hearings(c, rooms), unsent.strays)
		out.unsent = out.unsent.and(unsent)
	}
	if left != nil {
		return &out, fmt.Errorf("all at once: %w", left)
	}
	again, err := pair.allAtOnce(marks)
	if err != nil {
		return &out, fmt.Errorf("all at once: %w", err)
	}
	out.again = &again
	return &out, nil
}

// bothHear waits until each client has recognised the other's tone in every
// room, since its index in from, and reports whether it did.
func (pair *roomPair) bothHear(from [2]int) (bool, error) {
	return untilAll(pair.clients[:], 10*time.Second, func(p *probe) bool {
		c := slices.Index(pair.clients[:], p)
		return pair.heardIn(c, from[c]) == len(pair.names)
	})
}

// atOnce is what came of one client asking for all its rooms at once.
type atOnce struct {
	joined    int
	heard     [2]judgement // by listener
	gaps      [2][]float64 // by listener: the longest gap in each room after the tone was first heard, ms
	silent    []int        // rooms it says it publishes in while WebRTC says nothing was sent
	unknown   int          // rooms without WebRTC's word on that
	connect   []float64
	firstTone []float64
	failures  []string
	unsent    unsentTones
}

// leaveAll takes a client out of every room, the ones it is still joining
// included, and waits until that is over for the other client too.
func (pair *roomPair) leaveAll(client int) error {
	p := pair.clients[client]
	for _, room := range pair.notOut(client) {
		if err := p.send(fmt.Sprintf("leave %d", room)); err != nil {
			return err
		}
	}
	if _, err := untilAll([]*probe{p}, settleWait, func(*probe) bool { return len(pair.notOut(client)) == 0 }); err != nil {
		return err
	}
	if left := pair.notOut(client); len(left) > 0 {
		return fmt.Errorf("client %s did not leave rooms %v", roomClients[client], left)
	}
	return pause(time.Second)
}

// allAtOnce takes the second client, which is in no room, into all of them
// without waiting between them, while the first is in every one; marks is where
// each client's events since then begin. It is a
// measurement of its own, because it can fail where joining one by one works:
// from a machine with many network addresses (container bridges, a VPN) each
// connection sends LiveKit hundreds of ICE candidates in one burst, up to 1900
// for one of seven, and LiveKit was seen to close the signalling connection
// (SIGNAL_SOURCE_CLOSE) meanwhile. Then the join, or the publishing after it,
// is lost. Why LiveKit closes it is not known.
func (pair *roomPair) allAtOnce(marks [2]int) (atOnce, error) {
	var out atOnce
	b := pair.clients[1]
	asked, err := pair.joinAtOnce(1)
	if err != nil {
		return out, err
	}
	out.joined = len(pair.inRooms(1))
	out.failures = pair.unsettled(1, marks[1])
	if _, err := pair.bothHear(marks); err != nil {
		return out, err
	}
	l, err := pair.listen(atOnceIntervals, func(_, _ [2]roomReport) {})
	if err != nil {
		return out, err
	}
	out.silent, out.unknown = silentRooms(l.last[1].rtp)
	for room, at := range asked {
		if e, ok := b.first(marks[1], inRoom(room, "connected")); ok {
			out.connect = append(out.connect, msBetween(at, e.At))
		}
		if e, ok := pair.firstTone(1, room, marks[1]); ok {
			out.firstTone = append(out.firstTone, msBetween(at, e.At))
		}
	}
	for c, p := range pair.clients {
		for room := range pair.names {
			if e, ok := pair.firstTone(c, room, marks[c]); ok {
				out.gaps[c] = append(out.gaps[c], longestGap(p.since(0), room, roomClients[1-c], pair.plan.voice[1-c][room], e.At, l.to))
			}
		}
		out.failures = append(out.failures, pair.failures(c, marks[c])...)
	}
	if err := pair.leaveAll(1); err != nil {
		return out, err
	}
	for c, p := range pair.clients {
		unsent := pair.plan.unsent(c, p.since(marks[c]))
		out.heard[c] = judgeRooms(pair.plan, 1-c, l.hearings(c, len(pair.names)), unsent.strays)
		out.unsent = out.unsent.and(unsent)
	}
	return out, nil
}

// silentRooms is the rooms, of those that report, in which WebRTC says that no
// packet was sent, and in how many it says nothing.
func silentRooms(rtp map[int]event) (silent []int, unknown int) {
	for room := range maxRooms {
		e, ok := rtp[room]
		if !ok {
			continue
		}
		sent, ok := e.Fields["sent"].(map[string]any)
		switch {
		case !ok:
			unknown++
		case number(sent, "packets") == 0:
			silent = append(silent, room)
		}
	}
	return silent, unknown
}

// heardIn is in how many rooms the listener has recognised the other client's
// tone since index from.
func (pair *roomPair) heardIn(listener, from int) int {
	n := 0
	for room := range pair.names {
		if _, ok := pair.firstTone(listener, room, from); ok {
			n++
		}
	}
	return n
}

// times reads from the events how long everything took after it was asked for.
func (pair *roomPair) times(out *roomsRun, asked [2][]time.Time) {
	for c, p := range pair.clients {
		for room, at := range asked[c] {
			after := func(names ...string) float64 {
				if e, ok := p.first(0, inRoom(room, names...)); ok {
					return msBetween(at, e.At)
				}
				return math.NaN()
			}
			out.connect[c] = append(out.connect[c], after("connected"))
			out.published[c] = append(out.published[c], after("published"))
			if c == 1 {
				out.subscribed = append(out.subscribed, after("track_subscribed"))
				out.firstFrame = append(out.firstFrame, after("first_frame"))
			}
		}
	}
	for room, at := range asked[1] {
		for listener, to := range [2]*[]float64{&out.heardBack, &out.firstTone} {
			ms := math.NaN()
			if e, ok := pair.firstTone(listener, room, 0); ok {
				ms = msBetween(at, e.At)
			}
			*to = append(*to, ms)
		}
	}
}

// cpuPercent is the user and system time between two "stats" events, of one
// core, as costOnce works it out.
func (r *run) cpuPercent(a, b event) float64 {
	ticks := func(e event) float64 { return e.num("utime_ticks") + e.num("stime_ticks") }
	return (ticks(b) - ticks(a)) / r.clkTck / ((b.T - a.T) / 1000) * 100
}

// connectionMode is what an "rtp" event says of the room's peer connections:
// the SDK's word for it, and whether WebRTC has statistics for a second one.
func connectionMode(e event) string {
	mode := e.str("peer_connections")
	if mode == "" {
		return "unknown"
	}
	if e.num("subscriber_records") > 0 {
		return mode + ", with statistics for a subscriber connection"
	}
	return mode + ", with statistics for one connection only"
}

func countEvents(events []event, name string) int {
	n := 0
	for _, e := range events {
		if e.Ev == name {
			n++
		}
	}
	return n
}

// pooled is one list of what every repetition measured.
func pooled(runs []roomsRun, of func(roomsRun) []float64) []float64 {
	var all []float64
	for _, one := range runs {
		all = append(all, of(one)...)
	}
	return all
}

// again is what was measured with all rooms at once, where it was.
func again(of func(atOnce) []float64) func(roomsRun) []float64 {
	return func(o roomsRun) []float64 {
		if o.again == nil {
			return nil
		}
		return of(*o.again)
	}
}

// firstRooms and otherRooms split what was measured by room: a process's first
// connection also starts the WebRTC engine.
func firstRooms(of func(roomsRun) []float64) func(roomsRun) []float64 {
	return func(o roomsRun) []float64 { return of(o)[:min(1, len(of(o)))] }
}

func otherRooms(of func(roomsRun) []float64) func(roomsRun) []float64 {
	return func(o roomsRun) []float64 { return of(o)[min(1, len(of(o))):] }
}

func (r *run) reportRooms(rooms int, runs []roomsRun) {
	all := func(of func(roomsRun) []float64) []float64 { return pooled(runs, of) }
	apart := func(of func(roomsRun) []float64) string {
		return fmt.Sprintf("first room %s, others %s", spread(all(firstRooms(of)), "ms"), spread(all(otherRooms(of)), "ms"))
	}
	r.say("")
	r.say("-- %d room(s) --", rooms)
	hearing := func(judged [2]judgement) {
		for _, c := range []int{1, 0} {
			j := judged[c]
			line := fmt.Sprintf("    %s listening to %s: %s (%d of %d)", roomClients[c], roomClients[1-c], j.verdict, rooms-len(j.missing), rooms)
			if j.why != "" {
				line += ": " + j.why
			}
			r.say("%s", line)
		}
	}
	for rep, one := range runs {
		r.say("  repetition %d: joined: a %d, b %d of %d", rep+1, one.joined[0], one.joined[1], rooms)
		hearing(one.heard)
		for _, line := range one.unsent.artefactLines() {
			r.say("    %s", line)
		}
	}
	var failures []string
	for _, one := range runs {
		failures = append(failures, one.failures...)
	}
	if len(failures) > 0 {
		r.say("  joins that failed and rooms that were lost: %s", tally(failures))
	}
	r.say("  a's request -> connected: %s", apart(func(o roomsRun) []float64 { return o.connect[0] }))
	r.say("  b's request -> connected: %s", apart(func(o roomsRun) []float64 { return o.connect[1] }))
	r.say("  b's request -> published: %s", apart(func(o roomsRun) []float64 { return o.published[1] }))
	r.say("  b's request -> subscribed to a: %s", apart(func(o roomsRun) []float64 { return o.subscribed }))
	r.say("  b's request -> first frame from a (may be silence): %s", apart(func(o roomsRun) []float64 { return o.firstFrame }))
	r.say("  b's request -> a's tone recognised (up to 50 ms late): %s", apart(func(o roomsRun) []float64 { return o.firstTone }))
	r.say("  b's request -> a recognises b's tone: %s", apart(func(o roomsRun) []float64 { return o.heardBack }))
	r.say("  longest gap in a tone, per room, over the listening: %s", spread(all(func(o roomsRun) []float64 { return slices.Concat(o.gaps[0], o.gaps[1]) }), "ms"))
	r.say("  per received track: %s RTP packets/s, %s payload bytes/s (with RED's second copy); made-up samples %s", spread(all(func(o roomsRun) []float64 { return o.packets }), ""), spread(all(func(o roomsRun) []float64 { return o.bytes }), ""), spread(all(func(o roomsRun) []float64 { return o.concealed }), "%"))
	lost, stalls := 0.0, 0.0
	var modes []string
	var unsent unsentTones
	for _, one := range runs {
		lost, stalls = lost+one.lost, stalls+one.stalls
		modes = append(modes, one.modes...)
		unsent = unsent.and(one.unsent)
	}
	r.say("  packets lost: %s; stalls (no frame for 200 ms): %s", short(lost), short(stalls))
	r.say("  CPU per %s, with making and analysing the signal: %s of one core; threads: %s", roomInterval, spread(all(func(o roomsRun) []float64 { return o.cpuPercent }), "%"), spread(all(func(o roomsRun) []float64 { return o.threads }), ""))
	r.say("  resident memory: just started %s; at the end %s", spread(all(func(o roomsRun) []float64 { return o.rssStartMB }), "MB"), spread(all(func(o roomsRun) []float64 { return o.rssMB }), "MB"))
	r.say("  peer connections, by room and client: %s", tally(modes))
	r.say("  tones where they were not sent, from the first join until b had left: %s", unsent)
	var unsentAgain unsentTones
	for rep, one := range runs {
		o := one.again
		if o == nil {
			r.say("  all at once, repetition %d: could not be measured", rep+1)
			continue
		}
		unsentAgain = unsentAgain.and(o.unsent)
		line := fmt.Sprintf("  all at once, repetition %d: b joined %d of %d", rep+1, o.joined, rooms)
		if len(o.silent) > 0 {
			line += fmt.Sprintf("; in rooms %v the SDK said published and no packet was sent", o.silent)
		}
		if o.unknown > 0 {
			line += fmt.Sprintf("; in %d there are no statistics of what was sent", o.unknown)
		}
		if len(o.failures) > 0 {
			line += "; " + tally(o.failures)
		}
		r.say("%s", line)
		hearing(o.heard)
		for _, line := range o.unsent.artefactLines() {
			r.say("    %s", line)
		}
	}
	r.say("  all at once: request -> connected: %s, %d of them over %s; -> a's tone recognised: %s", spread(all(again(func(o atOnce) []float64 { return o.connect })), "ms"),
		slowConnects(runs), slowConnect, spread(all(again(func(o atOnce) []float64 { return o.firstTone })), "ms"))
	r.say("  all at once: longest gap per room after the tone was first heard: b %s; a %s", spread(all(again(func(o atOnce) []float64 { return o.gaps[1] })), "ms"), spread(all(again(func(o atOnce) []float64 { return o.gaps[0] })), "ms"))
	r.say("  all at once: tones where they were not sent, until b had left again: %s", unsentAgain)
}

func slowConnects(runs []roomsRun) int {
	n := 0
	for _, ms := range pooled(runs, again(func(o atOnce) []float64 { return o.connect })) {
		if ms > float64(slowConnect.Milliseconds()) {
			n++
		}
	}
	return n
}

// cell prints one number of a table, or a dash when there is none.
func cell(v float64) string {
	if math.IsNaN(v) {
		return "-"
	}
	return short(v)
}

const (
	tableFormat  = "%5s | %-16s | %-43s | %-43s | %-13s | %-17s | %-13s | %-17s | %-5s | %-6s | %s"
	atOnceFormat = "%5s | %-8s | %-43s | %-43s | %-14s | %-13s | %-9s | %-17s | %-26s | %s"
)

var (
	tableHead  = fmt.Sprintf(tableFormat, "rooms", "joined a, b", "b heard a", "a heard b", "b connected", "first frame (may", "a's tone", "longest gap b / a", "CPU", "memory", "unsent peak") + "\n" + fmt.Sprintf(tableFormat, "", "", "", "", "", "be silence)", "recognised", "", "", "", "")
	atOnceHead = fmt.Sprintf(atOnceFormat, "rooms", "b joined", "b heard a", "a heard b", "median connect", "worst connect", "over 15 s", "longest gap b / a", "published, but nothing sent", "unsent peak")
)

// most prints the largest number of all repetitions.
func most(runs []roomsRun, of func(roomsRun) []float64) string {
	worst := math.NaN()
	for _, v := range pooled(runs, of) {
		if math.IsNaN(worst) || v > worst {
			worst = v
		}
	}
	return cell(worst)
}

// roomsRow is one arm's line of the table, also when none of it was measured.
func roomsRow(arm roomArm) string {
	mid := func(of func(roomsRun) []float64) string { return cell(median(pooled(arm.runs, of))) }
	apart := func(of func(roomsRun) []float64) string { return mid(firstRooms(of)) + " / " + mid(otherRooms(of)) }
	joined, peak := "-", "-"
	least := [2]int{arm.rooms, arm.rooms}
	var heard [2][]judgement
	var unsent unsentTones
	for _, one := range arm.runs {
		least = [2]int{min(least[0], one.joined[0]), min(least[1], one.joined[1])}
		joined = fmt.Sprintf("%d of %d, %d of %d", least[0], arm.rooms, least[1], arm.rooms)
		unsent = unsent.and(one.unsent)
		peak = unsent.peakCell()
		for c := range heard {
			heard[c] = append(heard[c], one.heard[c])
		}
	}
	return fmt.Sprintf(tableFormat, strconv.Itoa(arm.rooms), joined,
		heardCell(arm.rooms, arm.asked, heard[1]), heardCell(arm.rooms, arm.asked, heard[0]),
		apart(func(o roomsRun) []float64 { return o.connect[1] }),
		apart(func(o roomsRun) []float64 { return o.firstFrame }),
		apart(func(o roomsRun) []float64 { return o.firstTone }),
		most(arm.runs, func(o roomsRun) []float64 { return o.gaps[1] })+" / "+most(arm.runs, func(o roomsRun) []float64 { return o.gaps[0] }),
		mid(func(o roomsRun) []float64 { return o.cpuPercent }),
		mid(func(o roomsRun) []float64 { return o.rssMB }),
		peak)
}

// atOnceRow is one arm's line of the second table: joined, the connects and
// the gaps are of the worst repetition and room.
func atOnceRow(arm roomArm) string {
	joined, nothing, slow, peak := "-", "-", "-", "-"
	least, tried, silent, unknown := arm.rooms, 0, 0, 0
	var heard [2][]judgement
	var unsent unsentTones
	for _, one := range arm.runs {
		if one.again == nil {
			continue
		}
		tried += arm.rooms
		least = min(least, one.again.joined)
		silent += len(one.again.silent)
		unknown += one.again.unknown
		unsent = unsent.and(one.again.unsent)
		for c := range heard {
			heard[c] = append(heard[c], one.again.heard[c])
		}
	}
	if tried > 0 {
		joined, peak = fmt.Sprintf("%d of %d", least, arm.rooms), unsent.peakCell()
		slow, nothing = fmt.Sprintf("%d of %d", slowConnects(arm.runs), tried), fmt.Sprintf("%d of %d", silent, tried)
	}
	if unknown > 0 {
		nothing += fmt.Sprintf(" (%d unknown)", unknown)
	}
	connects := again(func(o atOnce) []float64 { return o.connect })
	return fmt.Sprintf(atOnceFormat, strconv.Itoa(arm.rooms), joined,
		heardCell(arm.rooms, arm.asked, heard[1]), heardCell(arm.rooms, arm.asked, heard[0]),
		cell(median(pooled(arm.runs, connects))), most(arm.runs, connects), slow,
		most(arm.runs, again(func(o atOnce) []float64 { return o.gaps[1] }))+" / "+most(arm.runs, again(func(o atOnce) []float64 { return o.gaps[0] })), nothing, peak)
}

// --------------------------------------------------------- the second part

// roomChange is something done to one room while the others go on, and what
// came of it over the repetitions.
type roomChange struct {
	what string
	room int  // the room it is done to; -1 for none
	ends bool // whether that room is lost to somebody afterwards
	// do makes the change, and returns what the changed room showed.
	do func(pair *roomPair, room int) (string, error)

	showed          []string
	gaps, concealed []float64 // in every other room, for both clients
	stalls          int
}

// roomChanges does one thing after another to one room of seven and looks at
// all the others meanwhile; then it shows what the mode is read from.
func (r *run) roomChanges() error {
	r.say("")
	r.say("-- one room changes, the others go on --")
	r.say("two clients in %d rooms, all heard; %d repetitions. For each change: what the changed room showed; then, for every other room", maxRooms, r.reps)
	r.say("and both clients, the longest gap in the other's tone from the change until %s after it (0 is none; the resolution is 50 ms).", changeQuiet)
	changes := []*roomChange{
		{what: "nothing, for 2 s, for comparison", room: -1, do: func(*roomPair, int) (string, error) { return "", pause(2 * time.Second) }},
		{what: "b mutes one room for a second", room: 1, do: (*roomPair).muteOne},
		{what: "b leaves one room and joins it again with a new token", room: 2, do: (*roomPair).rejoinOne},
		{what: "b leaves one room, and its next join has a bad token", room: 3, do: (*roomPair).failOne},
		{what: "one room is deleted on the server", room: 4, ends: true, do: (*roomPair).deleteOne},
		{what: "b is removed from one room by the server", room: 5, ends: true, do: (*roomPair).removeOne},
	}
	var failed error
	var unsent unsentTones
	for rep := range r.reps {
		more, err := r.changeRooms(changes, rep)
		unsent = unsent.and(more)
		if errors.Is(err, errInterrupted) {
			return err
		}
		if err != nil {
			failed = fmt.Errorf("changing one room, repetition %d: %w", rep+1, err)
			break
		}
	}
	for _, c := range changes {
		r.say("  %s:", c.what)
		for _, showed := range c.showed {
			r.say("    room %d: %s", c.room, showed)
		}
		r.say("    the others: longest gap %s; stalls %d; made-up samples %s", spread(c.gaps, "ms"), c.stalls, spread(c.concealed, "%"))
	}
	r.say("  tones where they were not sent, from the first join to the last leave: %s", unsent)
	for _, s := range unsent.strays {
		r.say("    %s", s)
	}
	for _, line := range unsent.artefactLines() {
		r.say("    %s", line)
	}
	if failed == nil {
		r.say("  after all of that, in every repetition: both processes were still running, a in every room but the deleted one, and b also not in the one it was removed from")
	}
	return errors.Join(failed, r.dualForComparison())
}

// withUnsent does something with the clients, takes the second one out of
// every room and returns what was found where it was not sent: also when what
// was done failed, from what the clients reported until then.
func (pair *roomPair) withUnsent(do func() error) (unsentTones, error) {
	err := do()
	if left := pair.leaveAll(1); err == nil {
		err = left
	}
	var unsent unsentTones
	for c, p := range pair.clients {
		unsent = unsent.and(pair.plan.unsent(c, p.since(0)))
	}
	return unsent, err
}

// changeRooms is one repetition: every change once, with two new clients. It returns
// what was found where it was not sent.
func (r *run) changeRooms(changes []*roomChange, rep int) (unsentTones, error) {
	pair, err := r.newRoomPair(maxRooms, rep)
	if err != nil {
		return unsentTones{}, err
	}
	defer pair.end()
	return pair.withUnsent(func() error { return pair.changeAll(changes) })
}

// changeAll joins every room with both clients and makes every change once.
func (pair *roomPair) changeAll(changes []*roomChange) error {
	for c := range pair.clients {
		if _, err := pair.joinEach(c); err != nil {
			return err
		}
	}
	ready, err := pair.bothHear([2]int{})
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("of %d rooms a hears b in %d and b hears a in %d, so nothing can be said about disturbing them", maxRooms, pair.heardIn(0, 0), pair.heardIn(1, 0))
	}
	if err := pause(changeQuiet); err != nil {
		return err
	}
	gone := map[int]bool{}
	for _, c := range changes {
		if err := c.once(pair, gone); err != nil {
			return fmt.Errorf("%s: %w", c.what, err)
		}
		gone[c.room] = gone[c.room] || c.ends
	}
	for c, want := range [2][]int{{0, 1, 2, 3, 5, 6}, {0, 1, 2, 3, 6}} {
		if err := pair.clients[c].alive(); err != nil {
			return err
		}
		if in := pair.inRooms(c); !slices.Equal(in, want) {
			return fmt.Errorf("at the end client %s is in rooms %v and not in %v", roomClients[c], in, want)
		}
	}
	return nil
}

// once makes the change and looks at every room but the changed one and those
// already gone.
func (change *roomChange) once(pair *roomPair, gone map[int]bool) error {
	before, err := pair.reports()
	if err != nil {
		return err
	}
	from := time.Now()
	showed, err := change.do(pair, change.room)
	if err != nil {
		return err
	}
	if err := pause(changeQuiet); err != nil {
		return err
	}
	to := time.Now()
	after, err := pair.reports()
	if err != nil {
		return err
	}
	if showed != "" {
		change.showed = append(change.showed, showed)
	}
	for c, p := range pair.clients {
		events, speaker := p.since(0), roomClients[1-c]
		for room := range pair.names {
			if room == change.room || gone[room] {
				continue
			}
			change.gaps = append(change.gaps, longestGap(events, room, speaker, pair.plan.voice[1-c][room], from, to))
			a, b := receivedFrom(before[c].rtp[room], speaker), receivedFrom(after[c].rtp[room], speaker)
			change.concealed = append(change.concealed, b.madeUp(a))
			for _, e := range events {
				if inRoom(room, "stall")(e) && !e.At.Before(from) {
					change.stalls++
				}
			}
		}
	}
	return nil
}

// toneAgain waits until the listener recognises the other's tone in room.
func (pair *roomPair) toneAgain(listener, room, from int) (event, error) {
	hz := float64(pair.plan.voice[1-listener][room])
	return pair.clients[listener].next(from, 10*time.Second, "tone", func(e event) bool {
		return inRoom(room, "tone_heard")(e) && e.num("hz") == hz
	})
}

func (pair *roomPair) muteOne(room int) (string, error) {
	a, b := pair.clients[0], pair.clients[1]
	var after [2]float64
	for i, step := range []struct{ command, call, seen string }{
		{"mute", "mute_call", "tone_lost"},
		{"unmute", "unmute_call", "tone_heard"},
	} {
		fromA, fromB := a.mark(), b.mark()
		if err := b.send(fmt.Sprintf("%s %d", step.command, room)); err != nil {
			return "", err
		}
		call, err := b.next(fromB, 5*time.Second, step.call, inRoom(room, step.call))
		if err != nil {
			return "", err
		}
		seen, err := a.next(fromA, 10*time.Second, step.seen, inRoom(room, step.seen))
		if err != nil {
			return "", err
		}
		after[i] = msBetween(call.At, seen.At)
		if err := pause(time.Second); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("a no longer hears b %s ms after the mute, and hears b again %s ms after the unmute", short(after[0]), short(after[1])), nil
}

// leaveOne takes b out of room and waits until that is over.
func (pair *roomPair) leaveOne(room int) (string, error) {
	b := pair.clients[1]
	from := b.mark()
	if err := b.send(fmt.Sprintf("leave %d", room)); err != nil {
		return "", err
	}
	over, err := b.next(from, 30*time.Second, "room_over", inRoom(room, "room_over"))
	if err != nil {
		return "", err
	}
	reason := "no Disconnected event"
	if e, ok := b.first(from, inRoom(room, "disconnected")); ok {
		reason = "Disconnected: " + e.str("reason")
	}
	closed, _ := b.first(from, inRoom(room, "closed"))
	return fmt.Sprintf("%s (%s) in %s ms", over.str("how"), reason, short(closed.num("close_ms"))), pause(time.Second)
}

// joinAgain asks for room with a new token and waits until both hear each other.
func (pair *roomPair) joinAgain(room int) (string, error) {
	fromA, fromB := pair.clients[0].mark(), pair.clients[1].mark()
	asked, err := pair.ask(1, room)
	if err != nil {
		return "", err
	}
	heard, err := pair.toneAgain(1, room, fromB)
	if err != nil {
		return "", err
	}
	back, err := pair.toneAgain(0, room, fromA)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("asked again: b hears a after %s ms, a hears b after %s ms (session %s)", short(msBetween(asked, heard.At)), short(msBetween(asked, back.At)), short(heard.num("session"))), nil
}

func (pair *roomPair) rejoinOne(room int) (string, error) {
	left, err := pair.leaveOne(room)
	if err != nil {
		return "", err
	}
	again, err := pair.joinAgain(room)
	return left + "; " + again, err
}

func (pair *roomPair) failOne(room int) (string, error) {
	b := pair.clients[1]
	if _, err := pair.leaveOne(room); err != nil {
		return "", err
	}
	tok, err := pair.r.token(roomClients[1], pair.names[room])
	if err != nil {
		return "", err
	}
	bad := spoilToken(tok)
	pair.r.secret("a spoilt join token", bad)
	from := b.mark()
	if err := pair.join(1, room, bad); err != nil {
		return "", err
	}
	over, err := b.next(from, 30*time.Second, "room_over", inRoom(room, "room_over"))
	if err != nil {
		return "", err
	}
	failed, ok := b.first(from, inRoom(room, "connect_failed"))
	if !ok {
		return "", fmt.Errorf("the join with a bad token did not fail: %s", over.str("how"))
	}
	again, err := pair.joinAgain(room)
	return fmt.Sprintf("%s after %s ms (%s); %s", over.str("how"), short(failed.num("connect_ms")), failed.str("error"), again), err
}

// spoilToken changes one character of a token's signature.
func spoilToken(tok string) string {
	at := strings.LastIndex(tok, ".") + 1
	with := "A"
	if tok[at] == 'A' {
		with = "B"
	}
	return tok[:at] + with + tok[at+1:]
}

func (pair *roomPair) deleteOne(room int) (string, error) {
	return pair.lose(room, []int{0, 1}, func(ctx context.Context) error { return pair.r.api.DeleteRoom(ctx, pair.names[room]) })
}

func (pair *roomPair) removeOne(room int) (string, error) {
	return pair.lose(room, []int{1}, func(ctx context.Context) error {
		return pair.r.api.RemoveParticipant(ctx, pair.names[room], roomClients[1])
	})
}

// lose has the server end room for some clients, and returns what each of
// them was told and when.
func (pair *roomPair) lose(room int, clients []int, do func(context.Context) error) (string, error) {
	var from [2]int
	for _, c := range clients {
		from[c] = pair.clients[c].mark()
	}
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	called := time.Now()
	if err := do(ctx); err != nil {
		return "", err
	}
	var told []string
	for _, c := range clients {
		p := pair.clients[c]
		over, err := p.next(from[c], 30*time.Second, "room_over", inRoom(room, "room_over"))
		if err != nil {
			return "", err
		}
		line := fmt.Sprintf("%s: %s", roomClients[c], over.str("how"))
		if e, ok := p.first(from[c], inRoom(room, "disconnected")); ok {
			line += fmt.Sprintf(" after %s ms", short(msBetween(called, e.At)))
		}
		told = append(told, line)
	}
	return strings.Join(told, "; "), nil
}

// dualForComparison joins one room asking for two peer connections, to show
// that the reading of the mode above is not the same whatever happens.
func (r *run) dualForComparison() error {
	name, err := r.newRoom(true)
	if err != nil {
		return err
	}
	defer r.deleteRoom(name)
	p, err := r.launch("rooms-dual", r.roomBin, []string{"--dual"}, "ROOM_PROBE_URL="+r.srv.wsURL)
	if err != nil {
		return err
	}
	tok, err := r.token("dual", name)
	if err != nil {
		return err
	}
	if err := p.sendSecret(fmt.Sprintf("join 0 publish=440 %s %s", name, tok), "join 0"); err != nil {
		return err
	}
	if _, err := p.next(0, 30*time.Second, "room_joined", inRoom(0, "room_joined")); err != nil {
		return err
	}
	from := p.mark()
	if err := p.send("report"); err != nil {
		return err
	}
	rtp, err := p.next(from, 10*time.Second, "rtp report", inRoom(0, "rtp"))
	if err != nil {
		return err
	}
	r.say("")
	r.say("-- peer connections --")
	r.say("  the arms above ask for the SDK's default. Asked for two connections instead, a room reports: %s", connectionMode(rtp))
	r.say("  the mode is the SDK's answer (Room::is_single_peer_connection_active); the statistics are WebRTC's, by connection (Room::get_stats)")
	return nil
}

// median is the middle of the values that are numbers; NaN when there are none.
func median(values []float64) float64 {
	xs := slices.DeleteFunc(slices.Clone(values), math.IsNaN)
	if len(xs) == 0 {
		return math.NaN()
	}
	slices.Sort(xs)
	return (xs[(len(xs)-1)/2] + xs[len(xs)/2]) / 2
}
