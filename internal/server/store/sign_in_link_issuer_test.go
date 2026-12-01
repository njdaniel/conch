package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// A credential redeemed from a sign-in link names the link's maker as its
// issuer (issue #2296): the list of what operators issued to others and the
// owner's revoke-issued cover it, and a link a person made for themselves
// is neither listed nor revoked (issued_by = principal_id).
func TestSignInLinkCredentialIssuer(t *testing.T) {
	tests := []struct {
		name       string
		maker      string // key in f.ids
		holder     string
		wantListed bool
	}{
		{"an operator's link for a member", "operator-1", "member-1", true},
		{"a second operator's link for a member", "operator-no-invite", "member-1", true},
		// A device link names its person as its maker; the store has no
		// operator route to one, so the row is rewritten to that shape.
		{"a person's own device link", "self", "member-1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newPermFixture(t)
			holder, owner := f.ids[tc.holder], f.ids["owner"]
			maker := f.ids[tc.maker]
			creator := maker
			if tc.maker == "self" {
				maker, creator = holder, f.ids["operator-1"]
			}
			now := time.Now()
			link, err := f.s.CreateSignInLink(f.ctx, principalActor(creator), creator, holder, schema.CreateSignInLinkRequestV1{}, now)
			if err != nil {
				t.Fatal(err)
			}
			if maker != creator {
				if _, err := f.s.db.Exec("UPDATE sign_in_links SET created_by = ?, purpose = 'device'", maker); err != nil {
					t.Fatal(err)
				}
			}
			red, err := f.s.RedeemSignInLink(f.ctx, HashSignInLinkCode(link.Code), now)
			if err != nil {
				t.Fatal(err)
			}
			if got := issuedBy(t, f.s, "credentials", red.Credential.ID); got != maker {
				t.Fatalf("issued_by = %d, want the maker %d", got, maker)
			}
			listed, err := f.s.IssuedToOthersBy(f.ctx, maker, now)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(listed) == 1 && listed[0].ID == red.Credential.ID; got != tc.wantListed {
				t.Errorf("listed = %v (%+v), want %v", got, listed, tc.wantListed)
			}
			before, err := f.s.LastAuditID(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			res, err := f.s.RevokeIssued(f.ctx, principalActor(owner), owner, maker)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.wantListed {
				want = 1
			}
			if res.CredentialsRevoked != want {
				t.Errorf("revoked %d credentials, want %d", res.CredentialsRevoked, want)
			}
			var revokedAt *int64
			if err := f.s.db.QueryRow("SELECT revoked_at FROM credentials WHERE id = ?", red.Credential.ID).Scan(&revokedAt); err != nil {
				t.Fatal(err)
			}
			if (revokedAt != nil) != tc.wantListed {
				t.Errorf("credential revoked = %v, want %v", revokedAt != nil, tc.wantListed)
			}
			events, err := f.s.ListAuditEvents(f.ctx, before, 100)
			if err != nil {
				t.Fatal(err)
			}
			var audited int
			for _, e := range events {
				if e.Action == "credential_revoked" && e.Actor == principalActor(owner) {
					audited++
				}
			}
			if audited != want {
				t.Errorf("%d credential_revoked rows, want %d", audited, want)
			}
		})
	}
	t.Run("an owner maker is still protected", func(t *testing.T) {
		f := newPermFixture(t)
		owner := f.ids["owner"]
		if _, err := f.s.RevokeIssued(f.ctx, principalActor(owner), owner, owner); !errors.Is(err, ErrOwnerProtected) {
			t.Errorf("err = %v, want ErrOwnerProtected", err)
		}
	})
}

// Migration 61 fills issued_by on link credentials that exist already, and
// only those whose issued_by is NULL: a store at version 60 is reopened.
func TestMigration61SignInLinkIssuer(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/conch.db"
	s := openTestStoreAt(t, path)
	owner, _, _, err := s.BootstrapOperator(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) int64 {
		p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	op, member := mk("operator-1"), mk("member-1")
	mark := false
	if _, err := s.SetRole(ctx, principalActor(owner.ID), owner.ID, op, RoleOperator, &mark); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	link, err := s.CreateSignInLink(ctx, principalActor(op), op, member, schema.CreateSignInLinkRequestV1{}, now)
	if err != nil {
		t.Fatal(err)
	}
	red, err := s.RedeemSignInLink(ctx, HashSignInLinkCode(link.Code), now)
	if err != nil {
		t.Fatal(err)
	}
	direct, _, err := s.CreateCredential(ctx, "system", member, "by nobody", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Rewind to a version-60 store, where a link credential has no issuer.
	rewind, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		fmt.Sprintf("UPDATE credentials SET issued_by = NULL WHERE id = %d", red.Credential.ID),
		"PRAGMA user_version = 60",
	} {
		if _, err := rewind.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	if err := rewind.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStoreAt(t, path)
	tests := []struct {
		name string
		id   int64
		want int64
	}{
		{"the link credential is filled from created_by", red.Credential.ID, op},
		{"a credential with no link stays NULL", direct.ID, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := issuedBy(t, s, "credentials", tc.id); got != tc.want {
				t.Errorf("issued_by = %d, want %d", got, tc.want)
			}
		})
	}
	listed, err := s.IssuedToOthersBy(ctx, op, now)
	if err != nil || len(listed) != 1 || listed[0].ID != red.Credential.ID {
		t.Errorf("IssuedToOthersBy after the migration = %+v, %v; want the link credential", listed, err)
	}
}
