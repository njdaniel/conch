package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The per-person events stream (issue #2040, epic #2013): a socket that
// carries frames addressed to the caller alone, and no channel. It names no
// channel and no principal, so B's member has nothing of A's to ask for: the
// rows are "own" rows, the same shape as the occupancy socket's. A success
// shows a person's own self-made credential opens it (bea's is one: she
// joined through an invite). The other prober, ola, was made by hand, and her
// credential came through POST /v1/principals/{id}/credentials, which the
// store records as made by another: the same request is refused to her, 403
// own_sign_in_required, with the bearer and with a ticket. That refusal is the
// end-to-end proof that a credential made on someone's behalf (the act-as
// kind) cannot open the stream; it stays an expectation of the row, not a
// property to loosen. The first frame is the stream's hello, which holds an
// instance id and nothing else. The second is the DM snapshot, checked for
// the caller's own conversations and scanned for A's markers. A separate
// live check keeps an outsider's stream open through a send between Ann and Abe.

// personPath is the person stream.
const personPath = "/v1/events/person/ws"

// personSock is the request that opens the person stream: it takes no
// channel, and its row checks the hello and the DM snapshot.
func personSock(ticket bool) probe {
	return probe{method: http.MethodGet, path: personPath, socket: true, ticket: ticket, frame: 2}
}

// checkPersonHello requires exactly the schema and this socket's instance ID.
// The random hex ID can match a six-character marker by chance, so check its
// format here and scan the DM snapshot and subsequent frames for markers.
func checkPersonHello(body []byte) error {
	var hello schema.PersonStreamHelloV1
	dec := json.NewDecoder(bytes.NewReader(body))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return fmt.Errorf("the person stream's hello must be a JSON object")
	}
	// Exactly two keys plus Validate requires each field once. The decoder's
	// struct mode accepts duplicate keys and case-insensitive field names.
	for range 2 {
		key, err := dec.Token()
		if err != nil {
			return fmt.Errorf("read person stream hello key: %w", err)
		}
		switch key {
		case "schema":
			err = dec.Decode(&hello.Schema)
		case "instance_id":
			err = dec.Decode(&hello.InstanceID)
		default:
			return fmt.Errorf("unexpected person stream hello field %q", key)
		}
		if err != nil {
			return fmt.Errorf("read person stream hello field %q: %w", key, err)
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return fmt.Errorf("the person stream's hello must hold only schema and instance_id")
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("the person stream's hello has trailing data")
	}
	return hello.Validate()
}

// personNotOwn is the refusal of a prober whose credential another made.
var personNotOwn = answer{http.StatusForbidden, schema.ErrorCodeOwnSignInRequired}

// personMatrixRows are the rows of the person stream.
func personMatrixRows() []row {
	return []row{
		{route: "GET /v1/events/person/ws", what: "opens her own person stream", own: true, inspect: checkDMSnapshot, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe { return personSock(false) }},
		{route: "GET /v1/events/person/ws", what: "opens her own person stream with a ticket", own: true, inspect: checkDMSnapshot, withoutPassword: personNotOwn,
			probe: func(*world, subject) probe { return personSock(true) }},
	}
}

func openPerson(m *member, ticket bool) (*feed, error) {
	f, refused, err := dialSocket(m.api, m.name+"'s person stream", personPath, url.Values{}, ticket)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, fmt.Errorf("%s's person stream was refused with %d", m.name, refused.status)
	}
	return f, nil
}

func (w *world) checkLiveDMIsolation(outsider *member) error {
	ann, abe := w.a.people[0], w.a.people[1]
	outside, err := openPerson(outsider, false)
	if err != nil {
		return err
	}
	defer outside.close()
	peer, err := openPerson(abe, false)
	if err != nil {
		return err
	}
	defer peer.close()
	for _, f := range []*feed{outside, peer} {
		if err := waitFor(f.what+" to send hello and snapshot", 10*time.Second, func() (bool, string) {
			frames := f.received()
			return len(frames) >= 2, fmt.Sprintf("%d frames", len(frames))
		}); err != nil {
			return err
		}
		frames := f.received()
		if err := checkPersonHello(frames[0]); err != nil {
			return fmt.Errorf("%s: %w", f.what, err)
		}
		var snapshot schema.DMSnapshotV1
		if err := json.Unmarshal(frames[1], &snapshot); err != nil {
			return fmt.Errorf("%s snapshot: %w", f.what, err)
		}
		if err := snapshot.Validate(); err != nil {
			return fmt.Errorf("%s snapshot: %w", f.what, err)
		}
	}

	body := w.aName("word-dm-live")
	w.marks.str("A's live direct message", body)
	var sent schema.PostDMMessageResponseV1
	if err := ann.api.call(http.MethodPost, dmMessagesPath(w.a.dmID), schema.PostDMMessageRequestV1{Body: body, ClientNonce: "isolation-live"}, &sent); err != nil {
		return fmt.Errorf("another DM from Ann to Abe: %w", err)
	}
	if err := sent.Validate(); err != nil {
		return fmt.Errorf("live direct message from Ann: %w", err)
	}
	if err := waitFor(peer.what+" to receive Ann's DM", 10*time.Second, func() (bool, string) {
		frames := peer.received()
		for _, frame := range frames[2:] {
			var msg schema.DMMessageV1
			if json.Unmarshal(frame, &msg) == nil && msg.Validate() == nil &&
				msg.ConversationID == w.a.dmID && msg.AuthorID == ann.id && msg.Revision == sent.Message.Revision && msg.Body == body {
				return true, ""
			}
		}
		return false, fmt.Sprintf("%d frames", len(frames))
	}); err != nil {
		return err
	}
	// Directory-visibility changes among A's pair, with A's call accepted, owe
	// the pair's streams a re-read of their call view (issue #2282). The
	// outsider's stream, open throughout, is owed nothing of the call: it
	// may only ever hold a snapshot with no call, and the leak scan below
	// still looks for the call's id in every frame.
	if err := w.changeCallVisibility(); err != nil {
		return err
	}
	// Once the participant has the live frame, give the outsider's reader
	// time to observe any stray delivery before checking its captured frames.
	select {
	case <-stopCtx.Done():
		return errInterrupted
	case <-time.After(time.Second):
	}
	if ended, _ := outside.ended(); ended {
		return fmt.Errorf("%s closed during the other pair's DM", outside.what)
	}
	// The hello already passed its shape check above.
	for i, frame := range outside.received()[1:] {
		if leaks := w.leaks(frame, asked{}); len(leaks) > 0 {
			return fmt.Errorf("%s frame %d holds %s", outside.what, i+2, strings.Join(leaks, "; "))
		}
	}
	return nil
}

// changeCallVisibility has the operator put A's two people into a scratch
// channel and take them out again: two changes of what each may know of the
// other, with A's call live.
func (w *world) changeCallVisibility() error {
	scratch := w.aName("call-visibility")
	w.marks.str("A's channel name", scratch)
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: scratch}, nil); err != nil {
		return fmt.Errorf("create the scratch channel: %w", err)
	}
	path := func(m *member) string {
		return fmt.Sprintf("/v1/channels/%s/members/%d", url.PathEscape(scratch), m.id)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		for _, m := range w.a.people[:2] {
			if err := w.op.call(method, path(m), nil, nil); err != nil {
				return fmt.Errorf("%s %s on the scratch channel: %w", method, m.name, err)
			}
		}
	}
	return nil
}

// holdPerson keeps a live stream and one unspent ticket for the revocation checks.
func holdPerson(m *member) (*feed, string, error) {
	f, err := openPerson(m, true)
	if err != nil {
		return nil, "", err
	}
	ticket, err := m.api.ticket()
	return f, ticket, err
}

func checkPersonTicketRevoked(m *member, ticket string) error {
	f, refused, err := dialWithTicket(m.api, m.name+"'s kept person ticket", personPath, url.Values{}, ticket)
	if err != nil {
		return err
	}
	if f != nil {
		f.close()
		return fmt.Errorf("%s's kept ticket opened a person stream", m.name)
	}
	return checkRefusal(result(refused), dmInvalidCredential, asked{})
}
