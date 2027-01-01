package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Each writer of a credential or a hook asks in its transaction whether the
// credential it acts with is still live (issue #3913). A refused one writes no
// credential, no hook, no changed expiry and no audit row. A live credential,
// one whose expiry its use has just moved, and a caller with no credential work
// as before, and so does a credential that renews or rotates itself.
func TestEndedCredentialMakesNoCredentialOrHook(t *testing.T) {
	type asked struct {
		f     *recoveryWorld
		cred  int64
		token string
		// other is a fixed-expiry credential of alice's.
		other   int64
		channel int64
	}
	actor := func(a asked) string { return principalActor(a.f.op.ID) }
	later := func() time.Time { return time.Now().Add(72 * time.Hour) }
	writers := []struct {
		name string
		// self says the writer acts on the acting credential, which the host
		// does not hold and, for a renewal, must have a fixed expiry.
		self, fixed bool
		write       func(ctx context.Context, a asked) error
	}{
		{"CreateCredential", false, false, func(ctx context.Context, a asked) error {
			_, _, err := a.f.s.CreateCredential(ctx, actor(a), a.f.alice.ID, "new", nil)
			return err
		}},
		{"CreateRenewableCredential", false, false, func(ctx context.Context, a asked) error {
			_, _, err := a.f.s.CreateRenewableCredential(ctx, actor(a), a.f.alice.ID, "new", time.Hour)
			return err
		}},
		{"RotateCredential", false, false, func(ctx context.Context, a asked) error {
			_, _, err := a.f.s.RotateCredential(ctx, actor(a), a.other)
			return err
		}},
		{"RotateCredential of itself", true, false, func(ctx context.Context, a asked) error {
			_, _, err := a.f.s.RotateCredential(ctx, actor(a), a.cred)
			return err
		}},
		{"RenewCredential", false, false, func(ctx context.Context, a asked) error {
			_, err := a.f.s.RenewCredential(ctx, actor(a), a.other, later())
			return err
		}},
		{"RenewCredential of itself", true, true, func(ctx context.Context, a asked) error {
			_, err := a.f.s.RenewCredential(ctx, actor(a), a.cred, later())
			return err
		}},
		{"CreateHookWithFormat", false, false, func(ctx context.Context, a asked) error {
			_, err := a.f.s.CreateHookWithFormat(ctx, actor(a), "hook-token", "ci", schema.HookFormatConch, a.channel, a.f.alice.ID)
			return err
		}},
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
	// state is every credential and hook as a write could change it, and the
	// number of audit rows.
	state := func(t *testing.T, f *recoveryWorld) string {
		t.Helper()
		var creds, hooks string
		mustDo(t, f.s.db.QueryRow(`SELECT group_concat(id || ':' || ifnull(expires_at, '') || ':' || ifnull(revoked_at, ''), ' ')
			FROM (SELECT * FROM credentials ORDER BY id)`).Scan(&creds))
		mustDo(t, f.s.db.QueryRow("SELECT count(*) FROM hooks").Scan(&hooks))
		return fmt.Sprintf("%s hooks=%s audit=%d", creds, hooks, f.count("SELECT count(*) FROM audit_events"))
	}
	for _, w := range writers {
		for _, tt := range tests {
			if w.self && tt.host {
				continue
			}
			// A fixed-expiry credential is not renewed by its use.
			if w.fixed && strings.HasPrefix(tt.name, "renewed") {
				continue
			}
			t.Run(w.name+"/"+tt.name, func(t *testing.T) {
				f := newRecoveryWorld(t)
				ch, err := f.s.CreateChannel(f.ctx, "general")
				if errors.Is(err, ErrDuplicate) {
					ch, err = f.s.ChannelByName(f.ctx, "general")
				}
				mustDo(t, err)
				a := asked{f: f, channel: ch.ID}
				day := time.Now().Add(24 * time.Hour)
				other, _, err := f.s.CreateCredential(f.ctx, "system", f.alice.ID, "other", &day)
				mustDo(t, err)
				a.other = other.ID
				if w.fixed {
					c, tok, err := f.s.CreateCredential(f.ctx, "system", f.op.ID, "fixed", &day)
					mustDo(t, err)
					a.cred, a.token = c.ID, tok
				} else {
					a.cred, a.token = f.session(f.op.ID)
				}
				tt.before(t, a)
				ctx := f.ctx
				if !tt.host {
					ctx = WithActingCredential(ctx, a.cred)
				}
				was := state(t, f)
				if err := w.write(ctx, a); !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				if changed := state(t, f) != was; changed != (tt.want == nil) {
					t.Errorf("changed = %v, want %v\nbefore %s\nafter  %s", changed, tt.want == nil, was, state(t, f))
				}
			})
		}
	}
}
