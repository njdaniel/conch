package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Each writer of a sign-in link asks in its transaction whether the credential
// it acts with is still live (issue #3673). A refused one writes no link and no
// audit row. A live credential, one whose expiry its use has just moved, and a
// caller with no credential work as before.
func TestEndedCredentialMakesNoSignInLink(t *testing.T) {
	type asked struct {
		f     *recoveryWorld
		cred  int64
		token string
		guest int64
	}
	writers := []struct {
		name string
		// who holds the credential the link is asked for with.
		who  func(w *recoveryWorld) (int64, string)
		make func(ctx context.Context, a asked) error
		// hostless is false for a writer that only a session asks.
		hostless bool
	}{
		{"CreateSignInLink", func(w *recoveryWorld) (int64, string) { return w.session(w.op.ID) },
			func(ctx context.Context, a asked) error {
				_, err := a.f.s.CreateSignInLink(ctx, principalActor(a.f.op.ID), a.f.op.ID, a.f.alice.ID, schema.CreateSignInLinkRequestV1{}, a.f.now)
				return err
			}, true},
		{"CreateDeviceLink", func(w *recoveryWorld) (int64, string) {
			w.prove(w.aliceA, time.Hour)
			return w.aliceA, w.aliceATok
		}, func(ctx context.Context, a asked) error {
			_, err := a.f.s.CreateDeviceLink(ctx, principalActor(a.f.alice.ID), a.f.alice.ID, a.cred, schema.CreateDeviceLinkRequestV1{}, a.f.now)
			return err
		}, false},
		{"CreateConversionPermit", func(w *recoveryWorld) (int64, string) { return w.session(w.op.ID) },
			func(ctx context.Context, a asked) error {
				_, err := a.f.s.CreateConversionPermit(ctx, principalActor(a.f.op.ID), a.f.op.ID, a.guest, schema.CreateConversionPermitRequestV1{}, a.f.now)
				return err
			}, true},
	}
	revoke := func(t *testing.T, a asked) { mustDo(t, a.f.s.RevokeCredential(a.f.ctx, "system", a.cred)) }
	tests := []struct {
		name   string
		before func(t *testing.T, a asked)
		host   bool // the call carries no credential
		want   error
	}{
		{"live", func(*testing.T, asked) {}, false, nil},
		{"revoked", revoke, false, ErrCredentialInvalid},
		{"expired", func(_ *testing.T, a asked) {
			a.f.exec("UPDATE credentials SET expires_at = ? WHERE id = ?", time.Now().UnixMilli()-1, a.cred)
		}, false, ErrCredentialInvalid},
		{"renewed by its use", func(t *testing.T, a asked) {
			soon := time.Now().Add(24 * time.Hour).UnixMilli()
			a.f.exec("UPDATE credentials SET expires_at = ? WHERE id = ?", soon, a.cred)
			_, err := a.f.s.ResolveCredential(a.f.ctx, a.token)
			mustDo(t, err)
			if n := a.f.count("SELECT count(*) FROM credentials WHERE id = ? AND expires_at > ?", a.cred, soon); n != 1 {
				t.Fatal("the credential was not renewed")
			}
		}, false, nil},
		{"no credential", revoke, true, nil},
	}
	for _, w := range writers {
		for _, tt := range tests {
			if tt.host && !w.hostless {
				continue
			}
			t.Run(w.name+"/"+tt.name, func(t *testing.T) {
				f := newRecoveryWorld(t)
				g, err := f.s.CreateGuest(f.ctx, "system", NewGuest{Label: "gina", Origin: schema.GuestOriginAddress,
					Idle: time.Hour, Absolute: time.Hour, VoiceAllowed: true})
				mustDo(t, err)
				a := asked{f: f, guest: g.Principal.ID}
				a.cred, a.token = w.who(f)
				tt.before(t, a)
				ctx := f.ctx
				if !tt.host {
					ctx = WithActingCredential(ctx, a.cred)
				}
				links, audit := f.count("SELECT count(*) FROM sign_in_links"), f.count("SELECT count(*) FROM audit_events")
				if err := w.make(ctx, a); !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				made := f.count("SELECT count(*) FROM sign_in_links") - links
				rows := f.count("SELECT count(*) FROM audit_events") - audit
				want := 0
				if tt.want == nil {
					want = 1
				}
				if made != want || rows != want {
					t.Errorf("made %d links and %d audit rows, want %d of each", made, rows, want)
				}
			})
		}
	}
}
