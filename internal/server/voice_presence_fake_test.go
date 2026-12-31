package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Test doubles for voice presence (issue #127): a scripted LiveKit whose rooms
// and participants a test sets, a manual clock, and a fixture wiring them to a
// server. Nothing here sleeps; the poller is driven by runPass and runSweep.

// testPassGap is the gap between passes in the fixture, where the tests choose
// when a pass happens. The real gap is drawn at random (voicePassGap), which
// TestVoicePassGap covers.
const testPassGap = 500 * time.Millisecond

// testClock is the poller's injected clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeParticipant is one connection the scripted LiveKit reports.
type fakeParticipant struct {
	identity string
	joinedMs int64
	sid      string
	metadata string
	// marks is the name and the attributes LiveKit lists. nil is what
	// conchd's token would have given it (scriptedLiveKit.marksOf).
	marks *fakeMarks
	// published and muted describe the microphone track.
	published bool
	muted     bool
	// screen and screenAudio are published screen-share tracks (issue #443),
	// and shareGranted whether the participant's permission names the
	// screen-share sources. LiveKit refuses a share track that is not
	// granted; a test may still set one here to force what should be
	// impossible.
	screen, screenAudio bool
	shareGranted        bool
	// listenOnly is a participant whose permission does not let it publish
	// at all, as a net monitor's will (V5).
	listenOnly bool
	// noMicrophone is a participant who may publish and whose permission does
	// not name the microphone, as somebody muted for everyone with a share or
	// a camera has (issue #3607).
	noMicrophone bool
	// noSubscribe is a participant whose permission does not let it receive,
	// as a publish-only companion's does (issue #932).
	noSubscribe bool
	// camera is a published camera track (video under the camera source,
	// issue #1241), muted when cameraMuted; cameraGranted whether the
	// permission names the camera. LiveKit refuses a camera that is not
	// granted; a test may still set one here to force what should be
	// impossible. allSources lists the permission's sources as [], which
	// LiveKit reads as every source.
	camera, cameraMuted bool
	cameraGranted       bool
	allSources          bool
	// noPermission lists the participant with no permission at all, as a
	// listing LiveKit cut short would.
	noPermission bool
	// tracks are further published tracks, as a test declares them: the
	// mismatched kinds of webcam-video §4.5. One whose source the
	// permission no longer allows is unpublished, as LiveKit does.
	tracks []fakeTrack
}

// fakeMarks is a participant's name and attributes.
type fakeMarks struct {
	name       string
	attributes map[string]string
}

// fakeTrack is one published track the scripted LiveKit lists as it is
// given: LiveKit's id, type and source names.
type fakeTrack struct {
	sid, typ, source string
	muted            bool
}

// fakeAllows reports whether a permission of canPublish and sources (nil or
// empty is every source, as LiveKit reads it) lets a track of source publish.
func fakeAllows(canPublish bool, sources []string, source string) bool {
	return canPublish && (len(sources) == 0 || slices.Contains(sources, source))
}

// lkCall is one request the scripted LiveKit received (or an "http-response"
// marker a test inserts), in arrival order.
type lkCall struct {
	seq      int
	method   string
	room     string
	identity string
}

// scriptedLiveKit answers LiveKit's room API from state the test sets.
type scriptedLiveKit struct {
	*httptest.Server
	mu    sync.Mutex
	seq   int
	log   []lkCall
	rooms map[string][]fakeParticipant // a key present means LiveKit has the room
	// reportedCount is what ListRooms says for num_participants. LiveKit's
	// count lags a join (design note §10, finding 5), so tests leave it 0.
	reportedCount int
	// listStatus is the status of ListRooms and ListParticipants; 0 means 200.
	listStatus int
	// removeStatus is the status of RemoveParticipant; 0 means 200, or 404
	// not_found when the identity is not in the room, as LiveKit answers.
	removeStatus int
	// removeFail names rooms whose RemoveParticipant fails while others
	// answer (a partial-room failure).
	removeFail map[string]bool
	// listFail names rooms whose ListParticipants fails while others answer.
	listFail map[string]bool
	// deleteStatus is the status of DeleteRoom; 0 means 200, or 404 not_found
	// when LiveKit does not have the room, as it answers.
	deleteStatus int
	// deleteFail names rooms whose DeleteRoom fails while others succeed.
	deleteFail map[string]bool
	// keepAfterRemove makes RemoveParticipant answer 200 without dropping the
	// participant, as when LiveKit is slow to close the connection.
	keepAfterRemove bool
	// holdList, when set, makes ListParticipants wait until it is closed or
	// the request is cancelled. holdRooms does the same for ListRooms.
	holdList  chan struct{}
	holdRooms chan struct{}
	// entered receives one value each time a held request starts waiting.
	entered chan struct{}
	// inflight and maxInflight count ListParticipants requests being served.
	inflight, maxInflight int
	// onCreate runs while CreateRoom is being answered, before the answer: the
	// moment between a session request's room lookup and its token.
	onCreate func(room string)
	// onList runs while ListRooms is being answered, before the rooms are
	// read: the moment a room can appear between a sweep's list and its
	// reads of the store.
	onList func()
	// onRemove runs while RemoveParticipant is being answered, before it takes
	// effect: the moment a snapshot taken mid-removal would catch.
	onRemove func(room, identity string)
	// onDelete runs while DeleteRoom is being answered, before it takes
	// effect: the moment a second loss would fall in a rotation (issue #3243).
	onDelete func(room string)
	// updateStatus is the status of UpdateParticipant; 0 means 200, or 404
	// not_found when the identity is not in the room, as LiveKit answers.
	updateStatus int
	// onUpdate runs while UpdateParticipant is being answered, before it
	// takes effect: the moment between a claim's grant and its answer.
	onUpdate func(room, identity string, share bool)
	// onUpdateCamera is onUpdate for the camera source (issue #1241): it runs
	// at the same moment with whether the permission names the camera.
	onUpdateCamera func(room, identity string, camera bool)
	// updates is every UpdateParticipant request received, in order, with the
	// permission it carried (issue #932). updateFail names identities whose
	// UpdateParticipant fails while others succeed.
	updates    []fakeUpdate
	updateFail map[string]bool
	// getStatus is the status of GetParticipant; 0 means 200, or 404
	// not_found when the identity is not in the room.
	getStatus int
	// createStatus is the status of CreateRoom; 0 means 200 (issue #933).
	createStatus int
	// marksOf is the marks of a participant whose test gives it none: what
	// its token says now (issue #3244). nil, or nil from it, is none.
	marksOf func(identity string) *fakeMarks
}

// fakeUpdate is one UpdateParticipant request: who it was for and the
// permission it set. sources is nil when the request carried none (null) and
// empty when it carried [].
type fakeUpdate struct {
	room, identity string
	canPublish     bool
	canSubscribe   bool
	sources        []string
	// body is the request as it came.
	body string
}

func newScriptedLiveKit(t *testing.T) *scriptedLiveKit {
	t.Helper()
	f := &scriptedLiveKit{rooms: map[string][]fakeParticipant{}, entered: make(chan struct{}, 64)}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *scriptedLiveKit) record(method, room, identity string) {
	f.seq++
	f.log = append(f.log, lkCall{f.seq, method, room, identity})
}

func (f *scriptedLiveKit) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Name       string `json:"name"`
		Room       string `json:"room"`
		Identity   string `json:"identity"`
		Permission struct {
			CanPublish   bool     `json:"can_publish"`
			CanSubscribe bool     `json:"can_subscribe"`
			Sources      []string `json:"can_publish_sources"`
		} `json:"permission"`
	}
	_ = json.Unmarshal(raw, &req)
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]

	f.mu.Lock()
	switch method {
	case "CreateRoom":
		f.record(method, req.Name, "")
		if _, ok := f.rooms[req.Name]; !ok {
			f.rooms[req.Name] = nil
		}
		hook, status := f.onCreate, f.createStatus
		f.mu.Unlock()
		if hook != nil {
			hook(req.Name)
		}
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "internal", "msg": "scripted failure"})
			return
		}
		writeFakeJSON(w, http.StatusOK, map[string]any{"sid": "RM_test", "name": req.Name})
	case "ListRooms":
		f.record(method, "", "")
		if hook := f.onList; hook != nil {
			f.mu.Unlock()
			hook()
			f.mu.Lock()
		}
		status, hold, count := f.listStatus, f.holdRooms, f.reportedCount
		names := make([]string, 0, len(f.rooms))
		for name := range f.rooms {
			names = append(names, name)
		}
		f.mu.Unlock()
		if hold != nil && !f.wait(r, hold) {
			return
		}
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "unavailable"})
			return
		}
		rooms := make([]map[string]any, 0, len(names))
		for _, n := range names {
			rooms = append(rooms, map[string]any{"name": n, "num_participants": count})
		}
		writeFakeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
	case "ListParticipants":
		f.record(method, req.Room, "")
		f.inflight++
		f.maxInflight = max(f.maxInflight, f.inflight)
		status, hold := f.listStatus, f.holdList
		if f.listFail[req.Room] {
			status = http.StatusInternalServerError
		}
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.inflight--
			f.mu.Unlock()
		}()
		if hold != nil && !f.wait(r, hold) {
			return
		}
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "unavailable"})
			return
		}
		f.mu.Lock()
		parts := make([]map[string]any, 0)
		for _, p := range f.rooms[req.Room] {
			part := f.participantJSON(p)
			parts = append(parts, part)
		}
		f.mu.Unlock()
		writeFakeJSON(w, http.StatusOK, map[string]any{"participants": parts})
	case "GetParticipant":
		f.record(method, req.Room, req.Identity)
		status := f.getStatus
		f.mu.Unlock()
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "internal"})
			return
		}
		f.mu.Lock()
		var found *fakeParticipant
		for _, p := range f.rooms[req.Room] {
			if p.identity == req.Identity {
				found = &p
				break
			}
		}
		var body map[string]any
		if found != nil {
			body = f.participantJSON(*found)
		}
		f.mu.Unlock()
		if body == nil {
			writeFakeJSON(w, http.StatusNotFound, map[string]any{"code": "not_found", "msg": "participant does not exist"})
			return
		}
		writeFakeJSON(w, http.StatusOK, body)
	case "RemoveParticipant":
		f.record(method, req.Room, req.Identity)
		status, keep, hook := f.removeStatus, f.keepAfterRemove, f.onRemove
		if f.removeFail[req.Room] {
			status = http.StatusInternalServerError
		}
		f.mu.Unlock()
		if hook != nil {
			hook(req.Room, req.Identity)
		}
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "internal"})
			return
		}
		if !f.in(req.Room, req.Identity) {
			writeFakeJSON(w, http.StatusNotFound, map[string]any{"code": "not_found", "msg": "participant does not exist"})
			return
		}
		if !keep {
			f.drop(req.Room, req.Identity)
		}
		writeFakeJSON(w, http.StatusOK, map[string]any{})
	case "UpdateParticipant":
		// As LiveKit does: the permission replaces the old one, and a source
		// taken away unpublishes its tracks at once.
		f.record(method, req.Room, req.Identity)
		share := slices.Contains(req.Permission.Sources, "SCREEN_SHARE")
		camera := fakeAllows(req.Permission.CanPublish, req.Permission.Sources, "CAMERA")
		status, hook, camHook := f.updateStatus, f.onUpdate, f.onUpdateCamera
		f.updates = append(f.updates, fakeUpdate{req.Room, req.Identity, req.Permission.CanPublish, req.Permission.CanSubscribe, req.Permission.Sources, string(raw)})
		if f.updateFail[req.Identity] {
			status = http.StatusInternalServerError
		}
		f.mu.Unlock()
		if hook != nil {
			hook(req.Room, req.Identity, share)
		}
		if camHook != nil {
			camHook(req.Room, req.Identity, camera)
		}
		if status != 0 {
			writeFakeJSON(w, status, map[string]any{"code": "internal"})
			return
		}
		if !f.in(req.Room, req.Identity) {
			writeFakeJSON(w, http.StatusNotFound, map[string]any{"code": "not_found", "msg": "twirp error unknown: participant does not exist"})
			return
		}
		f.update(req.Room, req.Identity, func(p *fakeParticipant) {
			p.shareGranted = share
			p.listenOnly = !req.Permission.CanPublish
			p.noSubscribe = !req.Permission.CanSubscribe
			mic := fakeAllows(req.Permission.CanPublish, req.Permission.Sources, "MICROPHONE")
			p.noMicrophone = req.Permission.CanPublish && !mic
			if !mic {
				p.published, p.muted = false, false
			}
			if !share {
				p.screen, p.screenAudio = false, false
			}
			// The share's sound is its own source (issue #898): a
			// permission that names the screen alone unpublishes it.
			if !fakeAllows(req.Permission.CanPublish, req.Permission.Sources, "SCREEN_SHARE_AUDIO") {
				p.screenAudio = false
			}
			p.cameraGranted, p.allSources = camera, req.Permission.CanPublish && len(req.Permission.Sources) == 0
			if !camera {
				p.camera = false
			}
			kept := p.tracks[:0:0]
			for _, t := range p.tracks {
				if fakeAllows(req.Permission.CanPublish, req.Permission.Sources, t.source) {
					kept = append(kept, t)
				}
			}
			p.tracks = kept
		})
		writeFakeJSON(w, http.StatusOK, map[string]any{"identity": req.Identity, "state": "ACTIVE"})
	case "DeleteRoom":
		// Deleting a room disconnects everyone in it and forgets it.
		f.record(method, req.Room, "")
		if hook := f.onDelete; hook != nil {
			f.mu.Unlock()
			hook(req.Room)
			f.mu.Lock()
		}
		status := f.deleteStatus
		if f.deleteFail[req.Room] {
			status = http.StatusInternalServerError
		}
		_, had := f.rooms[req.Room]
		if status == 0 && had {
			delete(f.rooms, req.Room)
		}
		f.mu.Unlock()
		switch {
		case status != 0:
			writeFakeJSON(w, status, map[string]any{"code": "internal"})
		case !had:
			writeFakeJSON(w, http.StatusNotFound, map[string]any{"code": "not_found", "msg": "requested room does not exist"})
		default:
			writeFakeJSON(w, http.StatusOK, map[string]any{})
		}
	default:
		f.record(method, "", "")
		f.mu.Unlock()
		writeFakeJSON(w, http.StatusNotFound, map[string]any{"code": "bad_route"})
	}
}

// participantJSON is fakeParticipantJSON with p's marks. The caller holds
// f.mu.
func (f *scriptedLiveKit) participantJSON(p fakeParticipant) map[string]any {
	if p.marks == nil && f.marksOf != nil {
		p.marks = f.marksOf(p.identity)
	}
	return fakeParticipantJSON(p)
}

// fakeParticipantJSON is a participant as the room API lists it.
func fakeParticipantJSON(p fakeParticipant) map[string]any {
	part := map[string]any{"identity": p.identity}
	if p.joinedMs != 0 {
		part["joined_at_ms"] = strconv.FormatInt(p.joinedMs, 10)
	}
	if p.sid != "" {
		part["sid"] = p.sid
		part["metadata"] = p.metadata
	}
	if p.marks != nil {
		part["name"], part["attributes"] = p.marks.name, p.marks.attributes
	}
	// As LiveKit 1.13.7 lists it: the permission spelled out.
	sources := []string{"MICROPHONE"}
	if p.noMicrophone {
		sources = []string{}
	}
	if p.shareGranted {
		sources = append(sources, "SCREEN_SHARE", "SCREEN_SHARE_AUDIO")
	}
	if p.cameraGranted {
		sources = append(sources, "CAMERA")
	}
	if p.allSources {
		sources = []string{}
	}
	if !p.noPermission {
		part["permission"] = map[string]any{"can_subscribe": !p.noSubscribe, "can_publish": !p.listenOnly, "can_publish_data": false, "can_publish_sources": sources}
	}
	var tracks []map[string]any
	if p.published {
		tracks = append(tracks, map[string]any{"type": "AUDIO", "source": "MICROPHONE", "muted": p.muted})
	}
	if p.screen {
		tracks = append(tracks, map[string]any{"type": "VIDEO", "source": "SCREEN_SHARE", "muted": false})
	}
	if p.screenAudio {
		tracks = append(tracks, map[string]any{"type": "AUDIO", "source": "SCREEN_SHARE_AUDIO", "muted": false})
	}
	if p.camera {
		tracks = append(tracks, map[string]any{"sid": "TR_cam_" + p.identity, "type": "VIDEO", "source": "CAMERA", "muted": p.cameraMuted})
	}
	for _, t := range p.tracks {
		tracks = append(tracks, map[string]any{"sid": t.sid, "type": t.typ, "source": t.source, "muted": t.muted})
	}
	if tracks != nil {
		part["tracks"] = tracks
	}
	return part
}

// wait blocks a held request until released or cancelled and reports whether
// it was released.
func (f *scriptedLiveKit) wait(r *http.Request, hold chan struct{}) bool {
	f.entered <- struct{}{}
	select {
	case <-hold:
		return true
	case <-r.Context().Done():
		return false
	}
}

func writeFakeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *scriptedLiveKit) setRoom(room string, parts ...fakeParticipant) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms[room] = parts
}

// config changes the fake's behaviour under its lock: the server's goroutines
// read these fields while serving.
func (f *scriptedLiveKit) config(fn func(*scriptedLiveKit)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *scriptedLiveKit) setListStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.listStatus = s })
}
func (f *scriptedLiveKit) setRemoveStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.removeStatus = s })
}
func (f *scriptedLiveKit) setDeleteStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.deleteStatus = s })
}
func (f *scriptedLiveKit) setKeepAfterRemove(k bool) {
	f.config(func(l *scriptedLiveKit) { l.keepAfterRemove = k })
}
func (f *scriptedLiveKit) setHoldList(c chan struct{}) {
	f.config(func(l *scriptedLiveKit) { l.holdList = c })
}
func (f *scriptedLiveKit) setOnCreate(fn func(room string)) {
	f.config(func(l *scriptedLiveKit) { l.onCreate = fn })
}
func (f *scriptedLiveKit) setOnList(fn func()) {
	f.config(func(l *scriptedLiveKit) { l.onList = fn })
}
func (f *scriptedLiveKit) setOnRemove(fn func(room, identity string)) {
	f.config(func(l *scriptedLiveKit) { l.onRemove = fn })
}
func (f *scriptedLiveKit) setUpdateStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.updateStatus = s })
}
func (f *scriptedLiveKit) setCreateStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.createStatus = s })
}
func (f *scriptedLiveKit) setGetStatus(s int) {
	f.config(func(l *scriptedLiveKit) { l.getStatus = s })
}
func (f *scriptedLiveKit) setUpdateFail(identity string, fail bool) {
	f.config(func(l *scriptedLiveKit) {
		if l.updateFail == nil {
			l.updateFail = map[string]bool{}
		}
		l.updateFail[identity] = fail
	})
}

// updatesFor returns the UpdateParticipant requests made for identity.
func (f *scriptedLiveKit) updatesFor(identity string) []fakeUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeUpdate
	for _, u := range f.updates {
		if u.identity == identity {
			out = append(out, u)
		}
	}
	return out
}

func (f *scriptedLiveKit) setOnUpdate(fn func(room, identity string, share bool)) {
	f.config(func(l *scriptedLiveKit) { l.onUpdate = fn })
}

// participant returns identity's connection to room as the fake has it.
func (f *scriptedLiveKit) participant(room, identity string) (fakeParticipant, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.rooms[room] {
		if p.identity == identity {
			return p, true
		}
	}
	return fakeParticipant{}, false
}

// in reports whether identity is connected to room.
func (f *scriptedLiveKit) in(room, identity string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.rooms[room] {
		if p.identity == identity {
			return true
		}
	}
	return false
}

func (f *scriptedLiveKit) drop(room, identity string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := f.rooms[room][:0:0]
	for _, p := range f.rooms[room] {
		if p.identity != identity {
			kept = append(kept, p)
		}
	}
	f.rooms[room] = kept
}

// update changes one participant in place.
func (f *scriptedLiveKit) update(room, identity string, fn func(*fakeParticipant)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := append([]fakeParticipant(nil), f.rooms[room]...)
	for i := range parts {
		if parts[i].identity == identity {
			fn(&parts[i])
		}
	}
	f.rooms[room] = parts
}

func (f *scriptedLiveKit) mark(label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(label, "", "")
}

// has reports whether LiveKit has the room.
func (f *scriptedLiveKit) has(room string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.rooms[room]
	return ok
}

// callsFor returns how many logged calls of method name room.
func (f *scriptedLiveKit) callsFor(method, room string) int {
	n := 0
	for _, c := range f.calls() {
		if c.method == method && c.room == room {
			n++
		}
	}
	return n
}

// personIdentity reports whether identity is a person's own, not a companion's
// or a viewer's.
func personIdentity(identity string) bool {
	return !strings.HasSuffix(identity, ".screen") && !strings.HasSuffix(identity, ".view")
}

// personRemovals counts the RemoveParticipant calls aimed at a person's own
// identity: the removals of their companion and viewer (issue #932) are asked
// of LiveKit in every room regardless, and are counted by the tests of those.
func (f *scriptedLiveKit) personRemovals() int {
	n := 0
	for _, c := range f.calls() {
		if c.method == "RemoveParticipant" && personIdentity(c.identity) {
			n++
		}
	}
	return n
}

// calls returns a copy of the log.
func (f *scriptedLiveKit) calls() []lkCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]lkCall(nil), f.log...)
}

// count returns how many logged calls are of method.
func (f *scriptedLiveKit) count(method string) int {
	n := 0
	for _, c := range f.calls() {
		if c.method == method {
			n++
		}
	}
	return n
}

func (f *scriptedLiveKit) maxConcurrent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxInflight
}

func (f *scriptedLiveKit) currentInflight() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inflight
}

// presenceFixture is a server wired to a scripted LiveKit and a manual clock.
//
//	ann, ann2  human members of ops (ann also of ops2)
//	bob        human, a member of nothing
//	root       the operator, a member of nothing
//	robo       an agent member of ops with a full manifest
//	dora       a human member of ops who is disabled
type presenceFixture struct {
	*authFixture
	lk     *scriptedLiveKit
	clock  *testClock
	logs   *logCapture
	ops    store.Channel
	ops2   store.Channel
	tokens map[string]string
	ids    map[string]int64
}

type presenceOpts struct {
	auth         AuthMode
	unconfigured bool
	// host, when set, is the server's Config.Host, as a cell host's
	// ForCell gives it (issue #3288); nil is single mode.
	host *HostServices
	// ntfy is where approvals are announced; nowhere when it has no server.
	ntfy approvals.NtfyConfig
}

func newPresenceFixture(t *testing.T, o presenceOpts) *presenceFixture {
	t.Helper()
	logs := captureLogs(t)
	lk := newScriptedLiveKit(t)
	cfg := Config{AuthMode: o.auth, Ntfy: o.ntfy}
	if !o.unconfigured {
		cfg.LiveKit = voiceConfig(t, lk.URL)
	}
	if o.host != nil {
		cfg.Host, cfg.ShareKey = o.host, fairshare.Community(o.host.community)
	}
	srv := newTestServerWithConfig(t, cfg)
	clock := newTestClock()
	srv.voice.now = clock.Now
	srv.voice.gap = func() time.Duration { return testPassGap }
	ctx := context.Background()
	root, _, rootTok, err := srv.store.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	f := &presenceFixture{
		authFixture: &authFixture{srv: srv, root: root, rootTok: rootTok},
		lk:          lk, clock: clock, logs: logs,
		tokens: map[string]string{"root": rootTok},
		ids:    map[string]int64{"root": root.ID},
	}
	if f.ops, err = srv.store.CreateChannel(ctx, "ops"); err != nil {
		t.Fatal(err)
	}
	if f.ops2, err = srv.store.CreateChannel(ctx, "ops2"); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		name string
		kind store.PrincipalKind
		in   []store.Channel
	}{
		{"ann", store.PrincipalHuman, []store.Channel{f.ops, f.ops2}},
		{"ann2", store.PrincipalHuman, []store.Channel{f.ops}},
		{"bob", store.PrincipalHuman, nil},
		{"robo", store.PrincipalAgent, []store.Channel{f.ops}},
		{"dora", store.PrincipalHuman, []store.Channel{f.ops}},
	} {
		p, err := srv.store.CreatePrincipal(ctx, spec.kind, spec.name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.tokens[spec.name], f.ids[spec.name] = tok, p.ID
		for _, ch := range spec.in {
			if _, err := srv.store.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	setAgentManifest(t, srv, f.ids["robo"], nil, f.ops.ID)
	if _, err := srv.store.DisablePrincipal(ctx, "system", f.ids["dora"]); err != nil {
		t.Fatal(err)
	}
	return f
}

// identity is the LiveKit identity of a named principal.
func (f *presenceFixture) identity(who string) string { return voiceIdentity(f.ids[who]) }

// room returns the stored room name of ch, creating the row, without
// telling the poller (a restart has no memory of sessions).
func (f *presenceFixture) room(t *testing.T, ch store.Channel) string {
	t.Helper()
	r, err := f.srv.store.ChannelVoiceRoom(context.Background(), ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r.RoomName
}

// inUse creates ch's room and tells the poller a session was just issued.
func (f *presenceFixture) inUse(t *testing.T, ch store.Channel) string {
	t.Helper()
	r, err := f.srv.store.ChannelVoiceRoom(context.Background(), ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.srv.voice.noteSession(r, false)
	return r.RoomName
}

// credID is the id of the credential the fixture issued to who.
func (f *presenceFixture) credID(t *testing.T, who string) int64 {
	t.Helper()
	_, id, err := f.srv.store.ResolveCredentialDetail(context.Background(), f.tokens[who])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// holder records, in the store, a voice session for who in ch as the session
// endpoint would: against the credential the fixture issued them.
func (f *presenceFixture) holder(t *testing.T, who string, ch store.Channel) store.VoiceRoom {
	t.Helper()
	ctx := context.Background()
	credID := f.credID(t, who)
	room, err := f.srv.store.ChannelVoiceRoom(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.srv.store.RecordVoiceHolder(ctx, room.ID, f.ids[who], credID); err != nil {
		t.Fatal(err)
	}
	return room
}

func (f *presenceFixture) pass(t *testing.T) {
	t.Helper()
	if !f.srv.voice.runPass(context.Background()) {
		t.Fatal("pass did not run")
	}
}

func (f *presenceFixture) sweep(t *testing.T) {
	t.Helper()
	if !f.srv.voice.runSweep(context.Background()) {
		t.Fatal("sweep did not run")
	}
}

// snap returns ch's snapshot after checking it validates.
func (f *presenceFixture) snap(t *testing.T, ch store.Channel) schema.VoicePresenceV1 {
	t.Helper()
	return f.snapAs(t, ch, "")
}

// snapAs is ch's snapshot as who reads it ("" for nobody in particular).
func (f *presenceFixture) snapAs(t *testing.T, ch store.Channel, who string) schema.VoicePresenceV1 {
	t.Helper()
	s := f.srv.voice.snapshot(ch.ID, f.ids[who])
	if err := s.Validate(); err != nil {
		t.Fatalf("snapshot does not validate: %v", err)
	}
	return s
}

// who lists the principals in ch's channel-wide room, as names, with a "*"
// after those transmitting.
func (f *presenceFixture) who(t *testing.T, ch store.Channel) string {
	t.Helper()
	s := f.snap(t, ch)
	if len(s.Rooms) == 0 {
		return "-"
	}
	byID := map[int64]string{}
	for name, id := range f.ids {
		byID[id] = name
	}
	var out []string
	for _, p := range s.Rooms[0].Participants {
		n := byID[p.PrincipalID]
		if p.Transmitting {
			n += "*"
		}
		out = append(out, n)
	}
	return strings.Join(out, ",")
}

// voiceAudit lists the voice_* audit events in order as "action actor".
func (f *presenceFixture) voiceAudit(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range f.audit(t) {
		if strings.HasPrefix(e.Action, "voice_") && e.Action != store.AuditVoiceSessionIssued {
			out = append(out, e.Action+" "+e.Actor)
		}
	}
	return out
}

func (f *presenceFixture) audits(t *testing.T, action string) []store.AuditEvent {
	t.Helper()
	var out []store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func (f *presenceFixture) actor(who string) string { return fmt.Sprintf("principal:%d", f.ids[who]) }

func (f *presenceFixture) session(t *testing.T, who, channel string) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodPost, "/v1/channels/"+channel+"/voice/session", f.tokens[who], "")
}

// loopGoroutines counts running poller loops.
func loopGoroutines() int {
	var sb strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&sb, 2)
	return strings.Count(sb.String(), "(*voicePoller).loop")
}

// waitUntil spins, yielding the processor, until cond holds or a generous
// deadline passes. It is for observing another goroutine's progress (a request
// reaching a fake), never for waiting out a poller interval.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// orderWriter records, in the fake's log, the moment the server first writes
// a response.
type orderWriter struct {
	http.ResponseWriter
	lk   *scriptedLiveKit
	done bool
}

func (w *orderWriter) note() {
	if !w.done {
		w.done = true
		w.lk.mark("http-response")
	}
}

func (w *orderWriter) WriteHeader(code int) {
	w.note()
	w.ResponseWriter.WriteHeader(code)
}

func (w *orderWriter) Write(b []byte) (int, error) {
	w.note()
	return w.ResponseWriter.Write(b)
}

// doOrdered sends a request through the server and returns the status; the
// fake's log gets an "http-response" entry at the moment the response begins.
func (f *presenceFixture) doOrdered(t *testing.T, method, path, token string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(&orderWriter{ResponseWriter: rec, lk: f.lk}, req)
	return rec.Code
}
