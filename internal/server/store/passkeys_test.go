package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const testRPID = "chat.example.org"

// passkeyWorld is an owner, a second operator (not an owner), a member and
// an agent, each person with a password and the operators with a confirmed
// TOTP, plus a channel for guests.
type passkeyWorld struct {
	t                          *testing.T
	ctx                        context.Context
	s                          *Store
	now                        time.Time
	owner, operator, member    Principal
	agent                      Principal
	ownerS, operatorS, memberS int64 // a self-made session each, with a standing proof
}

func newPasskeyWorld(t *testing.T) *passkeyWorld {
	t.Helper()
	ctx := context.Background()
	s := openTestStore(t)
	w := &passkeyWorld{t: t, ctx: ctx, s: s, now: time.Now().Truncate(time.Millisecond)}
	var err error
	if w.owner, _, _, err = s.BootstrapOperator(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	if w.operator, err = s.CreatePrincipal(ctx, PrincipalHuman, "opal"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRole(ctx, "system", w.owner.ID, w.operator.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	if w.member, err = s.CreatePrincipal(ctx, PrincipalHuman, "wren"); err != nil {
		t.Fatal(err)
	}
	if w.agent, err = s.CreatePrincipal(ctx, PrincipalAgent, "bot"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{w.owner.ID, w.operator.ID, w.member.ID} {
		if _, err := s.SetPassword(ctx, "system", id, testRecord(fmt.Sprint(id)), "test", w.now); err != nil {
			t.Fatal(err)
		}
	}
	enrollTOTP(t, s, w.owner.ID)
	enrollTOTP(t, s, w.operator.ID)
	w.ownerS = w.session(w.owner.ID, true)
	w.operatorS = w.session(w.operator.ID, true)
	w.memberS = w.session(w.member.ID, true)
	return w
}

// session issues id a renewable sign-in session, made by the person
// themself, with a standing password proof when proven.
func (w *passkeyWorld) session(id int64, proven bool) int64 {
	w.t.Helper()
	c, _, err := w.s.CreateRenewableCredential(w.ctx, "system", id, "Browser", 30*24*time.Hour)
	if err != nil {
		w.t.Fatal(err)
	}
	w.exec("UPDATE credentials SET self_made = 1 WHERE id = ?", c.ID)
	if proven {
		w.prove(c.ID, 0)
	}
	return c.ID
}

// prove gives credential id a standing proof, made with passkey when it is
// not 0.
func (w *passkeyWorld) prove(id, passkey int64) {
	w.t.Helper()
	until := w.now.Add(schema.RecentAuthLifetimeSeconds * time.Second).UnixMilli()
	var pk any
	if passkey != 0 {
		pk = passkey
	}
	w.exec("UPDATE credentials SET recent_auth_until = ?, recent_auth_passkey_id = ? WHERE id = ?", until, pk, id)
}

func (w *passkeyWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.s.db.Exec(q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func randomCredentialID(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func (w *passkeyWorld) registration(principal, cred int64, credID []byte) PasskeyRegistration {
	return PasskeyRegistration{
		PrincipalID: principal, CredentialID: cred, RPID: testRPID, Label: "key",
		CredentialIDBytes: credID, PublicKey: []byte{1, 2, 3}, Algorithm: -7, UserVerified: true,
	}
}

func (w *passkeyWorld) register(principal, cred int64) Passkey {
	w.t.Helper()
	k, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(principal, cred, randomCredentialID(w.t)), w.now)
	if err != nil {
		w.t.Fatalf("RegisterPasskey(%d) = %v", principal, err)
	}
	return k
}

func (w *passkeyWorld) liveIDs(principal int64) []int64 {
	w.t.Helper()
	list, err := w.s.ListPasskeys(w.ctx, principal)
	if err != nil {
		w.t.Fatal(err)
	}
	ids := []int64{}
	for _, k := range list {
		ids = append(ids, k.ID)
	}
	return ids
}

func (w *passkeyWorld) credentialLive(id int64) bool {
	w.t.Helper()
	var revoked *int64
	if err := w.s.db.QueryRow("SELECT revoked_at FROM credentials WHERE id = ?", id).Scan(&revoked); err != nil {
		w.t.Fatal(err)
	}
	return revoked == nil
}

func (w *passkeyWorld) proofOf(id int64) (until, passkey *int64) {
	w.t.Helper()
	if err := w.s.db.QueryRow("SELECT recent_auth_until, recent_auth_passkey_id FROM credentials WHERE id = ?", id).Scan(&until, &passkey); err != nil {
		w.t.Fatal(err)
	}
	return until, passkey
}

// Who may register, and how (design §9.4, §8.4; ADR-025 decision 2).
func TestRegisterPasskeyWho(t *testing.T) {
	for _, tt := range []struct {
		name       string
		setup      func(w *passkeyWorld) (principal, cred int64)
		want       error
		with       schema.PasskeyRegisteredWith
		opConfirms bool
	}{
		{"member on a password proof", func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.memberS }, nil, schema.PasskeyRegisteredWithPassword, false},
		{"enrolled operator on a two-factor proof", func(w *passkeyWorld) (int64, int64) { return w.operator.ID, w.operatorS }, nil, schema.PasskeyRegisteredWithTwoFactor, true},
		{"owner on a two-factor proof", func(w *passkeyWorld) (int64, int64) { return w.owner.ID, w.ownerS }, nil, schema.PasskeyRegisteredWithTwoFactor, true},
		{"operator with no second factor", func(w *passkeyWorld) (int64, int64) {
			w.exec("DELETE FROM totp WHERE principal_id = ?", w.operator.ID)
			return w.operator.ID, w.operatorS
		}, ErrPasskeyNotAllowed, "", false},
		{"operator whose proof predates the second factor", func(w *passkeyWorld) (int64, int64) {
			w.exec("UPDATE totp SET enrolled_at = ? WHERE principal_id = ?", w.now.UnixMilli()+1, w.operator.ID)
			return w.operator.ID, w.operatorS
		}, ErrPasskeyNotAllowed, "", false},
		{"no standing proof", func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.session(w.member.ID, false) }, ErrReauthRequired, "", false},
		{"a proof that ran out", func(w *passkeyWorld) (int64, int64) {
			w.exec("UPDATE credentials SET recent_auth_until = ? WHERE id = ?", w.now.UnixMilli(), w.memberS)
			return w.member.ID, w.memberS
		}, ErrReauthRequired, "", false},
		{"a session someone else made", func(w *passkeyWorld) (int64, int64) {
			w.exec("UPDATE credentials SET self_made = 0 WHERE id = ?", w.memberS)
			return w.member.ID, w.memberS
		}, ErrPasskeyNotAllowed, "", false},
		{"a script credential", func(w *passkeyWorld) (int64, int64) {
			c, _, err := w.s.CreateCredential(w.ctx, "system", w.member.ID, "cli", nil)
			if err != nil {
				w.t.Fatal(err)
			}
			w.exec("UPDATE credentials SET self_made = 1 WHERE id = ?", c.ID)
			w.prove(c.ID, 0)
			return w.member.ID, c.ID
		}, ErrPasskeyNotAllowed, "", false},
		{"an agent", func(w *passkeyWorld) (int64, int64) { return w.agent.ID, w.session(w.agent.ID, true) }, ErrPasskeyNotAllowed, "", false},
		{"a guest", func(w *passkeyWorld) (int64, int64) {
			ch, err := w.s.CreateChannel(w.ctx, "lobby")
			if err != nil {
				w.t.Fatal(err)
			}
			g, err := w.s.CreateGuest(w.ctx, "system", NewGuest{Label: "visitor", Origin: schema.GuestOriginAddress, Channels: []int64{ch.ID}, Idle: time.Hour, Absolute: 2 * time.Hour})
			if err != nil {
				w.t.Fatal(err)
			}
			w.exec("UPDATE credentials SET self_made = 1 WHERE id = ?", g.Credential.ID)
			w.prove(g.Credential.ID, 0)
			return g.Principal.ID, g.Credential.ID
		}, ErrPasskeyNotAllowed, "", false},
		{"another person's session", func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.ownerS }, ErrLoginStale, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			principal, cred := tt.setup(w)
			_, beginErr := w.s.BeginPasskeyRegistration(w.ctx, principal, cred, testRPID, w.now)
			k, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(principal, cred, randomCredentialID(t)), w.now)
			if tt.want != nil {
				if !errors.Is(beginErr, tt.want) || !errors.Is(err, tt.want) {
					t.Fatalf("begin = %v, register = %v, want %v", beginErr, err, tt.want)
				}
				if ids := w.liveIDs(principal); len(ids) != 0 {
					t.Errorf("a refused registration stored %v", ids)
				}
				return
			}
			if beginErr != nil || err != nil {
				t.Fatalf("begin = %v, register = %v", beginErr, err)
			}
			if k.RegisteredWith != tt.with || k.OperatorConfirmed != tt.opConfirms || k.RegisteredBy != 0 {
				t.Errorf("registered %+v, want with %s, operator_confirmed %t, no parent", k, tt.with, tt.opConfirms)
			}
			notices, err := w.s.ListAccountNotices(w.ctx, principal)
			if err != nil {
				t.Fatal(err)
			}
			if len(notices) == 0 || notices[0].Kind != schema.AccountNoticeKindPasskeyAdded ||
				notices[0].DeviceName != "key" || notices[0].ByName != "Browser" {
				t.Errorf("notices = %+v, want a passkey_added naming the passkey and the sign-in", notices)
			}
		})
	}
}

// A credential id is stored once, ever: another person's, the same
// person's and a removed one all collide.
func TestRegisterPasskeyCollidingCredentialID(t *testing.T) {
	for _, tt := range []struct {
		name  string
		first func(w *passkeyWorld) int64 // registers credID, returns its principal
		again func(w *passkeyWorld) (int64, int64)
	}{
		{"same person", func(w *passkeyWorld) int64 { return w.member.ID }, func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.memberS }},
		{"another person", func(w *passkeyWorld) int64 { return w.owner.ID }, func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.memberS }},
	} {
		for _, removed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s removed=%t", tt.name, removed), func(t *testing.T) {
				w := newPasskeyWorld(t)
				credID := randomCredentialID(t)
				p := tt.first(w)
				sess := map[int64]int64{w.member.ID: w.memberS, w.owner.ID: w.ownerS}[p]
				k, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(p, sess, credID), w.now)
				if err != nil {
					t.Fatal(err)
				}
				if removed {
					w.exec("UPDATE passkeys SET removed_at = 1, removed_reason = 'removed' WHERE id = ?", k.ID)
				}
				principal, cred := tt.again(w)
				if _, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(principal, cred, credID), w.now); !errors.Is(err, ErrPasskeyCredentialTaken) {
					t.Errorf("a second registration of the id = %v, want ErrPasskeyCredentialTaken", err)
				}
			})
		}
	}
}

// A passkey proof registers with "passkey" under it (P3), and a session a
// passkey minted makes the new one its child too.
func TestRegisterPasskeyChainParent(t *testing.T) {
	w := newPasskeyWorld(t)
	parent := w.register(w.member.ID, w.memberS)
	w.prove(w.memberS, parent.ID)
	child := w.register(w.member.ID, w.memberS)
	if child.RegisteredWith != schema.PasskeyRegisteredWithPassword && child.RegisteredWith != schema.PasskeyRegisteredWithPasskey {
		t.Fatalf("child registered with %s", child.RegisteredWith)
	}
	if child.RegisteredWith != schema.PasskeyRegisteredWithPasskey || child.RegisteredBy != parent.ID {
		t.Errorf("child = %+v, want registered with passkey under %d", child, parent.ID)
	}
	minted := w.session(w.member.ID, true)
	w.exec("UPDATE credentials SET minted_by_passkey_id = ? WHERE id = ?", child.ID, minted)
	grandchild := w.register(w.member.ID, minted)
	if grandchild.RegisteredWith != schema.PasskeyRegisteredWithPassword || grandchild.RegisteredBy != child.ID {
		t.Errorf("grandchild = %+v, want a password registration under the minting passkey %d", grandchild, child.ID)
	}
	// Removing the root takes the whole chain (R1 c).
	res, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.ownSession(w.member.ID), PasskeyID: parent.ID, Own: true, RPID: testRPID}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{parent.ID, child.ID, grandchild.ID}; !slices.Equal(res.Removed, want) {
		t.Errorf("removed %v, want %v", res.Removed, want)
	}
	if ids := w.liveIDs(w.member.ID); len(ids) != 0 {
		t.Errorf("left %v", ids)
	}
	if w.credentialLive(minted) {
		t.Error("the session the child minted survived its removal")
	}
}

// ownSession is a fresh proven session of id, so a removal's own proof is
// not one a removal clears.
func (w *passkeyWorld) ownSession(id int64) int64 { return w.session(id, true) }

// A removal revokes every credential its passkeys minted, a kept one
// included, and clears every proof made with them (R1 a, b).
func TestRemovePasskeyRevokesWhatItMade(t *testing.T) {
	w := newPasskeyWorld(t)
	k := w.register(w.member.ID, w.memberS)
	other := w.register(w.member.ID, w.memberS)
	kept := w.session(w.member.ID, false)
	w.exec("UPDATE credentials SET minted_by_passkey_id = ?, kept = 1 WHERE id = ?", k.ID, kept)
	proven := w.session(w.member.ID, false)
	w.prove(proven, k.ID)
	unrelated := w.session(w.member.ID, false)
	w.exec("UPDATE credentials SET minted_by_passkey_id = ? WHERE id = ?", other.ID, unrelated)

	res, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Removed, []int64{k.ID}) {
		t.Errorf("removed %v", res.Removed)
	}
	if w.credentialLive(kept) {
		t.Error("the kept credential the passkey minted is live")
	}
	if !w.credentialLive(proven) {
		t.Error("a session proven with the passkey was revoked: only its proof goes")
	}
	if until, pk := w.proofOf(proven); until != nil || pk != nil {
		t.Errorf("the proof made with the passkey stands: %v %v", until, pk)
	}
	if !w.credentialLive(unrelated) || !w.credentialLive(w.memberS) {
		t.Error("a credential the passkey did not make was revoked")
	}
	notices, err := w.s.ListAccountNotices(w.ctx, w.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n := notices[0]; n.Kind != schema.AccountNoticeKindPasskeyRemoved || n.ByName != "" {
		t.Errorf("last notice %+v, want passkey_removed by the holder", n)
	}
}

// Who may remove or read someone else's passkeys, and the last-factor
// guards (design §3.2, §4, §9.4; P1).
func TestRemovePasskeyWho(t *testing.T) {
	for _, tt := range []struct {
		name  string
		run   func(w *passkeyWorld) error
		want  error
		gone  bool
		check func(w *passkeyWorld)
	}{
		{"holder removes their own", func(w *passkeyWorld) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, nil, true, nil},
		{"own route names another's", func(w *passkeyWorld) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.ownerS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyNotFound, false, nil},
		{"other route names the caller's own", func(w *passkeyWorld) error {
			k := w.register(w.owner.ID, w.ownerS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.ownerS, PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyNotFound, false, nil},
		{"owner removes a member's", func(w *passkeyWorld) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.ownerS, PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, nil, true, func(w *passkeyWorld) {
			notices, _ := w.s.ListAccountNotices(w.ctx, w.member.ID)
			if n := notices[0]; n.Kind != schema.AccountNoticeKindPasskeyRemoved || n.ByName != "root" {
				w.t.Errorf("notice %+v, want passkey_removed by root", n)
			}
		}},
		{"member removes another member's", func(w *passkeyWorld) error {
			other, err := w.s.CreatePrincipal(w.ctx, PrincipalHuman, "ivy")
			if err != nil {
				w.t.Fatal(err)
			}
			if _, err := w.s.SetPassword(w.ctx, "system", other.ID, testRecord("ivy"), "test", w.now); err != nil {
				w.t.Fatal(err)
			}
			k := w.register(other.ID, w.session(other.ID, true))
			_, err = w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyNotFound, false, nil},
		{"operator who is not an owner removes an operator's", func(w *passkeyWorld) error {
			k := w.register(w.owner.ID, w.ownerS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.operator.ID, CredentialID: w.operatorS, PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyNotFound, false, nil},
		{"owner removes an operator's", func(w *passkeyWorld) error {
			k := w.register(w.operator.ID, w.operatorS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.ownerS, PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, nil, true, nil},
		{"no standing proof", func(w *passkeyWorld) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.session(w.member.ID, false), PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, ErrReauthRequired, false, nil},
		{"operator's own last factor", func(w *passkeyWorld) error {
			k := w.register(w.operator.ID, w.operatorS)
			w.exec("DELETE FROM totp WHERE principal_id = ?", w.operator.ID)
			w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.operator.ID, CredentialID: w.operatorS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyLastFactor, false, nil},
		{"operator's own, a second factor left", func(w *passkeyWorld) error {
			k := w.register(w.operator.ID, w.operatorS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.operator.ID, CredentialID: w.operatorS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, nil, true, nil},
		{"an agent", func(w *passkeyWorld) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.agent.ID, CredentialID: w.session(w.agent.ID, true), PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, ErrPasskeyNotAllowed, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			err := tt.run(w)
			if !errors.Is(err, tt.want) {
				t.Fatalf("RemovePasskey = %v, want %v", err, tt.want)
			}
			var live int
			if err := w.s.db.QueryRow("SELECT COUNT(*) FROM passkeys WHERE removed_at IS NULL").Scan(&live); err != nil {
				t.Fatal(err)
			}
			if tt.gone != (live == 0) {
				t.Errorf("live passkeys after = %d, want gone %t", live, tt.gone)
			}
			if tt.check != nil {
				tt.check(w)
			}
		})
	}
}

func TestPrincipalPasskeysWho(t *testing.T) {
	for _, tt := range []struct {
		name   string
		actor  func(w *passkeyWorld) (int64, int64)
		target func(w *passkeyWorld) int64
		want   error
	}{
		{"owner reads a member's", func(w *passkeyWorld) (int64, int64) { return w.owner.ID, w.ownerS }, func(w *passkeyWorld) int64 { return w.member.ID }, nil},
		{"owner reads an operator's", func(w *passkeyWorld) (int64, int64) { return w.owner.ID, w.ownerS }, func(w *passkeyWorld) int64 { return w.operator.ID }, nil},
		{"operator reads an owner's", func(w *passkeyWorld) (int64, int64) { return w.operator.ID, w.operatorS }, func(w *passkeyWorld) int64 { return w.owner.ID }, ErrPrincipalNotFound},
		{"member reads a member's", func(w *passkeyWorld) (int64, int64) { return w.member.ID, w.memberS }, func(w *passkeyWorld) int64 { return w.member.ID }, ErrPrincipalNotFound},
		{"unknown target", func(w *passkeyWorld) (int64, int64) { return w.owner.ID, w.ownerS }, func(*passkeyWorld) int64 { return 9999 }, ErrPrincipalNotFound},
		{"no proof", func(w *passkeyWorld) (int64, int64) { return w.owner.ID, w.session(w.owner.ID, false) }, func(w *passkeyWorld) int64 { return w.member.ID }, ErrReauthRequired},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			w.register(w.member.ID, w.memberS)
			actor, cred := tt.actor(w)
			list, err := w.s.PrincipalPasskeys(w.ctx, actor, cred, tt.target(w), w.now)
			if !errors.Is(err, tt.want) {
				t.Fatalf("PrincipalPasskeys = %v, want %v", err, tt.want)
			}
			if err == nil && tt.target(w) == w.member.ID && len(list) != 1 {
				t.Errorf("listed %d, want 1", len(list))
			}
		})
	}
}

// Promotion from member removes every passkey (ADR-025 decision 2, M3).
func TestPromotionRemovesPasskeys(t *testing.T) {
	w := newPasskeyWorld(t)
	k := w.register(w.member.ID, w.memberS)
	res, err := w.s.SetRole(w.ctx, "test", w.owner.ID, w.member.ID, RoleOperator, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.PasskeysRemoved, []int64{k.ID}) {
		t.Errorf("PasskeysRemoved = %v, want [%d]", res.PasskeysRemoved, k.ID)
	}
	if ids := w.liveIDs(w.member.ID); len(ids) != 0 {
		t.Errorf("left %v", ids)
	}
	// The owner mark on an existing operator is not a promotion from
	// member: the operator keeps theirs.
	op := w.register(w.operator.ID, w.operatorS)
	owner := true
	if _, err := w.s.SetRole(w.ctx, "test", w.owner.ID, w.operator.ID, RoleOperator, &owner); err != nil {
		t.Fatal(err)
	}
	if ids := w.liveIDs(w.operator.ID); !slices.Equal(ids, []int64{op.ID}) {
		t.Errorf("an operator made owner has %v, want [%d]", ids, op.ID)
	}
}

// A password change and the holder's own sign-out everywhere remove the
// passkeys not kept: a member's all, an operator's two_factor ones (R1,
// R2, F1, P4).
func TestChangePasswordAndSignOutPasskeys(t *testing.T) {
	for _, tt := range []struct {
		name     string
		operator bool
		signOut  bool
		selfMade bool
		keep     bool // keep the second passkey
	}{
		{"member change, keep none", false, false, true, false},
		{"member change, keep one", false, false, true, true},
		{"operator change, keep none", true, false, true, false},
		{"operator change, keep one", true, false, true, true},
		{"member sign-out, keep none", false, true, true, false},
		{"member sign-out, keep one", false, true, true, true},
		{"operator sign-out, keep one", true, true, true, true},
		{"sign-out from a session someone else made", false, true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			p, sess := w.member, w.memberS
			if tt.operator {
				p, sess = w.operator, w.operatorS
			}
			a := w.register(p.ID, sess)
			b := w.register(p.ID, sess)
			// A child of b, registered on b's proof.
			w.prove(sess, b.ID)
			c := w.register(p.ID, sess)
			w.prove(sess, 0)
			var keep []int64
			if tt.keep {
				keep = []int64{b.ID, 9999}
			}
			var removed []int64
			if tt.signOut {
				if !tt.selfMade {
					w.exec("UPDATE credentials SET self_made = 0 WHERE id = ?", sess)
				}
				_, out, err := w.s.SignOutEverywhere(w.ctx, "test", p.ID, OwnSignOut{CredentialID: sess, KeepPasskeys: keep}, true)
				if err != nil {
					t.Fatal(err)
				}
				if !tt.selfMade {
					if out.PasskeysLeft != schema.PasskeysLeftNotSelfMade || len(out.Removed) != 0 || out.Removed == nil {
						t.Errorf("not self-made: %+v, want none removed and not_self_made", out)
					}
					if ids := w.liveIDs(p.ID); len(ids) != 3 {
						t.Errorf("left %v, want all three", ids)
					}
					return
				}
				removed = out.Removed
			} else {
				c2, found, err := w.s.LoginCandidate(w.ctx, p.Name)
				if err != nil || !found {
					t.Fatal(err)
				}
				in := PasswordChange{PrincipalID: p.ID, CredentialID: sess, AuthGeneration: c2.AuthGeneration,
					Record: c2.Record, NewRecord: testRecord("new"), KeepPasskeys: keep}
				if tt.operator {
					in.SecondFactor = stepCheck(10)
				}
				res, err := w.s.ChangePassword(w.ctx, "test", in, w.now)
				if err != nil {
					t.Fatal(err)
				}
				removed = res.PasskeysRemoved
			}
			// a and b are the operator's two_factor passkeys or the
			// member's password ones; c is registered with b's proof. A
			// member keeps only what is named, so c goes unless named; an
			// operator loses only two_factor ones and their chains, so c
			// stays with a kept b.
			want := []int64{a.ID, b.ID, c.ID}
			switch {
			case tt.keep && tt.operator:
				want = []int64{a.ID}
			case tt.keep:
				want = []int64{a.ID, c.ID}
			}
			if removed == nil || !slices.Equal(removed, want) {
				t.Errorf("removed %v, want %v", removed, want)
			}
		})
	}
}

// A reset removes a member's every passkey and an operator's two_factor
// ones (ADR-025 decision 5).
func TestResetPasswordPasskeys(t *testing.T) {
	for _, operator := range []bool{false, true} {
		t.Run(fmt.Sprintf("operator=%t", operator), func(t *testing.T) {
			w := newPasskeyWorld(t)
			p, sess := w.member, w.memberS
			if operator {
				p, sess = w.operator, w.operatorS
			}
			k := w.register(p.ID, sess)
			res, err := w.s.resetPassword(w.ctx, testRecord("reset"), w.now, func(execer, time.Time) (passwordResetFactor, error) {
				return passwordResetFactor{principalID: p.ID, actor: "test", auditDetail: "test", noticeKind: schema.AccountNoticeKindPasswordResetWithRecoveryCode}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.PasskeysRemoved, []int64{k.ID}) {
				t.Errorf("removed %v, want [%d]", res.PasskeysRemoved, k.ID)
			}
		})
	}
}

// A restore revokes every passkey and names the operators left with
// nothing usable (design §7.2).
func TestRestoreRevokesPasskeys(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(w.member.ID, w.memberS)
	w.register(w.operator.ID, w.operatorS)
	w.exec("DELETE FROM totp WHERE principal_id = ?", w.operator.ID)
	w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
	res, err := w.s.InvalidateRestored(w.ctx, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if res.PasskeysRevoked != 2 {
		t.Errorf("PasskeysRevoked = %d, want 2", res.PasskeysRevoked)
	}
	if !slices.Equal(res.SetupUnfinished, []string{"opal"}) {
		t.Errorf("SetupUnfinished = %v, want [opal]", res.SetupUnfinished)
	}
	var reason string
	if err := w.s.db.QueryRow("SELECT DISTINCT removed_reason FROM passkeys").Scan(&reason); err != nil || reason != PasskeyRemovedRestore {
		t.Errorf("removed_reason = %q, %v", reason, err)
	}
}

// An RP ID change keeps every row, and the passkeys of the old one are
// unusable until it is set back (design §6.4).
func TestStartPasskeysRPIDChange(t *testing.T) {
	w := newPasskeyWorld(t)
	if st, err := w.s.StartPasskeys(w.ctx, testRPID, "https://"+testRPID, w.now); err != nil || !st.Changed {
		t.Fatalf("first start = %+v, %v", st, err)
	}
	k := w.register(w.member.ID, w.memberS)
	if st, err := w.s.StartPasskeys(w.ctx, testRPID, "https://"+testRPID, w.now); err != nil || st.Changed || st.Unusable != 0 {
		t.Errorf("an unchanged start = %+v, %v", st, err)
	}
	st, err := w.s.StartPasskeys(w.ctx, "other.example.org", "https://other.example.org", w.now)
	if err != nil || !st.Changed || st.Unusable != 1 || st.PreviousRPID != testRPID {
		t.Errorf("a changed start = %+v, %v", st, err)
	}
	list, err := w.s.ListPasskeys(w.ctx, w.member.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if wire := list[0].Wire("other.example.org"); wire.Usable {
		t.Error("a passkey of the old RP ID is usable")
	}
	if wire := k.Wire(testRPID); !wire.Usable {
		t.Error("a passkey of the RP ID is not usable")
	}
}

// A removal and a registration under the removed passkey's proof race:
// whichever commits first, no live passkey hangs under a removed one.
func TestRemoveAndRegisterRace(t *testing.T) {
	for i := 0; i < 8; i++ {
		w := newPasskeyWorld(t)
		parent := w.register(w.member.ID, w.memberS)
		proven := w.session(w.member.ID, false)
		w.prove(proven, parent.ID)
		var wg sync.WaitGroup
		var regErr, remErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, regErr = w.s.RegisterPasskey(w.ctx, "test", w.registration(w.member.ID, proven, randomCredentialID(t)), w.now)
		}()
		go func() {
			defer wg.Done()
			_, remErr = w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: parent.ID, Own: true, RPID: testRPID}, w.now)
		}()
		wg.Wait()
		if remErr != nil {
			t.Fatalf("remove = %v", remErr)
		}
		if regErr != nil && !errors.Is(regErr, ErrReauthRequired) {
			t.Fatalf("register = %v", regErr)
		}
		if ids := w.liveIDs(w.member.ID); len(ids) != 0 {
			t.Fatalf("live after the race: %v (register %v)", ids, regErr)
		}
	}
}

// An operator's registration is two_factor only on a proof made after the
// TOTP was confirmed, and a proof slides (ADR-012 step-up amendment, item
// 3), so when it was made is recent_auth_since, not its end less the
// lifetime: a password-only proof from before the TOTP, slid past it, is
// no two-factor proof (issues #3084, #3100).
func TestRegisterPasskeyOperatorProofMadeAt(t *testing.T) {
	for _, tt := range []struct {
		name    string
		sinceMs func(w *passkeyWorld, totpAt int64) int64
		want    error
	}{
		{"made after the TOTP", func(_ *passkeyWorld, totpAt int64) int64 { return totpAt + 1 }, nil},
		{"made before the TOTP, slid past it", func(_ *passkeyWorld, totpAt int64) int64 { return totpAt - 1 }, ErrPasskeyNotAllowed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			totpAt := w.now.Add(-20 * time.Minute).UnixMilli()
			w.exec("UPDATE totp SET enrolled_at = ? WHERE principal_id = ?", totpAt, w.operator.ID)
			// The proof stands until ten minutes from now, as a slid one does:
			// its end less the lifetime is now, after the TOTP, in both cases.
			w.exec("UPDATE credentials SET recent_auth_since = ? WHERE id = ?", tt.sinceMs(w, totpAt), w.operatorS)
			_, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(w.operator.ID, w.operatorS, randomCredentialID(t)), w.now)
			if !errors.Is(err, tt.want) {
				t.Fatalf("RegisterPasskey = %v, want %v", err, tt.want)
			}
		})
	}
}

// An operator's proof made with a passkey registers another only when that
// passkey counts for them: confirmed for operator use, and of this server's
// name (design §9.4).
func TestRegisterPasskeyOperatorPasskeyProofCounts(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change string
		want   error
	}{
		{"confirmed, this server name", "", nil},
		{"not confirmed for operator use", "UPDATE passkeys SET operator_confirmed = 0 WHERE id = ?", ErrReauthRequired},
		{"another server name", "UPDATE passkeys SET rp_id = 'old.example.org' WHERE id = ?", ErrReauthRequired},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			k := w.setupRoot(w.operator.ID, w.operatorS)
			if tt.change != "" {
				w.exec(tt.change, k.ID)
			}
			w.prove(w.operatorS, k.ID)
			_, err := w.s.RegisterPasskey(w.ctx, "test", w.registration(w.operator.ID, w.operatorS, randomCredentialID(t)), w.now)
			if !errors.Is(err, tt.want) {
				t.Fatalf("RegisterPasskey = %v, want %v", err, tt.want)
			}
		})
	}
}

// Reading another person's passkeys asks no proof where operators sign in
// like members (ADR-012 amendment, issue #3093), but still a full sign-in
// session; removing them, a required process's mark, the holder's own
// removal and registration still ask the proof (Nick, 2026-12-24).
func TestOtherPasskeysProofAsMembers(t *testing.T) {
	for _, tt := range []struct {
		name         string
		passwordOnly bool
		marked       bool
		run          func(w *passkeyWorld, ctx context.Context) error
		want         error
	}{
		{"as members: list another's on a session with no proof", true, false, func(w *passkeyWorld, ctx context.Context) error {
			_, err := w.s.PrincipalPasskeys(ctx, w.owner.ID, w.session(w.owner.ID, false), w.member.ID, w.now)
			return err
		}, nil},
		{"as members: remove another's on a session with no proof", true, false, func(w *passkeyWorld, ctx context.Context) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.session(w.owner.ID, false), PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, ErrReauthRequired},
		{"as members: remove another's with a standing proof", true, false, func(w *passkeyWorld, ctx context.Context) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.session(w.owner.ID, true), PasskeyID: k.ID, RPID: testRPID}, w.now)
			return err
		}, nil},
		{"as members: a script credential", true, false, func(w *passkeyWorld, ctx context.Context) error {
			c, _, err := w.s.CreateCredential(ctx, "system", w.owner.ID, "cli", nil)
			if err != nil {
				w.t.Fatal(err)
			}
			_, err = w.s.PrincipalPasskeys(ctx, w.owner.ID, c.ID, w.member.ID, w.now)
			return err
		}, ErrReauthRequired},
		{"as members: another person's session", true, false, func(w *passkeyWorld, ctx context.Context) error {
			_, err := w.s.PrincipalPasskeys(ctx, w.owner.ID, w.memberS, w.member.ID, w.now)
			return err
		}, ErrLoginStale},
		{"as members: own removal with no proof", true, false, func(w *passkeyWorld, ctx context.Context) error {
			k := w.register(w.member.ID, w.memberS)
			_, err := w.s.RemovePasskey(ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.session(w.member.ID, false), PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now)
			return err
		}, ErrReauthRequired},
		{"as members: registration with no proof", true, false, func(w *passkeyWorld, ctx context.Context) error {
			s := w.session(w.member.ID, false)
			_, err := w.s.RegisterPasskey(ctx, "test", w.registration(w.member.ID, s, randomCredentialID(w.t)), w.now)
			return err
		}, ErrReauthRequired},
		{"a required process's request on an as-members store", true, true, func(w *passkeyWorld, ctx context.Context) error {
			_, err := w.s.PrincipalPasskeys(ctx, w.owner.ID, w.session(w.owner.ID, false), w.member.ID, w.now)
			return err
		}, ErrReauthRequired},
		{"required: list another's with no proof", false, false, func(w *passkeyWorld, ctx context.Context) error {
			_, err := w.s.PrincipalPasskeys(ctx, w.owner.ID, w.session(w.owner.ID, false), w.member.ID, w.now)
			return err
		}, ErrReauthRequired},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			if _, err := w.s.StartMode(w.ctx, ModeNormal, tt.passwordOnly, w.now); err != nil {
				t.Fatal(err)
			}
			ctx := w.ctx
			if tt.marked {
				ctx = WithOperatorTOTPRequired(ctx)
			}
			if err := tt.run(w, ctx); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

// A registration and a holder's own removal are writes that used the proof:
// each slides it, in its transaction (step-up amendment, item 3).
func TestPasskeyWritesSlideTheProof(t *testing.T) {
	w := newPasskeyWorld(t)
	since := w.now.Add(-5 * time.Minute).UnixMilli()
	w.exec("UPDATE credentials SET recent_auth_since = ?, recent_auth_until = ? WHERE id = ?", since, w.now.Add(time.Minute).UnixMilli(), w.memberS)
	k := w.register(w.member.ID, w.memberS)
	until, _ := w.proofOf(w.memberS)
	want := w.now.Add(schema.RecentAuthLifetimeSeconds * time.Second).UnixMilli()
	if until == nil || *until != want {
		t.Fatalf("after registering, the proof ends at %v, want %d", until, want)
	}
	later := w.now.Add(3 * time.Minute)
	if _, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: k.ID, Own: true, RPID: testRPID}, later); err != nil {
		t.Fatal(err)
	}
	until, _ = w.proofOf(w.memberS)
	want = later.Add(schema.RecentAuthLifetimeSeconds * time.Second).UnixMilli()
	if until == nil || *until != want {
		t.Fatalf("after removing, the proof ends at %v, want %d", until, want)
	}
}

// setupRoot registers a passkey for the operator and rewrites it as the
// setup page will register it (PK4): registered_with setup, no parent,
// confirmed for operator use.
func (w *passkeyWorld) setupRoot(principal, cred int64) Passkey {
	w.t.Helper()
	k := w.register(principal, cred)
	w.exec("UPDATE passkeys SET registered_with = 'setup', registered_by_passkey_id = NULL, operator_confirmed = 1 WHERE id = ?", k.ID)
	k.RegisteredWith, k.RegisteredBy, k.OperatorConfirmed = schema.PasskeyRegisteredWithSetup, 0, true
	return k
}

// registerUnder registers a passkey on a proof made with parent: it is
// registered with "passkey", parent its parent. The session's own password
// proof is put back after.
func (w *passkeyWorld) registerUnder(principal, cred, parent int64) Passkey {
	w.t.Helper()
	w.prove(cred, parent)
	k := w.register(principal, cred)
	w.prove(cred, 0)
	if k.RegisteredWith != schema.PasskeyRegisteredWithPasskey || k.RegisteredBy != parent {
		w.t.Fatalf("registered %+v, want with passkey under %d", k, parent)
	}
	return k
}

// operatorChange is the operator's own password change, naming nothing.
func (w *passkeyWorld) operatorChange() []int64 {
	w.t.Helper()
	c, found, err := w.s.LoginCandidate(w.ctx, w.operator.Name)
	if err != nil || !found {
		w.t.Fatal(err)
	}
	res, err := w.s.ChangePassword(w.ctx, "test", PasswordChange{PrincipalID: w.operator.ID, CredentialID: w.operatorS,
		AuthGeneration: c.AuthGeneration, Record: c.Record, NewRecord: testRecord("new"), SecondFactor: stepCheck(10)}, w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	return res.PasskeysRemoved
}

// R2: an operator's password change, own sign-out everywhere and
// recovery-code reset remove every two_factor passkey (T) with its chain
// (P, registered under T) and keep a setup-registered one (S).
func TestOperatorRemovalsKeepSetupPasskeys(t *testing.T) {
	for _, tt := range []struct {
		name string
		run  func(w *passkeyWorld) []int64
	}{
		{"password change", (*passkeyWorld).operatorChange},
		{"own sign-out everywhere", func(w *passkeyWorld) []int64 {
			_, out, err := w.s.SignOutEverywhere(w.ctx, "test", w.operator.ID, OwnSignOut{CredentialID: w.operatorS}, true)
			if err != nil {
				w.t.Fatal(err)
			}
			return out.Removed
		}},
		{"recovery-code reset", func(w *passkeyWorld) []int64 {
			res, err := w.s.resetPassword(w.ctx, testRecord("reset"), w.now, func(execer, time.Time) (passwordResetFactor, error) {
				return passwordResetFactor{principalID: w.operator.ID, actor: "test", auditDetail: "test", noticeKind: schema.AccountNoticeKindPasswordResetWithRecoveryCode}, nil
			})
			if err != nil {
				w.t.Fatal(err)
			}
			return res.PasskeysRemoved
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			s := w.setupRoot(w.operator.ID, w.operatorS)
			tk := w.register(w.operator.ID, w.operatorS)
			if tk.RegisteredWith != schema.PasskeyRegisteredWithTwoFactor || tk.RegisteredBy != 0 {
				t.Fatalf("T = %+v, want two_factor with no parent", tk)
			}
			p := w.registerUnder(w.operator.ID, w.operatorS, tk.ID)
			if got := tt.run(w); !slices.Equal(got, []int64{tk.ID, p.ID}) {
				t.Errorf("removed %v, want T and P %v", got, []int64{tk.ID, p.ID})
			}
			if got := w.liveIDs(w.operator.ID); !slices.Equal(got, []int64{s.ID}) {
				t.Errorf("left %v, want the setup passkey %d", got, s.ID)
			}
		})
	}
}

// F1: a two_factor passkey T registered on a password-and-code proof from a
// session the setup passkey S minted has S as its parent, yet goes with a
// password change, and S stays; a passkey registered inside S's own
// standing proof is kept (the residual) and goes when S is removed.
func TestOperatorTwoFactorUnderSetupRoot(t *testing.T) {
	w := newPasskeyWorld(t)
	s := w.setupRoot(w.operator.ID, w.operatorS)
	minted := w.session(w.operator.ID, true)
	w.exec("UPDATE credentials SET minted_by_passkey_id = ? WHERE id = ?", s.ID, minted)
	tk := w.register(w.operator.ID, minted)
	if tk.RegisteredWith != schema.PasskeyRegisteredWithTwoFactor || tk.RegisteredBy != s.ID {
		t.Fatalf("T = %+v, want two_factor under S %d", tk, s.ID)
	}
	residual := w.registerUnder(w.operator.ID, minted, s.ID)
	if got := w.operatorChange(); !slices.Equal(got, []int64{tk.ID}) {
		t.Errorf("the change removed %v, want T alone %v", got, []int64{tk.ID})
	}
	if got := w.liveIDs(w.operator.ID); !slices.Equal(got, []int64{s.ID, residual.ID}) {
		t.Errorf("left %v, want S and the residual %v", got, []int64{s.ID, residual.ID})
	}
	res, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.operator.ID, CredentialID: w.ownSession(w.operator.ID), PasskeyID: s.ID, Own: true, RPID: testRPID}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Removed, []int64{s.ID, residual.ID}) {
		t.Errorf("removing S removed %v, want S and the residual", res.Removed)
	}
}

// P1: the last-factor 409 is decided on the state after the chain. With
// two setup roots either goes alone and the second is refused; a parent
// whose child is the only other factor is refused, and nothing changes; an
// owner's removal of the same leaves the operator setup unfinished.
func TestOperatorLastFactorAfterChain(t *testing.T) {
	for _, tt := range []struct {
		name string
		run  func(w *passkeyWorld) error
		want error
		left int
	}{
		{"two setup roots: the first alone", func(w *passkeyWorld) error {
			a := w.setupRoot(w.operator.ID, w.operatorS)
			w.setupRoot(w.operator.ID, w.operatorS)
			return w.removeOwnOperator(a.ID)
		}, nil, 1},
		{"two setup roots: the second alone", func(w *passkeyWorld) error {
			w.setupRoot(w.operator.ID, w.operatorS)
			b := w.setupRoot(w.operator.ID, w.operatorS)
			return w.removeOwnOperator(b.ID)
		}, nil, 1},
		{"two setup roots: both, one after the other", func(w *passkeyWorld) error {
			a := w.setupRoot(w.operator.ID, w.operatorS)
			b := w.setupRoot(w.operator.ID, w.operatorS)
			if err := w.removeOwnOperator(a.ID); err != nil {
				w.t.Fatal(err)
			}
			return w.removeOwnOperator(b.ID)
		}, ErrPasskeyLastFactor, 1},
		{"the other passkey is of another server name", func(w *passkeyWorld) error {
			a := w.setupRoot(w.operator.ID, w.operatorS)
			b := w.setupRoot(w.operator.ID, w.operatorS)
			w.exec("UPDATE passkeys SET rp_id = 'old.example.org' WHERE id = ?", b.ID)
			return w.removeOwnOperator(a.ID)
		}, ErrPasskeyLastFactor, 2},
		{"a parent whose child is the only other factor", func(w *passkeyWorld) error {
			a := w.setupRoot(w.operator.ID, w.operatorS)
			w.registerUnder(w.operator.ID, w.operatorS, a.ID)
			return w.removeOwnOperator(a.ID)
		}, ErrPasskeyLastFactor, 2},
		{"an owner removes the parent of an operator's only other factor", func(w *passkeyWorld) error {
			a := w.setupRoot(w.operator.ID, w.operatorS)
			w.registerUnder(w.operator.ID, w.operatorS, a.ID)
			w.dropOperatorTOTP()
			_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.owner.ID, CredentialID: w.ownerS, PasskeyID: a.ID, RPID: testRPID}, w.now)
			if err == nil {
				unfinished, err := setupUnfinishedTx(w.ctx, w.s.db, testRPID)
				if err != nil || !slices.Equal(unfinished, []string{w.operator.Name}) {
					w.t.Errorf("setup unfinished = %v, %v, want the operator", unfinished, err)
				}
			}
			return err
		}, nil, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			// The operator is enrolled, under required (no stored row: the
			// stricter rule); the passkeys are registered on the two-factor
			// proof, and the TOTP goes before any removal.
			w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
			if err := tt.run(w); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if got := w.liveIDs(w.operator.ID); len(got) != tt.left {
				t.Errorf("left %v, want %d", got, tt.left)
			}
		})
	}
}

// dropOperatorTOTP removes the operator's TOTP, so their passkeys are their
// only factors.
func (w *passkeyWorld) dropOperatorTOTP() {
	w.exec("DELETE FROM totp WHERE principal_id = ?", w.operator.ID)
}

// removeOwnOperator is the operator's own removal of id, on a fresh proven
// session, with no TOTP left.
func (w *passkeyWorld) removeOwnOperator(id int64) error {
	w.t.Helper()
	w.dropOperatorTOTP()
	_, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.operator.ID, CredentialID: w.ownSession(w.operator.ID), PasskeyID: id, Own: true, RPID: testRPID}, w.now)
	return err
}

// The 409 applies only where the removal leaves no factor the server
// requires: under required always, and where operators sign in like
// members only for an operator who enrolled a passkey (issue #3084).
func TestOperatorLastFactorOnlyWhereRequired(t *testing.T) {
	for _, tt := range []struct {
		name         string
		passwordOnly bool
		enrolled     bool
		want         error
	}{
		{"required, enrolled", false, true, ErrPasskeyLastFactor},
		{"required, not enrolled", false, false, ErrPasskeyLastFactor},
		{"as members, enrolled", true, true, ErrPasskeyLastFactor},
		{"as members, not enrolled", true, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			if _, err := w.s.StartMode(w.ctx, ModeNormal, tt.passwordOnly, w.now); err != nil {
				t.Fatal(err)
			}
			k := w.register(w.operator.ID, w.operatorS)
			if tt.enrolled {
				w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
			}
			if err := w.removeOwnOperator(k.ID); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

// Removing the TOTP removes the operator's two_factor passkeys with their
// chains, revoking what they minted, in its transaction: one
// passkey_removed audit row with the count and one notice; a setup passkey
// stays (ADR-025 decision 5; issue #3084).
func TestRemoveTOTPRemovesTwoFactorPasskeys(t *testing.T) {
	for _, tt := range []struct {
		name      string
		twoFactor bool
	}{{"with two_factor passkeys", true}, {"with none", false}} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			if _, err := w.s.StartMode(w.ctx, ModeNormal, true, w.now); err != nil {
				t.Fatal(err)
			}
			s := w.setupRoot(w.operator.ID, w.operatorS)
			var want []int64
			minted := int64(0)
			if tt.twoFactor {
				tk := w.register(w.operator.ID, w.operatorS)
				p := w.registerUnder(w.operator.ID, w.operatorS, tk.ID)
				want = []int64{tk.ID, p.ID}
				minted = w.session(w.operator.ID, false)
				w.exec("UPDATE credentials SET minted_by_passkey_id = ?, kept = 1 WHERE id = ?", p.ID, minted)
			}
			auditBefore := countAudit(w.t, w.s, AuditPasskeyRemoved)
			res, err := w.removeTOTP()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.PasskeysRemoved, want) {
				t.Errorf("removed %v, want %v", res.PasskeysRemoved, want)
			}
			if got := w.liveIDs(w.operator.ID); !slices.Equal(got, []int64{s.ID}) {
				t.Errorf("left %v, want the setup passkey", got)
			}
			if minted != 0 && w.credentialLive(minted) {
				t.Error("a credential a removed passkey minted is live")
			}
			wantRows := 0
			if tt.twoFactor {
				wantRows = 1
			}
			if got := countAudit(w.t, w.s, AuditPasskeyRemoved) - auditBefore; got != wantRows {
				t.Errorf("passkey_removed audit rows = %d, want %d", got, wantRows)
			}
			if got := countNotices(w, w.operator.ID, schema.AccountNoticeKindPasskeyRemoved); got != wantRows {
				t.Errorf("passkey_removed notices = %d, want %d", got, wantRows)
			}
		})
	}
}

func countNotices(w *passkeyWorld, principal int64, kind schema.AccountNoticeKind) int {
	w.t.Helper()
	var n int
	if err := w.s.db.QueryRow("SELECT COUNT(*) FROM account_notices WHERE principal_id = ? AND kind = ?", principal, string(kind)).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// conchd operator recover removes every passkey of the operator, one a
// thief registered included, revokes what it minted and clears the enrolled
// mark (ADR-025 decision 5).
func TestRecoverOperatorRemovesPasskeys(t *testing.T) {
	w := newPasskeyWorld(t)
	s := w.setupRoot(w.operator.ID, w.operatorS)
	thief := w.register(w.operator.ID, w.operatorS)
	w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
	rec, err := w.s.RecoverOperator(w.ctx, w.operator.ID, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if rec.PasskeysRemoved != 2 {
		t.Errorf("PasskeysRemoved = %d, want 2 (%d, %d)", rec.PasskeysRemoved, s.ID, thief.ID)
	}
	if got := w.liveIDs(w.operator.ID); len(got) != 0 {
		t.Errorf("left %v after recovery", got)
	}
	var mark *int64
	if err := w.s.db.QueryRow("SELECT passkey_enrolled_at FROM principals WHERE id = ?", w.operator.ID).Scan(&mark); err != nil || mark != nil {
		t.Errorf("passkey_enrolled_at = %v, %v, want cleared", mark, err)
	}
	var reason string
	if err := w.s.db.QueryRow("SELECT removed_reason FROM passkeys WHERE id = ?", thief.ID).Scan(&reason); err != nil || reason != PasskeyRemovedRecover {
		t.Errorf("removed_reason = %q, %v", reason, err)
	}
}

// A restore leaves each holder one passkey_removed notice, naming the
// passkey when there was one alone.
func TestRestorePasskeyNotices(t *testing.T) {
	w := newPasskeyWorld(t)
	w.register(w.member.ID, w.memberS)
	w.register(w.member.ID, w.memberS)
	w.register(w.operator.ID, w.operatorS)
	if _, err := w.s.InvalidateRestored(w.ctx, w.now); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		principal int64
		device    string
	}{{w.member.ID, ""}, {w.operator.ID, "key"}} {
		var devices []string
		rows, err := w.s.db.Query("SELECT device_name FROM account_notices WHERE principal_id = ? AND kind = ?", tt.principal, string(schema.AccountNoticeKindPasskeyRemoved))
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var d string
			if err := rows.Scan(&d); err != nil {
				t.Fatal(err)
			}
			devices = append(devices, d)
		}
		_ = rows.Close()
		if !slices.Equal(devices, []string{tt.device}) {
			t.Errorf("principal %d notices %q, want one naming %q", tt.principal, devices, tt.device)
		}
	}
	if got := countNotices(w, w.owner.ID, schema.AccountNoticeKindPasskeyRemoved); got != 0 {
		t.Errorf("the owner, with no passkey, got %d notices", got)
	}
}

// Dismissing a passkey notice is audited, and from a kept sign-in needs a
// standing proof, as the kept sign-in notice's is, so a thief cannot clear
// it silently (issue #3084).
func TestDismissPasskeyNotices(t *testing.T) {
	for _, tt := range []struct {
		name  string
		kind  schema.AccountNoticeKind
		kept  bool
		proof bool
		want  error
	}{
		{"added, ordinary session", schema.AccountNoticeKindPasskeyAdded, false, false, nil},
		{"added, kept, no proof", schema.AccountNoticeKindPasskeyAdded, true, false, ErrReauthRequired},
		{"added, kept, proof", schema.AccountNoticeKindPasskeyAdded, true, true, nil},
		{"removed, kept, no proof", schema.AccountNoticeKindPasskeyRemoved, true, false, ErrReauthRequired},
		{"removed, ordinary session", schema.AccountNoticeKindPasskeyRemoved, false, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			k := w.register(w.member.ID, w.memberS)
			if tt.kind == schema.AccountNoticeKindPasskeyRemoved {
				if _, err := w.s.RemovePasskey(w.ctx, "test", PasskeyRemoval{ActorID: w.member.ID, CredentialID: w.memberS, PasskeyID: k.ID, Own: true, RPID: testRPID}, w.now); err != nil {
					t.Fatal(err)
				}
			}
			var id int64
			if err := w.s.db.QueryRow("SELECT id FROM account_notices WHERE principal_id = ? AND kind = ?", w.member.ID, string(tt.kind)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			cred := w.session(w.member.ID, tt.proof)
			if tt.kept {
				w.exec("UPDATE credentials SET kept = 1 WHERE id = ?", cred)
			}
			before := countAudit(w.t, w.s, AuditAccountNoticeDismissed)
			err := w.s.DismissAccountNotice(w.ctx, w.member.ID, cred, id, w.now)
			if !errors.Is(err, tt.want) {
				t.Fatalf("dismiss = %v, want %v", err, tt.want)
			}
			wantRows := 1
			if tt.want != nil {
				wantRows = 0
			}
			if got := countAudit(w.t, w.s, AuditAccountNoticeDismissed) - before; got != wantRows {
				t.Errorf("account_notice_dismissed rows = %d, want %d", got, wantRows)
			}
		})
	}
}

// removeTOTP is the operator's own removal of their TOTP, with the password
// and a code, on their proven session.
func (w *passkeyWorld) removeTOTP() (TOTPRemoved, error) {
	w.t.Helper()
	c, found, err := w.s.LoginCandidate(w.ctx, w.operator.Name)
	if err != nil || !found {
		w.t.Fatal(err)
	}
	return w.s.RemoveTOTP(w.ctx, "test", TOTPRemoval{
		Login:        LoginIssue{PrincipalID: w.operator.ID, AuthGeneration: c.AuthGeneration, Record: c.Record},
		CredentialID: w.operatorS, Check: stepCheck(10), RPID: testRPID,
	}, w.now)
}

// An operator who enrolled a passkey needs a factor whatever the setting,
// so removing the TOTP, which takes the two_factor passkeys with it, is
// refused with nothing changed when no setup passkey would survive; a
// surviving setup passkey, or an operator who never enrolled, lets it go
// ahead (issue #3084).
func TestRemoveTOTPLastFactor(t *testing.T) {
	for _, tt := range []struct {
		name     string
		enrolled bool
		setup    bool
		want     error
	}{
		{"enrolled, two_factor passkeys alone", true, false, ErrPasskeyLastFactor},
		{"enrolled, a setup passkey survives", true, true, nil},
		{"not enrolled, two_factor passkeys alone", false, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newPasskeyWorld(t)
			if _, err := w.s.StartMode(w.ctx, ModeNormal, true, w.now); err != nil {
				t.Fatal(err)
			}
			var setupID int64
			if tt.setup {
				setupID = w.setupRoot(w.operator.ID, w.operatorS).ID
			}
			tk := w.register(w.operator.ID, w.operatorS)
			p := w.registerUnder(w.operator.ID, w.operatorS, tk.ID)
			if tt.enrolled {
				w.exec("UPDATE principals SET passkey_enrolled_at = 1 WHERE id = ?", w.operator.ID)
			}
			before := w.liveIDs(w.operator.ID)
			auditBefore := countAudit(t, w.s, AuditTOTPRemoved)
			_, err := w.removeTOTP()
			if !errors.Is(err, tt.want) {
				t.Fatalf("RemoveTOTP = %v, want %v", err, tt.want)
			}
			var totp bool
			if err := w.s.db.QueryRow("SELECT EXISTS (SELECT 1 FROM totp WHERE principal_id = ?)", w.operator.ID).Scan(&totp); err != nil {
				t.Fatal(err)
			}
			if tt.want != nil {
				if !totp || !slices.Equal(w.liveIDs(w.operator.ID), before) || countAudit(t, w.s, AuditTOTPRemoved) != auditBefore {
					t.Errorf("a refused removal changed something: totp %t, passkeys %v (were %v)", totp, w.liveIDs(w.operator.ID), before)
				}
				return
			}
			want := []int64{}
			if tt.setup {
				want = []int64{setupID}
			}
			if got := w.liveIDs(w.operator.ID); totp || !slices.Equal(got, want) {
				t.Errorf("after removal: totp %t, passkeys %v, want none and %v (T %d, P %d gone)", totp, got, want, tk.ID, p.ID)
			}
		})
	}
}
