package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The private call routes (issue #2030, ADR-017). A call attempt belongs to
// the two people of a direct-message conversation and to nobody else, and
// every route here answers about the caller's own attempts alone:
//
//   - a conversation id or a call id the caller has no part in, and one that
//     was never issued, are the same 404 (dm_not_found, call_not_found), with
//     one fixed body; a call id never says whether the attempt exists;
//   - the snapshot of the caller's current call is the caller's own: with no
//     call of hers, it is empty;
//   - every route is in selfMadeCredentialRoutes, so the operator-made
//     prober (ola: her credential was made on her behalf, which is what
//     act-as is) is refused 403 own_sign_in_required before anything is
//     looked up. That refusal is the end-to-end proof that an act-as
//     credential does not reach a person's calls; it stays an expectation of
//     the row.
//
// The media row names A's accepted attempt and compares its refusal with the
// answer for a never-issued id. The other lookup rows use never-issued ids.

var (
	dmNotFound   = answer{http.StatusNotFound, schema.ErrorCodeDMNotFound}
	callNotFound = answer{http.StatusNotFound, schema.ErrorCodeCallNotFound}
)

// neverIssuedConversation and neverIssuedCall are ids nobody was given: a
// conversation id past any in use and a well-formed call id of the right
// shape (schema.MinPrivateCallIDBytes characters of base64url).
const (
	neverIssuedConversation = 987654321
	neverIssuedCall         = "never-issued-call-0123"
)

func callsOfConversation() string {
	return "/v1/dms/" + strconv.Itoa(neverIssuedConversation) + "/calls"
}

func (w *world) acceptCallA() error {
	ann, abe := w.a.people[0], w.a.people[1]
	var invite schema.PrivateCallResponseV1
	path := fmt.Sprintf("/v1/dms/%d/calls", w.a.dmID)
	if err := ann.api.call(http.MethodPost, path, schema.InvitePrivateCallRequestV1{ActionID: "isolation-invite"}, &invite); err != nil {
		return err
	}
	var accepted schema.PrivateCallResponseV1
	path = "/v1/calls/" + invite.Call.ID + "/accept"
	action := schema.PrivateCallActionRequestV1{ActionID: "isolation-accept", Revision: invite.Call.Revision}
	if err := abe.api.call(http.MethodPost, path, action, &accepted); err != nil {
		return err
	}
	if accepted.Call.ID != invite.Call.ID || accepted.Call.State != schema.PrivateCallStateAccepted {
		return fmt.Errorf("accept did not return A's accepted call")
	}
	if err := accepted.Call.Validate(); err != nil {
		return err
	}
	w.a.callID = accepted.Call.ID
	w.marks.str("A's call attempt", w.a.callID)
	return nil
}

// ringOutA starts a ring nobody answers (issue #2240): amy calls abe in a
// conversation of their own, so the ring runs out while the run goes on and
// does not add its 40 s. Its attempt id and the conversation are markers:
// the missed-call entry is abe's alone, and no body B is given may hold
// either. Both people want notifications, so the feed would give the entry
// to whichever of them it wrongly reached.
func (w *world) ringOutA() error {
	abe, amy := w.a.people[1], w.a.people[2]
	for _, m := range []*member{abe, amy} {
		if err := m.api.call(http.MethodPut, "/v1/notifications/preferences", allPreferences, nil); err != nil {
			return err
		}
	}
	var dm schema.OpenDMResponseV1
	if err := amy.api.call(http.MethodPost, "/v1/dms", schema.OpenDMRequestV1{PeerID: abe.id}, &dm); err != nil {
		return fmt.Errorf("amy opens a conversation with abe: %w", err)
	}
	w.a.missedDMID = dm.Conversation.ID
	w.marks.id("conversation", "amy's conversation with abe", w.a.missedDMID)
	var invite schema.PrivateCallResponseV1
	path := fmt.Sprintf("/v1/dms/%d/calls", w.a.missedDMID)
	if err := amy.api.call(http.MethodPost, path, schema.InvitePrivateCallRequestV1{ActionID: "isolation-ring-out"}, &invite); err != nil {
		return err
	}
	if invite.Call.State != schema.PrivateCallStateRinging {
		return fmt.Errorf("amy's call to abe is %s, want ringing", invite.Call.State)
	}
	w.a.missedCallID = invite.Call.ID
	w.marks.str("A's missed call attempt", w.a.missedCallID)
	w.a.missedCallEnds = time.Now().Add((schema.PrivateCallRingSeconds + 1) * time.Second)
	return w.checkRingHiddenFromB()
}

// ringWakeReads are the reads a push wake makes a phone do with nobody at it
// (wakeReadRoutes, internal/server/auth.go): a ring's wake and its
// end-of-ringing wake (issue #2867) lead only here.
var ringWakeReads = []string{"/v1/calls/current", "/v1/notifications/pending", "/v2/notifications/pending"}

// checkRingHiddenFromB makes each of B's people do what a ring's wake makes a
// phone do while amy's call to abe still rings: the wake goes to abe's own
// registrations alone, and a B person who woke anyway finds no call of hers
// and nothing of A's, the attempt id and the conversation included.
func (w *world) checkRingHiddenFromB() error {
	for _, m := range w.b.people {
		for _, path := range ringWakeReads {
			status, body, err := m.api.do(http.MethodGet, path, nil)
			if err != nil {
				return err
			}
			if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
				return fmt.Errorf("%s's %s while A's call rings holds %v", m.name, path, leaks)
			}
			if status == http.StatusForbidden && path == "/v1/calls/current" {
				// ola's credential was made on her behalf (act-as): the call
				// routes refuse it before anything is looked up.
				if err := checkRefusal(result{status: status, body: body}, personNotOwn, asked{}); err != nil {
					return fmt.Errorf("%s's %s while A's call rings: %w", m.name, path, err)
				}
				continue
			}
			if status != http.StatusOK {
				return fmt.Errorf("%s's %s while A's call rings: %d", m.name, path, status)
			}
			if path == "/v1/calls/current" {
				if err := checkNoCurrentCall(w, m.api, body); err != nil {
					return fmt.Errorf("%s while A's call rings: %w", m.name, err)
				}
			}
		}
	}
	return nil
}

// checkMissedCallA waits for amy's ring to run out, then requires one entry
// for it in abe's pending feed and none in amy's. abe asking for his current
// call settles the ring at once, as the sweep would. It runs before A goes
// into voice (amy is in A's room), before the matrix, whose pending-feed row
// (checkPendingFeedV2OfB) then has a real missed call to keep from B, and
// before acceptCallA, which rings abe.
func (w *world) checkMissedCallA() error {
	abe, amy := w.a.people[1], w.a.people[2]
	time.Sleep(time.Until(w.a.missedCallEnds))
	missedIn := func(m *member) ([]schema.MissedCallNotificationV1, error) {
		var out []schema.MissedCallNotificationV1
		after := ""
		for range 10 {
			path := "/v2/notifications/pending"
			if after != "" {
				path += "?after=" + url.QueryEscape(after)
			}
			var page schema.ListPendingNotificationsResponseV2
			if err := m.api.call(http.MethodGet, path, nil, &page); err != nil {
				return nil, err
			}
			if err := page.Validate(); err != nil {
				return nil, fmt.Errorf("%s's pending feed: %w", m.name, err)
			}
			out = append(out, page.MissedCalls...)
			if !page.More {
				return out, nil
			}
			after = page.Cursor
		}
		return nil, fmt.Errorf("%s's pending feed did not end in ten pages", m.name)
	}
	var got []schema.MissedCallNotificationV1
	if err := waitFor("abe's missed call from amy", 30*time.Second, func() (bool, string) {
		var snap schema.PrivateCallSnapshotV1
		if err := abe.api.call(http.MethodGet, "/v1/calls/current", nil, &snap); err != nil {
			return false, err.Error()
		}
		var err error
		if got, err = missedIn(abe); err != nil {
			return false, err.Error()
		}
		return len(got) > 0, fmt.Sprintf("%d missed calls", len(got))
	}); err != nil {
		return err
	}
	if len(got) != 1 || got[0].CallID != w.a.missedCallID || got[0].ConversationID != w.a.missedDMID ||
		got[0].CallerID != amy.id || got[0].CallerName != amy.name {
		return fmt.Errorf("abe's missed calls are %+v, want amy's one ring", got)
	}
	mine, err := missedIn(amy)
	if err != nil {
		return err
	}
	if len(mine) != 0 {
		return fmt.Errorf("the caller's pending feed holds %d missed calls", len(mine))
	}
	return nil
}

// ownCallHistory reads Ann's call history with m's self-made credential.
func (w *world) ownCallHistory(m *member) ([]byte, error) {
	path := fmt.Sprintf("/v1/dms/%d/calls", w.a.dmID)
	status, body, err := m.api.do(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%s reads Ann's call history: %d %s", m.name, status, body)
	}
	var history schema.ListPrivateCallsResponseV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&history); err != nil {
		return nil, err
	}
	if err := history.Validate(); err != nil {
		return nil, err
	}
	return body, nil
}

// checkCallParticipantRefused runs every call route with m's credential and
// requires the stated refusal, including the caller-only current-call route.
func (w *world) checkCallParticipantRefused(m *member, want answer) error {
	prober := w.prober
	defer func() { w.prober = prober }()
	rows := callMatrixRows()
	for i := range rows {
		rows[i].own, rows[i].withoutPassword, rows[i].want = false, answer{}, want
	}
	_, err := w.runMatrix(m, rows)
	return err
}

// checkNoCurrentCall is the snapshot row's own check: a valid snapshot with
// no call in it, since the prober has none.
func checkNoCurrentCall(_ *world, _ api, body []byte) error {
	var snap schema.PrivateCallSnapshotV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		return fmt.Errorf("the call snapshot does not decode: %w", err)
	}
	if err := snap.Validate(); err != nil {
		return err
	}
	if snap.Call != nil {
		return fmt.Errorf("the prober has no call, and her snapshot holds one")
	}
	return nil
}

// callMatrixRows are the rows for private calls and their media route.
func callMatrixRows() []row {
	action := schema.PrivateCallActionRequestV1{ActionID: "isolation-probe", Revision: 1}
	callAction := func(verb string) row {
		return row{route: "POST /v1/calls/{call}/" + verb, what: "acts (" + verb + ") on a call attempt she has no part in",
			want: callNotFound, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe {
				return post("/v1/calls/"+neverIssuedCall+"/"+verb, action)
			}}
	}
	return []row{
		{route: "POST /v1/dms/{conversation}/calls", what: "invites into a conversation she has no part in",
			want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe {
				return post(callsOfConversation(), schema.InvitePrivateCallRequestV1{ActionID: "isolation-probe"})
			}},
		{route: "GET /v1/dms/{conversation}/calls", what: "lists the calls of a conversation she has no part in",
			want: dmNotFound, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe { return get(callsOfConversation()) }},
		{route: "GET /v1/calls/current", what: "reads her own current call (none)", own: true, inspect: checkNoCurrentCall, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe { return get("/v1/calls/current") }},
		callAction("accept"), callAction("decline"), callAction("cancel"), callAction("hangup"),
		{route: "POST /v1/calls/{call}/session", what: "requests media for a call attempt she has no part in",
			want: callNotFound, withoutPassword: personNotOwn,
			pick: func(w *world) subject { return subject{kind: "call", name: w.a.callID} },
			probe: func(_ *world, s subject) probe {
				id := s.name
				if len(id) < schema.MinPrivateCallIDBytes {
					id = neverIssuedCall
				}
				return post("/v1/calls/"+id+"/session", nil)
			}},
	}
}
