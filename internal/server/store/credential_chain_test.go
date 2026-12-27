package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The chain behind a credential (issue #3415): a credential made with
// somebody else's credential is theirs as well, at any number of steps.

// operator makes an operator who may decide in the approval channel.
func (f *scopeFixture) operator(t *testing.T, name string) Principal {
	t.Helper()
	ctx := context.Background()
	p, err := f.s.CreatePrincipal(ctx, PrincipalHuman, name)
	mustDo(t, err)
	_, err = f.s.SetRole(ctx, f.ownerA, f.owner.ID, p.ID, RoleOperator, nil)
	mustDo(t, err)
	yes := true
	_, err = f.s.PutChannelMember(ctx, "system", f.scope.ID, p.ID, 0, &yes)
	mustDo(t, err)
	return p
}

// issue has holder, acting with the credential acting (0: a session of their
// own), make a credential for target, as POST .../credentials does.
func (f *scopeFixture) issue(t *testing.T, holder, acting, target int64) int64 {
	t.Helper()
	c, _, err := f.s.CreateCredential(f.acting(t, holder, acting), principalActor(holder), target, "issued", nil)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return c.ID
}

// rotate has holder, acting with acting, rotate the credential cred.
func (f *scopeFixture) rotate(t *testing.T, holder, acting, cred int64) int64 {
	t.Helper()
	c, _, err := f.s.RotateCredential(f.acting(t, holder, acting), principalActor(holder), cred)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	return c.ID
}

// handToHand has holder make a credential for other with acting, other one for
// holder with that, and so on n times. It returns them all.
func (f *scopeFixture) handToHand(t *testing.T, holder, other, acting int64, n int) []int64 {
	t.Helper()
	var made []int64
	for range n {
		acting = f.issue(t, holder, acting, other)
		made = append(made, acting)
		holder, other = other, holder
	}
	return made
}

func (f *scopeFixture) acting(t *testing.T, holder, cred int64) context.Context {
	t.Helper()
	if cred == 0 {
		cred = f.credOf(t, holder, 0)
	}
	return WithActingCredential(context.Background(), cred)
}

// mustExec runs one statement, to put a row in a state no route writes.
func (f *scopeFixture) mustExec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := f.s.db.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func (f *scopeFixture) makers(t *testing.T, cred, holder int64) credentialMakers {
	t.Helper()
	var m credentialMakers
	mustDo(t, f.s.withImmediateTx(context.Background(), func(tx execer) (err error) {
		m, err = credentialMakersTx(context.Background(), tx, cred, holder)
		return err
	}))
	return m
}

func madeWithOf(t *testing.T, s *Store, table string, id int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	if err := s.db.QueryRow("SELECT made_with FROM "+table+" WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatalf("made_with of %s %d: %v", table, id, err)
	}
	return v
}

// longChain makes op2 a credential with n in its chain, itself included: an
// owner's first, then those of two operators who are no party to anything.
func longChain(t *testing.T, f *scopeFixture, n int) int64 {
	t.Helper()
	xena, yuri := f.operator(t, "xena"), f.operator(t, "yuri")
	made := f.handToHand(t, xena.ID, yuri.ID, f.issue(t, f.owner.ID, 0, xena.ID), n-2)
	last := xena
	if len(made)%2 == 1 {
		last = yuri
	}
	return f.issue(t, last.ID, made[len(made)-1], f.op2.ID)
}

// TestDecideThroughCredentialChain: op, the requester and the agent's
// sponsor, may not decide the request. Neither may op2 with a credential op
// stands behind, however it was made, while every credential no party stands
// behind still decides. after changes the server once the credential exists.
func TestDecideThroughCredentialChain(t *testing.T) {
	for _, tt := range []struct {
		name string
		cred func(t *testing.T, f *scopeFixture) int64
		want error // nil: approved, and applied
	}{
		{"op makes op2's", func(t *testing.T, f *scopeFixture) int64 { return f.issue(t, f.op.ID, 0, f.op2.ID) }, ErrActAsDecision},
		{"re-issued through itself", func(t *testing.T, f *scopeFixture) int64 {
			return f.issue(t, f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID), f.op2.ID)
		}, ErrActAsDecision},
		{"rotated through itself", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return f.rotate(t, f.op2.ID, c, c)
		}, ErrActAsDecision},
		{"through a third operator's", func(t *testing.T, f *scopeFixture) int64 {
			xena := f.operator(t, "xena")
			return f.issue(t, xena.ID, f.issue(t, f.op.ID, 0, xena.ID), f.op2.ID)
		}, ErrActAsDecision},
		{"re-issued, then rotated twice", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID), f.op2.ID)
			c = f.rotate(t, f.op2.ID, c, c)
			return f.rotate(t, f.op2.ID, c, c)
		}, ErrActAsDecision},
		{"through a third operator's, then re-issued through itself", func(t *testing.T, f *scopeFixture) int64 {
			xena := f.operator(t, "xena")
			c := f.issue(t, xena.ID, f.issue(t, f.op.ID, 0, xena.ID), f.op2.ID)
			return f.issue(t, f.op2.ID, c, f.op2.ID)
		}, ErrActAsDecision},
		// The maker counts whatever they acted with, so an owner behind op
		// does not hide op.
		// Everyone behind these could decide, and no party is: only the length
		// refuses the second. The owner's credential and op2's are two of it.
		{"as long a chain as may be", func(t *testing.T, f *scopeFixture) int64 {
			return longChain(t, f, maxCredentialChain)
		}, nil},
		{"one longer", func(t *testing.T, f *scopeFixture) int64 {
			return longChain(t, f, maxCredentialChain+1)
		}, ErrActAsDecision},
		{"op on a token an owner made", func(t *testing.T, f *scopeFixture) int64 {
			return f.issue(t, f.op.ID, f.issue(t, f.owner.ID, 0, f.op.ID), f.op2.ID)
		}, ErrActAsDecision},
		{"op on a token another operator made", func(t *testing.T, f *scopeFixture) int64 {
			xena := f.operator(t, "xena")
			return f.issue(t, f.op.ID, f.issue(t, xena.ID, 0, f.op.ID), f.op2.ID)
		}, ErrActAsDecision},
		{"op on a token an owner made rotates op2's own", func(t *testing.T, f *scopeFixture) int64 {
			return f.rotate(t, f.op.ID, f.issue(t, f.owner.ID, 0, f.op.ID), f.credOf(t, f.op2.ID, 0))
		}, ErrActAsDecision},
		{"behind it, somebody since disabled", func(t *testing.T, f *scopeFixture) int64 {
			xena, yuri := f.operator(t, "xena"), f.operator(t, "yuri")
			c := f.issue(t, yuri.ID, f.issue(t, xena.ID, 0, yuri.ID), f.op2.ID)
			_, err := f.s.DisablePrincipal(context.Background(), f.ownerA, xena.ID)
			mustDo(t, err)
			return c
		}, ErrActAsDecision},
		{"behind it, somebody since made a member", func(t *testing.T, f *scopeFixture) int64 {
			xena, yuri := f.operator(t, "xena"), f.operator(t, "yuri")
			c := f.issue(t, yuri.ID, f.issue(t, xena.ID, 0, yuri.ID), f.op2.ID)
			_, err := f.s.SetRole(context.Background(), f.ownerA, f.owner.ID, xena.ID, RoleMember, nil)
			mustDo(t, err)
			return c
		}, ErrActAsDecision},
		{"re-issued since the upgrade from one op made before it", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", c)
			return f.issue(t, f.op2.ID, c, f.op2.ID)
		}, ErrActAsDecision},

		// What keeps working.
		{"op2's own", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.op2.ID, 0) }, nil},
		{"op2 makes their own", func(t *testing.T, f *scopeFixture) int64 { return f.issue(t, f.op2.ID, 0, f.op2.ID) }, nil},
		{"op2 rotates their own", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.op2.ID, 0, f.op2.ID)
			return f.rotate(t, f.op2.ID, c, c)
		}, nil},
		{"an owner makes op2's", func(t *testing.T, f *scopeFixture) int64 { return f.issue(t, f.owner.ID, 0, f.op2.ID) }, nil},
		{"an owner makes op2's, rotated through itself", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.owner.ID, 0, f.op2.ID)
			return f.rotate(t, f.op2.ID, c, c)
		}, nil},
		{"an owner on a token of their own makes op2's", func(t *testing.T, f *scopeFixture) int64 {
			return f.issue(t, f.owner.ID, f.issue(t, f.owner.ID, 0, f.owner.ID), f.op2.ID)
		}, nil},
		{"an operator who is no party makes op2's", func(t *testing.T, f *scopeFixture) int64 {
			return f.issue(t, f.operator(t, "xena").ID, 0, f.op2.ID)
		}, nil},
		{"two operators who are no parties stand behind it", func(t *testing.T, f *scopeFixture) int64 {
			xena, yuri := f.operator(t, "xena"), f.operator(t, "yuri")
			return f.issue(t, yuri.ID, f.issue(t, xena.ID, 0, yuri.ID), f.op2.ID)
		}, nil},
		// A credential made before the upgrade records only who asked for it:
		// what they acted with was never written down, so it reads as it did.
		{"re-issued before the upgrade", func(t *testing.T, f *scopeFixture) int64 {
			c := f.issue(t, f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID), f.op2.ID)
			f.mustExec(t, "UPDATE credentials SET made_with = NULL")
			return c
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newScopeFixture(t)
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			cred := tt.cred(t, f)
			_, res, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, cred, time.Now), approval, f.op2.ID, AgentScopeApproveOption, "x")
			_, applyErr := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, f.requestOf(t, approval).ID)
			_, stored := f.manifestOf(t)
			if tt.want != nil {
				if !errors.Is(err, tt.want) {
					t.Errorf("decide = %v, want %v", err, tt.want)
				}
				if applyErr == nil || stored {
					t.Errorf("apply = %v, stored %v; want refused", applyErr, stored)
				}
				if n := countAudit(t, f.s, AuditDecisionCast); n != 0 {
					t.Errorf("%d decisions cast, want none", n)
				}
				return
			}
			if err != nil || res == nil {
				t.Errorf("decide = %+v, %v; want resolved", res, err)
			}
			if applyErr != nil || !stored {
				t.Errorf("apply = %v, stored %v; want applied", applyErr, stored)
			}
		})
	}
}

// An owner who loses the mark stands behind what they made as what they are
// now: their own request is not decided with it.
func TestDecideThroughAFormerOwnersChain(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	cred := f.issue(t, f.op2.ID, f.issue(t, f.owner2.ID, 0, f.op2.ID), f.op2.ID)
	no := false
	_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
	mustDo(t, err)
	f.mustExec(t, "UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", f.owner2.ID, f.agent.ID)
	approval := f.raise(t, ctx, f.owner2, grantReq(rw(f.outside.ID)))
	if _, _, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, cred, time.Now), approval, f.op2.ID, AgentScopeApproveOption, "x"); !errors.Is(err, ErrActAsDecision) {
		t.Errorf("decide = %v, want ErrActAsDecision", err)
	}
}

// Whoever stands behind the credential a request was raised with is a party
// to it, at any number of steps, with a sign-in of their own.
func TestScopeRequestPartiesThroughCredentialChain(t *testing.T) {
	for _, tt := range []struct {
		name  string
		raise func(t *testing.T, f *scopeFixture) int64 // the credential op raises with
		want  error
	}{
		{"op2 made it", func(t *testing.T, f *scopeFixture) int64 { return f.issue(t, f.op2.ID, 0, f.op.ID) }, ErrSelfDecision},
		{"op2 made it, re-issued through itself", func(t *testing.T, f *scopeFixture) int64 {
			return f.issue(t, f.op.ID, f.issue(t, f.op2.ID, 0, f.op.ID), f.op.ID)
		}, ErrSelfDecision},
		{"op2 made it through a third operator's", func(t *testing.T, f *scopeFixture) int64 {
			xena := f.operator(t, "xena")
			return f.issue(t, xena.ID, f.issue(t, f.op2.ID, 0, xena.ID), f.op.ID)
		}, ErrSelfDecision},
		{"op's own", func(t *testing.T, f *scopeFixture) int64 { return f.credOf(t, f.op.ID, 0) }, nil},
		{"an owner made it", func(t *testing.T, f *scopeFixture) int64 { return f.issue(t, f.owner.ID, 0, f.op.ID) }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			ctx := WithActingCredential(context.Background(), tt.raise(t, f))
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			if err := f.decide(t, approval, f.op2.ID, AgentScopeApproveOption); !errors.Is(err, tt.want) {
				t.Errorf("op2 decides = %v, want %v", err, tt.want)
			}
		})
	}
}

// An owner's widening applies at once only if everyone behind the credential
// they act with is an owner now.
func TestWidenThroughCredentialChain(t *testing.T) {
	ctx := context.Background()
	for _, demoted := range []bool{false, true} {
		t.Run(fmt.Sprintf("demoted %v", demoted), func(t *testing.T) {
			f := newScopeFixture(t)
			cred := f.issue(t, f.owner.ID, f.issue(t, f.owner2.ID, 0, f.owner.ID), f.owner.ID)
			if demoted {
				no := false
				_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
				mustDo(t, err)
			}
			_, _, err := f.s.PutAgentManifest(WithActingCredential(ctx, cred), f.ownerA, f.agent.ID, grantReq(rw(f.c.ID)))
			if held := errors.Is(err, ErrAgentScopeRequestNeeded); held != demoted || (!held && err != nil) {
				t.Errorf("widen = %v, want held %v", err, demoted)
			}
		})
	}
}

// A chain that does not add up is one whose makers are unknown, and the walk
// ends: nobody decides with it.
func TestCredentialChainThatDoesNotAddUp(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// break changes the chain first <- second, both op2's, second made
		// with first.
		breakIt func(t *testing.T, f *scopeFixture, first, second int64)
	}{
		{"it points at itself", func(t *testing.T, f *scopeFixture, _, second int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = id WHERE id = ?", second)
		}},
		{"a loop", func(t *testing.T, f *scopeFixture, first, second int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = ?, issued_by = principal_id WHERE id = ?", second, first)
		}},
		{"a credential that does not exist", func(t *testing.T, f *scopeFixture, first, _ int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = 0 WHERE id = ?", first)
			f.mustExec(t, "PRAGMA foreign_keys = OFF")
			f.mustExec(t, "DELETE FROM credentials WHERE id = ?", first)
		}},
		{"somebody else's credential", func(t *testing.T, f *scopeFixture, _, second int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = (SELECT MIN(id) FROM credentials WHERE principal_id <> ?) WHERE id = ?", f.op2.ID, second)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
			first := f.issue(t, f.owner.ID, 0, f.op2.ID)
			second := f.issue(t, f.op2.ID, first, f.op2.ID)
			if m := f.makers(t, second, f.op2.ID); m.unknown || !slices.Equal(m.ids, []int64{f.owner.ID}) {
				t.Fatalf("before: makers = %+v, want the owner", m)
			}
			tt.breakIt(t, f, first, second)
			if m := f.makers(t, second, f.op2.ID); !m.unknown || !m.foreign() || m.nearest() != 0 {
				t.Errorf("makers = %+v, want unknown", m)
			}
			if _, _, err := f.s.CastMemberDecision(WithDecidingCredential(ctx, second, time.Now), approval, f.op2.ID, AgentScopeApproveOption, "x"); !errors.Is(err, ErrActAsDecision) {
				t.Errorf("decide = %v, want ErrActAsDecision", err)
			}
			// What is made with it is no better.
			if m := f.makers(t, f.issue(t, f.op2.ID, second, f.op2.ID), f.op2.ID); !m.unknown {
				t.Errorf("a credential made with it: makers = %+v, want unknown", m)
			}
		})
	}
	t.Run("acting with a credential that is not the actor's", func(t *testing.T) {
		f := newScopeFixture(t)
		c := f.issue(t, f.op2.ID, f.credOf(t, f.alice.ID, 0), f.op2.ID)
		if m := f.makers(t, c, f.op2.ID); !m.unknown {
			t.Errorf("makers = %+v, want unknown", m)
		}
	})
}

// Only a step through somebody else's hands lengthens the chain, and past the
// bound its makers are unknown, though all of them are still found.
func TestCredentialChainLength(t *testing.T) {
	f := newScopeFixture(t)
	t.Run("rotating one's own", func(t *testing.T) {
		c := f.issue(t, f.op2.ID, 0, f.op2.ID)
		for range maxCredentialChain + 5 {
			c = f.rotate(t, f.op2.ID, c, c)
		}
		if got := madeWithOf(t, f.s, "credentials", c); got != madeWithNothing() {
			t.Errorf("made_with = %+v, want 0", got)
		}
		if m := f.makers(t, c, f.op2.ID); m.foreign() {
			t.Errorf("makers = %+v, want none", m)
		}
	})
	t.Run("rotating one somebody else made", func(t *testing.T) {
		first := f.issue(t, f.owner.ID, 0, f.op2.ID)
		c := first
		for range maxCredentialChain + 5 {
			c = f.rotate(t, f.op2.ID, c, c)
		}
		if got := madeWithOf(t, f.s, "credentials", c); got.Int64 != first {
			t.Errorf("made_with = %+v, want %d, the owner's", got, first)
		}
		if m := f.makers(t, c, f.op2.ID); m.unknown || !slices.Equal(m.ids, []int64{f.owner.ID}) {
			t.Errorf("makers = %+v, want the owner", m)
		}
	})
	t.Run("from hand to hand", func(t *testing.T) {
		c := f.issue(t, f.owner.ID, 0, f.op.ID)
		holder, other := f.op.ID, f.op2.ID
		for n := 1; n <= maxCredentialChain; n++ {
			if m := f.makers(t, c, holder); m.unknown || !slices.Contains(m.ids, f.owner.ID) {
				t.Fatalf("after %d credentials: makers = %+v, want the owner among them", n, m)
			}
			c = f.issue(t, holder, c, other)
			holder, other = other, holder
		}
		if m := f.makers(t, c, holder); !m.unknown || !slices.Equal(m.ids, []int64{other, f.owner.ID}) {
			t.Errorf("past the bound: makers = %+v, want unknown, and the owner on record", m)
		}
	})
}

// testPasswordRecord is a well-formed stored record of no real password.
const testPasswordRecord = passwordRecordPrefix + "v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g"

// Every way a person's credential turns into another one: what stands behind
// the new one. alice's first credential is one op made.
func TestCredentialMakersByWay(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	f := newScopeFixture(t)
	want := func(what string, cred, holder int64, ids ...int64) {
		t.Helper()
		if m := f.makers(t, cred, holder); m.unknown || !slices.Equal(m.ids, ids) {
			t.Errorf("%s: makers = %+v, want %v", what, m, ids)
		}
	}
	generation := func() (gen int64) {
		t.Helper()
		mustDo(t, f.s.db.QueryRow("SELECT auth_generation FROM principals WHERE id = ?", f.alice.ID).Scan(&gen))
		return gen
	}
	alice := principalActor(f.alice.ID)
	link := func(ctx context.Context, maker int64, purpose schema.SignInLinkPurpose) string {
		t.Helper()
		l, err := f.s.CreateSignInLink(ctx, principalActor(maker), maker, f.alice.ID, schema.CreateSignInLinkRequestV1{Purpose: purpose}, now)
		mustDo(t, err)
		return HashSignInLinkCode(l.Code)
	}
	redeem := func(code string) int64 {
		t.Helper()
		r, err := f.s.RedeemSignInLink(ctx, code, now)
		mustDo(t, err)
		return r.Credential.ID
	}

	c, _, err := f.s.CreateRenewableCredential(f.acting(t, f.op.ID, 0), principalActor(f.op.ID), f.alice.ID, "for alice", time.Hour)
	mustDo(t, err)
	want("op's credential for alice", c.ID, f.alice.ID, f.op.ID)

	up, err := f.s.EnrollPassword(WithActingCredential(ctx, c.ID), alice, PasswordEnrollment{
		PrincipalID: f.alice.ID, CredentialID: c.ID, Record: testPasswordRecord,
		ProofHash: link(f.acting(t, f.op.ID, 0), f.op.ID, schema.SignInLinkPurposeEnrollment)}, now)
	mustDo(t, err)
	session := up.Credential.ID
	want("a first password on it, the session rotated", session, f.alice.ID, f.op.ID)

	acting := WithActingCredential(ctx, session)
	_, err = f.s.RecordRecentAuth(acting, LoginIssue{PrincipalID: f.alice.ID, AuthGeneration: generation(), Record: testPasswordRecord}, session, now)
	mustDo(t, err)
	dl, err := f.s.CreateDeviceLink(acting, alice, f.alice.ID, session, schema.CreateDeviceLinkRequestV1{}, now)
	mustDo(t, err)
	device := redeem(HashSignInLinkCode(dl.Code))
	want("a device link made on it, redeemed", device, f.alice.ID, f.op.ID)
	// Direct messages go by self_made, which this leaves as it was.
	var self bool
	mustDo(t, f.s.db.QueryRow("SELECT self_made FROM credentials WHERE id = ?", device).Scan(&self))
	if self {
		t.Error("the device's credential reads as self-made")
	}

	ch, err := f.s.ChangePassword(acting, alice, PasswordChange{PrincipalID: f.alice.ID, CredentialID: session,
		AuthGeneration: generation(), Record: testPasswordRecord, NewRecord: testPasswordRecord + "x"}, now)
	mustDo(t, err)
	want("a password change on it, the session rotated", ch.Credential.ID, f.alice.ID, f.op.ID)

	// A password set through op's reset link is alice's own, accepted by
	// issue #2042: alice is told, and the audit log names op.
	_, err = f.s.ResetPassword(ctx, link(f.acting(t, f.op.ID, 0), f.op.ID, schema.SignInLinkPurposeReset), testPasswordRecord, now)
	mustDo(t, err)
	in, err := f.s.IssueLoginCredential(ctx, LoginIssue{PrincipalID: f.alice.ID, AuthGeneration: generation(), Record: testPasswordRecord}, now)
	mustDo(t, err)
	want("a password sign-in after a reset through op's link", in.Credential.ID, f.alice.ID)

	want("op's sign-in link, redeemed", redeem(link(f.acting(t, f.op.ID, 0), f.op.ID, schema.SignInLinkPurposeSignIn)), f.alice.ID, f.op.ID)
	ops := f.issue(t, f.op.ID, 0, f.op2.ID)
	through := WithActingCredential(ctx, ops)
	want("a sign-in link op made through op2's credential, redeemed",
		redeem(link(through, f.op2.ID, schema.SignInLinkPurposeSignIn)), f.alice.ID, f.op2.ID, f.op.ID)

	h, err := f.s.CreateHook(through, principalActor(f.op2.ID), "tok-chain", f.c.ID, f.agent.ID)
	mustDo(t, err)
	mustDo(t, f.s.withImmediateTx(ctx, func(tx execer) error {
		m, err := hookMakersTx(ctx, tx, nil, h.ID)
		if err == nil && (m.unknown || !slices.Equal(m.ids, []int64{f.op2.ID, f.op.ID})) {
			t.Errorf("a hook op made through op2's credential: makers = %+v, want op2 and op", m)
		}
		if err != nil {
			return err
		}
		if m, err = hookMakersTx(ctx, tx, nil, h.ID+100); err == nil && !m.unknown {
			t.Errorf("a hook that does not exist: makers = %+v, want unknown", m)
		}
		return err
	}))
}

// liveIssued is every unrevoked credential and hook.
func (f *scopeFixture) liveIssued(t *testing.T) map[issuedItem]bool {
	t.Helper()
	rows, err := f.s.db.Query(`SELECT 'credential', id FROM credentials WHERE revoked_at IS NULL
		UNION ALL SELECT 'hook', id FROM hooks WHERE revoked_at IS NULL`)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	out := map[issuedItem]bool{}
	for rows.Next() {
		var it issuedItem
		mustDo(t, rows.Scan(&it.kind, &it.id))
		out[it] = true
	}
	mustDo(t, rows.Err())
	return out
}

type issuedItem struct {
	kind schema.IssuedKind
	id   int64
}

// TestIssuedThroughCredentialChain: what op issued to others is every live
// credential and hook op stands behind, at any number of steps and whoever made
// the last one. The list names op for each, and the sweep ends exactly those,
// with the expired ones the list leaves out.
func TestIssuedThroughCredentialChain(t *testing.T) {
	ctx := context.Background()
	cred := func(ids ...int64) (out []issuedItem) {
		for _, id := range ids {
			out = append(out, issuedItem{schema.IssuedCredential, id})
		}
		return out
	}
	hook := func(t *testing.T, f *scopeFixture, maker, acting, holder int64) issuedItem {
		t.Helper()
		h, err := f.s.CreateHook(f.acting(t, maker, acting), principalActor(maker), "tok-issued", f.scope.ID, holder)
		mustDo(t, err)
		return issuedItem{schema.IssuedHook, h.ID}
	}
	for _, tt := range []struct {
		name string
		make func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem)
	}{
		{"op on a token an owner made", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			return cred(f.issue(t, f.op.ID, f.issue(t, f.owner.ID, 0, f.op.ID), f.alice.ID)), nil
		}},
		{"rotated through itself", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return cred(f.rotate(t, f.op2.ID, c, c)), nil
		}},
		{"re-issued through itself", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return cred(c, f.issue(t, f.op2.ID, c, f.op2.ID)), nil
		}},
		{"through two hands, then rotated", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			xena := f.operator(t, "xena")
			xenas := f.issue(t, f.op.ID, 0, xena.ID)
			c := f.issue(t, xena.ID, xenas, f.op2.ID)
			return cred(xenas, f.rotate(t, f.op2.ID, c, c)), nil
		}},
		{"a hook for the person themself", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return append(cred(c), hook(t, f, f.op2.ID, c, f.op2.ID)), nil
		}},
		{"a hook another made for the agent", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return append(cred(c), hook(t, f, f.op2.ID, c, f.agent.ID)), nil
		}},
		{"a device link's, which records no issuer", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			// A device link needs a sign-in session and a password proof
			// just made.
			now := time.Now()
			made, _, err := f.s.CreateRenewableCredential(f.acting(t, f.op.ID, 0), principalActor(f.op.ID), f.alice.ID, "for alice", time.Hour)
			mustDo(t, err)
			c := made.ID
			enrol, err := f.s.CreateSignInLink(ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, schema.CreateSignInLinkRequestV1{Purpose: schema.SignInLinkPurposeEnrollment}, now)
			mustDo(t, err)
			acting := WithActingCredential(ctx, c)
			up, err := f.s.EnrollPassword(acting, principalActor(f.alice.ID), PasswordEnrollment{
				PrincipalID: f.alice.ID, CredentialID: c, Record: testPasswordRecord, ProofHash: HashSignInLinkCode(enrol.Code)}, now)
			mustDo(t, err)
			c = up.Credential.ID
			acting = WithActingCredential(ctx, c)
			var gen int64
			mustDo(t, f.s.db.QueryRow("SELECT auth_generation FROM principals WHERE id = ?", f.alice.ID).Scan(&gen))
			_, err = f.s.RecordRecentAuth(acting, LoginIssue{PrincipalID: f.alice.ID, AuthGeneration: gen, Record: testPasswordRecord}, c, now)
			mustDo(t, err)
			link, err := f.s.CreateDeviceLink(acting, principalActor(f.alice.ID), f.alice.ID, c, schema.CreateDeviceLinkRequestV1{}, now)
			mustDo(t, err)
			r, err := f.s.RedeemSignInLink(ctx, HashSignInLinkCode(link.Code), now)
			mustDo(t, err)
			return cred(c, r.Credential.ID), nil
		}},
		{"rotated from one made before made_with", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", c)
			return cred(f.rotate(t, f.op2.ID, c, c)), nil
		}},
		{"past the bound", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return cred(append([]int64{c}, f.handToHand(t, f.op2.ID, f.operator(t, "xena").ID, c, maxCredentialChain+1)...)...), nil
		}},
		{"an unknown chain op is on record in", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			again := f.issue(t, f.op2.ID, c, f.op2.ID)
			f.mustExec(t, "UPDATE credentials SET made_with = 99999 WHERE id = ?", c)
			return cred(c, again), nil
		}},
		{"an unknown chain op is not on record in", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			f.mustExec(t, "UPDATE credentials SET made_with = 99999 WHERE id = ?", f.issue(t, f.op2.ID, 0, f.op2.ID))
			return nil, nil
		}},
		{"an expired one", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			again := f.issue(t, f.op2.ID, c, f.op2.ID)
			f.mustExec(t, "UPDATE credentials SET expires_at = 1 WHERE id = ?", again)
			return cred(c), cred(again)
		}},
		// op, an owner then, made owner2's credential, and owner2 used it for
		// themself and for alice. What owners hold is never listed or swept.
		{"owners hold some", func(t *testing.T, f *scopeFixture) (listed, sweptToo []issuedItem) {
			yes, no := true, false
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleOperator, &yes)
			mustDo(t, err)
			c := f.issue(t, f.op.ID, 0, f.owner2.ID)
			f.issue(t, f.owner2.ID, c, f.owner2.ID)
			hook(t, f, f.owner2.ID, c, f.owner2.ID)
			alices := f.issue(t, f.owner2.ID, c, f.alice.ID)
			_, err = f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleOperator, &no)
			mustDo(t, err)
			return cred(alices), nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			// Not op's: each made with somebody else's credential, by others.
			yuri, zoe := f.operator(t, "yuri"), f.operator(t, "zoe")
			f.issue(t, zoe.ID, f.issue(t, yuri.ID, 0, zoe.ID), f.alice.ID)
			zoes := f.issue(t, f.owner.ID, 0, zoe.ID)
			f.rotate(t, zoe.ID, zoes, zoes)
			f.issue(t, f.op.ID, 0, f.op.ID)
			listed, sweptToo := tt.make(t, f)

			holders := map[issuedItem]int64{}
			got := []issuedItem{}
			list, err := f.s.IssuedToOthersBy(ctx, f.op.ID, time.Now())
			mustDo(t, err)
			for _, it := range list {
				got = append(got, issuedItem{it.Kind, it.ID})
				holders[issuedItem{it.Kind, it.ID}] = it.PrincipalID
				if it.IssuedBy != f.op.ID || it.PrincipalID == f.op.ID {
					t.Errorf("listed %+v; want issued by op to somebody else", it)
				}
			}
			byItem := func(a, b issuedItem) int {
				return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id))
			}
			slices.SortFunc(got, byItem)
			if !slices.Equal(got, append([]issuedItem{}, listed...)) {
				t.Errorf("listed for op = %v, want %v", got, listed)
			}

			// The list of every operator's holds them too, and names an
			// operator who is neither the holder nor an owner for each.
			all, err := f.s.IssuedToOthers(ctx, time.Now())
			mustDo(t, err)
			inAll := map[issuedItem]bool{}
			for _, it := range all {
				inAll[issuedItem{it.Kind, it.ID}] = true
				if it.IssuedBy == 0 || it.IssuedBy == it.PrincipalID || it.IssuedBy == f.owner.ID || it.IssuedBy == f.owner2.ID {
					t.Errorf("listed %+v among everyone's; want an operator other than the holder as the issuer", it)
				}
			}
			for _, it := range listed {
				if !inAll[it] {
					t.Errorf("%v is not in everyone's list", it)
				}
			}

			before := f.liveIssued(t)
			r, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
			mustDo(t, err)
			var swept []issuedItem
			after := f.liveIssued(t)
			for it := range before {
				if !after[it] {
					swept = append(swept, it)
				}
			}
			slices.SortFunc(swept, byItem)
			want := append(slices.Clone(listed), sweptToo...)
			if !slices.Equal(swept, want) {
				t.Errorf("swept %v, want %v", swept, want)
			}
			if n := r.CredentialsRevoked + r.HooksRevoked; n != len(want) || len(r.Credentials) != r.CredentialsRevoked {
				t.Errorf("RevokeIssued = %+v, want %d in all", r, len(want))
			}
		})
	}
}

// stepCounter counts the steps of chains read through it.
type stepCounter struct {
	execer
	steps int
}

func (c *stepCounter) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if query == credentialStepSQL {
		c.steps++
	}
	return c.execer.QueryRowContext(ctx, query, args...)
}

// The list and the sweep read a step once, however many chains share it: a
// long chain must not make ending it slow, with the write lock held.
func TestIssuedRowsReadEachStepOnce(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	c := f.issue(t, f.op.ID, 0, f.op2.ID)
	made := f.handToHand(t, f.op2.ID, f.operator(t, "xena").ID, c, 2*maxCredentialChain)
	mustDo(t, f.s.withImmediateTx(ctx, func(tx execer) error {
		counted := &stepCounter{execer: tx}
		rows, err := issuedRowsTx(ctx, counted, f.op.ID, sql.NullInt64{})
		if err == nil && (len(rows) != len(made)+1 || counted.steps > len(made)+1) {
			t.Errorf("%d rows and %d steps read for a chain of %d", len(rows), counted.steps, len(made)+1)
		}
		return err
	}))
}

// An agent's credential or hook stands on everyone behind it: when an owner
// widens the agent's permissions, one that somebody other than an owner
// stands behind is revoked, and until then it may not use the grant.
func TestAgentAccessThroughCredentialChain(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// acting returns who makes the agent's credential and hook, and the
		// credential they act with (0: their own); after runs once both exist.
		acting func(t *testing.T, f *scopeFixture) (issuer, cred int64)
		after  func(t *testing.T, f *scopeFixture, issuer int64)
		live   bool
	}{
		{name: "an owner", live: true, acting: func(_ *testing.T, f *scopeFixture) (int64, int64) { return f.owner.ID, 0 }},
		{name: "an owner on a credential another owner made", live: true, acting: func(t *testing.T, f *scopeFixture) (int64, int64) {
			return f.owner.ID, f.issue(t, f.owner2.ID, 0, f.owner.ID)
		}},
		{name: "an owner on a credential made by an owner who no longer is", acting: func(t *testing.T, f *scopeFixture) (int64, int64) {
			return f.owner.ID, f.issue(t, f.owner2.ID, 0, f.owner.ID)
		}, after: func(t *testing.T, f *scopeFixture, _ int64) {
			no := false
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
			mustDo(t, err)
		}},
		{name: "an operator", acting: func(_ *testing.T, f *scopeFixture) (int64, int64) { return f.op.ID, 0 }},
		{name: "an operator on a credential an owner made", acting: func(t *testing.T, f *scopeFixture) (int64, int64) {
			return f.op.ID, f.issue(t, f.owner.ID, 0, f.op.ID)
		}},
		{name: "an operator who is an owner now, on a credential another operator made", acting: func(t *testing.T, f *scopeFixture) (int64, int64) {
			xena := f.operator(t, "xena")
			return xena.ID, f.issue(t, f.op.ID, 0, xena.ID)
		}, after: func(t *testing.T, f *scopeFixture, issuer int64) {
			yes := true
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, issuer, RoleOperator, &yes)
			mustDo(t, err)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			bot, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "helperbot")
			mustDo(t, err)
			_, err = f.s.AddChannelMember(ctx, "system", f.scope.ID, bot.ID, 0)
			mustDo(t, err)
			issuer, with := tt.acting(t, f)
			cred := f.issue(t, issuer, with, bot.ID)
			hook, err := f.s.CreateHook(f.acting(t, issuer, with), principalActor(issuer), "tok-agent", f.scope.ID, bot.ID)
			mustDo(t, err)
			if tt.after != nil {
				tt.after(t, f, issuer)
			}
			req := schema.PutAgentManifestRequestV1{DisplayName: "helperbot", Tier: schema.AgentTierA,
				Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityAdminAct},
				Channels:     []schema.ChannelGrant{{ChannelID: f.scope.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
				Permissions:  []schema.Permission{schema.PermReadAuditLog},
				Admin:        &schema.AgentAdminV1{ApprovalChannelID: f.scope.ID}}
			_, _, err = f.s.PutAgentManifest(ctx, f.ownerA, bot.ID, req)
			mustDo(t, err)
			for table, id := range map[string]int64{"credentials": cred, "hooks": hook.ID} {
				var live bool
				mustDo(t, f.s.db.QueryRow("SELECT revoked_at IS NULL FROM "+table+" WHERE id = ?", id).Scan(&live))
				if live != tt.live {
					t.Errorf("%s row live = %v after the widening, want %v", table, live, tt.live)
				}
			}
			if may, err := f.s.CredentialMayUseAgentGrant(ctx, cred, bot.ID); err != nil || may != tt.live {
				t.Errorf("may use the grant = %v, %v; want %v", may, err, tt.live)
			}
		})
	}
}

// Issuing for an agent asks the same of everyone behind the acting
// credential as using it does.
func TestIssueForAgentThroughCredentialChain(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	bot, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "helperbot")
	mustDo(t, err)
	_, err = f.s.AddChannelMember(ctx, "system", f.scope.ID, bot.ID, 0)
	mustDo(t, err)
	_, _, err = f.s.PutAgentManifest(ctx, f.ownerA, bot.ID, schema.PutAgentManifestRequestV1{DisplayName: "helperbot", Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityAdminAct},
		Channels:     []schema.ChannelGrant{{ChannelID: f.scope.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
		Permissions:  []schema.Permission{schema.PermReadAuditLog},
		Admin:        &schema.AgentAdminV1{ApprovalChannelID: f.scope.ID}})
	mustDo(t, err)
	with := f.issue(t, f.owner2.ID, 0, f.owner.ID)
	f.issue(t, f.owner.ID, with, bot.ID)
	no := false
	_, err = f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.owner2.ID, RoleOperator, &no)
	mustDo(t, err)
	_, _, err = f.s.CreateCredential(WithActingCredential(ctx, with), f.ownerA, bot.ID, "x", nil)
	var denied *PermissionError
	if !errors.As(err, &denied) || !errors.Is(err, ErrPermissionDenied) || denied.Permission != schema.PermReadAuditLog {
		t.Errorf("issue on a credential made by somebody without read_audit_log = %v, want refused naming it", err)
	}
	f.issue(t, f.owner.ID, 0, bot.ID)
}

// A membership made through a credential somebody else stands behind is
// recorded by them too, at any number of steps: carol manages cove by its own
// rules, opal does not.
func TestMembershipViaThroughCredentialChain(t *testing.T) {
	standing, added := schema.ChannelMembershipViaOperatorStanding, schema.ChannelMembershipViaAdded
	// carol may hold a credential of her own that makes others only while she
	// is an operator, so she is one here; she stays an ordinary manager.
	setup := func(t *testing.T) *viaFixture {
		t.Helper()
		f := newViaFixture(t)
		_, err := f.s.SetRole(f.ctx, principalActor(f.owner.ID), f.owner.ID, f.carol.ID, RoleOperator, nil)
		mustDo(t, err)
		return f
	}
	again := func(t *testing.T, f *viaFixture, ctx context.Context, holder, target Principal) context.Context {
		t.Helper()
		c, _, err := f.s.CreateCredential(ctx, principalActor(holder.ID), target.ID, "again", nil)
		mustDo(t, err)
		return WithActingCredential(f.ctx, c.ID)
	}
	for _, tt := range []struct {
		name string
		ctx  func(t *testing.T, f *viaFixture) context.Context // carol's
		want schema.ChannelMembershipVia
	}{
		{"carol's own", func(_ *testing.T, f *viaFixture) context.Context { return f.credentialCtx(f.carol, f.carol) }, added},
		{"carol's own, re-issued", func(t *testing.T, f *viaFixture) context.Context {
			return again(t, f, f.credentialCtx(f.carol, f.carol), f.carol, f.carol)
		}, added},
		{"opal made it", func(_ *testing.T, f *viaFixture) context.Context { return f.credentialCtx(f.op, f.carol) }, standing},
		{"opal made it, re-issued", func(t *testing.T, f *viaFixture) context.Context {
			return again(t, f, f.credentialCtx(f.op, f.carol), f.carol, f.carol)
		}, standing},
		{"opal made it, re-issued twice", func(t *testing.T, f *viaFixture) context.Context {
			return again(t, f, again(t, f, f.credentialCtx(f.op, f.carol), f.carol, f.carol), f.carol, f.carol)
		}, standing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := setup(t)
			ctx := tt.ctx(t, f)
			_, err := f.s.PutChannelMember(ctx, principalActor(f.carol.ID), f.cove.ID, f.dave.ID, f.carol.ID, nil, nil)
			mustDo(t, err)
			if via, _ := f.via(f.cove, f.dave); via != tt.want {
				t.Errorf("an add: via = %s, want %s", via, tt.want)
			}
			made, err := f.s.CreateChannelV1(ctx, ChannelCreate{CallerID: f.carol.ID, Name: "nook", Visibility: schema.ChannelPrivate, Attempts: 30}, f.now)
			mustDo(t, err)
			if via, _ := f.via(made, f.carol); via != tt.want {
				t.Errorf("the creator's own row: via = %s, want %s", via, tt.want)
			}
			landed := schema.ChannelMembershipViaInvite
			if tt.want == standing {
				landed = standing
			}
			joiner := f.redeemWith(t, ctx, f.carol, "cove")
			if via, _ := f.via(f.cove, joiner); via != landed {
				t.Errorf("a landing from an invite: via = %s, want %s", via, landed)
			}
		})
	}
	t.Run("an invite two others stand behind records neither", func(t *testing.T) {
		f := setup(t)
		ctx := again(t, f, f.credentialCtx(f.owner, f.op), f.op, f.carol)
		f.redeemWith(t, ctx, f.carol, "cove")
		var issuer int64
		mustDo(t, f.s.db.QueryRow("SELECT credential_issuer FROM invites ORDER BY id DESC LIMIT 1").Scan(&issuer))
		if issuer != 0 {
			t.Errorf("credential_issuer = %d, want 0", issuer)
		}
	})
	t.Run("the first maker's own join is theirs", func(t *testing.T) {
		f := setup(t)
		ctx := again(t, f, f.credentialCtx(f.op, f.carol), f.carol, f.carol)
		mustDo(t, f.s.withImmediateTx(ctx, func(tx execer) error {
			own, err := ownAddTx(ctx, tx, f.op.ID, f.carol.ID)
			if err == nil && !own {
				t.Error("opal added through carol's re-issued credential is not opal's own add")
			}
			return err
		}))
	})
	t.Run("makers who cannot be told might be anyone", func(t *testing.T) {
		f := setup(t)
		f.setStoredProfile(t, schema.ProfilePrivate)
		wilma := f.human("wilma")
		_, err := f.s.SetRole(f.ctx, principalActor(f.owner.ID), f.owner.ID, wilma.ID, RoleOperator, nil)
		mustDo(t, err)
		// opal's credential for carol is gone from behind the one carol made
		// with it, as no route leaves it.
		opals, holder := f.credentialCtx(f.op, f.carol), wilma
		ctx := again(t, f, opals, f.carol, wilma)
		gone, _ := actingCredential(opals)
		_, err = f.s.db.Exec("DELETE FROM credentials WHERE id = ?", gone)
		mustDo(t, err)
		mustDo(t, f.s.withImmediateTx(ctx, func(tx execer) error {
			makers, err := actingMakersTx(ctx, tx, holder.ID)
			if err == nil && (!makers.unknown || slices.Contains(makers.ids, f.op.ID)) {
				t.Errorf("makers = %+v; want unknown, without opal", makers)
			}
			return err
		}))
		join := func(confirmed bool) error {
			_, err := f.s.PutChannelMemberConfirmed(ctx, principalActor(holder.ID), f.keep.ID, f.op.ID, holder.ID, nil, nil, confirmed)
			return err
		}
		if err := join(false); !errors.Is(err, ErrOperatorJoinNeedsConfirmation) || f.isMember(t, f.keep, f.op) {
			t.Errorf("opal added through a chain with a gap, unconfirmed = %v; want ErrOperatorJoinNeedsConfirmation and nothing written", err)
		}
		mustDo(t, join(true))
	})
}

// TestMadeWithEveryInsert is the source check behind "a new row never leaves
// made_with out": every INSERT into the three tables names it, but the one
// written before the column exists (migration 10's copy of hooks).
func TestMadeWithEveryInsert(t *testing.T) {
	files, err := filepath.Glob("*.go")
	mustDo(t, err)
	insert := regexp.MustCompile(`(?is)INSERT\s+(?:OR\s+\w+\s+)?INTO\s+(credentials|hooks|sign_in_links|agent_scope_requests)\s*\(([^)]*)\)`)
	column := map[string]string{"agent_scope_requests": "credential_id"}
	before := 0
	total := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file) // #nosec G304 -- a source file of this package, from the glob above
		mustDo(t, err)
		for _, m := range insert.FindAllStringSubmatch(string(src), -1) {
			total++
			want := column[m[1]]
			if want == "" {
				want = "made_with"
			}
			if regexp.MustCompile(`\b` + want + `\b`).MatchString(m[2]) {
				continue
			}
			if file == "hooks.go" && !strings.Contains(m[2], "label") {
				before++
				continue
			}
			t.Errorf("%s: INSERT INTO %s (%s) does not set %s", file, m[1], m[2], want)
		}
	}
	if before != 1 || total != 7 {
		t.Errorf("%d inserts, %d from before the column; want 7 and 1: update this test", total, before)
	}
}

// The upgrade leaves made_with NULL on every row it finds, and the server
// judges them as it did; what is made with one of them points at it.
func TestMadeWithMigration(t *testing.T) {
	ctx := context.Background()
	at := slices.IndexFunc(namedMigrations, func(m migration) bool { return m.name == "made_with" }) + 1
	if at != 93 {
		t.Fatalf("made_with is migration %d, want 93: update its comments", at)
	}
	far := time.Now().Add(time.Hour).UnixMilli()
	s, path := migrateTo(t, at-1, []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
			(1, 'human', 'owner', 'owner', 'owner', 'operator', 1, 1, 0, 1),
			(2, 'human', 'op', 'op', 'op', 'operator', 0, 1, 1, 2),
			(3, 'human', 'wren', 'wren', 'wren', 'member', 0, 1, 1, 2)`,
		`INSERT INTO channels (id, name, name_key, name_skel, created_at) VALUES (1, 'general', 'general', 'general', 1)`,
		`INSERT INTO credentials (id, principal_id, label, token_hash, created_at, issued_by, self_made) VALUES
			(10, 2, 'by the owner', 'h10', 3, 1, 0), (11, 2, 'their own', 'h11', 4, 2, 1)`,
		`INSERT INTO hooks (id, token_hash, label, channel_id, principal_id, created_at, issued_by) VALUES (20, 'hh20', '', 1, 3, 1, 2)`,
		fmt.Sprintf(`INSERT INTO sign_in_links (id, code_hash, principal_id, created_by, created_at, expires_at, purpose) VALUES
			(30, '%s', 3, 2, 6, %d, 'sign_in')`, HashSignInLinkCode("old-link"), far),
	})
	for table, ids := range map[string][]int64{"credentials": {10, 11}, "hooks": {20}, "sign_in_links": {30}} {
		for _, id := range ids {
			if got := madeWithOf(t, s, table, id); got.Valid {
				t.Errorf("%s %d: made_with = %d, want NULL", table, id, got.Int64)
			}
		}
	}
	makers := func(s *Store, cred, holder int64, want ...int64) {
		t.Helper()
		mustDo(t, s.withImmediateTx(ctx, func(tx execer) error {
			m, err := credentialMakersTx(ctx, tx, cred, holder)
			if err == nil && (m.unknown || !slices.Equal(m.ids, want)) {
				t.Errorf("credential %d: makers = %+v, want %v", cred, m, want)
			}
			return err
		}))
	}
	makers(s, 10, 2, 1)
	makers(s, 11, 2)
	r, err := s.RedeemSignInLink(ctx, HashSignInLinkCode("old-link"), time.Now())
	mustDo(t, err)
	makers(s, r.Credential.ID, 3, 2)
	for acting, want := range map[int64][]int64{10: {1}, 11: nil} {
		c, _, err := s.CreateCredential(WithActingCredential(ctx, acting), principalActor(2), 2, "new", nil)
		mustDo(t, err)
		if got := madeWithOf(t, s, "credentials", c.ID); got.Int64 != acting {
			t.Errorf("made with credential %d from before: made_with = %+v", acting, got)
		}
		makers(s, c.ID, 2, want...)
	}
	mustDo(t, s.Close())
	makers(openTestStoreAt(t, path), 10, 2, 1)
}

// The walk reads each step by key: it runs inside write transactions.
func TestCredentialStepUsesIndexes(t *testing.T) {
	s := openTestStore(t)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+credentialStepSQL, 1)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		mustDo(t, rows.Scan(&id, &parent, &unused, &detail))
		if strings.HasPrefix(detail, "SCAN") && !strings.Contains(detail, "CONSTANT ROW") {
			t.Errorf("plan step %q reads a whole table", detail)
		}
		t.Log(detail)
	}
	mustDo(t, rows.Err())
}
