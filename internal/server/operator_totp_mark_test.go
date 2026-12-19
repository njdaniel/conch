package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestRequiredConfigOverOptionalStoreFailsClosed is the mirror of
// TestTemporaryConfigOverNormalStoreFailsClosed (issue #3093 security
// review): this process is configured to require an operator's
// authenticator, but the stored flag says optional, as a second conchd
// serve on the same data directory started without the setting writes
// before it fails to bind. Every store check that reads the flag takes this
// process's word: a kept sign-in with no proof decides nothing and keeps
// its notice, and the code step mints the bounded operator session, not a
// member's credential.
func TestRequiredConfigOverOptionalStoreFailsClosed(t *testing.T) {
	for _, tt := range []struct {
		name  string
		check func(t *testing.T, k *keptDecisionFixture, keptTok string)
	}{
		{"an approval decision needs the kept sign-in's proof", func(t *testing.T, k *keptDecisionFixture, keptTok string) {
			id := k.ordinary(t)
			assertErrorBody(t, k.decide(t, id, keptTok, "approve"), http.StatusForbidden, schema.ErrorCodeReauthRequired)
			if a, err := k.srv.store.ApprovalByID(context.Background(), id); err != nil || a.State != schema.ApprovalStatePending {
				t.Fatalf("after the refusal: %s, %v", a.State, err)
			}
		}},
		{"the kept sign-in's notice stays without a proof", func(t *testing.T, k *keptDecisionFixture, keptTok string) {
			var id int64
			for _, n := range decodeBody[schema.ListAccountNoticesResponseV1](t, k.send(t, "GET", "/v1/notices/mine", keptTok, "", "")).Notices {
				if n.Kind == schema.AccountNoticeKindOperatorSignInKept {
					id = n.ID
				}
			}
			if id == 0 {
				t.Fatal("no kept sign-in notice")
			}
			assertErrorBody(t, k.send(t, "DELETE", fmt.Sprintf("/v1/notices/mine/%d", id), keptTok, "", ""), http.StatusForbidden, schema.ErrorCodeReauthRequired)
		}},
		{"the code step mints the bounded operator session", func(t *testing.T, k *keptDecisionFixture, _ string) {
			k.nextStep()
			rec := k.completeLogin(t, k.rootChallenge(t, rootPassword, ""), k.code(k.secret), "")
			if rec.Code != http.StatusOK {
				t.Fatalf("login/totp = %d %s", rec.Code, rec.Body)
			}
			c := decodeBody[schema.LoginResponseV1](t, rec).Credential
			if c == nil || c.Label != store.OperatorSessionLabel || c.Renews || c.IdleExpiresAt == nil {
				t.Errorf("the code step minted %+v, want the bounded operator session", c)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			k := newKeptDecisionFixture(t, Config{OperatorTOTP: store.OperatorTOTPRequired})
			if _, err := k.srv.store.StartMode(ctx, store.ModeNormal, false, k.srv.now()); err != nil {
				t.Fatal(err)
			}
			keptTok := keptSignIn(t, k.operatorFixture, k.secret).Token
			k.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			// The other process's start.
			if _, err := k.srv.store.StartMode(ctx, store.ModeNormal, true, k.srv.now()); err != nil {
				t.Fatal(err)
			}
			if k.srv.operatorsAsMembers(ctx) {
				t.Fatal("operatorsAsMembers says yes under a required configuration")
			}
			tt.check(t, k, keptTok)
		})
	}
}

// TestKeptSignInNeedsNoProofAsMembers pins the step-up amendment's kept
// sign-in rules (#3100) against issue #3093 on a server whose operators sign
// in like members: no route of the recent-auth class asks a kept sign-in
// for a proof there either, so a kept owner exports the audit log and a
// kept operator makes a member link with none. Where the host requires the
// authenticator both still ask.
func TestKeptSignInNeedsNoProofAsMembers(t *testing.T) {
	for _, tt := range []struct {
		name     string
		optional bool
	}{
		{"optional", true},
		{"required", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			cfg := Config{OperatorTOTP: store.OperatorTOTPRequired}
			if tt.optional {
				cfg.OperatorTOTP = store.OperatorTOTPOptional
			}
			k := newKeptDecisionFixture(t, cfg)
			if _, err := k.srv.store.StartMode(ctx, store.ModeNormal, false, k.srv.now()); err != nil {
				t.Fatal(err)
			}
			keptTok := keptSignIn(t, k.operatorFixture, k.secret).Token
			if _, err := k.srv.store.StartMode(ctx, store.ModeNormal, tt.optional, k.srv.now()); err != nil {
				t.Fatal(err)
			}
			k.advance(schema.RecentAuthLifetimeSeconds * time.Second)
			for _, c := range []struct {
				what, method, path, body string
				ok                       int
			}{
				{"a kept owner's audit export", "GET", "/v1/audit?limit=1", "", http.StatusOK},
				{"a kept operator's member link", "POST", "/v2/invites", `{"kind":"member"}`, http.StatusCreated},
			} {
				rec := k.send(t, c.method, c.path, keptTok, c.body, "")
				if tt.optional {
					if rec.Code != c.ok {
						t.Errorf("%s with no proof = %d %s, want %d", c.what, rec.Code, rec.Body, c.ok)
					}
					continue
				}
				assertErrorBody(t, rec, http.StatusForbidden, schema.ErrorCodeReauthRequired)
			}
		})
	}
}
