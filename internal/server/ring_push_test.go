package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/push/pushtest"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// ringWakeFixture is a server with Web Push on and a recording provider, and
// a caller, a callee and an outsider in one conversation (the caller's and
// callee's), each with a device registered for push under the policy
// mentions. The callee's device is a second sign-in of the callee's own, so
// the callee's first token is "another device".
type ringWakeFixture struct {
	*dmFixture
	offset                   atomic.Int64
	caller, callee, outsider dmMember
	conv                     schema.DMConversationV1
	devices, registrations   map[string]string
	mu                       sync.Mutex
	wakes                    map[string][]string
	decryptErr               error
}

func newRingWakeFixture(t *testing.T) *ringWakeFixture {
	t.Helper()
	r := &ringWakeFixture{devices: map[string]string{}, registrations: map[string]string{}, wakes: map[string][]string{}}
	subscribers := map[string]*pushtest.Subscriber{}
	provider := dmWakeProvider(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		path := strings.TrimPrefix(req.URL.Path, "/")
		r.mu.Lock()
		defer r.mu.Unlock()
		plain, err := subscribers[path].Decrypt(raw)
		r.decryptErr = errors.Join(r.decryptErr, err)
		r.wakes[path] = append(r.wakes[path], string(plain))
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
	})
	fix := newPushFixture(t, PushConfig{WebPush: true, Resolver: sendHosts(), client: &http.Client{Transport: provider}})
	r.dmFixture = &dmFixture{authFixture: fix.authFixture}
	start := time.Now()
	r.srv.now = func() time.Time { return start.Add(time.Duration(r.offset.Load())) }
	r.caller, r.callee, r.outsider = r.join(t), r.join(t), r.join(t)
	r.conv = r.mustOpen(t, r.caller, r.callee.p.ID)
	for _, m := range []struct {
		name   string
		member dmMember
	}{{"caller", r.caller}, {"callee", r.callee}, {"outsider", r.outsider}} {
		device, _ := notificationDevice(t, r.dmFixture, m.member)
		sub := pushtest.NewSubscriber(t)
		r.mu.Lock()
		subscribers[m.name] = sub
		r.mu.Unlock()
		body := fmt.Sprintf(`{"transport":"webpush","platform":"android","app":"https://app.example","endpoint":"https://example.com/%s","p256dh":%q,"auth":%q}`,
			m.name, sub.P256DH(), sub.Auth())
		rec := r.do(t, http.MethodPost, "/v1/push/registrations", device, body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("register %s: %d %s", m.name, rec.Code, rec.Body)
		}
		r.registrations[m.name] = decodeBody[schema.PushRegistrationV1](t, rec).ID
		r.devices[m.name] = device
		r.policy(t, m.name, schema.NotificationPolicyMentions)
	}
	r.srv.pushSender.Start(t.Context())
	t.Cleanup(r.srv.pushSender.Stop)
	return r
}

func (r *ringWakeFixture) policy(t *testing.T, who string, policy schema.NotificationPolicy) {
	t.Helper()
	body := fmt.Sprintf(`{"policy":%q,"muted":[]}`, policy)
	if rec := r.do(t, http.MethodPut, "/v1/notifications/preferences", r.devices[who], body); rec.Code != http.StatusOK {
		t.Fatalf("preferences: %d %s", rec.Code, rec.Body)
	}
}

// settle waits for the sender, then returns every wake so far by who, failing
// on one that is not the content-free wake of that person's registration.
func (r *ringWakeFixture) settle(t *testing.T) map[string]int {
	t.Helper()
	waitFor(t, "the sender to finish", r.srv.pushSender.Idle)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.decryptErr != nil {
		t.Fatal(r.decryptErr)
	}
	out := map[string]int{}
	for who, wakes := range r.wakes {
		out[who] = len(wakes)
		for _, wake := range wakes {
			if want := fmt.Sprintf(`{"schema":"conch.push_wake.v1","registration":%q}`, r.registrations[who]); wake != want {
				t.Errorf("%s's wake = %q, want the content-free %s", who, wake, want)
			}
		}
	}
	return out
}

// fetch reads the callee's pending feed from the callee's device, as a phone
// does on any wake, a second later: the next wake is then not coalesced.
func (r *ringWakeFixture) fetch(t *testing.T) {
	t.Helper()
	r.offset.Add(int64(time.Second))
	if rec := r.do(t, http.MethodGet, "/v2/notifications/pending", r.devices["callee"], ""); rec.Code != http.StatusOK {
		t.Fatalf("feed: %d %s", rec.Code, rec.Body)
	}
	r.offset.Add(int64(time.Second))
}

func (r *ringWakeFixture) ring(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	return r.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/calls", r.conv.ID), token, `{"action_id":"ring"}`)
}

func (r *ringWakeFixture) sweep(t *testing.T) {
	t.Helper()
	for range 2 {
		if err := r.srv.store.SweepPrivateCalls(t.Context(), r.srv.now); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRingWakeThroughTheRoutes drives issue #2867 through the real routes, the
// sweep and a recording provider: a ring sends the callee's own registration
// one content-free wake, and its end one more, unless it timed out (the
// missed-call wake is its end) or the end left the callee someone who may
// not be called by the caller. The caller and an outsider are never woken.
func TestRingWakeThroughTheRoutes(t *testing.T) {
	for _, test := range []struct {
		name string
		end  func(t *testing.T, r *ringWakeFixture, call schema.PrivateCallV1)
		want int
	}{
		{"answered on another device", func(t *testing.T, r *ringWakeFixture, call schema.PrivateCallV1) {
			decodePrivateCallResponse(t, r.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/accept", r.callee.tok, privateCallTestCommand(call, "accept")), http.StatusOK)
		}, 2},
		{"declined", func(t *testing.T, r *ringWakeFixture, call schema.PrivateCallV1) {
			decodePrivateCallResponse(t, r.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/decline", r.callee.tok, privateCallTestCommand(call, "decline")), http.StatusOK)
		}, 2},
		{"cancelled", func(t *testing.T, r *ringWakeFixture, call schema.PrivateCallV1) {
			decodePrivateCallResponse(t, r.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/cancel", r.caller.tok, privateCallTestCommand(call, "cancel")), http.StatusOK)
		}, 2},
		{"cancelled by the caller's revocation", func(t *testing.T, r *ringWakeFixture, _ schema.PrivateCallV1) {
			if _, err := r.srv.store.SetVoiceAllowed(t.Context(), "system", 0, r.caller.p.ID, false); err != nil {
				t.Fatal(err)
			}
			r.sweep(t)
		}, 2},
		// The callee blocked the caller: the end wakes nobody (the phone's
		// ring times out at the deadline, ADR-016's amendment item 4).
		{"cancelled by the callee's block", func(t *testing.T, r *ringWakeFixture, _ schema.PrivateCallV1) {
			if rec := r.do(t, http.MethodPut, fmt.Sprintf("/v1/blocks/%d", r.caller.p.ID), r.callee.tok, ""); rec.Code != http.StatusOK {
				t.Fatalf("block: %d %s", rec.Code, rec.Body)
			}
		}, 1},
		// One wake for the ring and the missed call's own, and no third.
		{"timed out", func(t *testing.T, r *ringWakeFixture, _ schema.PrivateCallV1) {
			r.offset.Add(int64((schema.PrivateCallRingSeconds + 1) * time.Second))
			r.sweep(t)
		}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRingWakeFixture(t)
			call := decodePrivateCallResponse(t, r.ring(t, r.caller.tok), http.StatusCreated).Call
			if got := r.settle(t); got["callee"] != 1 || got["caller"]+got["outsider"] != 0 {
				t.Fatalf("after the ring: %v, want the callee's one wake", got)
			}
			r.fetch(t)
			test.end(t, r, call)
			r.sweep(t)
			got := r.settle(t)
			if got["callee"] != test.want {
				t.Errorf("callee wakes = %d, want %d", got["callee"], test.want)
			}
			if got["caller"]+got["outsider"] != 0 {
				t.Errorf("caller and outsider were woken: %v", got)
			}
		})
	}
}

// TestRingWakeRefusals: an attempt that never rings, from an act-as caller, a
// blocked pair or a callee whose preference refuses the caller, wakes nobody;
// a callee whose policy is off is not woken by a ring that does.
func TestRingWakeRefusals(t *testing.T) {
	for _, test := range []struct {
		name   string
		before func(t *testing.T, r *ringWakeFixture) (token string, code int)
	}{
		{"act-as caller", func(t *testing.T, r *ringWakeFixture) (string, int) {
			_, issued, err := r.srv.store.CreateCredential(t.Context(), fmt.Sprintf("principal:%d", r.root.ID), r.caller.p.ID, "act as", nil)
			if err != nil {
				t.Fatal(err)
			}
			return issued, http.StatusForbidden
		}},
		{"blocked pair", func(t *testing.T, r *ringWakeFixture) (string, int) {
			if rec := r.do(t, http.MethodPut, fmt.Sprintf("/v1/blocks/%d", r.caller.p.ID), r.callee.tok, ""); rec.Code != http.StatusOK {
				t.Fatalf("block: %d %s", rec.Code, rec.Body)
			}
			return r.caller.tok, http.StatusOK
		}},
		{"contact preference nobody", func(t *testing.T, r *ringWakeFixture) (string, int) {
			if _, err := r.srv.store.SetDMPreferences(t.Context(), r.callee.p.ID, schema.DMPreferencesV1{Accept: schema.DMAcceptNobody}, r.srv.now()); err != nil {
				t.Fatal(err)
			}
			return r.caller.tok, http.StatusOK
		}},
		{"policy off", func(t *testing.T, r *ringWakeFixture) (string, int) {
			r.policy(t, "callee", schema.NotificationPolicyOff)
			return r.caller.tok, http.StatusCreated
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRingWakeFixture(t)
			token, code := test.before(t, r)
			rec := r.ring(t, token)
			if rec.Code != code {
				t.Fatalf("ring: %d %s, want %d", rec.Code, rec.Body, code)
			}
			if code == http.StatusOK {
				if call := decodePrivateCallResponse(t, rec, http.StatusOK).Call; call.State != schema.PrivateCallStateUnavailable {
					t.Fatalf("ring answered %s, want unavailable", call.State)
				}
			}
			if code == http.StatusCreated {
				call := decodePrivateCallResponse(t, rec, http.StatusCreated).Call
				decodePrivateCallResponse(t, r.do(t, http.MethodPost, "/v1/calls/"+call.ID+"/cancel", r.caller.tok, privateCallTestCommand(call, "cancel")), http.StatusOK)
			}
			r.sweep(t)
			if got := r.settle(t); len(got) != 0 {
				t.Errorf("wakes = %v, want none", got)
			}
		})
	}
}

// TestPrivateCallWakeIsQueuedOncePerWay pins privateCallWake: the ring
// (revision 1) and the way out of ringing (revision 2) queue a ring post,
// a missed revision queues the missed-call post, and later revisions none.
func TestPrivateCallWakeIsQueuedOncePerWay(t *testing.T) {
	id := schema.NewPrivateCallID()
	for _, test := range []struct {
		revision int64
		state    schema.PrivateCallState
		want     bool
		ring     bool
	}{
		{1, schema.PrivateCallStateRinging, true, true},
		{2, schema.PrivateCallStateAccepted, true, true},
		{2, schema.PrivateCallStateDeclined, true, true},
		{2, schema.PrivateCallStateCancelled, true, true},
		{2, schema.PrivateCallStateFailed, true, true},
		{2, schema.PrivateCallStateMissed, true, false},
		{3, schema.PrivateCallStateActive, false, false},
		{3, schema.PrivateCallStateFailed, false, false},
		{4, schema.PrivateCallStateEnded, false, false},
	} {
		t.Run(fmt.Sprintf("%d %s", test.revision, test.state), func(t *testing.T) {
			post, ok := privateCallWake(store.PrivateCallUpdate{ID: id, Revision: test.revision, CallerID: 1, CalleeID: 2, ConversationID: 9, State: test.state})
			if ok != test.want {
				t.Fatalf("queued = %t, want %t", ok, test.want)
			}
			if !ok {
				return
			}
			want := push.Post{ConversationID: 9, AuthorID: 1, CallID: id, CallRevision: test.revision, CallRing: test.ring}
			if post != want {
				t.Errorf("post = %+v, want %+v", post, want)
			}
		})
	}
}
