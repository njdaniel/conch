package server

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/push/pushtest"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestMissedCallFeedAndWake drives issue #2240 through the real routes, the
// sweep and a recording push provider: a ring that times out gives the callee
// one entry in GET /v2/notifications/pending and one content-free wake beside
// the ring's own (issue #2867), the caller and an outsider neither, and a
// declined or cancelled ring no entry and no wake past the ring's: its
// end-of-ringing wake falls inside the ring's coalescing window, since the
// callee has not fetched (ring_push_test.go sends it after a fetch).
func TestMissedCallFeedAndWake(t *testing.T) {
	for _, test := range []struct {
		name   string
		end    string
		missed bool
	}{
		{"rang out", "timeout", true},
		{"declined", "decline", false},
		{"cancelled", "cancel", false},
		{"answered", "accept", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			wakes := map[string][]string{}
			var decryptErr error
			subscribers := map[string]*pushtest.Subscriber{}
			provider := dmWakeProvider(func(r *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				path := strings.TrimPrefix(r.URL.Path, "/")
				mu.Lock()
				defer mu.Unlock()
				plain, err := subscribers[path].Decrypt(raw)
				decryptErr = errors.Join(decryptErr, err)
				wakes[path] = append(wakes[path], string(plain))
				return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
			})
			fix := newPushFixture(t, PushConfig{WebPush: true, Resolver: sendHosts(), client: &http.Client{Transport: provider}})
			f := &dmFixture{authFixture: fix.authFixture}
			var offset atomic.Int64
			start := time.Now()
			f.srv.now = func() time.Time { return start.Add(time.Duration(offset.Load())) }
			caller, callee, outsider := f.join(t), f.join(t), f.join(t)
			conv := f.mustOpen(t, caller, callee.p.ID)
			registrations := map[string]string{}
			for _, m := range []struct {
				name   string
				member dmMember
			}{{"caller", caller}, {"callee", callee}, {"outsider", outsider}} {
				device, _ := notificationDevice(t, f, m.member)
				sub := pushtest.NewSubscriber(t)
				mu.Lock()
				subscribers[m.name] = sub
				mu.Unlock()
				body := fmt.Sprintf(`{"transport":"webpush","platform":"web","app":"https://app.example","endpoint":"https://example.com/%s","p256dh":%q,"auth":%q}`,
					m.name, sub.P256DH(), sub.Auth())
				rec := f.do(t, http.MethodPost, "/v1/push/registrations", device, body)
				if rec.Code != http.StatusCreated {
					t.Fatalf("register %s: %d %s", m.name, rec.Code, rec.Body)
				}
				registrations[m.name] = decodeBody[schema.PushRegistrationV1](t, rec).ID
				if rec := f.do(t, http.MethodPut, "/v1/notifications/preferences", device, `{"policy":"mentions","muted":[]}`); rec.Code != http.StatusOK {
					t.Fatalf("preferences: %d %s", rec.Code, rec.Body)
				}
				registrations[m.name+"-token"] = device
			}
			f.srv.pushSender.Start(t.Context())
			t.Cleanup(f.srv.pushSender.Stop)

			call := decodePrivateCallResponse(t, f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/calls", conv.ID),
				caller.tok, `{"action_id":"ring"}`), http.StatusCreated).Call
			// The ring's wake goes out before the clock moves.
			waitFor(t, "the ring's wake", f.srv.pushSender.Idle)
			switch test.end {
			case "timeout":
				offset.Store(int64((schema.PrivateCallRingSeconds + 1) * time.Second))
			case "decline":
				decodePrivateCallResponse(t, f.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/decline", callee.tok, privateCallTestCommand(call, "decline")), http.StatusOK)
			case "cancel":
				decodePrivateCallResponse(t, f.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/cancel", caller.tok, privateCallTestCommand(call, "cancel")), http.StatusOK)
			case "accept":
				decodePrivateCallResponse(t, f.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/accept", callee.tok, privateCallTestCommand(call, "accept")), http.StatusOK)
				waitFor(t, "the end of ringing's wake", f.srv.pushSender.Idle)
				offset.Store(int64((schema.PrivateCallRingSeconds + 1) * time.Second))
			}
			// The sweep makes the ring missed; a second one must change nothing.
			for range 2 {
				if err := f.srv.store.SweepPrivateCalls(t.Context(), f.srv.now); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "the sender to finish", f.srv.pushSender.Idle)
			f.srv.pushSender.Stop()

			mu.Lock()
			defer mu.Unlock()
			if decryptErr != nil {
				t.Fatal(decryptErr)
			}
			wantCallee := 1
			if test.missed {
				wantCallee = 2
			}
			if got := len(wakes["callee"]); got != wantCallee {
				t.Fatalf("callee wakes = %d, want %d", got, wantCallee)
			}
			for _, wake := range wakes["callee"] {
				if want := fmt.Sprintf(`{"schema":"conch.push_wake.v1","registration":%q}`, registrations["callee"]); wake != want {
					t.Errorf("wake = %q, want the content-free %s", wake, want)
				}
			}
			if len(wakes["caller"])+len(wakes["outsider"]) != 0 {
				t.Errorf("caller and outsider were woken: %v", wakes)
			}

			feed := func(who string) schema.ListPendingNotificationsResponseV2 {
				t.Helper()
				rec := f.do(t, http.MethodGet, "/v2/notifications/pending", registrations[who+"-token"], "")
				if rec.Code != http.StatusOK {
					t.Fatalf("%s's feed: %d %s", who, rec.Code, rec.Body)
				}
				page := decodeBody[schema.ListPendingNotificationsResponseV2](t, rec)
				if err := page.Validate(); err != nil {
					t.Fatalf("%s's feed: %v", who, err)
				}
				return page
			}
			page := feed("callee")
			if !test.missed {
				if len(page.MissedCalls) != 0 {
					t.Fatalf("callee's feed = %+v, want no missed call", page.MissedCalls)
				}
				return
			}
			if len(page.MissedCalls) != 1 || page.MissedCalls[0].CallID != call.ID || page.MissedCalls[0].ConversationID != conv.ID ||
				page.MissedCalls[0].CallerID != caller.p.ID || page.MissedCalls[0].Revision != 2 {
				t.Fatalf("callee's missed calls = %+v", page.MissedCalls)
			}
			if len(page.Cursor) > schema.MaxDMCursorBytes {
				t.Fatalf("cursor is %d bytes", len(page.Cursor))
			}
			// The cursor resumes past the entry.
			rec := f.do(t, http.MethodGet, "/v2/notifications/pending?after="+url.QueryEscape(page.Cursor), registrations["callee-token"], "")
			if next := decodeBody[schema.ListPendingNotificationsResponseV2](t, rec); rec.Code != http.StatusOK || len(next.MissedCalls) != 0 || next.More {
				t.Fatalf("resumed: %d %+v", rec.Code, next)
			}
			for _, who := range []string{"caller", "outsider"} {
				if got := feed(who); len(got.MissedCalls) != 0 {
					t.Errorf("%s's feed holds %+v", who, got.MissedCalls)
				}
			}
		})
	}
}

// TestPendingCursorCallPosition: a missed call's position survives the
// signed cursor, stays within the schema's cursor bound for the largest
// conversation id, and a forged call part is refused.
func TestPendingCursorCallPosition(t *testing.T) {
	s := newAuthFixture(t, AuthRequired).srv
	const credentialID = 7
	position := store.PendingNotificationPosition{At: 1797000000000, ConversationID: 1<<53 - 1, MessageID: math.MaxInt64, CallID: schema.NewPrivateCallID()}
	cursor := s.pendingCursor(credentialID, position)
	if len(cursor) > schema.MaxDMCursorBytes || !schemaCursorOK(cursor) {
		t.Fatalf("cursor %q is %d bytes", cursor, len(cursor))
	}
	if got, ok := s.parsePendingCursor(credentialID, cursor); !ok || got != position {
		t.Fatalf("parse = %+v, %t; want %+v", got, ok, position)
	}
	if _, ok := s.parsePendingCursor(credentialID+1, cursor); ok {
		t.Fatal("another credential's cursor was accepted")
	}
	message := store.PendingNotificationPosition{At: 1, ConversationID: 2, MessageID: 3}
	if got, ok := s.parsePendingCursor(credentialID, s.pendingCursor(credentialID, message)); !ok || got != message {
		t.Fatalf("message position = %+v, %t", got, ok)
	}
	// A signed call part that is not an attempt id is refused, as is one in
	// a channel position.
	for _, bad := range []store.PendingNotificationPosition{
		{At: 1, ConversationID: 2, MessageID: math.MaxInt64, CallID: "short"},
		{At: 1, ConversationID: 0, MessageID: math.MaxInt64, CallID: schema.NewPrivateCallID()},
	} {
		if _, ok := s.parsePendingCursor(credentialID, s.pendingCursor(credentialID, bad)); ok {
			t.Errorf("position %+v was accepted", bad)
		}
	}
}

// TestMissedCallEndsWhenMarkedRead: in a conversation with no message, PUT
// read-state has no message to move the mark to and still records the read,
// so the callee's entry leaves the feed and the wake's recheck finds nobody.
// The read state it answers is the empty one it was before.
func TestMissedCallEndsWhenMarkedRead(t *testing.T) {
	fix := newPushFixture(t, PushConfig{WebPush: true, Resolver: sendHosts()})
	f := &dmFixture{authFixture: fix.authFixture}
	var offset atomic.Int64
	start := time.Now()
	f.srv.now = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	caller, callee := f.join(t), f.join(t)
	conv := f.mustOpen(t, caller, callee.p.ID)
	device, _ := notificationDevice(t, f, callee)
	sub := pushtest.NewSubscriber(t)
	body := fmt.Sprintf(`{"transport":"webpush","platform":"web","app":"https://app.example","endpoint":"https://example.com/callee","p256dh":%q,"auth":%q}`,
		sub.P256DH(), sub.Auth())
	if rec := f.do(t, http.MethodPost, "/v1/push/registrations", device, body); rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPut, "/v1/notifications/preferences", device, `{"policy":"mentions","muted":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("preferences: %d %s", rec.Code, rec.Body)
	}
	call := decodePrivateCallResponse(t, f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/calls", conv.ID),
		caller.tok, `{"action_id":"ring"}`), http.StatusCreated).Call
	offset.Store(int64((schema.PrivateCallRingSeconds + 1) * time.Second))
	if err := f.srv.store.SweepPrivateCalls(t.Context(), f.srv.now); err != nil {
		t.Fatal(err)
	}
	feed := func() []schema.MissedCallNotificationV1 {
		t.Helper()
		rec := f.do(t, http.MethodGet, "/v2/notifications/pending", device, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("feed: %d %s", rec.Code, rec.Body)
		}
		return decodeBody[schema.ListPendingNotificationsResponseV2](t, rec).MissedCalls
	}
	wakes := func() int {
		t.Helper()
		targets, err := f.srv.store.MissedCallPushTargets(t.Context(), call.ID, 2, f.srv.now())
		if err != nil {
			t.Fatal(err)
		}
		return len(targets)
	}
	if got := feed(); len(got) != 1 || got[0].CallID != call.ID {
		t.Fatalf("before: %+v, want the missed call", got)
	}
	if n := wakes(); n != 1 {
		t.Fatalf("before: %d wake targets, want 1", n)
	}
	offset.Add(int64(time.Second))
	var state schema.DMReadStateV1
	mustDMReply(t, f, callee, http.MethodPut, fmt.Sprintf("/v1/dms/%d/read-state", conv.ID), `{"last_read_id":0}`, http.StatusOK, &state)
	if state.LastReadID != 0 || state.Unread != 0 || state.UpdatedAt != nil {
		t.Fatalf("read state = %+v, want the empty one", state)
	}
	if got := feed(); len(got) != 0 {
		t.Errorf("after: %+v, want no missed call", got)
	}
	if n := wakes(); n != 0 {
		t.Errorf("after: %d wake targets, want none", n)
	}
}
