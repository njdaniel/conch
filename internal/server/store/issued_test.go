package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// issuedBy reads the issued_by column of one credential or hook row: the id,
// or 0 for NULL.
func issuedBy(t *testing.T, s *Store, table string, id int64) int64 {
	t.Helper()
	var v sql.NullInt64
	if err := s.db.QueryRow("SELECT issued_by FROM "+table+" WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatalf("read %s %d: %v", table, id, err)
	}
	return v.Int64
}

// Every issuing path records its issuer (issue #1024): a create and a
// rotate by an operator name the operator, a create by the system names
// nobody, a hook names whoever bound it, and a rotation by someone other
// than the maker names the rotator on the replacement row.
func TestIssuedByWrittenByEveryPath(t *testing.T) {
	f := newPermFixture(t)
	op1, op2, member := f.ids["operator-1"], f.ids["operator-no-invite"], f.ids["member-1"]
	ch, err := f.s.ChannelByName(f.ctx, "channel-a")
	if err != nil {
		t.Fatal(err)
	}

	byOp, _, err := f.s.CreateCredential(f.ctx, principalActor(op1), member, "by operator-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	bySystem, _, err := f.s.CreateCredential(f.ctx, "system", member, "by nobody", nil)
	if err != nil {
		t.Fatal(err)
	}
	own, _, err := f.s.CreateCredential(f.ctx, principalActor(op1), op1, "its own", nil)
	if err != nil {
		t.Fatal(err)
	}
	rotated, _, err := f.s.RotateCredential(f.ctx, principalActor(op2), byOp.ID)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := f.s.CreateHook(f.ctx, principalActor(op1), "issued-by-hook-token", ch.ID, member)
	if err != nil {
		t.Fatal(err)
	}
	systemHook, err := f.s.CreateHook(f.ctx, "system", "issued-by-system-hook-token", ch.ID, member)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		table string
		id    int64
		want  int64
	}{
		{"created by an operator", "credentials", byOp.ID, op1},
		{"created by the system", "credentials", bySystem.ID, 0},
		{"an operator's own", "credentials", own.ID, op1},
		{"rotated by another operator", "credentials", rotated.ID, op2},
		{"a hook bound by an operator", "hooks", hook.ID, op1},
		{"a hook bound by the system", "hooks", systemHook.ID, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := issuedBy(t, f.s, tt.table, tt.id); got != tt.want {
				t.Errorf("issued_by = %d, want %d", got, tt.want)
			}
		})
	}
	// The rotation revoked the original: its issuer stands, unread.
	if got := issuedBy(t, f.s, "credentials", byOp.ID); got != op1 {
		t.Errorf("the replaced credential's issued_by = %d, want %d", got, op1)
	}
}

// auditJoinIssuedToOthers is what IssuedToOthers answered before migration
// 42, joined from the audit trail (the A3b implementation, kept here as the
// oracle): the live credentials and hooks whose credential_created,
// credential_rotated or hook_created row names a principal actor other
// than the subject, the issuer not an owner, each once at its first row.
func auditJoinIssuedToOthers(t *testing.T, s *Store, now time.Time) []schema.IssuedByOperatorV1 {
	t.Helper()
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx,
		`SELECT actor, subject, detail, created_at FROM audit_events
		 WHERE action IN ('credential_created', 'credential_rotated', 'hook_created')
		   AND actor LIKE 'principal:%' AND subject LIKE 'principal:%' AND actor <> subject
		 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	type issued struct {
		kind             schema.IssuedKind
		id, target, from int64
		at               int64
	}
	var found []issued
	for rows.Next() {
		var actor, subject, detail string
		var at int64
		if err := rows.Scan(&actor, &subject, &detail, &at); err != nil {
			t.Fatal(err)
		}
		from, _ := principalOfActor(actor)
		target, _ := principalOfActor(subject)
		m := issuedDetail.FindStringSubmatch(detail)
		if m == nil {
			continue
		}
		id, _ := strconv.ParseInt(m[2], 10, 64)
		found = append(found, issued{kind: schema.IssuedKind(m[1]), id: id, target: target, from: from, at: at})
	}
	_ = rows.Close()
	out := []schema.IssuedByOperatorV1{}
	seen := map[string]bool{}
	for _, it := range found {
		key := string(it.kind) + ":" + strconv.FormatInt(it.id, 10)
		if seen[key] {
			continue
		}
		seen[key] = true
		p, ok, err := queryPrincipal(ctx, s.db, it.from)
		if err != nil {
			t.Fatal(err)
		}
		if ok && p.IsOwner() {
			continue
		}
		var holder int64
		var query string
		args := []any{it.id}
		switch it.kind {
		case schema.IssuedCredential:
			query = `SELECT principal_id FROM credentials WHERE id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`
			args = append(args, now.UnixMilli())
		case schema.IssuedHook:
			query = `SELECT principal_id FROM hooks WHERE id = ? AND revoked_at IS NULL`
		}
		switch err := s.db.QueryRowContext(ctx, query, args...).Scan(&holder); {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			t.Fatal(err)
		}
		if holder != it.target {
			continue
		}
		out = append(out, schema.IssuedByOperatorV1{Kind: it.kind, ID: it.id, PrincipalID: it.target, IssuedBy: it.from,
			IssuedAt: schema.NewTimestamp(time.UnixMilli(it.at))})
	}
	return out
}

// seedIssued makes the mixed set the issued tests read: what operator-1 and
// operator-no-invite issued to others and to themselves, what the owner
// issued, what the system issued, what was revoked, rotated or expires, and
// hooks of the same kinds. It returns the ids the list should hold, in
// issuing order, and a now at which the expiring credential has expired.
type issuedSeed struct {
	listed      []schema.IssuedByOperatorV1
	expiring    int64
	afterExpiry time.Time
}

func seedIssued(t *testing.T, f *permFixture) issuedSeed {
	t.Helper()
	op1, op2, owner := f.ids["operator-1"], f.ids["operator-no-invite"], f.ids["owner"]
	member, member2 := f.ids["member-1"], f.ids["member-no-voice"]
	ch, err := f.s.ChannelByName(f.ctx, "channel-a")
	if err != nil {
		t.Fatal(err)
	}
	cred := func(actor string, to int64, label string, exp *time.Time) schema.CredentialV1 {
		t.Helper()
		c, _, err := f.s.CreateCredential(f.ctx, actor, to, label, exp)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		return c
	}
	hook := func(actor string, to int64, token string) Hook {
		t.Helper()
		h, err := f.s.CreateHook(f.ctx, actor, token, ch.ID, to)
		if err != nil {
			t.Fatalf("%s: %v", token, err)
		}
		return h
	}
	var seed issuedSeed
	item := func(kind schema.IssuedKind, id, to, from int64, at schema.Timestamp) {
		seed.listed = append(seed.listed, schema.IssuedByOperatorV1{Kind: kind, ID: id, PrincipalID: to, IssuedBy: from, IssuedAt: at})
	}

	c := cred(principalActor(op1), member, "op1 to member-1", nil)
	item(schema.IssuedCredential, c.ID, member, op1, c.CreatedAt)
	cred(principalActor(op1), op1, "op1's own", nil)
	revoked := cred(principalActor(op1), member2, "revoked since", nil)
	if err := f.s.RevokeCredential(f.ctx, "system", revoked.ID); err != nil {
		t.Fatal(err)
	}
	cred(principalActor(owner), member2, "the owner's", nil)
	cred("system", member, "nobody's", nil)
	// Rotated by operator-no-invite: the replacement is op2's, the original
	// is dead.
	original := cred(principalActor(op1), member2, "rotated since", nil)
	replacement, _, err := f.s.RotateCredential(f.ctx, principalActor(op2), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	item(schema.IssuedCredential, replacement.ID, member2, op2, replacement.CreatedAt)
	// Expires a day on: listed now, not after.
	exp := time.Now().Add(24 * time.Hour)
	expiring := cred(principalActor(op2), member, "expiring", &exp)
	item(schema.IssuedCredential, expiring.ID, member, op2, expiring.CreatedAt)
	seed.expiring = expiring.ID
	seed.afterExpiry = exp.Add(time.Hour)

	h := hook(principalActor(op1), member, "seed-hook-op1-member")
	item(schema.IssuedHook, h.ID, member, op1, schema.NewTimestamp(h.CreatedAt))
	hook(principalActor(op1), op1, "seed-hook-op1-own")
	hook(principalActor(owner), member, "seed-hook-owner")
	hook("system", member, "seed-hook-system")
	gone := hook(principalActor(op2), member2, "seed-hook-revoked")
	if err := f.s.RevokeHook(f.ctx, "system", gone.ID); err != nil {
		t.Fatal(err)
	}
	return seed
}

// sameIssued compares two items by value, the times by instant.
func sameIssued(a, b schema.IssuedByOperatorV1) bool {
	return a.Kind == b.Kind && a.ID == b.ID && a.PrincipalID == b.PrincipalID && a.IssuedBy == b.IssuedBy && a.IssuedAt.Time().Equal(b.IssuedAt.Time())
}

// sortedIssued orders a list as the audit join did, by issuing time then
// kind then id, so the two implementations compare whatever their tie
// order.
func sortedIssued(in []schema.IssuedByOperatorV1) []schema.IssuedByOperatorV1 {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b schema.IssuedByOperatorV1) int {
		if c := a.IssuedAt.Time().Compare(b.IssuedAt.Time()); c != 0 {
			return c
		}
		if a.Kind != b.Kind {
			if a.Kind == schema.IssuedCredential {
				return -1
			}
			return 1
		}
		return int(a.ID - b.ID)
	})
	return out
}

// IssuedToOthers over the columns answers what the audit join answered for
// every row the trail covers (issue #1024): the same items, issuers,
// holders and times, now and once a credential has expired, and
// IssuedToOthersBy narrows it to one issuer.
func TestIssuedToOthersMatchesAuditJoin(t *testing.T) {
	f := newPermFixture(t)
	seed := seedIssued(t, f)
	now := time.Now()

	got, err := f.s.IssuedToOthers(f.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := sortedIssued(seed.listed); !slices.EqualFunc(got, want, sameIssued) {
		t.Errorf("IssuedToOthers = %+v\nwant %+v", got, want)
	}
	if join := sortedIssued(auditJoinIssuedToOthers(t, f.s, now)); !slices.EqualFunc(got, join, sameIssued) {
		t.Errorf("IssuedToOthers = %+v\naudit join = %+v", got, join)
	}

	// Once the expiring one has expired, both leave it out.
	got, err = f.s.IssuedToOthers(f.ctx, seed.afterExpiry)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(got, func(it schema.IssuedByOperatorV1) bool {
		return it.ID == seed.expiring && it.Kind == schema.IssuedCredential
	}) {
		t.Errorf("an expired credential is listed: %+v", got)
	}
	if join := sortedIssued(auditJoinIssuedToOthers(t, f.s, seed.afterExpiry)); !slices.EqualFunc(got, join, sameIssued) {
		t.Errorf("after expiry: IssuedToOthers = %+v\naudit join = %+v", got, join)
	}

	// One issuer at a time.
	for _, name := range []string{"operator-1", "operator-no-invite"} {
		id := f.ids[name]
		by, err := f.s.IssuedToOthersBy(f.ctx, id, now)
		if err != nil {
			t.Fatal(err)
		}
		var want []schema.IssuedByOperatorV1
		for _, it := range sortedIssued(seed.listed) {
			if it.IssuedBy == id {
				want = append(want, it)
			}
		}
		if !slices.EqualFunc(by, want, sameIssued) {
			t.Errorf("IssuedToOthersBy(%s) = %+v, want %+v", name, by, want)
		}
	}
	// An owner's and an unknown id's are empty, never nil.
	for _, id := range []int64{f.ids["owner"], 99999, 0} {
		by, err := f.s.IssuedToOthersBy(f.ctx, id, now)
		if err != nil || by == nil || len(by) != 0 {
			t.Errorf("IssuedToOthersBy(%d) = %v, %v; want []", id, by, err)
		}
	}
}

// TestMigration42IssuedBy: migration 42 adds issued_by to credentials and
// hooks and fills it from the audit trail: credentials and hooks issued to
// self and to others name their issuer, a rotation names the rotator on the
// replacement, a row from before e48b6e3 (no audit row names it) stays NULL,
// and when two rows name one id the latest wins.
func TestMigration42IssuedBy(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/conch.db"
	s := openTestStoreAt(t, path)
	owner, _, _, err := s.BootstrapOperator(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	human := func(name string) int64 {
		t.Helper()
		p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	operator := func(name string) int64 {
		t.Helper()
		id := human(name)
		mark := false
		if _, err := s.SetRole(ctx, principalActor(owner.ID), owner.ID, id, RoleOperator, &mark); err != nil {
			t.Fatal(err)
		}
		return id
	}
	op1, op2, member := operator("operator-1"), operator("operator-2"), human("member-1")
	ch, err := s.CreateChannel(ctx, "channel-a")
	if err != nil {
		t.Fatal(err)
	}
	cred := func(actor string, to int64, label string) int64 {
		t.Helper()
		c, _, err := s.CreateCredential(ctx, actor, to, label, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	toOther := cred(principalActor(op1), member, "op1 to member-1")
	toSelf := cred(principalActor(op1), op1, "op1's own")
	noIssuer := cred("system", member, "the system's")
	original := cred(principalActor(op1), member, "rotated since")
	replacement, _, err := s.RotateCredential(ctx, principalActor(op2), original)
	if err != nil {
		t.Fatal(err)
	}
	hookToOther, err := s.CreateHook(ctx, principalActor(op1), "migration-hook-to-other", ch.ID, member)
	if err != nil {
		t.Fatal(err)
	}
	hookToSelf, err := s.CreateHook(ctx, principalActor(op2), "migration-hook-to-self", ch.ID, op2)
	if err != nil {
		t.Fatal(err)
	}
	hookNoIssuer, err := s.CreateHook(ctx, "system", "migration-hook-system", ch.ID, member)
	if err != nil {
		t.Fatal(err)
	}
	// From before e48b6e3: a credential and a hook with no audit row at
	// all, as a server of that time left them.
	var before, beforeHook int64
	if err := s.db.QueryRow(
		`INSERT INTO credentials (principal_id, label, token_hash, created_at, auth_generation)
		 VALUES (?, 'from before', 'before-hash', 1000, 0) RETURNING id`, member).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(
		`INSERT INTO hooks (token_hash, label, channel_id, principal_id, created_at)
		 VALUES ('before-hook-hash', 'from before', ?, ?, 1000) RETURNING id`, ch.ID, member).Scan(&beforeHook); err != nil {
		t.Fatal(err)
	}
	// Two rows naming one id: a created row by op1, then a rotated row by
	// op2 naming the same credential (the trail of an older server that
	// rotated in place). The latest wins.
	twice := cred(principalActor(op1), member, "named twice")
	if _, err := s.AppendAuditEvent(ctx, principalActor(op2), "credential_rotated", principalActor(member),
		credentialDetail(twice, "named twice")+" replaces=0"); err != nil {
		t.Fatal(err)
	}
	// A row whose actor is no principal on record: the column stays NULL
	// rather than failing the migration.
	stray := cred("system", member, "stray actor")
	if _, err := s.AppendAuditEvent(ctx, "principal:424242", "credential_created", principalActor(member),
		credentialDetail(stray, "stray actor")); err != nil {
		t.Fatal(err)
	}
	live, err := s.IssuedToOthers(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Rewind to 41: no columns, as a server before this issue held them.
	rewind, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range slices.Concat(dmDropStatements, []string{
		"DROP TABLE account_notices",                      // migration 52 (issue #2042)
		"ALTER TABLE credentials DROP COLUMN self_made",   // migration 52 (issue #2042)
		"ALTER TABLE sign_in_links DROP COLUMN self_made", // migration 52
		"DROP TABLE blocks",                               // migration 51 (issue #1832)
		"DROP TABLE push_registrations",                   // migration 49 (issue #1714)
		"DROP TABLE notification_preferences",             // migration 48 (issue #1713)
		"ALTER TABLE channels DROP COLUMN topic",          // migration 47 (issue #1503)
		`CREATE TABLE open_channels (channel_id INTEGER PRIMARY KEY REFERENCES channels (id), added_by INTEGER REFERENCES principals (id), added_at INTEGER NOT NULL)`, // migration 46 (issue #998)
		"DROP TABLE message_removals",                         // migration 45 (issue #849); its triggers go with it
		"DROP TABLE channel_bans",                             // migration 45 (issue #849)
		"DROP TABLE admin_actions",                            // migration 43 (issue #1326)
		"ALTER TABLE agent_manifests DROP COLUMN admin",       // migration 43
		"ALTER TABLE agent_manifests DROP COLUMN permissions", // migration 43
		"ALTER TABLE credentials DROP COLUMN issued_by",
		"ALTER TABLE hooks DROP COLUMN issued_by",
		fmt.Sprintf("PRAGMA user_version = %d", issuedByMigration-1),
	}) {
		if _, err := rewind.Exec(stmt); err != nil {
			t.Fatalf("rewind %q: %v", stmt, err)
		}
	}
	if err := rewind.Close(); err != nil {
		t.Fatal(err)
	}

	s = openTestStoreAt(t, path)
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) || version < issuedByMigration {
		t.Fatalf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	tests := []struct {
		name  string
		table string
		id    int64
		want  int64
	}{
		{"credential to another", "credentials", toOther, op1},
		{"credential to self", "credentials", toSelf, op1},
		{"credential by the system", "credentials", noIssuer, 0},
		{"the rotated original", "credentials", original, op1},
		{"the replacement, by the rotator", "credentials", replacement.ID, op2},
		{"credential from before e48b6e3", "credentials", before, 0},
		{"credential named twice: the latest wins", "credentials", twice, op2},
		{"credential whose actor is on no record", "credentials", stray, 0},
		{"hook to another", "hooks", hookToOther.ID, op1},
		{"hook to self", "hooks", hookToSelf.ID, op2},
		{"hook by the system", "hooks", hookNoIssuer.ID, 0},
		{"hook from before e48b6e3", "hooks", beforeHook, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := issuedBy(t, s, tt.table, tt.id); got != tt.want {
				t.Errorf("issued_by = %d, want %d", got, tt.want)
			}
		})
	}
	// The list reads the same after the backfill as the live columns gave
	// before it, the twice-named credential now op2's.
	after, err := s.IssuedToOthers(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for i := range live {
		if live[i].ID == twice && live[i].Kind == schema.IssuedCredential {
			live[i].IssuedBy = op2
		}
	}
	if !slices.EqualFunc(after, live, sameIssued) {
		t.Errorf("IssuedToOthers after the migration = %+v\nbefore %+v", after, live)
	}
}

// RevokeIssued revokes everything a principal issued to others in one step
// (issue #1024): an owner's call alone, never for an owner issuer, and it
// leaves what the issuer issued to itself and what others issued.
func TestRevokeIssued(t *testing.T) {
	f := newPermFixture(t)
	seed := seedIssued(t, f)
	owner, op1, op2 := f.ids["owner"], f.ids["operator-1"], f.ids["operator-no-invite"]
	ownerActor := principalActor(owner)

	t.Run("an operator may not", func(t *testing.T) {
		if _, err := f.s.RevokeIssued(f.ctx, principalActor(op2), op2, op1); !errors.Is(err, ErrNotOwner) {
			t.Errorf("err = %v, want ErrNotOwner", err)
		}
	})
	t.Run("an unknown issuer", func(t *testing.T) {
		if _, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, 99999); !errors.Is(err, ErrPrincipalNotFound) {
			t.Errorf("err = %v, want ErrPrincipalNotFound", err)
		}
	})
	t.Run("an owner issuer is protected", func(t *testing.T) {
		for _, id := range []int64{owner, f.ids["owner-braked"]} {
			if _, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, id); !errors.Is(err, ErrOwnerProtected) {
				t.Errorf("issuer %d: err = %v, want ErrOwnerProtected", id, err)
			}
		}
	})
	// Nothing above revoked anything.
	got, err := f.s.IssuedToOthers(f.ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(seed.listed) {
		t.Fatalf("a refused call revoked something: %d listed, was %d", len(got), len(seed.listed))
	}

	t.Run("operator-1's", func(t *testing.T) {
		before, err := f.s.LastAuditID(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		res, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, op1)
		if err != nil {
			t.Fatal(err)
		}
		// Seeded: one live credential and one live hook to others. The
		// revoked one and the rotated original are revoked already.
		if res.CredentialsRevoked != 1 || res.HooksRevoked != 1 || len(res.Credentials) != 1 {
			t.Errorf("revoked = %+v, want 1 credential and 1 hook", res)
		}
		got, err := f.s.IssuedToOthers(f.ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range got {
			if it.IssuedBy == op1 {
				t.Errorf("still listed after the revoke: %+v", it)
			}
		}
		// operator-no-invite's two credentials stand, and operator-1's own.
		if n := len(got); n != 2 {
			t.Errorf("%d items listed after the revoke, want operator-no-invite's 2: %+v", n, got)
		}
		var own int
		if err := f.s.db.QueryRow("SELECT COUNT(*) FROM credentials WHERE principal_id = ? AND issued_by = ? AND revoked_at IS NULL", op1, op1).Scan(&own); err != nil || own != 1 {
			t.Errorf("operator-1's own live credentials = %d, %v; want 1", own, err)
		}
		events, err := f.s.ListAuditEvents(f.ctx, before, 100)
		if err != nil {
			t.Fatal(err)
		}
		var revokedCreds, revokedHooks, summaries int
		for _, e := range events {
			switch {
			case e.Action == "credential_revoked" && e.Actor == ownerActor:
				revokedCreds++
			case e.Action == "hook_revoked" && e.Actor == ownerActor:
				revokedHooks++
			case e.Action == AuditIssuedRevokedAll:
				summaries++
				if e.Actor != ownerActor || e.Subject != principalActor(op1) || e.Detail != "credentials=1 hooks=1 sign_in_links=0" {
					t.Errorf("summary row = %+v", e)
				}
			}
		}
		if revokedCreds != 1 || revokedHooks != 1 || summaries != 1 {
			t.Errorf("audit rows: %d credential_revoked, %d hook_revoked, %d summaries; want 1 each", revokedCreds, revokedHooks, summaries)
		}
	})
	t.Run("a repeat revokes nothing and is audited", func(t *testing.T) {
		res, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, op1)
		if err != nil || res.CredentialsRevoked != 0 || res.HooksRevoked != 0 {
			t.Errorf("repeat = %+v, %v; want zeros", res, err)
		}
		last, err := f.s.LastAuditEvent(f.ctx, AuditIssuedRevokedAll)
		if err != nil || last.Detail != "credentials=0 hooks=0 sign_in_links=0" {
			t.Errorf("last summary = %+v, %v", last, err)
		}
	})
	t.Run("an expired credential is revoked and counted", func(t *testing.T) {
		// operator-no-invite issued the expiring credential and the
		// rotation's replacement. Expire the first by hand.
		if _, err := f.s.db.Exec("UPDATE credentials SET expires_at = 1 WHERE id = ?", seed.expiring); err != nil {
			t.Fatal(err)
		}
		listed, err := f.s.IssuedToOthersBy(f.ctx, op2, time.Now())
		if err != nil || len(listed) != 1 {
			t.Fatalf("listed for operator-no-invite = %+v, %v; want the replacement alone", listed, err)
		}
		res, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, op2)
		if err != nil || res.CredentialsRevoked != 2 || res.HooksRevoked != 0 {
			t.Errorf("revoked = %+v, %v; want 2 credentials (one expired) and no hook", res, err)
		}
	})
	t.Run("an owner holder's are neither listed nor revoked", func(t *testing.T) {
		// Owner X issues a credential and a hook to owner O and a
		// credential to member-1, then is demoted (security review of
		// #1024, NB-1). The sweep of X ends member-1's and leaves O's: an
		// owner's credentials end deliberately, never as a side effect.
		x, member := f.ids["operator-no-settings"], f.ids["member-1"]
		promoteToOwner(t, f.s, owner, x)
		toOwner, _, err := f.s.CreateCredential(f.ctx, principalActor(x), owner, "x to the owner", nil)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := f.s.ChannelByName(f.ctx, "channel-a")
		if err != nil {
			t.Fatal(err)
		}
		hookToOwner, err := f.s.CreateHook(f.ctx, principalActor(x), "x-hook-to-owner", ch.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		toMember, _, err := f.s.CreateCredential(f.ctx, principalActor(x), member, "x to member-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetRole(f.ctx, ownerActor, owner, x, RoleMember, nil); err != nil {
			t.Fatal(err)
		}
		listed, err := f.s.IssuedToOthersBy(f.ctx, x, time.Now())
		if err != nil || len(listed) != 1 || listed[0].ID != toMember.ID || listed[0].Kind != schema.IssuedCredential {
			t.Fatalf("listed for the ex-owner = %+v, %v; want member-1's credential alone", listed, err)
		}
		res, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, x)
		if err != nil || res.CredentialsRevoked != 1 || res.HooksRevoked != 0 || len(res.Credentials) != 1 || res.Credentials[0] != toMember.ID {
			t.Errorf("revoked = %+v, %v; want member-1's credential alone", res, err)
		}
		var revoked sql.NullInt64
		if err := f.s.db.QueryRow("SELECT revoked_at FROM credentials WHERE id = ?", toOwner.ID).Scan(&revoked); err != nil || revoked.Valid {
			t.Errorf("the owner's credential: revoked_at = %v, %v; want NULL", revoked, err)
		}
		if err := f.s.db.QueryRow("SELECT revoked_at FROM hooks WHERE id = ?", hookToOwner.ID).Scan(&revoked); err != nil || revoked.Valid {
			t.Errorf("the owner's hook: revoked_at = %v, %v; want NULL", revoked, err)
		}
	})
	t.Run("a demoted issuer's still revoke", func(t *testing.T) {
		member := f.ids["member-1"]
		c, _, err := f.s.CreateCredential(f.ctx, principalActor(op1), member, "before the demotion", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.SetRole(f.ctx, ownerActor, owner, op1, RoleMember, nil); err != nil {
			t.Fatal(err)
		}
		res, err := f.s.RevokeIssued(f.ctx, ownerActor, owner, op1)
		if err != nil || res.CredentialsRevoked != 1 || res.Credentials[0] != c.ID {
			t.Errorf("revoked = %+v, %v; want the one credential", res, err)
		}
	})
}

// linkFixture is scopeFixture with people who have nothing to do with op:
// yuri, an operator, and dave, a member. What they hold and make must be
// there before and after whatever ends what op issued.
type linkFixture struct {
	*scopeFixture
	yuri, dave Principal
	now        time.Time
}

func newLinkFixture(t *testing.T) *linkFixture {
	t.Helper()
	f := &linkFixture{scopeFixture: newScopeFixture(t), now: time.Now()}
	f.yuri = f.operator(t, "yuri")
	var err error
	f.dave, err = f.s.CreatePrincipal(context.Background(), PrincipalHuman, "dave")
	mustDo(t, err)
	return f
}

// madeLink is a link as a test follows it: its id and its code's hash.
type madeLink struct {
	id   int64
	hash string
}

// link has maker, acting with acting (0: a session of their own), make a link
// of purpose for target.
func (f *linkFixture) link(t *testing.T, maker, acting, target int64, purpose schema.SignInLinkPurpose) madeLink {
	t.Helper()
	l, err := f.s.CreateSignInLink(f.acting(t, maker, acting), principalActor(maker), maker, target, schema.CreateSignInLinkRequestV1{Purpose: purpose}, f.now)
	mustDo(t, err)
	return madeLink{l.SignInLink.ID, HashSignInLinkCode(l.Code)}
}

func (f *linkFixture) redeem(t *testing.T, l madeLink) int64 {
	t.Helper()
	r, err := f.s.RedeemSignInLink(context.Background(), l.hash, f.now)
	mustDo(t, err)
	return r.Credential.ID
}

// signInWith has maker make a sign-in link for target and target use it.
func (f *linkFixture) signInWith(t *testing.T, maker, acting, target int64) int64 {
	t.Helper()
	return f.redeem(t, f.link(t, maker, acting, target, schema.SignInLinkPurposeSignIn))
}

// deviceLink has holder make a device link on their session cred.
func (f *linkFixture) deviceLink(t *testing.T, holder, cred int64) madeLink {
	t.Helper()
	f.mustExec(t, "UPDATE credentials SET recent_auth_until = ? WHERE id = ?", f.now.Add(time.Hour).UnixMilli(), cred)
	l, err := f.s.CreateDeviceLink(WithActingCredential(context.Background(), cred), principalActor(holder), holder, cred, schema.CreateDeviceLinkRequestV1{}, f.now)
	mustDo(t, err)
	return madeLink{l.SignInLink.ID, HashSignInLinkCode(l.Code)}
}

// ownSession gives holder a password and signs them in with it.
func (f *linkFixture) ownSession(t *testing.T, holder int64) int64 {
	t.Helper()
	_, err := f.s.SetPassword(context.Background(), "system", holder, testPasswordRecord, "test", f.now)
	mustDo(t, err)
	var gen int64
	mustDo(t, f.s.db.QueryRow("SELECT auth_generation FROM principals WHERE id = ?", holder).Scan(&gen))
	in, err := f.s.IssueLoginCredential(context.Background(), LoginIssue{PrincipalID: holder, AuthGeneration: gen, Record: testPasswordRecord}, f.now)
	mustDo(t, err)
	return in.Credential.ID
}

// ids reads the ids query selects, oldest first.
func (f *linkFixture) ids(t *testing.T, query string, args ...any) []int64 {
	t.Helper()
	rows, err := f.s.db.Query(query, args...)
	mustDo(t, err)
	defer func() { _ = rows.Close() }()
	out := []int64{}
	for rows.Next() {
		var id int64
		mustDo(t, rows.Scan(&id))
		out = append(out, id)
	}
	mustDo(t, rows.Err())
	return out
}

func (f *linkFixture) liveCredentials(t *testing.T) []int64 {
	t.Helper()
	return f.ids(t, "SELECT id FROM credentials WHERE revoked_at IS NULL ORDER BY id")
}

func (f *linkFixture) openLinks(t *testing.T) []int64 {
	t.Helper()
	return f.ids(t, "SELECT id FROM sign_in_links WHERE used_at IS NULL AND closed_at IS NULL ORDER BY id")
}

func without(all []int64, gone ...int64) []int64 {
	return slices.DeleteFunc(slices.Clone(all), func(id int64) bool { return slices.Contains(gone, id) })
}

// TestIssuedThroughSignInLinks: a credential redeemed from a sign-in link is
// issued by the link's maker, though its row names nobody (issue #3434). The
// list names it and the sweep ends it, by one rule; both leave alone what the
// person's own device link gave, what others made and what an owner holds.
func TestIssuedThroughSignInLinks(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		make func(t *testing.T, f *linkFixture) (listed, sweptToo []int64)
	}{
		{"a link op made in a session of their own", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			return []int64{f.signInWith(t, f.op.ID, 0, f.alice.ID)}, nil
		}},
		{"a link from before made_with", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			l := f.link(t, f.op.ID, 0, f.alice.ID, schema.SignInLinkPurposeSignIn)
			f.mustExec(t, "UPDATE sign_in_links SET made_with = NULL WHERE id = ?", l.id)
			return []int64{f.redeem(t, l)}, nil
		}},
		{"a link op2 made with op's credential", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			c := f.issue(t, f.op.ID, 0, f.op2.ID)
			return []int64{c, f.signInWith(t, f.op2.ID, c, f.alice.ID)}, nil
		}},
		{"an expired one", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			c := f.signInWith(t, f.op.ID, 0, f.alice.ID)
			f.mustExec(t, "UPDATE credentials SET expires_at = 1 WHERE id = ?", c)
			return nil, []int64{c}
		}},
		{"alice's second device, from her own session", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			f.redeem(t, f.deviceLink(t, f.alice.ID, f.ownSession(t, f.alice.ID)))
			return nil, nil
		}},
		{"alice's second device, from the session op's link gave", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			c := f.signInWith(t, f.op.ID, 0, f.alice.ID)
			return []int64{c, f.redeem(t, f.deviceLink(t, f.alice.ID, c))}, nil
		}},
		{"her own second device beside one op's link gave", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			f.redeem(t, f.deviceLink(t, f.alice.ID, f.ownSession(t, f.alice.ID)))
			return []int64{f.signInWith(t, f.op.ID, 0, f.alice.ID)}, nil
		}},
		{"an owner holds it now", func(t *testing.T, f *linkFixture) (listed, sweptToo []int64) {
			f.signInWith(t, f.op.ID, 0, f.alice.ID)
			f.mustExec(t, "UPDATE principals SET role = 'operator', owner = 1 WHERE id = ?", f.alice.ID)
			return nil, nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLinkFixture(t)
			everyones := func(f *linkFixture) []int64 {
				t.Helper()
				all, err := f.s.IssuedToOthers(ctx, time.Now())
				mustDo(t, err)
				out := []int64{}
				for _, it := range all {
					out = append(out, it.ID)
				}
				slices.Sort(out)
				return out
			}
			// Nobody's concern but their own: links of yuri's and the owner's,
			// used by the same alice and by dave, and dave's second device.
			yuris := f.signInWith(t, f.yuri.ID, 0, f.alice.ID)
			f.signInWith(t, f.owner.ID, 0, f.alice.ID)
			f.signInWith(t, f.yuri.ID, f.issue(t, f.owner.ID, 0, f.yuri.ID), f.dave.ID)
			f.redeem(t, f.deviceLink(t, f.dave.ID, f.ownSession(t, f.dave.ID)))
			others := everyones(f)
			if len(others) != 2 || others[0] != yuris {
				t.Fatalf("listed before op did anything = %v, want what yuri's two links gave", others)
			}
			listed, sweptToo := tt.make(t, f)

			got := []int64{}
			list, err := f.s.IssuedToOthersBy(ctx, f.op.ID, time.Now())
			mustDo(t, err)
			for _, it := range list {
				got = append(got, it.ID)
				if it.Kind != schema.IssuedCredential || it.IssuedBy != f.op.ID || it.PrincipalID == f.op.ID {
					t.Errorf("listed %+v; want a credential issued by op to somebody else", it)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, listed) {
				t.Errorf("listed for op = %v, want %v", got, listed)
			}
			// Everyone's list has these and the others' as before, and never
			// somebody's own second device.
			want := append(slices.Clone(others), listed...)
			if tt.name == "an owner holds it now" {
				want = without(others, yuris)
			}
			if got := everyones(f); !slices.Equal(got, want) {
				t.Errorf("listed for everyone = %v, want %v", got, want)
			}

			before := f.liveCredentials(t)
			r, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
			mustDo(t, err)
			ended := append(slices.Clone(listed), sweptToo...)
			if after := f.liveCredentials(t); !slices.Equal(after, without(before, ended...)) {
				t.Errorf("live after the sweep = %v, want %v without %v", after, before, ended)
			}
			if slices.Sort(r.Credentials); !slices.Equal(r.Credentials, ended) {
				t.Errorf("RevokeIssued = %+v, want %v", r, ended)
			}
		})
	}
}

// TestOpenSignInLinksEndWithTheirMakers: a disable, a demotion and the
// owner's sweep each close every open link op made or stands behind, whatever
// it is for and whoever made the last step, with one audit row each, and no
// other (issue #3434). A link that stayed open would sign op in to a member's
// account after the owner has ended everything on the list.
func TestOpenSignInLinksEndWithTheirMakers(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name, reason string
		do           func(f *linkFixture) error
	}{
		{"disable", SignInLinkCloseCreatorDisabled, func(f *linkFixture) error {
			_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.op.ID)
			return err
		}},
		{"demotion", SignInLinkCloseCreatorDisabled, func(f *linkFixture) error {
			_, err := f.s.SetRole(ctx, f.ownerA, f.owner.ID, f.op.ID, RoleMember, nil)
			return err
		}},
		{"sweep", SignInLinkCloseIssuedRevoked, func(f *linkFixture) error {
			r, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
			if err == nil && r.SignInLinksClosed != 6 {
				err = fmt.Errorf("closed %d links, want 6", r.SignInLinksClosed)
			}
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLinkFixture(t)
			signIn := schema.SignInLinkPurposeSignIn
			xena := f.operator(t, "xena")
			ops := f.issue(t, f.op.ID, 0, f.op2.ID)
			// Not op's: another operator's, op2's from a session of their
			// own, one made with a credential the owner made and dave's own
			// device link. One of op's is used already.
			f.link(t, f.yuri.ID, 0, f.alice.ID, signIn)
			f.link(t, f.op2.ID, 0, f.alice.ID, signIn)
			f.link(t, f.yuri.ID, f.issue(t, f.owner.ID, 0, f.yuri.ID), f.dave.ID, schema.SignInLinkPurposeReset)
			f.deviceLink(t, f.dave.ID, f.ownSession(t, f.dave.ID))
			f.signInWith(t, f.op2.ID, ops, f.alice.ID)
			others := f.openLinks(t)

			gone := []madeLink{
				f.link(t, f.op.ID, 0, f.alice.ID, signIn),
				f.link(t, f.op.ID, 0, f.dave.ID, schema.SignInLinkPurposeEnrollment),
				f.link(t, f.op2.ID, ops, f.alice.ID, signIn),
				f.link(t, f.op2.ID, ops, f.alice.ID, schema.SignInLinkPurposeReset),
				f.link(t, xena.ID, f.issue(t, f.op2.ID, ops, xena.ID), f.alice.ID, signIn),
			}
			// The credential op2 acted with is gone: the list no longer has
			// it, and the link it made is all that is left of it.
			lost := f.issue(t, f.op.ID, 0, f.op2.ID)
			gone = append(gone, f.link(t, f.op2.ID, lost, f.dave.ID, signIn))
			mustDo(t, f.s.RevokeCredential(ctx, f.ownerA, lost))

			since, err := f.s.LastAuditID(ctx)
			mustDo(t, err)
			mustDo(t, tt.do(f))

			if got := f.openLinks(t); !slices.Equal(got, others) {
				t.Errorf("open links = %v, want %v", got, others)
			}
			events, err := f.s.ListAuditEvents(ctx, since, 1000)
			mustDo(t, err)
			var rows, want []string
			for _, e := range events {
				if e.Action == AuditSignInLinkClosed {
					rows = append(rows, e.Actor+" "+e.Detail)
				}
			}
			for _, l := range gone {
				want = append(want, fmt.Sprintf("%s sign_in_link=%d reason=%s", f.ownerA, l.id, tt.reason))
			}
			if !slices.Equal(rows, want) {
				t.Errorf("sign_in_link_closed rows:\n%s\nwant:\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
			}
			for _, l := range gone {
				if _, err := f.s.RedeemSignInLink(ctx, l.hash, f.now); !errors.Is(err, ErrSignInLinkInvalid) {
					t.Errorf("link %d redeemed afterwards = %v, want ErrSignInLinkInvalid", l.id, err)
				}
			}
		})
	}
}

// An owner's credentials for others are no reason to list or end anything
// while they are an owner, and so no reason to close a link either: disabling
// one closes only the links they made themselves.
func TestDisabledOwnerClosesOnlyDirectLinks(t *testing.T) {
	ctx := context.Background()
	f := newLinkFixture(t)
	signIn := schema.SignInLinkPurposeSignIn
	f.link(t, f.yuri.ID, f.issue(t, f.owner2.ID, 0, f.yuri.ID), f.alice.ID, signIn)
	others := f.openLinks(t)
	f.link(t, f.owner2.ID, 0, f.alice.ID, signIn)
	_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.owner2.ID)
	mustDo(t, err)
	if got := f.openLinks(t); !slices.Equal(got, others) {
		t.Errorf("open links = %v, want %v", got, others)
	}
}

// A device link on a session op stands behind closes with that session in the
// sweep, once, and on a disable, which leaves the session itself on the list.
// One on alice's own session stays through a disable.
func TestOpenDeviceLinksEndWithTheirMakers(t *testing.T) {
	ctx := context.Background()
	f := newLinkFixture(t)
	f.deviceLink(t, f.alice.ID, f.ownSession(t, f.alice.ID))
	f.deviceLink(t, f.dave.ID, f.ownSession(t, f.dave.ID))
	others := f.openLinks(t)
	session := f.signInWith(t, f.op.ID, 0, f.alice.ID)
	behind := f.deviceLink(t, f.alice.ID, session)
	_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.op.ID)
	mustDo(t, err)
	if got := f.openLinks(t); !slices.Equal(got, others) {
		t.Errorf("open links after the disable = %v, want %v: %d closed alone", got, others, behind.id)
	}
	if !slices.Contains(f.liveCredentials(t), session) {
		t.Error("the disable ended alice's session")
	}

	// yuri's, swept: alice's session goes, and with it every device link she
	// has open, as when any of her sign-ins is revoked by id. dave's stays.
	since, err := f.s.LastAuditID(ctx)
	mustDo(t, err)
	f.deviceLink(t, f.alice.ID, f.signInWith(t, f.yuri.ID, 0, f.alice.ID))
	r, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.yuri.ID)
	mustDo(t, err)
	if r.CredentialsRevoked != 1 || r.SignInLinksClosed != 0 {
		t.Errorf("RevokeIssued = %+v, want 1 credential and no link of its own", r)
	}
	if got := f.openLinks(t); !slices.Equal(got, others[1:]) {
		t.Errorf("open links after the sweep = %v, want dave's %v", got, others[1:])
	}
	events, err := f.s.ListAuditEvents(ctx, since, 1000)
	mustDo(t, err)
	n := 0
	for _, e := range events {
		if e.Action == AuditSignInLinkClosed && strings.HasSuffix(e.Detail, "reason="+SignInLinkCloseCredentialRevoked) {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d links closed for the revocation, want alice's 2, once each", n)
	}
}

// TestRedeemWhileItsMakerEnds: a redemption and the disable or sweep of a
// person behind the link serialize on the write lock, so at any moment the
// link either gave a credential that is on the list, and goes with the sweep,
// or gives none.
func TestRedeemWhileItsMakerEnds(t *testing.T) {
	ctx := context.Background()
	disable := func(f *linkFixture) error {
		_, err := f.s.DisablePrincipal(ctx, f.ownerA, f.op.ID)
		return err
	}
	sweep := func(f *linkFixture) error {
		_, err := f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
		return err
	}
	for _, end := range []struct {
		name  string
		do    func(f *linkFixture) error
		swept bool
	}{{"disable", disable, false}, {"sweep", sweep, true}} {
		for _, through := range []bool{false, true} {
			for _, order := range []string{"redeemed first", "ended first", "at once"} {
				t.Run(fmt.Sprintf("%s/through op2=%v/%s", end.name, through, order), func(t *testing.T) {
					f := newLinkFixture(t)
					yuris := f.signInWith(t, f.yuri.ID, 0, f.alice.ID)
					maker, acting := f.op.ID, int64(0)
					if through {
						maker, acting = f.op2.ID, f.issue(t, f.op.ID, 0, f.op2.ID)
					}
					l := f.link(t, maker, acting, f.alice.ID, schema.SignInLinkPurposeSignIn)
					var r RedeemedSignInLink
					var redeemErr, endErr error
					redeem := func() { r, redeemErr = f.s.RedeemSignInLink(ctx, l.hash, f.now) }
					switch order {
					case "redeemed first":
						redeem()
						endErr = end.do(f)
						mustDo(t, redeemErr)
					case "ended first":
						endErr = end.do(f)
						redeem()
						if redeemErr == nil {
							t.Error("the link still worked")
						}
					default:
						var wg sync.WaitGroup
						wg.Add(2)
						go func() { defer wg.Done(); redeem() }()
						go func() { defer wg.Done(); endErr = end.do(f) }()
						wg.Wait()
					}
					mustDo(t, endErr)
					if redeemErr != nil && !errors.Is(redeemErr, ErrSignInLinkInvalid) {
						t.Fatal(redeemErr)
					}
					live := f.liveCredentials(t)
					if !slices.Contains(live, yuris) {
						t.Error("the sign-in yuri's link gave alice is gone")
					}
					list, err := f.s.IssuedToOthersBy(ctx, f.op.ID, time.Now())
					mustDo(t, err)
					listed := slices.ContainsFunc(list, func(it schema.IssuedByOperatorV1) bool { return it.ID == r.Credential.ID })
					if want := redeemErr == nil && !end.swept; slices.Contains(live, r.Credential.ID) != want || listed != want {
						t.Errorf("redeemed = %v: live %v and listed %v, want %v", redeemErr, slices.Contains(live, r.Credential.ID), listed, want)
					}
					if len(f.openLinks(t)) != 0 {
						t.Error("the link is still open")
					}
				})
			}
		}
	}
}

// TestInvitesOutliveTheCredentialsMaker records a gap, not a rule (issue
// #3556): an invite op2 made with op's credential stays open when op is
// disabled and swept, for good if it never expires, and still lands its joiner
// in a private channel. Closing that gap changes this test.
func TestInvitesOutliveTheCredentialsMaker(t *testing.T) {
	ctx := context.Background()
	f := newLinkFixture(t)
	yes := true
	_, err := f.s.PutChannelMember(ctx, "system", f.d.ID, f.op2.ID, f.op.ID, nil, &yes)
	mustDo(t, err)
	invite := func(maker, acting int64) (id int64, hash string) {
		t.Helper()
		l, err := f.s.CreateMemberLink(f.acting(t, maker, acting), principalActor(maker), maker, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{"d"}, NeverExpires: true}, InviteOptions{}, f.now)
		mustDo(t, err)
		return l.Invite.ID, HashInviteCode(l.Code)
	}
	join := func(hash, name string, at time.Time) (principal, cred int64) {
		t.Helper()
		r, err := f.s.RedeemInviteWithPassword(ctx, hash, name, testPasswordRecord, at)
		mustDo(t, err)
		return r.Principal.ID, r.Credential.ID
	}
	ops := f.issue(t, f.op.ID, 0, f.op2.ID)
	through, hash := invite(f.op2.ID, ops)
	yuris, _ := invite(f.yuri.ID, 0)
	direct, _ := invite(f.op.ID, 0)
	_, early := join(hash, "erin", f.now)

	_, err = f.s.DisablePrincipal(ctx, f.ownerA, f.op.ID)
	mustDo(t, err)
	list, err := f.s.IssuedToOthersBy(ctx, f.op.ID, time.Now())
	mustDo(t, err)
	if len(list) != 1 || list[0].ID != ops {
		t.Errorf("listed %+v, want op2's credential %d alone", list, ops)
	}
	_, err = f.s.RevokeIssued(ctx, f.ownerA, f.owner.ID, f.op.ID)
	mustDo(t, err)
	if open := f.ids(t, "SELECT id FROM invites WHERE closed_at IS NULL ORDER BY id"); !slices.Equal(open, []int64{through, yuris}) {
		t.Errorf("open invites = %v, want %d and %d, not op's own %d", open, through, yuris, direct)
	}
	frank, late := join(hash, "frank", f.now.AddDate(0, 0, 400))
	live := f.liveCredentials(t)
	if !slices.Contains(live, early) || !slices.Contains(live, late) || slices.Contains(live, ops) {
		t.Errorf("live = %v, want the joiners' %d and %d and not %d", live, early, late, ops)
	}
	if via := f.via(t, f.d.ID, frank); via != schema.ChannelMembershipViaOperatorStanding {
		t.Errorf("frank's landing in d: via = %s, want operator_standing", via)
	}
}

// planReader notes the plan of each query read through it.
type planReader struct {
	execer
	plan []string
}

func (p *planReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := p.execer.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			_ = rows.Close()
			return nil, err
		}
		p.plan = append(p.plan, detail)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return p.execer.QueryContext(ctx, query, args...)
}

// The list and the sweep find the used links by credential, not person by
// person: one member's many sign-ins from links would otherwise cost their
// square, with the write lock held.
func TestIssuedRowsFindLinksByCredential(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	mustDo(t, s.withImmediateTx(ctx, func(tx execer) error {
		p := &planReader{execer: tx}
		_, err := issuedRowsTx(ctx, p, 0, sql.NullInt64{})
		if !slices.ContainsFunc(p.plan, func(d string) bool {
			return strings.HasPrefix(d, "SEARCH l ") && strings.Contains(d, "(credential_id=?")
		}) {
			t.Errorf("the plan does not search the links by credential:\n%s", strings.Join(p.plan, "\n"))
		}
		return err
	}))
}
