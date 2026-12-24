package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestPrincipalExternalRefMigration(t *testing.T) {
	pre := len(namedMigrations) - 1
	s, _ := migrateTo(t, pre, []string{
		`INSERT INTO principals (id, kind, name, name_key, name_skel, created_at) VALUES
			(1, 'human', 'legacy', 'legacy', 'legacy', 1),
			(2, 'agent', 'old-bot', 'old-bot', 'old-bot', 2)`,
		`UPDATE principals SET disabled_at = 3, hidden_at = 3 WHERE id = 2`,
	})
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(namedMigrations) {
		t.Fatalf("user_version = %d (%v), want %d", version, err, len(namedMigrations))
	}
	var nulls int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM principals WHERE external_ref IS NULL").Scan(&nulls); err != nil || nulls != 2 {
		t.Fatalf("legacy NULL references = %d (%v), want 2", nulls, err)
	}
	for _, id := range []int64{1, 2} {
		if _, err := s.PrincipalByID(ctx, id); err != nil {
			t.Errorf("legacy principal %d is unreadable: %v", id, err)
		}
	}

	// The host sponsors its agents by an owner (issue #3148).
	seedSponsorOwner(t, s)
	ref := "CaseSensitive"
	created, ok, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "bound", &ref)
	if err != nil || !ok {
		t.Fatalf("create with ref = %+v, %v, %v", created, ok, err)
	}
	otherKind := PrincipalAgent
	if _, _, err := s.CreatePrincipalWithRefAs(ctx, "system", otherKind, "bound-agent", &ref); !errors.Is(err, ErrExternalRefConflict) {
		t.Errorf("same ref across kinds = %v, want ErrExternalRefConflict", err)
	}
	lower := "casesensitive"
	if _, ok, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalAgent, "lower", &lower); err != nil || !ok {
		t.Errorf("case-distinct ref was not independent: created %v, %v", ok, err)
	}
	if _, err := s.DisablePrincipal(ctx, "system", created.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreatePrincipalWithRefAs(ctx, "system", otherKind, "disabled-agent", &ref); !errors.Is(err, ErrExternalRefConflict) {
		t.Errorf("same ref across a disabled row = %v, want ErrExternalRefConflict", err)
	}
	if _, err := s.HidePrincipal(ctx, "system", created.ID, HideOptions{}); err != nil {
		t.Fatal(err)
	}
	replay, ok, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "replacement-name", &ref)
	if err != nil || ok || replay.ID != created.ID || replay.HiddenAt == nil {
		t.Errorf("hidden replay = %+v, created %v, %v", replay, ok, err)
	}
}

func TestCreatePrincipalWithRefAsRules(t *testing.T) {
	ctx := context.Background()
	ref := "provisioner:one"
	tests := []struct {
		name     string
		kind     PrincipalKind
		second   PrincipalKind
		wantErr  error
		wantName string
	}{
		{name: "fresh human", kind: PrincipalHuman, second: PrincipalHuman, wantName: "first"},
		{name: "fresh agent", kind: PrincipalAgent, second: PrincipalAgent, wantName: "first"},
		{name: "same kind replay ignores requested name", kind: PrincipalHuman, second: PrincipalHuman, wantName: "first"},
		{name: "different kind conflicts before name claim", kind: PrincipalHuman, second: PrincipalAgent, wantErr: ErrExternalRefConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			seedSponsorOwner(t, s)
			first, created, err := s.CreatePrincipalWithRefAs(ctx, "system", tt.kind, "first", &ref)
			if err != nil || !created {
				t.Fatalf("first create = %+v, %v, %v", first, created, err)
			}
			e, err := s.LastAuditEvent(ctx, AuditPrincipalCreated)
			if err != nil || e.Actor != "system" || e.Subject != principalActor(first.ID) || e.Detail != "kind="+string(tt.kind)+" external_ref_set=true" || strings.Contains(e.Detail, ref) {
				t.Errorf("principal_created = %+v, %v", e, err)
			}
			before := countRows(t, s, "audit_events")
			second, created, err := s.CreatePrincipalWithRefAs(ctx, "system", tt.second, "first", &ref)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("replay error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil || created || second.ID != first.ID || second.Name != tt.wantName || !second.CreatedAt.Equal(first.CreatedAt) {
				t.Errorf("replay = %+v, created %v, %v; first %+v", second, created, err, first)
			}
			if got := countRows(t, s, "audit_events"); got != before {
				t.Errorf("replay/conflict wrote %d audit rows", got-before)
			}
			// The created principal, and the owner seeded to sponsor agents.
			if got := countRows(t, s, "principals"); got != 2 {
				t.Errorf("principals = %d, want 2", got)
			}
		})
	}

	t.Run("different ref with a taken name leaves the ref available", func(t *testing.T) {
		s := openTestStore(t)
		first := "first-ref"
		if _, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "taken", &first); err != nil || !created {
			t.Fatalf("first create: created %v, %v", created, err)
		}
		second := "second-ref"
		if _, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "taken", &second); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("same name = %v, want ErrDuplicate", err)
		}
		if _, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "available", &second); err != nil || !created {
			t.Errorf("ref after the refused create: created %v, %v", created, err)
		}
	})

	t.Run("unbound create keeps the legacy audit detail", func(t *testing.T) {
		s := openTestStore(t)
		if _, err := s.CreatePrincipalAs(ctx, "system", PrincipalHuman, "legacy"); err != nil {
			t.Fatal(err)
		}
		e, err := s.LastAuditEvent(ctx, AuditPrincipalCreated)
		if err != nil || e.Detail != "kind=human" {
			t.Errorf("principal_created = %+v, %v", e, err)
		}
		var nulls int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM principals WHERE external_ref IS NULL").Scan(&nulls); err != nil || nulls != 1 {
			t.Errorf("unbound NULL rows = %d (%v), want 1", nulls, err)
		}
	})
}

func TestCreatePrincipalWithRefAsReplayAfterStateChange(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		state string
	}{
		{name: "rename", state: "renamed"},
		{name: "disable", state: "disabled"},
		{name: "hide", state: "hidden"},
		{name: "enable after hide", state: "enabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			ref := "stable-ref"
			first, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "original", &ref)
			if err != nil || !created {
				t.Fatalf("create: %v, created %v", err, created)
			}
			wantName := "original"
			switch tt.state {
			case "renamed":
				wantName = "renamed"
				if _, err := s.RenamePrincipal(ctx, "system", first.ID, wantName, RenameLimits{}, time.Now()); err != nil {
					t.Fatal(err)
				}
			case "disabled":
				if _, err := s.DisablePrincipal(ctx, "system", first.ID); err != nil {
					t.Fatal(err)
				}
			case "hidden", "enabled":
				wantName = fmt.Sprintf("hidden-%d", first.ID)
				if _, err := s.HidePrincipal(ctx, "system", first.ID, HideOptions{}); err != nil {
					t.Fatal(err)
				}
				if tt.state == "enabled" {
					if _, err := s.EnablePrincipal(ctx, "system", first.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := s.CreatePrincipal(ctx, PrincipalHuman, "claimed"); err != nil {
				t.Fatal(err)
			}
			before := countRows(t, s, "audit_events")
			replay, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "claimed", &ref)
			if err != nil || created || replay.ID != first.ID || replay.Name != wantName || !replay.CreatedAt.Equal(first.CreatedAt) {
				t.Errorf("replay = %+v, created %v, %v; want id %d name %q created_at %s", replay, created, err, first.ID, wantName, first.CreatedAt)
			}
			if got := countRows(t, s, "audit_events"); got != before {
				t.Errorf("replay wrote %d audit rows", got-before)
			}
		})
	}
}

func TestCreatePrincipalWithRefAsValidationAndRollback(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		ref  string
	}{
		{name: "empty", ref: ""},
		{name: "space", ref: "has space"},
		{name: "control", ref: "line\nfeed"},
		{name: "DEL", ref: "delete\x7f"},
		{name: "non-ASCII", ref: "caf\u00e9"},
		{name: "oversized", ref: strings.Repeat("x", schema.MaxExternalRefBytes+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			if _, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "valid", &tt.ref); err == nil {
				t.Fatal("invalid reference was accepted")
			}
			if got := countRows(t, s, "principals"); got != 0 {
				t.Errorf("invalid create left %d principals", got)
			}
		})
	}

	t.Run("audit failure rolls back principal and binding", func(t *testing.T) {
		s := openTestStore(t)
		if _, err := s.db.Exec(`CREATE TRIGGER fail_principal_created BEFORE INSERT ON audit_events
			WHEN NEW.action = 'principal_created' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		ref := "rollback-ref"
		if _, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "rolled-back", &ref); err == nil || created {
			t.Fatalf("create with failed audit: created %v, %v", created, err)
		}
		if got := countRows(t, s, "principals"); got != 0 {
			t.Fatalf("rolled-back create left %d principals", got)
		}
		if _, err := s.db.Exec("DROP TRIGGER fail_principal_created"); err != nil {
			t.Fatal(err)
		}
		if _, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "retry", &ref); err != nil || !created {
			t.Errorf("retry after rollback: created %v, %v", created, err)
		}
	})

	t.Run("permission is rechecked before a replay lookup", func(t *testing.T) {
		s := openTestStore(t)
		ref := "permission-ref"
		if _, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "bound", &ref); err != nil {
			t.Fatal(err)
		}
		op, err := s.CreatePrincipal(ctx, PrincipalHuman, "operator")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("UPDATE principals SET role = 'operator' WHERE id = ?", op.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('operator', 'manage_members', 0, 1)
			ON CONFLICT (role, permission) DO UPDATE SET granted = 0`); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreatePrincipalWithRefAs(ctx, principalActor(op.ID), PrincipalHuman, "other", &ref); !errors.Is(err, ErrPermissionDenied) {
			t.Errorf("replay without manage_members = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestCreatePrincipalWithRefAsConcurrent(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedSponsorOwner(t, s)
	seeded := countRows(t, s, "audit_events")
	ref := "concurrent-ref"
	type result struct {
		principal Principal
		created   bool
		err       error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, name := range []string{"first", "second"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p, created, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalAgent, name, &ref)
			results <- result{principal: p, created: created, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var got []result
	for r := range results {
		if r.err != nil {
			t.Errorf("concurrent create: %v", r.err)
			continue
		}
		got = append(got, r)
	}
	if len(got) != 2 || got[0].principal.ID != got[1].principal.ID || got[0].created == got[1].created {
		t.Fatalf("concurrent results = %+v, want the same id with one create and one replay", got)
	}
	// The created agent and the owner seeded to sponsor it.
	if n := countRows(t, s, "principals"); n != 2 {
		t.Errorf("principals = %d, want 2", n)
	}
	// One principal_created and its agent_sponsor_set.
	if n := countRows(t, s, "audit_events"); n != seeded+2 {
		t.Errorf("audit rows written = %d, want 2", n-seeded)
	}
}

func TestListPrincipalsExternalRef(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	seedSponsorOwner(t, s)
	activeRef := "active-ref"
	active, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "active", &activeRef)
	if err != nil {
		t.Fatal(err)
	}
	disabledRef := "disabled-ref"
	disabled, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalAgent, "disabled", &disabledRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DisablePrincipal(ctx, "system", disabled.ID); err != nil {
		t.Fatal(err)
	}
	hiddenRef := "hidden-ref"
	hidden, _, err := s.CreatePrincipalWithRefAs(ctx, "system", PrincipalHuman, "person-to-hide", &hiddenRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.HidePrincipal(ctx, "system", hidden.ID, HideOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePrincipal(ctx, PrincipalHuman, "unbound"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		filter  PrincipalFilter
		wantIDs []int64
		wantRef string
	}{
		{name: "exact active", filter: PrincipalFilter{ExternalRef: activeRef}, wantIDs: []int64{active.ID}, wantRef: activeRef},
		{name: "exact disabled included by default", filter: PrincipalFilter{ExternalRef: disabledRef}, wantIDs: []int64{disabled.ID}, wantRef: disabledRef},
		{name: "exact hidden included by default", filter: PrincipalFilter{ExternalRef: hiddenRef}, wantIDs: []int64{hidden.ID}, wantRef: hiddenRef},
		{name: "state narrows hidden out", filter: PrincipalFilter{ExternalRef: hiddenRef, State: schema.PrincipalStateActive}, wantIDs: []int64{}},
		{name: "state narrows hidden in", filter: PrincipalFilter{ExternalRef: hiddenRef, State: schema.PrincipalStateHidden}, wantIDs: []int64{hidden.ID}, wantRef: hiddenRef},
		{name: "kind narrows", filter: PrincipalFilter{ExternalRef: activeRef, Kind: PrincipalAgent}, wantIDs: []int64{}},
		{name: "before narrows", filter: PrincipalFilter{ExternalRef: activeRef, Before: active.ID}, wantIDs: []int64{}},
		{name: "case sensitive no match", filter: PrincipalFilter{ExternalRef: "ACTIVE-REF"}, wantIDs: []int64{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.filter.Limit = 100
			tt.filter.IncludeExternalRef = true
			got, err := s.ListPrincipals(ctx, tt.filter, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]int64, 0, len(got))
			for _, p := range got {
				ids = append(ids, p.ID)
				if p.ExternalRef != tt.wantRef {
					t.Errorf("principal %d external ref = %q, want %q", p.ID, p.ExternalRef, tt.wantRef)
				}
			}
			if fmt.Sprint(ids) != fmt.Sprint(tt.wantIDs) {
				t.Errorf("ids = %v, want %v", ids, tt.wantIDs)
			}
		})
	}

	t.Run("projection is opt in", func(t *testing.T) {
		got, err := s.ListPrincipals(ctx, PrincipalFilter{ExternalRef: activeRef, Limit: 1}, time.Now())
		if err != nil || len(got) != 1 || got[0].ExternalRef != "" {
			t.Errorf("without projection = %+v, %v", got, err)
		}
		row, err := s.PrincipalAdmin(ctx, active.ID, time.Now())
		if err != nil || row.ExternalRef != "" {
			t.Errorf("PrincipalAdmin = %+v, %v", row, err)
		}
	})

	t.Run("store validation", func(t *testing.T) {
		if _, err := s.ListPrincipals(ctx, PrincipalFilter{ExternalRef: "not valid", Limit: 1}, time.Now()); err == nil {
			t.Error("invalid filter reference was accepted")
		}
	})

	t.Run("legacy NULLs remain queryable without a ref", func(t *testing.T) {
		got, err := s.ListPrincipals(ctx, PrincipalFilter{Limit: 100, IncludeExternalRef: true}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range got {
			if p.ID != active.ID && p.ID != disabled.ID && p.ExternalRef != "" {
				t.Errorf("unbound principal %d has ref %q", p.ID, p.ExternalRef)
			}
		}
	})

	var bound sql.NullString
	if err := s.db.QueryRow("SELECT external_ref FROM principals WHERE id = ?", active.ID).Scan(&bound); err != nil || !bound.Valid || bound.String != activeRef {
		t.Errorf("stored ref = %+v, %v", bound, err)
	}
}
