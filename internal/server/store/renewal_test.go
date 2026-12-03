package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

type renewalTestClock struct {
	ms atomic.Int64
}

func newRenewalTestClock(t *testing.T, now time.Time) *renewalTestClock {
	t.Helper()
	c := &renewalTestClock{}
	c.ms.Store(now.UnixMilli())
	old := credentialNow
	credentialNow = func() time.Time { return time.UnixMilli(c.ms.Load()) }
	t.Cleanup(func() { credentialNow = old })
	return c
}

func (c *renewalTestClock) Now() time.Time  { return time.UnixMilli(c.ms.Load()) }
func (c *renewalTestClock) Set(t time.Time) { c.ms.Store(t.UnixMilli()) }

type renewalRow struct {
	principalID             int64
	label, tokenHash, scope string
	createdAt               int64
	expiresAt               sqlNullInt64
	renewMs, idleMs         sqlNullInt64
	revokedAt               sqlNullInt64
	kept, selfMade          bool
	deviceName              string
	issuedBy                sqlNullInt64
	authGeneration          int64
}

// sqlNullInt64 keeps every nullable column in the comparable row snapshot.
type sqlNullInt64 = sql.NullInt64

func readRenewalRow(t *testing.T, s *Store, id int64) renewalRow {
	t.Helper()
	var row renewalRow
	var expires, renew, idle, revoked, issued sqlNullInt64
	err := s.db.QueryRow(`SELECT principal_id, label, token_hash, scope, created_at, expires_at, renew_ms, idle_ms,
		revoked_at, kept, self_made, device_name, issued_by, auth_generation FROM credentials WHERE id = ?`, id).
		Scan(&row.principalID, &row.label, &row.tokenHash, &row.scope, &row.createdAt, &expires, &renew, &idle,
			&revoked, &row.kept, &row.selfMade, &row.deviceName, &issued, &row.authGeneration)
	if err != nil {
		t.Fatal(err)
	}
	row.expiresAt, row.renewMs, row.idleMs, row.revokedAt, row.issuedBy = expires, renew, idle, revoked, issued
	return row
}

func renewalAudits(t *testing.T, s *Store, credentialID int64) []AuditEvent {
	t.Helper()
	var out []AuditEvent
	prefix := fmt.Sprintf("credential=%d ", credentialID)
	for _, event := range allAuditEvents(t, s) {
		if event.Action == schema.AuditActionCredentialExtended && strings.HasPrefix(event.Detail, prefix) {
			out = append(out, event)
		}
	}
	return out
}

func newFixedRenewalCredential(t *testing.T, s *Store, principalID int64, now time.Time) (schema.CredentialV1, string) {
	t.Helper()
	expiresAt := now.Add(2 * time.Hour)
	cred, token, err := s.CreateCredential(context.Background(), "system", principalID, "fixed", &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	return cred, token
}

func TestRenewCredentialDeadlineTable(t *testing.T) {
	for _, tt := range []struct {
		name       string
		newExpiry  func(time.Time, time.Time) time.Time
		wantAudits int
	}{
		{"extend", func(now, old time.Time) time.Time { return old.Add(time.Hour) }, 1},
		{"shorten", func(now, old time.Time) time.Time { return now.Add(time.Hour) }, 1},
		{"identical", func(_, old time.Time) time.Time { return old }, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := newStandingFixture(t)
			clock := newRenewalTestClock(t, time.Now())
			cred, token := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
			before := readRenewalRow(t, f.s, cred.ID)
			newExpiry := tt.newExpiry(clock.Now(), cred.ExpiresAt.Time())
			actor := principalActor(f.owner.ID)
			got, err := f.s.RenewCredential(ctx, actor, cred.ID, newExpiry)
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != cred.ID || got.PrincipalID != cred.PrincipalID || got.Label != cred.Label ||
				!got.CreatedAt.Time().Equal(cred.CreatedAt.Time()) || got.ExpiresAt == nil || !got.ExpiresAt.Time().Equal(newExpiry) ||
				got.RevokedAt != nil || got.Renews || got.IdleExpiresAt != nil || got.Kept != nil {
				t.Errorf("response = %+v, want the same token-free credential with expiry %v", got, newExpiry)
			}
			after := readRenewalRow(t, f.s, cred.ID)
			wantRow := before
			wantRow.expiresAt = sqlNullInt64{Int64: newExpiry.UnixMilli(), Valid: true}
			if after != wantRow {
				t.Errorf("stored row changed beyond expires_at:\n got %+v\nwant %+v", after, wantRow)
			}
			if principal, err := f.s.ResolveCredential(ctx, token); err != nil || principal.ID != f.member.ID {
				t.Errorf("original bearer after renewal = %+v, %v", principal, err)
			}
			rows := renewalAudits(t, f.s, cred.ID)
			if len(rows) != tt.wantAudits {
				t.Fatalf("renewal audits = %d, want %d", len(rows), tt.wantAudits)
			}
			if tt.wantAudits == 1 {
				canonical := func(t time.Time) string {
					return schema.NewTimestamp(t).Time().Format("2006-01-02T15:04:05.000Z")
				}
				wantDetail := fmt.Sprintf("credential=%d from=%s to=%s", cred.ID, canonical(cred.ExpiresAt.Time()), canonical(newExpiry))
				if rows[0].Action != schema.AuditActionCredentialExtended || rows[0].Actor != actor ||
					rows[0].Subject != principalActor(f.member.ID) || rows[0].Detail != wantDetail ||
					strings.Contains(rows[0].Detail, token) || strings.Contains(rows[0].Detail, before.tokenHash) {
					t.Errorf("audit = %+v, want credential_extended with actor, subject and canonical deadlines without secrets", rows[0])
				}
			}
		})
	}
}

func TestRenewCredentialRefusalTable(t *testing.T) {
	for _, tt := range []struct {
		name    string
		prepare func(*testing.T, *standingFixture, *renewalTestClock, schema.CredentialV1) int64
		want    error
	}{
		{"unknown", func(_ *testing.T, _ *standingFixture, _ *renewalTestClock, _ schema.CredentialV1) int64 {
			return 999999
		}, ErrCredentialNotFound},
		{"revoked", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if err := f.s.RevokeCredential(f.ctx, "system", cred.ID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialRevoked},
		{"expired", func(_ *testing.T, _ *standingFixture, clock *renewalTestClock, cred schema.CredentialV1) int64 {
			clock.Set(cred.ExpiresAt.Time())
			return cred.ID
		}, ErrCredentialExpired},
		{"disabled", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.DisablePrincipal(f.ctx, "system", cred.PrincipalID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrPrincipalDisabled},
		{"stale auth generation", func(t *testing.T, f *standingFixture, clock *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.BumpAuthGeneration(f.ctx, "system", cred.PrincipalID, "test", clock.Now()); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialRevoked},
		{"setup scope", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.db.Exec("UPDATE credentials SET scope = 'setup' WHERE id = ?", cred.ID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialRevoked},
		{"renewable", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.db.Exec("UPDATE credentials SET renew_ms = 7200000 WHERE id = ?", cred.ID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialNotFixedExpiry},
		{"idle bound", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.db.Exec("UPDATE credentials SET idle_ms = 3600000 WHERE id = ?", cred.ID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialNotFixedExpiry},
		{"no expiry", func(t *testing.T, f *standingFixture, _ *renewalTestClock, cred schema.CredentialV1) int64 {
			if _, err := f.s.db.Exec("UPDATE credentials SET expires_at = NULL WHERE id = ?", cred.ID); err != nil {
				t.Fatal(err)
			}
			return cred.ID
		}, ErrCredentialNotFixedExpiry},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStandingFixture(t)
			clock := newRenewalTestClock(t, time.Now())
			cred, token := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
			id := tt.prepare(t, f, clock, cred)
			var before renewalRow
			if tt.name != "unknown" {
				before = readRenewalRow(t, f.s, id)
			}
			_, err := f.s.RenewCredential(f.ctx, "system", id, clock.Now().Add(4*time.Hour))
			if !errors.Is(err, tt.want) {
				t.Fatalf("RenewCredential = %v, want %v", err, tt.want)
			}
			if tt.name != "unknown" {
				if after := readRenewalRow(t, f.s, id); after != before {
					t.Errorf("refusal changed the row:\n got %+v\nwant %+v", after, before)
				}
				if errors.Is(err, ErrCredentialNotFixedExpiry) {
					if _, resolveErr := f.s.ResolveCredential(f.ctx, token); resolveErr != nil {
						t.Errorf("refusal changed the original bearer: %v", resolveErr)
					}
				}
			}
			if rows := renewalAudits(t, f.s, cred.ID); len(rows) != 0 {
				t.Errorf("refusal wrote renewal audits: %+v", rows)
			}
		})
	}
}

func TestRenewCredentialRequestedDeadlineBoundary(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, _ := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
	before := readRenewalRow(t, f.s, cred.ID)
	for _, tt := range []struct {
		name string
		at   time.Time
	}{
		{"past", clock.Now().Add(-time.Millisecond)},
		{"at now", clock.Now()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.s.RenewCredential(f.ctx, "system", cred.ID, tt.at); !errors.Is(err, ErrCredentialExpiryPast) {
				t.Fatalf("RenewCredential = %v, want ErrCredentialExpiryPast", err)
			}
			if after := readRenewalRow(t, f.s, cred.ID); after != before {
				t.Error("a bad requested deadline changed the row")
			}
		})
	}
}

func TestRenewCredentialNeverMovesKeptHardBound(t *testing.T) {
	w := newLoginWorld(t)
	clock := newRenewalTestClock(t, w.now)
	kept := w.keptSignIn(t)
	before := readRenewalRow(t, w.s, kept.Credential.ID)
	hard := kept.Credential.ExpiresAt.Time()
	_, err := w.s.RenewCredential(context.Background(), "system", kept.Credential.ID, hard.Add(24*time.Hour))
	if !errors.Is(err, ErrCredentialNotFixedExpiry) {
		t.Fatalf("kept renewal = %v, want ErrCredentialNotFixedExpiry", err)
	}
	if after := readRenewalRow(t, w.s, kept.Credential.ID); after != before || !after.expiresAt.Valid || after.expiresAt.Int64 != hard.UnixMilli() {
		t.Errorf("kept hard bound moved: before %+v after %+v", before, after)
	}
	if rows := renewalAudits(t, w.s, kept.Credential.ID); len(rows) != 0 {
		t.Errorf("refused kept renewal wrote audits: %+v", rows)
	}
	if _, err := w.s.ResolveCredential(context.Background(), kept.Token); err != nil {
		t.Errorf("refusal changed the kept bearer: %v", err)
	}
	clock.Set(hard.Add(time.Hour))
	if _, err := w.s.ResolveCredential(context.Background(), kept.Token); !errors.Is(err, ErrCredentialInvalid) {
		t.Errorf("kept bearer survived its unchanged hard bound: %v", err)
	}
}

func TestRenewCredentialOwnerMasking(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, _ := newFixedRenewalCredential(t, f.s, f.owner.ID, clock.Now())
	for _, requested := range []bool{false, true} {
		t.Run(fmt.Sprintf("requested_%v", requested), func(t *testing.T) {
			before := readRenewalRow(t, f.s, cred.ID)
			_, err := f.s.RenewCredential(f.ctx, principalActor(f.op.ID), cred.ID, clock.Now().Add(3*time.Hour), requested)
			if !errors.Is(err, ErrCredentialNotFound) {
				t.Fatalf("non-owner renewal = %v, want ErrCredentialNotFound", err)
			}
			if after := readRenewalRow(t, f.s, cred.ID); after != before {
				t.Error("owner masking changed the deadline")
			}
		})
	}
	if _, err := f.s.RenewCredential(f.ctx, principalActor(f.owner.ID), cred.ID, clock.Now().Add(3*time.Hour)); err != nil {
		t.Errorf("owner renewal = %v", err)
	}
}

func TestRenewCredentialAgentGrantCoverage(t *testing.T) {
	f := newAIAdminFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	f.put(t, f.ownerA, schema.PermReadAuditLog)
	cred, _ := newFixedRenewalCredential(t, f.s, f.agent.ID, clock.Now())
	if _, err := f.s.db.Exec("UPDATE credentials SET issued_by = ? WHERE id = ?", f.op.ID, cred.ID); err != nil {
		t.Fatal(err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	for _, requested := range []time.Time{clock.Now().Add(3 * time.Hour), cred.ExpiresAt.Time()} {
		_, err := f.s.RenewCredential(context.Background(), principalActor(f.op.ID), cred.ID, requested)
		var denied *PermissionError
		if !errors.As(err, &denied) || denied.Permission != schema.PermReadAuditLog {
			t.Fatalf("operator renewal to %v = %v, want a refusal naming read_audit_log", requested, err)
		}
	}
	if after := readRenewalRow(t, f.s, cred.ID); after != before {
		t.Error("grant refusal changed the credential")
	}
	if _, err := f.s.RenewCredential(context.Background(), f.ownerA, cred.ID, clock.Now().Add(3*time.Hour)); err != nil {
		t.Errorf("owner renewal = %v", err)
	}
}

func TestRenewCredentialRechecksActorPermission(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, _ := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
	f.setOperatorCells(t, false, schema.PermActAsMembers)
	before := readRenewalRow(t, f.s, cred.ID)
	_, err := f.s.RenewCredential(f.ctx, principalActor(f.op.ID), cred.ID, clock.Now().Add(3*time.Hour))
	var denied *PermissionError
	if !errors.As(err, &denied) || denied.Permission != schema.PermActAsMembers {
		t.Fatalf("renewal after permission loss = %v", err)
	}
	if after := readRenewalRow(t, f.s, cred.ID); after != before {
		t.Error("permission refusal changed the credential")
	}
}

func TestRenewCredentialAuditFailureRollsBack(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, token := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
	if _, err := f.s.db.Exec(`CREATE TRIGGER refuse_credential_renewal_audit BEFORE INSERT ON audit_events
		WHEN NEW.action = 'credential_extended' BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	if _, err := f.s.RenewCredential(f.ctx, "system", cred.ID, clock.Now().Add(3*time.Hour)); err == nil {
		t.Fatal("renewal succeeded although its audit insert failed")
	}
	if after := readRenewalRow(t, f.s, cred.ID); after != before {
		t.Errorf("failed audit left a deadline change: before %+v after %+v", before, after)
	}
	if _, err := f.s.ResolveCredential(f.ctx, token); err != nil {
		t.Errorf("rollback changed the bearer: %v", err)
	}
}

func TestRenewCredentialAndRevokeLockOrders(t *testing.T) {
	for _, tt := range []struct {
		name        string
		renewFirst  bool
		wantRenewal error
	}{
		{"renewal commits before revoke", true, nil},
		{"revoke commits before renewal", false, ErrCredentialRevoked},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStandingFixture(t)
			clock := newRenewalTestClock(t, time.Now())
			cred, token := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
			if tt.renewFirst {
				_, err := f.s.RenewCredential(f.ctx, "system", cred.ID, clock.Now().Add(3*time.Hour))
				if !errors.Is(err, tt.wantRenewal) {
					t.Fatalf("renewal = %v, want %v", err, tt.wantRenewal)
				}
			}
			if revokeErr := f.s.RevokeCredential(f.ctx, "system", cred.ID); revokeErr != nil {
				t.Fatal(revokeErr)
			}
			if !tt.renewFirst {
				_, err := f.s.RenewCredential(f.ctx, "system", cred.ID, clock.Now().Add(3*time.Hour))
				if !errors.Is(err, tt.wantRenewal) {
					t.Fatalf("renewal after revoke = %v, want %v", err, tt.wantRenewal)
				}
			}
			if _, err := f.s.ResolveCredential(f.ctx, token); !errors.Is(err, ErrCredentialInvalid) {
				t.Errorf("revoked bearer resolved: %v", err)
			}
		})
	}
}

func TestRenewCredentialCanExpireWhileWaitingForTheWriteLock(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, _ := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
	f.s.db.SetMaxOpenConns(1)
	conn, err := f.s.db.Conn(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	waited := f.s.db.Stats().WaitCount
	done := make(chan error, 1)
	go func() {
		_, err := f.s.RenewCredential(context.Background(), "system", cred.ID, clock.Now().Add(4*time.Hour))
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for f.s.db.Stats().WaitCount <= waited && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if f.s.db.Stats().WaitCount <= waited {
		t.Fatal("renewal did not wait for the store connection")
	}
	clock.Set(cred.ExpiresAt.Time())
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrCredentialExpired) {
		t.Fatalf("renewal after waiting past expiry = %v, want ErrCredentialExpired", err)
	}
	if after := readRenewalRow(t, f.s, cred.ID); after.expiresAt.Int64 != cred.ExpiresAt.Time().UnixMilli() {
		t.Errorf("expired target was renewed: %+v", after)
	}
}

func TestRenewCredentialNonOwnerCannotRenewOwnerIssuedAgent(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	f.put(t, f.ownerA)
	expiresAt := clock.Now().Add(2 * time.Hour)
	cred, token, err := f.s.CreateCredential(ctx, f.ownerA, f.agent.ID, "owner 2h", &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	_, err = f.s.RenewCredential(ctx, principalActor(f.op.ID), cred.ID, clock.Now().Add(10*365*24*time.Hour), true)
	var denied *PermissionError
	if !errors.Is(err, ErrPermissionDenied) || !errors.As(err, &denied) || denied.Permission != schema.PermActAsMembers {
		t.Fatalf("operator renewal of the owner-issued agent credential = %v, want permission_denied naming act_as_members", err)
	}
	if after := readRenewalRow(t, f.s, cred.ID); after != before {
		t.Errorf("refusal changed the owner-issued credential:\n got %+v\nwant %+v", after, before)
	}
	if principal, err := f.s.ResolveCredential(ctx, token); err != nil || principal.ID != f.agent.ID {
		t.Errorf("original bearer after refusal = %+v, %v", principal, err)
	}
	if rows := renewalAudits(t, f.s, cred.ID); len(rows) != 0 {
		t.Errorf("refusal wrote renewal audits: %+v", rows)
	}
}

func TestRenewCredentialOwnerRenewalPreservesDemotedMaker(t *testing.T) {
	ctx := context.Background()
	f := newAIAdminFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	f.seatDecider(t, f.op.ID)
	maker, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "demoted-maker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, maker.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	makerA := principalActor(maker.ID)
	expiresAt := clock.Now().Add(2 * time.Hour)
	cred, token, err := f.s.CreateCredential(ctx, makerA, f.op.ID, "approver credential", &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	approval := f.gatedApproval(t, f.agent.ID, 1)
	if _, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, maker.ID, RoleMember, nil); err != nil {
		t.Fatal(err)
	}
	decisionCtx := WithDecidingCredential(ctx, cred.ID, time.Now)
	if _, _, err := f.s.CastMemberDecision(decisionCtx, approval.ID, f.op.ID, "run", "x"); !errors.Is(err, ErrActAsDecision) {
		t.Fatalf("decision after the maker's demotion = %v, want ErrActAsDecision", err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	newExpiry := clock.Now().Add(3 * time.Hour)
	if _, err := f.s.RenewCredential(ctx, f.ownerA, cred.ID, newExpiry); err != nil {
		t.Fatalf("owner renewal: %v", err)
	}
	after := readRenewalRow(t, f.s, cred.ID)
	if !after.issuedBy.Valid || after.issuedBy.Int64 != maker.ID {
		t.Fatalf("issuer after owner renewal = %+v, want original maker %d", after.issuedBy, maker.ID)
	}
	wantRow := before
	wantRow.expiresAt = sqlNullInt64{Int64: newExpiry.UnixMilli(), Valid: true}
	if after != wantRow {
		t.Errorf("owner renewal changed more than expires_at:\n got %+v\nwant %+v", after, wantRow)
	}
	if principal, err := f.s.ResolveCredential(ctx, token); err != nil || principal.ID != f.op.ID {
		t.Fatalf("same bearer after owner renewal = %+v, %v", principal, err)
	}
	if _, _, err := f.s.CastMemberDecision(decisionCtx, approval.ID, f.op.ID, "run", "x"); !errors.Is(err, ErrActAsDecision) {
		t.Fatalf("decision after owner renewal = %v, want ErrActAsDecision", err)
	}
	out, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, maker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.CredentialsRevoked != 1 || len(out.Credentials) != 1 || out.Credentials[0] != cred.ID {
		t.Fatalf("RevokeIssued on the original maker = %+v, want only credential %d", out, cred.ID)
	}
	if _, err := f.s.ResolveCredential(ctx, token); !errors.Is(err, ErrCredentialInvalid) {
		t.Errorf("bearer after RevokeIssued on the original maker = %v, want ErrCredentialInvalid", err)
	}
}

func TestRenewCredentialNonOwnerRenewsOwnIssuedRow(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	opA := principalActor(f.op.ID)
	expiresAt := clock.Now().Add(2 * time.Hour)
	cred, token, err := f.s.CreateCredential(f.ctx, opA, f.member.ID, "operator 2h", &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	newExpiry := clock.Now().Add(3 * time.Hour)
	if _, err := f.s.RenewCredential(f.ctx, opA, cred.ID, newExpiry); err != nil {
		t.Fatalf("operator renewal of its own issued row: %v", err)
	}
	after := readRenewalRow(t, f.s, cred.ID)
	wantRow := before
	wantRow.expiresAt = sqlNullInt64{Int64: newExpiry.UnixMilli(), Valid: true}
	if after != wantRow {
		t.Errorf("own-row renewal changed more than expires_at:\n got %+v\nwant %+v", after, wantRow)
	}
	if principal, err := f.s.ResolveCredential(f.ctx, token); err != nil || principal.ID != f.member.ID {
		t.Errorf("original bearer after own-row renewal = %+v, %v", principal, err)
	}
}

func TestRenewCredentialNonOwnerCannotRenewAnotherNonOwnersRow(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	opA := principalActor(f.op.ID)
	other, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, "other-operator")
	if err != nil {
		t.Fatal(err)
	}
	ownerA := principalActor(f.owner.ID)
	if _, err := f.s.SetRole(f.ctx, ownerA, f.owner.ID, other.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	expiresAt := clock.Now().Add(2 * time.Hour)
	cred, _, err := f.s.CreateCredential(f.ctx, opA, f.member.ID, "operator 2h", &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	before := readRenewalRow(t, f.s, cred.ID)
	_, err = f.s.RenewCredential(f.ctx, principalActor(other.ID), cred.ID, clock.Now().Add(3*time.Hour))
	var denied *PermissionError
	if !errors.Is(err, ErrPermissionDenied) || !errors.As(err, &denied) || denied.Permission != schema.PermActAsMembers {
		t.Fatalf("another operator's renewal = %v, want permission_denied naming act_as_members", err)
	}
	if after := readRenewalRow(t, f.s, cred.ID); after != before {
		t.Errorf("refusal changed the other operator's credential:\n got %+v\nwant %+v", after, before)
	}
	if rows := renewalAudits(t, f.s, cred.ID); len(rows) != 0 {
		t.Errorf("refusal wrote renewal audits: %+v", rows)
	}
}

func TestRenewCredentialUsesExtendedAuditAction(t *testing.T) {
	f := newStandingFixture(t)
	clock := newRenewalTestClock(t, time.Now())
	cred, token := newFixedRenewalCredential(t, f.s, f.member.ID, clock.Now())
	before := readRenewalRow(t, f.s, cred.ID)
	actor := principalActor(f.owner.ID)
	if _, err := f.s.RenewCredential(f.ctx, actor, cred.ID, clock.Now().Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("credential=%d ", cred.ID)
	var rows []AuditEvent
	for _, event := range allAuditEvents(t, f.s) {
		if (event.Action == schema.AuditActionCredentialExtended || event.Action == schema.AuditActionCredentialRenewed) &&
			strings.HasPrefix(event.Detail, prefix) {
			rows = append(rows, event)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("renewal audit rows = %+v, want one", rows)
	}
	row := rows[0]
	if row.Action != schema.AuditActionCredentialExtended {
		t.Errorf("renewal action = %q, want credential_extended", row.Action)
	}
	if row.Actor != actor || row.Subject != principalActor(f.member.ID) ||
		strings.Contains(row.Detail, token) || strings.Contains(row.Detail, before.tokenHash) {
		t.Errorf("renewal audit = %+v, want actor and subject without secrets", row)
	}
}
