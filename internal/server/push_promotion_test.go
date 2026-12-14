package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Promotion and push (issue #2875). A member promoted to operator loses, in
// the promotion's transaction, every push registration and every credential
// that ever held one, each audited; their other sign-ins stand (and one of
// them may register afterwards and is woken: a gap the phone must close, which
// is #2866's to build); and a demotion brings nothing back. Each row goes
// through the real role route and the real sender, with a bystander phone that
// must keep being woken.
func TestPushPromotionEndsRegistrations(t *testing.T) {
	tests := []struct {
		name string
		// registered: dave's phone sign-in holds a registration before the
		// promotion. Without one, the promotion revokes nothing.
		registered bool
		// owner: the promotion also sets the owner mark, which revokes every
		// credential by its own rule.
		owner bool
	}{
		{name: "promote with a registration", registered: true},
		{name: "promote without a registration", registered: false},
		{name: "promote to owner with a registration", registered: true, owner: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSendFixture(t, sendOpts{})
			ctx := context.Background()
			erin := f.phone(t, "erin", "all") // the bystander
			dave, phoneTok := f.human(t, "dave")
			phoneCred := f.credentialID(t, phoneTok)
			laptopTok := f.credential(t, dave, "laptop")
			var davePhone *phone
			if tt.registered {
				davePhone = f.phoneOf(t, dave, phoneTok, "all", "")
			}
			posts := int64(0)

			// Before: a post wakes erin, and dave if registered.
			f.postAs(t, f.aliceTok, "general", "before")
			posts++
			f.settled(t, posts)
			wantSent := 1
			if tt.registered {
				wantSent = 2
			}
			if n := f.prov.Count(); n != wantSent {
				t.Fatalf("before the promotion the provider got %d requests, want %d", n, wantSent)
			}

			body := `{"role":"operator"}`
			if tt.owner {
				body = `{"role":"operator","owner":true}`
			}
			rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/role", dave.ID), f.rootTok, body)
			if rec.Code != http.StatusOK {
				t.Fatalf("promote = %d %s", rec.Code, rec.Body)
			}
			res := decodeBody[schema.RoleChangeResponseV1](t, rec)

			// The phone's bearer is dead when it held a registration (or when
			// the owner mark revoked everything); otherwise it stands.
			phoneDead := tt.registered || tt.owner
			if got := f.do(t, http.MethodGet, "/v1/push/registrations/mine", phoneTok, "").Code; (got == http.StatusUnauthorized) != phoneDead {
				t.Errorf("the phone's sign-in answered %d after the promotion; revoked = %v", got, phoneDead)
			}
			// The laptop held no registration: it stands unless the owner mark
			// took everything (the existing rule).
			if got := f.do(t, http.MethodGet, "/v1/push/registrations/mine", laptopTok, "").Code; (got == http.StatusUnauthorized) != tt.owner {
				t.Errorf("the laptop's sign-in answered %d after the promotion; revoked = %v", got, tt.owner)
			}
			wantRevoked := 0
			switch {
			case tt.owner:
				wantRevoked = 2
			case tt.registered:
				wantRevoked = 1
			}
			if res.CredentialsRevoked != wantRevoked {
				t.Errorf("credentials_revoked = %d, want %d", res.CredentialsRevoked, wantRevoked)
			}

			if tt.registered {
				regs, err := f.srv.store.ListOwnPushRegistrations(ctx, phoneCred)
				if err != nil || len(regs) != 0 {
					t.Errorf("dave's registrations after the promotion = %v, %v; want none", regs, err)
				}
				if live, err := f.srv.store.PushRegistrationLive(ctx, davePhone.reg.ID, f.srv.now()); err != nil || live {
					t.Errorf("dave's registration live = %v, %v", live, err)
				}
				ended := 0
				for _, e := range auditRows(t, f.authFixture, schema.AuditActionPushRegistrationEnded) {
					if strings.Contains(e.Detail, davePhone.reg.ID) && strings.Contains(e.Detail, "reason=credential_revoked") {
						ended++
					}
				}
				if ended != 1 {
					t.Errorf("%d push_registration_ended rows for dave's phone, want 1", ended)
				}
				if !tt.owner {
					revoked := 0
					for _, e := range auditRows(t, f.authFixture, "credential_revoked") {
						if strings.Contains(e.Detail, "reason=promoted to operator") {
							revoked++
						}
					}
					if revoked != 1 {
						t.Errorf("%d credential_revoked rows for the promotion, want 1", revoked)
					}
				}
			}
			// The bystander is untouched.
			if regs, err := f.srv.store.ListOwnPushRegistrations(ctx, erin.cred); err != nil || len(regs) != 1 {
				t.Errorf("erin's registrations = %v, %v; want hers", regs, err)
			}

			// The known gap, pinned so it is not mistaken for a guarantee: a
			// member-era sign-in that never registered (the laptop) survives
			// the promotion, may register afterwards and is woken like any
			// operator's. The server cannot tell it from an operator's own
			// sign-in. To close the gap the phone must store its bearer only
			// after the 201 and a whoami role check; that is #2866's to
			// build. The member's
			// registration from before the promotion is not woken.
			wantAfter := 1 // erin's
			if !tt.owner {
				laptop := f.phoneOf(t, dave, laptopTok, "all", "")
				if live, err := f.srv.store.PushRegistrationLive(ctx, laptop.reg.ID, f.srv.now()); err != nil || !live {
					t.Errorf("the surviving member-era sign-in's registration made after the promotion is live = %v, %v; want true", live, err)
				}
				wantAfter = 2
			}
			f.advance(2 * time.Minute)
			before := f.prov.Count()
			f.postAs(t, f.aliceTok, "general", "after")
			posts++
			f.settled(t, posts)
			if n := f.prov.Count() - before; n != wantAfter {
				t.Errorf("after the promotion the post made %d requests, want %d (erin's, and the operator's new registration)", n, wantAfter)
			}

			// Demotion restores nothing.
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/role", dave.ID), f.rootTok, `{"role":"member","owner":false}`); rec.Code != http.StatusOK {
				t.Fatalf("demote = %d %s", rec.Code, rec.Body)
			}
			if phoneDead {
				if got := f.do(t, http.MethodGet, "/v1/push/registrations/mine", phoneTok, "").Code; got != http.StatusUnauthorized {
					t.Errorf("the phone's sign-in answered %d after the demotion; a demotion revived it", got)
				}
			}
			if tt.registered {
				if regs, err := f.srv.store.ListOwnPushRegistrations(ctx, phoneCred); err != nil || len(regs) != 0 {
					t.Errorf("dave's registrations after the demotion = %v, %v; want none", regs, err)
				}
			}
		})
	}
}

// TestPushWakeQueuedBeforePromotionIsDropped (issue #2875): a channel wake
// chosen before the promotion and sent after it is dropped by the sender's
// recheck, since the promotion revoked the credential that held the
// registration. The bystander chosen with it is still woken.
func TestPushWakeQueuedBeforePromotionIsDropped(t *testing.T) {
	f := newSendFixture(t, sendOpts{noStart: true})
	erin := f.phone(t, "erin", "all")
	dave := f.phone(t, "dave", "all")
	selected := make(chan struct{})
	resume := make(chan struct{})
	var first sync.Once
	f.src.afterTargets = func() {
		first.Do(func() {
			close(selected)
			<-resume
		})
	}
	f.srv.pushSender.Start(context.Background())
	t.Cleanup(f.srv.pushSender.Stop)
	release := sync.OnceFunc(func() { close(resume) })
	defer release()

	f.postAs(t, f.aliceTok, "general", "hello")
	waitOr(t, selected, "the post's target selection")
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/role", dave.who.ID), f.rootTok, `{"role":"operator"}`); rec.Code != http.StatusOK {
		t.Fatalf("promote = %d %s", rec.Code, rec.Body)
	}
	release()
	f.settled(t, 1)

	got := f.prov.WaitFor(t, 1, 5*time.Second)
	if n := f.prov.Count(); n != 1 {
		t.Fatalf("the provider got %d requests, want 1 (erin's)", n)
	}
	want := `{"schema":"conch.push_wake.v1","registration":"` + erin.reg.ID + `"}`
	if string(got[0].Plain) != want {
		t.Errorf("the one wake = %q, want erin's %s", got[0].Plain, want)
	}
	if live, err := f.srv.store.PushRegistrationLive(context.Background(), dave.reg.ID, f.srv.now()); err != nil || live {
		t.Errorf("dave's registration live = %v, %v; want false", live, err)
	}
}
