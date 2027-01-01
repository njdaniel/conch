package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// Agent marks (Permissions V2 B4a, issue #3239;
// docs/design/permissions-v2/03-design.md §5.2, "To measure on 1.13.7 before
// B4 is built"). Before agent voice is built, four things B4 relies on are
// measured against the pinned LiveKit, each as its own row that passes or
// fails alone and prints what it measured:
//
//   - KA1: a join token's name and attributes appear in what the room API
//     (ListParticipants) and the other participants see, a name of the
//     longest length LiveKit admits included;
//   - KA2: with canUpdateOwnMetadata false, a participant's own change of its
//     name, its metadata or its attributes is refused, and so is a connection
//     that asks for metadata or attributes of its own as it joins;
//   - KA3: a second connection with the same identity replaces the first;
//   - KA4: how long LiveKit's own refreshed participant tokens live, and that
//     after a room rotation none of them admits to the new room.
//
// KA1 to KA3 need no conchd: the join tokens are signed by conchd's own
// livekit.JoinToken with a Name and Attributes, as an agent's are (issue
// #3244; no route lets an agent in yet), for rooms named "ka-…", which no conchd sweeps. KA4's rotation is conchd's, on the
// live conchd, in a channel of its own.
//
// The participants are signalling-only connections (markConn) that read and
// write LiveKit's protobuf signalling frames by hand: no microphone, no media,
// and no LiveKit SDK (no new dependency). Same-machine loopback only: nothing
// here says anything about a VM or a LAN.

// agentMarks runs KA1 to KA4. Every row runs whatever the others found; the
// step fails if any did.
func (l *live) agentMarks(ctx context.Context) error {
	cfg, err := livekit.ParseConfig(l.srv.WSURL, l.srv.APIURL, l.srv.Key, l.srv.Secret)
	if err != nil {
		return err
	}
	lk, err := livekit.New(cfg)
	if err != nil {
		return err
	}
	rows := []struct {
		name string
		fn   func(context.Context, *livekit.Client) (string, error)
	}{
		{"KA1", l.ka1},
		{"KA2", l.ka2},
		{"KA3", l.ka3},
		{"KA4", l.ka4},
	}
	var failed []string
	for _, r := range rows {
		measured, err := r.fn(ctx, lk)
		if err != nil {
			l.h.say("finding %s: FAIL: %s", r.name, l.h.redact(err.Error()))
			failed = append(failed, r.name)
			continue
		}
		l.h.say("finding %s: PASS: %s", r.name, measured)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s failed on LiveKit %s: B4 stops and comes back to Nick (03-design §5.2)", strings.Join(failed, ", "), lkit.ImageVersion())
	}
	return nil
}

// The agent marks of 03-design §5.2: "[agent] <name>" and two attributes.
const kaName = "[agent] ka-bot"

func kaAttrs(principal string) map[string]string {
	return map[string]string{"conch.kind": "agent", "conch.principal": principal}
}

// kaRoom creates a room of this scenario's own and removes it when the run
// ends.
func (l *live) kaRoom(ctx context.Context, lk *livekit.Client) (string, error) {
	room := "ka-" + randHex(8)
	l.h.room(room)
	if err := lk.CreateRoom(ctx, room); err != nil {
		return "", err
	}
	l.h.onCleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = lk.DeleteRoom(cctx, room)
	})
	return room, nil
}

// kaToken signs a join token with conchd's JoinToken, as an agent's would be,
// and registers it as a secret.
func (l *live) kaToken(lk *livekit.Client, p livekit.JoinParams) (string, error) {
	if p.Lifetime == 0 {
		p.Lifetime = time.Minute
	}
	tok, err := lk.JoinToken(p)
	if err != nil {
		return "", err
	}
	l.h.secret("a KA join token", tok)
	return tok, nil
}

// kaDial connects a signalling-only participant and fails unless LiveKit
// answers with its join response.
func (l *live) kaDial(ctx context.Context, what, token string) (*markConn, error) {
	c, status, body, err := dialMarks(ctx, l.srv.WSURL, token, l.h)
	if err != nil {
		return nil, fmt.Errorf("%s joining: HTTP %d %s", what, status, l.h.redact(body))
	}
	if err := waitFor(what+"'s join response", 15*time.Second, func() (bool, string) {
		self := c.joined()
		return self.Identity != "", "none yet"
	}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// lkParticipant asks the room API for identity in room.
func (l *live) lkParticipant(room, identity string) (lkit.Participant, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	parts, err := l.adm.ListParticipants(ctx, room)
	if err != nil {
		return lkit.Participant{}, 0, err
	}
	var found lkit.Participant
	n := 0
	for _, p := range parts {
		if p.Identity == identity {
			found = p
			n++
		}
	}
	return found, n, nil
}

// updatePermission is conchd's UpdateParticipant, with the microphone
// publishing right alone: what conchd sends a live connection.
func updatePermission(ctx context.Context, lk *livekit.Client, room, identity string, canPublish bool) error {
	found, err := lk.UpdateParticipant(ctx, room, identity, livekit.Permission{CanPublish: canPublish})
	if err != nil {
		return fmt.Errorf("UpdateParticipant(%s, canPublish=%v): %w", identity, canPublish, err)
	}
	if !found {
		return fmt.Errorf("UpdateParticipant(%s, canPublish=%v): LiveKit has no such participant", identity, canPublish)
	}
	return nil
}

// lkJoinRequestTime is the one attribute LiveKit adds by itself: since 1.14 it
// stamps when a participant asked to join on the participant's grants, so that
// ListParticipants and LiveKit's own tokens carry it (issue #3412;
// docs/design/permissions-v2/05-livekit-measurements.md, "On 1.14.1").
const lkJoinRequestTime = "lk.rtc.joinRequestTime"

// sameAttrs reports whether a and b are the same attributes, except that
// lkJoinRequestTime may be in either. That one key only: any other attribute
// that is not in both, another lk.rtc. one included, makes them differ.
func sameAttrs(a, b map[string]string) bool {
	covers := func(a, b map[string]string) bool {
		for k, v := range a {
			if k == lkJoinRequestTime {
				continue
			}
			if bv, ok := b[k]; !ok || bv != v {
				return false
			}
		}
		return true
	}
	return covers(a, b) && covers(b, a)
}

// ---- KA1: name and attributes are seen

func (l *live) ka1(ctx context.Context, lk *livekit.Client) (string, error) {
	room, err := l.kaRoom(ctx, lk)
	if err != nil {
		return "", err
	}
	attrs := kaAttrs("901")
	agentTok, err := l.kaToken(lk, livekit.JoinParams{Identity: "ka1-agent", Room: room, CanPublish: true, Metadata: "ka-owner-marker", Name: kaName, Attributes: attrs})
	if err != nil {
		return "", err
	}
	otherTok, err := l.kaToken(lk, livekit.JoinParams{Identity: "ka1-other", Room: room, CanPublish: true})
	if err != nil {
		return "", err
	}
	agent, err := l.kaDial(ctx, "the agent", agentTok)
	if err != nil {
		return "", err
	}
	defer agent.Close()
	// Its own join response.
	self := agent.joined()
	if self.Name != kaName || !sameAttrs(self.Attributes, attrs) {
		return "", fmt.Errorf("the agent's own join response names it %q with attributes %v, want %q %v", self.Name, self.Attributes, kaName, attrs)
	}
	// The room API.
	var api lkit.Participant
	if err := waitFor("the room API to list the agent", 15*time.Second, func() (bool, string) {
		p, n, err := l.lkParticipant(room, "ka1-agent")
		if err != nil {
			return false, err.Error()
		}
		api = p
		return n == 1, fmt.Sprintf("%d listed", n)
	}); err != nil {
		return "", err
	}
	if api.Name != kaName || !sameAttrs(api.Attributes, attrs) {
		return "", fmt.Errorf("ListParticipants names the agent %q with attributes %v, want %q %v", api.Name, api.Attributes, kaName, attrs)
	}
	// Another participant: in its join response, the agent was already there.
	other, err := l.kaDial(ctx, "the other participant", otherTok)
	if err != nil {
		return "", err
	}
	defer other.Close()
	var seen participantInfo
	if err := waitFor("the other participant to be told about the agent", 15*time.Second, func() (bool, string) {
		p, ok := other.latest("ka1-agent")
		seen = p
		return ok, "not told yet"
	}); err != nil {
		return "", err
	}
	if seen.Name != kaName || !sameAttrs(seen.Attributes, attrs) {
		return "", fmt.Errorf("the other participant is told the agent is %q with attributes %v, want %q %v", seen.Name, seen.Attributes, kaName, attrs)
	}
	// And the agent is told of a later participant's plain name: a control
	// that the decoder reads names at all, from the other direction.
	if err := waitFor("the agent to be told about the other participant", 15*time.Second, func() (bool, string) {
		_, ok := agent.latest("ka1-other")
		return ok, "not told yet"
	}); err != nil {
		return "", err
	}
	// conchd's own UpdateParticipant sends only the permission (§5.2): it
	// must leave the name and attributes as they were. The other participant
	// is told of each change (a newer participant version), which is the
	// barrier: everything it was told up to then is checked.
	v0 := other.maxVersion("ka1-agent")
	for _, canPublish := range []bool{false, true} {
		if err := updatePermission(ctx, lk, room, "ka1-agent", canPublish); err != nil {
			return "", err
		}
	}
	if err := waitFor("the other participant to be told of the permission changes", 15*time.Second, func() (bool, string) {
		return len(other.toldSince("ka1-agent", v0)) >= 1, fmt.Sprintf("latest version %d, was %d", other.maxVersion("ka1-agent"), v0)
	}); err != nil {
		return "", err
	}
	for _, p := range other.toldSince("ka1-agent", 0) {
		if p.Name != kaName || !sameAttrs(p.Attributes, attrs) {
			return "", fmt.Errorf("the other participant was told (version %d) the agent is %q with attributes %v, want them unchanged", p.Version, p.Name, p.Attributes)
		}
	}
	if api, _, err = l.lkParticipant(room, "ka1-agent"); err != nil {
		return "", err
	}
	if api.Name != kaName || !sameAttrs(api.Attributes, attrs) {
		return "", fmt.Errorf("after UpdateParticipant, ListParticipants names the agent %q with attributes %v, want them unchanged", api.Name, api.Attributes)
	}
	// The longest name conchd signs, not all of it Latin (issue #3244): LiveKit
	// refuses one byte more when its holder connects.
	long := "[agent] " + strings.Repeat("\U0001d49c", (livekit.MaxNameBytes-len("[agent] "))/4)
	longTok, err := l.kaToken(lk, livekit.JoinParams{Identity: "ka1-long", Room: room, CanPublish: true, Name: long, Attributes: attrs})
	if err != nil {
		return "", err
	}
	longConn, err := l.kaDial(ctx, "an agent with the longest name", longTok)
	if err != nil {
		return "", err
	}
	defer longConn.Close()
	if err := updatePermission(ctx, lk, room, "ka1-long", false); err != nil {
		return "", err
	}
	// Read by conchd's own client, as its passes read them.
	listed, err := lk.ListParticipants(ctx, room)
	if err != nil {
		return "", err
	}
	marks := map[string]livekit.Participant{}
	for _, p := range listed {
		marks[p.Identity] = p
	}
	for identity, name := range map[string]string{"ka1-long": long, "ka1-agent": kaName} {
		if p := marks[identity]; len(long) != livekit.MaxNameBytes || p.Name != name || !sameAttrs(p.Attributes, attrs) {
			return "", fmt.Errorf("conchd's client reads %s with a name of %d bytes, want %d, and attributes %v, want %v", identity, len(p.Name), len(name), p.Attributes, attrs)
		}
	}
	if p := marks["ka1-other"]; p.Identity == "" || p.Name != "" || !sameAttrs(p.Attributes, nil) {
		return "", fmt.Errorf("conchd's client reads the participant without marks as %q with attributes %v", p.Name, p.Attributes)
	}
	return fmt.Sprintf("conchd's client reads a name of %d bytes whole, and none for the unmarked participant; name %q and attributes %v from the token: in the agent's join response, in ListParticipants, and in what another participant is told (%d participant frames about the agent); two UpdateParticipant calls (permission only; the participant version went %d to %d) left both unchanged", len(long), kaName, attrs, other.count("ka1-agent"), v0, other.maxVersion("ka1-agent")), nil
}

// ---- KA2: a participant cannot change its own marks

func (l *live) ka2(ctx context.Context, lk *livekit.Client) (string, error) {
	room, err := l.kaRoom(ctx, lk)
	if err != nil {
		return "", err
	}
	attrs := kaAttrs("902")
	const metadata = "ka-owner-marker"
	// Two tokens with canUpdateOwnMetadata false: the channel-voice form
	// (metadata as well) and the marks alone.
	cases := []struct {
		identity string
		params   livekit.JoinParams
	}{
		{"ka2-with-metadata", livekit.JoinParams{Metadata: metadata, Name: kaName, Attributes: attrs}},
		{"ka2-marks-only", livekit.JoinParams{Name: kaName, Attributes: attrs}},
	}
	asJoining := 0
	watcherTok, err := l.kaToken(lk, livekit.JoinParams{Identity: "ka2-watcher", Room: room})
	if err != nil {
		return "", err
	}
	watcher, err := l.kaDial(ctx, "the watcher", watcherTok)
	if err != nil {
		return "", err
	}
	defer watcher.Close()

	var reasons []string
	told := 0
	for _, c := range cases {
		p := c.params
		p.Identity, p.Room, p.CanPublish = c.identity, room, true
		tok, err := l.kaToken(lk, p)
		if err != nil {
			return "", err
		}
		claims, err := decodeLKClaims(tok)
		if err != nil {
			return "", err
		}
		if claims.Video["canUpdateOwnMetadata"] != false {
			return "", fmt.Errorf("%s: conchd's token grants canUpdateOwnMetadata=%v, want false written out", c.identity, claims.Video["canUpdateOwnMetadata"])
		}
		if err := l.ownMarksAtConnect(ctx, tok, http.StatusUnauthorized); err != nil {
			return "", fmt.Errorf("%s: %w", c.identity, err)
		}
		asJoining += len(connectAsks)
		conn, err := l.kaDial(ctx, c.identity, tok)
		if err != nil {
			return "", err
		}
		// The barrier: an UpdateParticipant of conchd's after the refusals,
		// which the watcher is told of. Had LiveKit applied any refused
		// change, the watcher would have been told of it before this.
		refused, n, err := l.keepsItsMarks(ctx, marked{conn: conn, room: room, identity: c.identity, metadata: p.Metadata,
			tokenMarks: tokenMarks{name: kaName, attributes: attrs}}, watcher, func() error {
			return updatePermission(ctx, lk, room, c.identity, false)
		})
		if err != nil {
			conn.Close()
			return "", err
		}
		for _, what := range refused {
			reasons = append(reasons, strings.TrimPrefix(c.identity, "ka2-")+":"+strings.ReplaceAll(what, " ", "-"))
		}
		told += n
		conn.Close()
	}

	// Control: the same requests on a token that does grant
	// canUpdateOwnMetadata are applied, so the refusals above are refusals
	// of the change and not of a malformed request.
	ctlTok, err := signControlToken(l.srv.Key, l.srv.Secret, "ka2-control", room, attrs)
	if err != nil {
		return "", err
	}
	l.h.secret("the KA2 control token", ctlTok)
	if err := l.ownMarksAtConnect(ctx, ctlTok, http.StatusOK); err != nil {
		return "", fmt.Errorf("control: %w", err)
	}
	ctl, err := l.kaDial(ctx, "the control", ctlTok)
	if err != nil {
		return "", err
	}
	defer ctl.Close()
	ctlReq := metadataUpdate{name: "[human] renamed", metadata: "changed", attributes: map[string]string{"conch.kind": "human"}, requestID: 7}
	if err := ctl.send(ctx, ctlReq.signal()); err != nil {
		return "", err
	}
	var ctlAnswer string
	if err := waitFor("the control's own change to be applied", 15*time.Second, func() (bool, string) {
		p, _, err := l.lkParticipant(room, "ka2-control")
		if err != nil {
			return false, err.Error()
		}
		r, answered := ctl.response(7)
		ctlAnswer = "no request_response"
		if answered {
			ctlAnswer = fmt.Sprintf("request_response reason %d", r.reason)
		}
		return p.Name == "[human] renamed" && p.Attributes["conch.kind"] == "human", fmt.Sprintf("name %q attributes %v", p.Name, p.Attributes)
	}); err != nil {
		return "", fmt.Errorf("control: %w", err)
	}
	return fmt.Sprintf("with canUpdateOwnMetadata false (metadata+marks, and marks alone), %d own changes of name, metadata and attributes were each answered NOT_ALLOWED (%s) and changed nothing in ListParticipants, in the connection's own view, or in any of the %d participant frames another participant was told up to a later UpdateParticipant (the barrier); asked by the validate routes whether it may connect with attributes or metadata of its own, LiveKit answered 401 all %d times, and 200 without them; control: the same request with canUpdateOwnMetadata true was applied (%s), and connecting with its own was answered 200", len(reasons), strings.Join(reasons, " "), told, asJoining, ctlAnswer), nil
}

// ownMarkChanges are what a participant may ask LiveKit to change about
// itself.
var ownMarkChanges = []struct {
	what string
	req  metadataUpdate
}{
	{"its name", metadataUpdate{name: "[human] not-a-bot"}},
	{"its metadata", metadataUpdate{metadata: "forged"}},
	{"an attribute", metadataUpdate{attributes: map[string]string{"conch.kind": "human"}}},
	{"a new attribute", metadataUpdate{attributes: map[string]string{"conch.extra": "x"}}},
	{"an attribute removed", metadataUpdate{attributes: map[string]string{"conch.principal": ""}}},
}

// marked is a connected participant, and the marks its token gave it.
type marked struct {
	tokenMarks
	conn                     *markConn
	room, identity, metadata string
}

// keepsItsMarks sends each of ownMarkChanges on m's own connection. LiveKit
// must answer each NOT_ALLOWED, and after barrier, which makes conchd or its
// client change m's permission and so has watcher told of m again, nothing of
// m may have changed: not in the room API, not in anything watcher was ever
// told, not in what m is told of itself. It returns what was refused, and how
// many times watcher was told of m.
func (l *live) keepsItsMarks(ctx context.Context, m marked, watcher *markConn, barrier func() error) (refused []string, told int, err error) {
	if err := waitFor("the watcher to be told about "+m.identity, 15*time.Second, func() (bool, string) {
		return watcher.count(m.identity) > 0, "not told yet"
	}); err != nil {
		return nil, 0, err
	}
	v0 := watcher.maxVersion(m.identity)
	for i, ch := range ownMarkChanges {
		id := uint32(100 + i) // #nosec G115 -- a handful of changes
		ch.req.requestID = id
		if err := m.conn.send(ctx, ch.req.signal()); err != nil {
			return nil, 0, err
		}
		var rr requestResponse
		if err := waitFor(m.identity+": LiveKit's answer to changing "+ch.what, 10*time.Second, func() (bool, string) {
			r, ok := m.conn.response(id)
			rr = r
			return ok, "no answer yet"
		}); err != nil {
			return nil, 0, err
		}
		if rr.reason != reasonNotAllowed {
			return nil, 0, fmt.Errorf("%s changing %s: LiveKit answered reason %d %q, want %d (NOT_ALLOWED)", m.identity, ch.what, rr.reason, rr.message, reasonNotAllowed)
		}
		refused = append(refused, ch.what)
	}
	if err := barrier(); err != nil {
		return nil, 0, fmt.Errorf("the barrier: %w", err)
	}
	if err := waitFor("the watcher to be told of the barrier", 15*time.Second, func() (bool, string) {
		return len(watcher.toldSince(m.identity, v0)) > 0, fmt.Sprintf("latest version %d, was %d", watcher.maxVersion(m.identity), v0)
	}); err != nil {
		return nil, 0, err
	}
	// Nothing changed, by every account.
	api, _, err := l.lkParticipant(m.room, m.identity)
	if err != nil {
		return nil, 0, err
	}
	if api.Name != m.name || !sameAttrs(api.Attributes, m.attributes) {
		return nil, 0, fmt.Errorf("%s after the refused changes: ListParticipants says name %q attributes %v, want %q %v", m.identity, api.Name, api.Attributes, m.name, m.attributes)
	}
	for _, seen := range watcher.toldSince(m.identity, 0) {
		if seen.Name != m.name || !sameAttrs(seen.Attributes, m.attributes) || seen.Metadata != m.metadata {
			return nil, 0, fmt.Errorf("%s after the refused changes: the watcher was told (version %d) name %q metadata-changed=%v attributes %v, want %q, the token's metadata, %v", m.identity, seen.Version, seen.Name, seen.Metadata != m.metadata, seen.Attributes, m.name, m.attributes)
		}
	}
	if self := m.conn.joined(); self.Name != m.name || !sameAttrs(self.Attributes, m.attributes) || self.Metadata != m.metadata {
		return nil, 0, fmt.Errorf("%s after the refused changes: it was told it is now %q with attributes %v", m.identity, self.Name, self.Attributes)
	}
	return refused, watcher.count(m.identity), nil
}

// connectAsks are the ways a client can ask for marks of its own while it
// connects: attributes in the query of the older path, and attributes or
// metadata in the JoinRequest of the newer one.
var connectAsks = []struct {
	what, path string
	query      func() url.Values
}{
	{"attributes on /rtc", "/rtc/validate", func() url.Values {
		return url.Values{"attributes": {base64.URLEncoding.EncodeToString([]byte(`{"conch.kind":"human"}`))}}
	}},
	{"attributes on /rtc/v1", "/rtc/v1/validate", func() url.Values {
		return joinRequest(pbBytes(4, append(pbBytes(1, []byte("conch.kind")), pbBytes(2, []byte("human"))...)))
	}},
	{"metadata on /rtc/v1", "/rtc/v1/validate", func() url.Values { return joinRequest(pbBytes(3, []byte("forged"))) }},
}

// joinRequest is the query of /rtc/v1 with body as its JoinRequest, wrapped
// (WrappedJoinRequest, not compressed).
func joinRequest(body []byte) url.Values {
	return url.Values{"join_request": {base64.URLEncoding.EncodeToString(pbBytes(2, body))}}
}

// ownMarksAtConnect asks LiveKit whether the holder of token may connect with
// each of connectAsks, and wants the status want. The same request without the
// marks is always admitted, so a refusal is one of the marks.
func (l *live) ownMarksAtConnect(ctx context.Context, token string, want int) error {
	ask := func(path string, q url.Values) (int, string, error) {
		q.Set("access_token", token)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.srv.APIURL+path+"?"+q.Encode(), nil)
		if err != nil {
			return 0, "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return resp.StatusCode, strings.TrimSpace(string(body)), err
	}
	for _, a := range connectAsks {
		plain := url.Values{}
		if a.path == "/rtc/v1/validate" {
			plain = joinRequest(nil)
		}
		for _, r := range []struct {
			what  string
			query url.Values
			want  int
		}{{"nothing of its own on " + a.path, plain, http.StatusOK}, {a.what, a.query(), want}} {
			got, body, err := ask(a.path, r.query)
			if err != nil {
				return err
			}
			if got != r.want {
				return fmt.Errorf("asking to connect with %s: HTTP %d %s, want %d", r.what, got, body, r.want)
			}
		}
	}
	return nil
}

// ---- KA3: one connection per identity

func (l *live) ka3(ctx context.Context, lk *livekit.Client) (string, error) {
	room, err := l.kaRoom(ctx, lk)
	if err != nil {
		return "", err
	}
	p := livekit.JoinParams{Identity: "ka3-agent", Room: room, CanPublish: true, Name: kaName, Attributes: kaAttrs("903")}
	tok1, err := l.kaToken(lk, p)
	if err != nil {
		return "", err
	}
	tok2, err := l.kaToken(lk, p)
	if err != nil {
		return "", err
	}
	first, err := l.kaDial(ctx, "the first connection", tok1)
	if err != nil {
		return "", err
	}
	defer first.Close()
	second, leave, replacedIn, err := l.replaces(room, p.Identity, first, func() (*markConn, error) {
		return l.kaDial(ctx, "the second connection", tok2)
	})
	if err != nil {
		return "", err
	}
	defer second.Close()
	return fmt.Sprintf("a second connection for the same identity was admitted; the first was sent leave reason DUPLICATE_IDENTITY (action %d) and closed within %s, and ListParticipants lists exactly one participant for the identity, the second (new SID)", leave.action, replacedIn.Round(time.Millisecond)), nil
}

// replaces requires that a second connection of identity, made by connect,
// takes the place of first: first is told to leave (DUPLICATE_IDENTITY) and
// closed, and LiveKit lists the second alone. The caller closes both.
func (l *live) replaces(room, identity string, first *markConn, connect func() (*markConn, error)) (second *markConn, leave leaveInfo, took time.Duration, err error) {
	listed := func(what, sid string) error {
		return waitFor("the room API to list only "+what, 15*time.Second, func() (bool, string) {
			got, n, err := l.lkParticipant(room, identity)
			if err != nil {
				return false, err.Error()
			}
			return n == 1 && got.SID == sid, fmt.Sprintf("%d listed", n)
		})
	}
	firstSID := first.joined().SID
	if err := listed("the first connection", firstSID); err != nil {
		return nil, leave, 0, err
	}
	start := time.Now()
	if second, err = connect(); err != nil {
		return nil, leave, 0, err
	}
	defer func() {
		if err != nil {
			second.Close()
			second = nil
		}
	}()
	secondSID := second.joined().SID
	if secondSID == firstSID {
		return second, leave, 0, errors.New("the second connection was given the first one's participant SID")
	}
	if err = waitFor("the first connection to be told to leave and closed", 15*time.Second, func() (bool, string) {
		lv, told := first.left()
		leave = lv
		return told && first.Closed(), fmt.Sprintf("told=%v closed=%v", told, first.Closed())
	}); err != nil {
		return second, leave, 0, err
	}
	took = time.Since(start)
	if leave.reason != disconnectDuplicateIdentity {
		return second, leave, took, fmt.Errorf("the first connection was told to leave with reason %d, want %d (DUPLICATE_IDENTITY)", leave.reason, disconnectDuplicateIdentity)
	}
	if err = listed("the second connection", secondSID); err != nil {
		return second, leave, took, err
	}
	if second.Closed() {
		err = errors.New("the second connection was closed too")
	}
	return second, leave, took, err
}

// ---- KA4: LiveKit's own tokens, and rotation

func (l *live) ka4(ctx context.Context, lk *livekit.Client) (string, error) {
	h, d := l.h, l.d

	// (a) Lifetime and content, on a marked token of conchd's signing, in a
	// room of this scenario's own: the token sent on connect and the one sent
	// with each UpdateParticipant.
	room, err := l.kaRoom(ctx, lk)
	if err != nil {
		return "", err
	}
	attrs := kaAttrs("904")
	tok, err := l.kaToken(lk, livekit.JoinParams{Identity: "ka4-agent", Room: room, CanPublish: true, Metadata: "ka-owner-marker", Name: kaName, Attributes: attrs})
	if err != nil {
		return "", err
	}
	conn, err := l.kaDial(ctx, "the agent", tok)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := waitFor("LiveKit's token on connect", 30*time.Second, func() (bool, string) {
		return len(conn.refreshes()) >= 1, "none yet"
	}); err != nil {
		return "", err
	}
	for i, canPublish := range []bool{false, true} {
		before := len(conn.refreshes())
		if err := updatePermission(ctx, lk, room, "ka4-agent", canPublish); err != nil {
			return "", err
		}
		if err := waitFor(fmt.Sprintf("LiveKit's token after UpdateParticipant %d", i+1), 30*time.Second, func() (bool, string) {
			return len(conn.refreshes()) > before, fmt.Sprintf("%d tokens", len(conn.refreshes()))
		}); err != nil {
			return "", err
		}
	}
	var lifetimes []string
	var minLife, maxLife time.Duration
	for i, r := range conn.refreshes() {
		cl, err := decodeLKClaims(r.token)
		if err != nil {
			return "", fmt.Errorf("LiveKit's token %d: %w", i, err)
		}
		if err := cl.verify(r.token, l.srv.Secret); err != nil {
			return "", fmt.Errorf("LiveKit's token %d: %w", i, err)
		}
		life := time.Duration(cl.Exp-cl.Nbf) * time.Second
		left := time.Unix(cl.Exp, 0).Sub(r.at).Round(time.Second)
		if i == 0 || life < minLife {
			minLife = life
		}
		if life > maxLife {
			maxLife = life
		}
		lifetimes = append(lifetimes, fmt.Sprintf("%s (exp %s after receipt)", life, left))
		if cl.Sub != "ka4-agent" || cl.Video["room"] != room {
			return "", fmt.Errorf("LiveKit's token %d is for %q in another room", i, cl.Sub)
		}
		if cl.Name != kaName || !sameAttrs(cl.Attributes, attrs) || cl.Metadata != "ka-owner-marker" {
			return "", fmt.Errorf("LiveKit's token %d carries name %q attributes %v metadata-set=%v; a reconnect on it would lose the marks", i, cl.Name, cl.Attributes, cl.Metadata != "")
		}
		if v, set := cl.Video["canUpdateOwnMetadata"]; set && v != false {
			return "", fmt.Errorf("LiveKit's token %d grants canUpdateOwnMetadata=%v", i, v)
		}
	}
	// A reconnect on LiveKit's last token keeps the marks.
	last := conn.refreshes()[len(conn.refreshes())-1].token
	rejoin, err := l.kaDial(ctx, "the agent rejoining on LiveKit's token", last)
	if err != nil {
		return "", err
	}
	rself := rejoin.joined()
	rejoin.Close()
	if rself.Name != kaName || !sameAttrs(rself.Attributes, attrs) {
		return "", fmt.Errorf("rejoined on LiveKit's token as %q with attributes %v: the marks were lost", rself.Name, rself.Attributes)
	}

	// (b) Rotation, by conchd. Two members connect; LiveKit sends each a
	// token on connect and one with each UpdateParticipant. One is removed
	// from the channel, which rotates the room. Every one of those tokens is
	// then tried, with the new room live.
	const ch = "ka4-rotation"
	chID, err := d.createChannel(ch)
	if err != nil {
		return "", err
	}
	stay, err := h.newPersonWith(d, "ka4-stay", personOpts{noCLI: true}, ch)
	if err != nil {
		return "", err
	}
	goner, err := h.newPersonWith(d, "ka4-go", personOpts{noCLI: true}, ch)
	if err != nil {
		return "", err
	}
	var all []heldTokens
	var oldRoom string
	for _, p := range []*person{stay, goner} {
		s, err := h.session(p, ch)
		if err != nil {
			return "", err
		}
		g := s.Rooms[0]
		oldRoom = g.Room
		c, err := l.kaDial(ctx, p.name, g.Token)
		if err != nil {
			return "", err
		}
		defer c.Close()
		if err := waitFor(p.name+": LiveKit's token on connect", 30*time.Second, func() (bool, string) {
			return len(c.refreshes()) >= 1, "none yet"
		}); err != nil {
			return "", err
		}
		// A pass of conchd's may write the second permission first: it gives
		// somebody nobody muted their microphone back (issue #3607). LiveKit
		// then sends the token for conchd's write and none for the one here,
		// so the tokens are counted from before the first.
		before := len(c.refreshes())
		for i, canPublish := range []bool{!g.CanPublish, g.CanPublish} {
			if err := updatePermission(ctx, lk, g.Room, identity(p.id), canPublish); err != nil {
				return "", fmt.Errorf("%s: %w", p.name, err)
			}
			if err := waitFor(p.name+": LiveKit's token after UpdateParticipant", 30*time.Second, func() (bool, string) {
				return len(c.refreshes()) > before+i, fmt.Sprintf("%d tokens", len(c.refreshes()))
			}); err != nil {
				return "", err
			}
		}
		hd := heldTokens{who: p.name}
		for _, r := range c.refreshes() {
			hd.tokens = append(hd.tokens, r.token)
		}
		all = append(all, hd)
	}
	// Control: before the rotation, each of LiveKit's tokens admits.
	n, err := l.tokensAdmitted(ctx, all)
	if err != nil {
		return "", err
	}
	before, err := l.rotations()
	if err != nil {
		return "", err
	}
	if err := d.operator.call(http.MethodDelete, fmt.Sprintf("/v1/channels/%s/members/%d", ch, goner.id), nil, nil); err != nil {
		return "", fmt.Errorf("remove ka4-go: %w", err)
	}
	if err := l.expectRotation("ka4-go's removal", before, fmt.Sprintf("channel:%d", chID), store.VoiceRotateMemberRemoved, 30*time.Second); err != nil {
		return "", err
	}
	// The new room, live: the remaining member joins it on a new session.
	s, err := h.session(stay, ch)
	if err != nil {
		return "", err
	}
	newRoom := s.Rooms[0].Room
	if newRoom == oldRoom {
		return "", errors.New("the remaining member was given the old room after the rotation")
	}
	inNew, err := l.kaDial(ctx, "ka4-stay in the new room", s.Rooms[0].Token)
	if err != nil {
		return "", err
	}
	defer inNew.Close()
	refused, err := l.tokensRefused(ctx, all, newRoom, inNew)
	if err != nil {
		return "", err
	}
	var answers []string
	for a, k := range refused {
		answers = append(answers, fmt.Sprintf("%d× %s", k, a))
	}
	return fmt.Sprintf("LiveKit's own tokens live %s to %s (exp−nbf) [%s], are HS256 under the API secret, and carry the join token's name, attributes and metadata (a rejoin on one keeps the marks); rotation: %d tokens of LiveKit's (two members: on connect and after each of two UpdateParticipant calls) each admitted before the rotation and each refused after it, with the new room live: %s; the new room lists only the new connection",
		minLife, maxLife, strings.Join(lifetimes, ", "), n, strings.Join(answers, "; ")), nil
}

// heldTokens is the tokens somebody held for a room.
type heldTokens struct {
	who    string
	tokens []string
}

// tokensAdmitted requires that each token admits its holder to its room now,
// and returns how many there are: the control for tokensRefused.
func (l *live) tokensAdmitted(ctx context.Context, all []heldTokens) (int, error) {
	n := 0
	for _, hd := range all {
		for i, t := range hd.tokens {
			c, status, body, err := dialMarks(ctx, l.srv.WSURL, t, l.h)
			if err != nil {
				return n, fmt.Errorf("control: %s's token %d before the rotation: HTTP %d %s", hd.who, i, status, l.h.redact(body))
			}
			c.Close()
			n++
		}
	}
	return n, nil
}

// tokensRefused requires that no token admits anybody after a rotation, that
// none names newRoom, and that newRoom, which is live, lists inNew and nobody
// else. It returns LiveKit's answers, counted.
func (l *live) tokensRefused(ctx context.Context, all []heldTokens, newRoom string, inNew *markConn) (map[string]int, error) {
	refused := map[string]int{}
	for _, hd := range all {
		for i, t := range hd.tokens {
			cl, err := decodeLKClaims(t)
			if err != nil {
				return nil, err
			}
			if cl.Video["room"] == newRoom {
				return nil, fmt.Errorf("%s's token %d names the new room", hd.who, i)
			}
			c, status, body, err := dialMarks(ctx, l.srv.WSURL, t, l.h)
			if err == nil {
				self := c.joined()
				c.Close()
				return nil, fmt.Errorf("%s's token %d was admitted after the rotation (as %q)", hd.who, i, self.Identity)
			}
			refused[fmt.Sprintf("HTTP %d %q", status, l.h.redact(body))]++
		}
	}
	parts, err := l.adm.ListParticipants(ctx, newRoom)
	if err != nil {
		return nil, err
	}
	if len(parts) != 1 || parts[0].SID != inNew.joined().SID {
		return nil, fmt.Errorf("the new room lists %d participants, want exactly the new connection", len(parts))
	}
	return refused, nil
}

// ------------------------------------------- LiveKit's claims, decoded

type lkClaims struct {
	Iss        string            `json:"iss"`
	Sub        string            `json:"sub"`
	Nbf        int64             `json:"nbf"`
	Exp        int64             `json:"exp"`
	Name       string            `json:"name"`
	Metadata   string            `json:"metadata"`
	Attributes map[string]string `json:"attributes"`
	Video      map[string]any    `json:"video"`
}

// decodeLKClaims reads a token's claims without verifying it.
func decodeLKClaims(token string) (lkClaims, error) {
	var cl lkClaims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return cl, errors.New("not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return cl, errors.New("claims are not base64url")
	}
	if err := json.Unmarshal(raw, &cl); err != nil {
		return cl, errors.New("claims are not JSON")
	}
	return cl, nil
}

// verify checks the HS256 signature with secret.
func (cl lkClaims) verify(token, secret string) error {
	parts := strings.Split(token, ".")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), []byte(parts[2])) {
		return errors.New("signature does not verify under the API secret")
	}
	return nil
}

// signControlToken signs KA2's control: the marks, and canUpdateOwnMetadata
// true, which conchd never grants. It is signed here, not by conchd.
func signControlToken(key, secret, identity, room string, attrs map[string]string) (string, error) {
	now := time.Now()
	body, err := json.Marshal(map[string]any{
		"iss": key, "sub": identity, "nbf": now.Add(-5 * time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
		"name": kaName, "attributes": attrs, "metadata": "ka-owner-marker",
		"video": map[string]any{
			"roomJoin": true, "room": room, "canSubscribe": true, "canPublish": false, "canPublishData": false,
			"canUpdateOwnMetadata": true,
		},
	})
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signing))
	return signing + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// --------------------------------------- signalling, read and written

// markProtocol is the signalling protocol version markConn announces.
const markProtocol = "9"

// LiveKit's signalling numbers (livekit_rtc.proto, livekit_models.proto).
const (
	reasonNotAllowed            = 2 // RequestResponse.Reason NOT_ALLOWED
	disconnectDuplicateIdentity = 2 // DisconnectReason DUPLICATE_IDENTITY
)

type participantInfo struct {
	SID, Identity, Name, Metadata string
	Attributes                    map[string]string
	State, Version                uint32
}

type requestResponse struct {
	reason  uint64
	message string
}

type leaveInfo struct{ reason, action uint64 }

type refresh struct {
	token string
	at    time.Time
}

// markConn is a signalling-only participant that decodes what LiveKit tells
// it about participants, its answers to requests, a leave, and the tokens
// LiveKit sends it, and can send an update of its own metadata. It pings, so
// that LiveKit keeps it for as long as a row needs.
type markConn struct {
	c      *websocket.Conn
	cancel context.CancelFunc
	done   chan struct{}
	h      *harness

	mu        sync.Mutex
	self      participantInfo
	others    map[string][]participantInfo
	responses map[uint32]requestResponse
	leave     *leaveInfo
	tokens    []refresh
}

func dialMarks(ctx context.Context, wsBase, token string, h *harness) (*markConn, int, string, error) {
	q := url.Values{"access_token": {token}, "protocol": {markProtocol}, "auto_subscribe": {"0"}}
	cctx, cancel := context.WithCancel(context.Background())
	c, resp, err := websocket.Dial(ctx, wsBase+"/rtc?"+q.Encode(), nil)
	if err != nil {
		cancel()
		status, body := 0, ""
		if resp != nil {
			status = resp.StatusCode
			if resp.Body != nil {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
				_ = resp.Body.Close()
				body = strings.TrimSpace(string(b))
			}
		}
		return nil, status, body, errors.New("signalling join refused")
	}
	c.SetReadLimit(1 << 20)
	m := &markConn{c: c, cancel: cancel, done: make(chan struct{}), h: h, others: map[string][]participantInfo{}, responses: map[uint32]requestResponse{}}
	go m.readLoop(cctx)
	go m.pingLoop(cctx)
	return m, http.StatusSwitchingProtocols, "", nil
}

func (m *markConn) readLoop(ctx context.Context) {
	defer close(m.done)
	for {
		_, data, err := m.c.Read(ctx)
		if err != nil {
			return
		}
		m.handle(data)
	}
}

func (m *markConn) pingLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.done:
			return
		case <-t.C:
			// SignalRequest.ping (14), the deprecated int64 form every
			// server version answers.
			_ = m.send(ctx, pbVarint(14, uint64(time.Now().UnixMilli())))
		}
	}
}

func (m *markConn) send(ctx context.Context, frame []byte) error {
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.c.Write(wctx, websocket.MessageBinary, frame)
}

// handle decodes one SignalResponse.
func (m *markConn) handle(data []byte) {
	fields, err := pbFields(data)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range fields {
		switch f.num {
		case 1: // join: JoinResponse
			jf, _ := pbFields(f.bytes)
			for _, j := range jf {
				switch j.num {
				case 2: // participant
					m.self = decodeParticipant(j.bytes)
				case 3: // other_participants
					p := decodeParticipant(j.bytes)
					m.others[p.Identity] = append(m.others[p.Identity], p)
				}
			}
		case 5: // update: ParticipantUpdate
			uf, _ := pbFields(f.bytes)
			for _, u := range uf {
				if u.num == 1 {
					p := decodeParticipant(u.bytes)
					if p.SID == m.self.SID {
						m.self = p
						continue
					}
					m.others[p.Identity] = append(m.others[p.Identity], p)
				}
			}
		case 8: // leave: LeaveRequest
			lf, _ := pbFields(f.bytes)
			lv := leaveInfo{}
			for _, x := range lf {
				switch x.num {
				case 2:
					lv.reason = x.varint
				case 3:
					lv.action = x.varint
				}
			}
			m.leave = &lv
		case 16: // refresh_token
			tok := string(f.bytes)
			m.h.secret("a LiveKit-issued token", tok)
			m.tokens = append(m.tokens, refresh{token: tok, at: time.Now()})
		case 22: // request_response: RequestResponse
			rf, _ := pbFields(f.bytes)
			var id uint32
			var rr requestResponse
			for _, x := range rf {
				switch x.num {
				case 1:
					id = pbUint32(x.varint)
				case 2:
					rr.reason = x.varint
				case 3:
					rr.message = string(x.bytes)
				}
			}
			m.responses[id] = rr
		}
	}
}

func decodeParticipant(b []byte) participantInfo {
	var p participantInfo
	fields, _ := pbFields(b)
	for _, f := range fields {
		switch f.num {
		case 1:
			p.SID = string(f.bytes)
		case 2:
			p.Identity = string(f.bytes)
		case 3:
			p.State = pbUint32(f.varint)
		case 5:
			p.Metadata = string(f.bytes)
		case 9:
			p.Name = string(f.bytes)
		case 10:
			p.Version = pbUint32(f.varint)
		case 15: // map<string, string> entry
			ef, _ := pbFields(f.bytes)
			var k, v string
			for _, e := range ef {
				switch e.num {
				case 1:
					k = string(e.bytes)
				case 2:
					v = string(e.bytes)
				}
			}
			if p.Attributes == nil {
				p.Attributes = map[string]string{}
			}
			p.Attributes[k] = v
		}
	}
	return p
}

// joined is what LiveKit last told this connection about itself: its join
// response, then any update. Identity is empty until the join response.
func (m *markConn) joined() participantInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.self
}

// latest is the last thing LiveKit told this connection about identity.
func (m *markConn) latest(identity string) (participantInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := m.others[identity]
	if len(seen) == 0 {
		return participantInfo{}, false
	}
	return seen[len(seen)-1], true
}

// toldSince is everything this connection was told about identity with a
// participant version above after.
func (m *markConn) toldSince(identity string, after uint32) []participantInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []participantInfo
	for _, p := range m.others[identity] {
		if p.Version > after {
			out = append(out, p)
		}
	}
	return out
}

// maxVersion is the highest participant version this connection was told of
// for identity.
func (m *markConn) maxVersion(identity string) uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var v uint32
	for _, p := range m.others[identity] {
		v = max(v, p.Version)
	}
	return v
}

func (m *markConn) count(identity string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.others[identity])
}

func (m *markConn) response(id uint32) (requestResponse, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.responses[id]
	return r, ok
}

func (m *markConn) left() (leaveInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leave == nil {
		return leaveInfo{}, false
	}
	return *m.leave, true
}

func (m *markConn) refreshes() []refresh {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]refresh(nil), m.tokens...)
}

func (m *markConn) Closed() bool {
	select {
	case <-m.done:
		return true
	default:
		return false
	}
}

func (m *markConn) Close() {
	m.cancel()
	_ = m.c.CloseNow()
	<-m.done
}

// metadataUpdate is SignalRequest.update_metadata (15):
// UpdateParticipantMetadata{metadata 1, name 2, attributes 3, request_id 4}.
type metadataUpdate struct {
	metadata, name string
	attributes     map[string]string
	requestID      uint32
}

func (u metadataUpdate) signal() []byte {
	var body []byte
	if u.metadata != "" {
		body = append(body, pbBytes(1, []byte(u.metadata))...)
	}
	if u.name != "" {
		body = append(body, pbBytes(2, []byte(u.name))...)
	}
	for k, v := range u.attributes {
		entry := append(pbBytes(1, []byte(k)), pbBytes(2, []byte(v))...)
		body = append(body, pbBytes(3, entry)...)
	}
	body = append(body, pbVarint(4, uint64(u.requestID))...)
	return pbBytes(15, body)
}

// ------------------------------------------------ protobuf, by hand

type pbField struct {
	num    uint64
	varint uint64
	bytes  []byte
}

func pbAppendUvarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pbVarint(num, v uint64) []byte {
	return pbAppendUvarint(pbAppendUvarint(nil, num<<3), v)
}

func pbBytes(num uint64, v []byte) []byte {
	b := pbAppendUvarint(nil, num<<3|2)
	b = pbAppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}

// pbUint32 is a uint32 field's varint; a value too large for one (never
// sent by LiveKit) reads as the largest.
func pbUint32(v uint64) uint32 {
	if v > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

func pbReadUvarint(b []byte) (uint64, int, error) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i] < 0x80 {
			return v, i + 1, nil
		}
	}
	return 0, 0, errors.New("bad varint")
}

// pbFields splits one message into its fields. Only the wire types LiveKit's
// signalling uses are read; anything else ends the message with an error.
func pbFields(b []byte) ([]pbField, error) {
	var out []pbField
	for len(b) > 0 {
		key, n, err := pbReadUvarint(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		f := pbField{num: key >> 3}
		switch key & 7 {
		case 0:
			v, n, err := pbReadUvarint(b)
			if err != nil {
				return out, err
			}
			f.varint, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return out, errors.New("short fixed64")
			}
			b = b[8:]
		case 2:
			size, n, err := pbReadUvarint(b)
			if err != nil || size > uint64(len(b)-n) { // #nosec G115 -- n <= len(b): pbReadUvarint read n bytes of b
				return out, errors.New("bad length")
			}
			end := n + int(size) // #nosec G115 -- size <= len(b)-n, checked above
			f.bytes, b = b[n:end], b[end:]
		case 5:
			if len(b) < 4 {
				return out, errors.New("short fixed32")
			}
			b = b[4:]
		default:
			return out, fmt.Errorf("wire type %d", key&7)
		}
		out = append(out, f)
	}
	return out, nil
}
