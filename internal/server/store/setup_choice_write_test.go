package store

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The setup write (Permissions V2 B1b, issue #2675, design §4.1).

// setupOwners are a second owner, for the races, and a disabled owner, who
// is refused.
const setupOwners = `INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, disabled_at, hidden_at, created_at) VALUES
	(12, 'human', 'owner-2', 'owner-2', 'owner-2', 'operator', 1, 1, 0, NULL, NULL, 12),
	(13, 'human', 'owner-3', 'owner-3', 'owner-3', 'operator', 1, 1, 0, 13, NULL, 13)`

// setupStore is a pending store seeded with freezePeople, the agents, the
// guest and setupOwners.
func setupStore(t *testing.T) *Store {
	t.Helper()
	s := openTestStore(t)
	for _, stmt := range append([]string{freezePeople, setupOwners}, freezeAgentsAndGuest...) {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// configurableCells is every cell of the catalog that is not fixed: the
// cells a setup choice writes a row for.
func configurableCells() map[permissionCell]bool {
	out := map[permissionCell]bool{}
	for _, p := range schema.Permissions {
		for _, r := range permissionColumns {
			if fixed, _ := p.Fixed(r); !fixed {
				out[permissionCell{r, p}] = true
			}
		}
	}
	return out
}

// storedCells reads every role_permissions row as stored.
func storedCells(t *testing.T, s *Store) map[permissionCell]bool {
	t.Helper()
	rows, err := s.db.Query(`SELECT role, permission, granted FROM role_permissions`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[permissionCell]bool{}
	for rows.Next() {
		var r, p string
		var g int
		if err := rows.Scan(&r, &p, &g); err != nil {
			t.Fatal(err)
		}
		out[permissionCell{schema.PermissionRole(r), schema.Permission(p)}] = g == 1
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertNothingWritten holds a refused setup choice to having written
// nothing: the choice is still pending, and there is no cell row, no audit
// row and no revision.
func assertNothingWritten(t *testing.T, s *Store) {
	t.Helper()
	if c, err := s.SetupChoice(context.Background()); err != nil || c.Choice != schema.SetupChoicePending {
		t.Errorf("setup choice = %+v, %v; want pending", c, err)
	}
	for _, table := range []string{"role_permissions", "audit_events", "server_settings"} {
		if n := countRows(t, s, table); n != 0 {
			t.Errorf("%d %s rows, want none", n, table)
		}
	}
}

// TestChooseSetupRefusesAllButAnOwner: only an enabled, visible human owner,
// as the write transaction reads it, makes the choice, and never in a
// context the admin door dispatched. Every refusal writes nothing.
func TestChooseSetupRefusesAllButAnOwner(t *testing.T) {
	for _, tt := range []struct {
		name       string
		actor      int64
		dispatched bool
	}{
		{"an operator", 2, false},
		{"a member", 4, false},
		{"a disabled member", 7, false},
		{"an agent", 9, false},
		{"an AI administrator", 10, false},
		{"an AI administrator through the door", 10, true},
		{"a guest", 11, false},
		{"a disabled owner", 13, false},
		{"an owner through the door", 1, true},
		{"nobody", 0, false},
		{"a principal that does not exist", 99, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := setupStore(t)
			ctx := context.Background()
			if tt.dispatched {
				ctx = WithAdminDispatch(ctx)
			}
			_, err := s.ChooseSetup(ctx, tt.actor, schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceRestricted, Revision: 1}, time.Now())
			if !errors.Is(err, ErrSetupOwnerRequired) {
				t.Fatalf("ChooseSetup = %v, want ErrSetupOwnerRequired", err)
			}
			assertNothingWritten(t, s)
		})
	}
}

// TestChooseSetup: an owner's choice, once. Every configurable cell gets a
// row (the member profile's member values, the operator column as it
// stood), the profile's lifetime cap is stored (at most the host's
// ceiling), the label is the choice's profile (D-B6-2: open is Community,
// restricted Private), setup_chosen and profile_chosen are always written,
// and the revision always moves on (the label changes); permissions_changed
// is written when a cell or a limit changed, which every choice here does.
func TestChooseSetup(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	ms := strconv.FormatInt(at.UnixMilli(), 10)
	personalOff := []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels,
		schema.PermMakeMemberLinks, schema.PermSeeMemberDirectory}
	for _, tt := range []struct {
		name string
		// seed runs before the choice: cells an owner set while pending.
		seed        []string
		choice      schema.SetupChoice
		wantRev     int64
		wantChanged bool
		wantOff     []schema.Permission
		wantOn      []schema.Permission
		wantClamped []schema.Permission
		wantDetail  string
		// ceiling is the host's channels_per_member flag, when set.
		ceiling *int64
		// wantCap is the lifetime cap stored.
		wantCap int64
	}{
		// Community differs from the defaults in create_private_channels.
		{name: "open on a default server", choice: schema.SetupChoiceOpen, wantRev: 2, wantChanged: true, wantCap: 10,
			wantOff: []schema.Permission{schema.PermCreatePrivateChannels}, wantClamped: []schema.Permission{},
			wantDetail: "choice=open;chosen_by=principal:1;chosen_at=" + ms + ";off=member.create_private_channels;on=;clamped=;profile=community;clamped_limits="},
		// The host's flag below Community's 10: the setup choice stores the
		// ceiling and says so, never refuses the owner's one answer.
		{name: "open under a lower host cap", choice: schema.SetupChoiceOpen, wantRev: 2, wantChanged: true,
			ceiling: ptr64(4), wantCap: 4,
			wantOff: []schema.Permission{schema.PermCreatePrivateChannels}, wantClamped: []schema.Permission{},
			wantDetail: "choice=open;chosen_by=principal:1;chosen_at=" + ms + ";off=member.create_private_channels;on=;clamped=;profile=community;clamped_limits=channels_per_member"},
		{name: "restricted on a default server", choice: schema.SetupChoiceRestricted, wantRev: 2, wantChanged: true,
			wantOff: personalOff, wantClamped: []schema.Permission{},
			wantDetail: "choice=restricted;chosen_by=principal:1;chosen_at=" + ms +
				";off=member.create_public_channels,member.create_private_channels,member.make_member_links,member.see_member_directory;on=;clamped=;profile=private;clamped_limits="},
		// The operator camera cell stored off (as migration 44 stores it on
		// an old server, here set by the owner while pending): open clamps
		// the member cell rather than refuse with permissions_conflict.
		{name: "open with the operator camera off", choice: schema.SetupChoiceOpen,
			seed: []string{`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
				('member', 'use_camera', 0, 5), ('operator', 'use_camera', 0, 5)`,
				`INSERT INTO server_settings (key, value, updated_at) VALUES ('permissions_revision', '2', 5)`},
			wantRev: 3, wantChanged: true, wantCap: 10,
			wantOff: []schema.Permission{schema.PermCreatePrivateChannels}, wantClamped: []schema.Permission{schema.PermUseCamera},
			wantDetail: "choice=open;chosen_by=principal:1;chosen_at=" + ms + ";off=member.create_private_channels;on=;clamped=member.use_camera;profile=community;clamped_limits="},
		// Members already cut to personal while pending: open turns
		// Community's cells back on, a change; create_private_channels stays
		// off, as Community has it.
		{name: "open over personal", choice: schema.SetupChoiceOpen, seed: []string{personalCells}, wantRev: 2, wantChanged: true, wantCap: 10,
			wantOff: []schema.Permission{}, wantClamped: []schema.Permission{},
			wantOn: []schema.Permission{schema.PermCreatePublicChannels, schema.PermMakeMemberLinks, schema.PermSeeMemberDirectory},
			wantDetail: "choice=open;chosen_by=principal:1;chosen_at=" + ms + ";off=;on=member.create_public_channels," +
				"member.make_member_links,member.see_member_directory;clamped=;profile=community;clamped_limits="},
		// The security review of 3585447d: an owner turned member voice,
		// screen share and camera off while pending (operators keep them).
		// Restricted never turns a member cell on, so they stay off.
		{name: "restricted keeps member cells an owner turned off", choice: schema.SetupChoiceRestricted,
			seed: []string{`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
				('member', 'use_voice', 0, 5), ('member', 'share_screen', 0, 5), ('member', 'use_camera', 0, 5)`,
				`INSERT INTO server_settings (key, value, updated_at) VALUES ('permissions_revision', '2', 5)`},
			wantRev: 3, wantChanged: true, wantOff: personalOff, wantClamped: []schema.Permission{},
			wantDetail: "choice=restricted;chosen_by=principal:1;chosen_at=" + ms +
				";off=member.create_public_channels,member.create_private_channels,member.make_member_links,member.see_member_directory;on=;clamped=;profile=private;clamped_limits="},
		{name: "restricted with the operator camera off", choice: schema.SetupChoiceRestricted,
			seed: []string{`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
				('member', 'use_camera', 0, 5), ('operator', 'use_camera', 0, 5)`},
			wantRev: 2, wantChanged: true, wantOff: personalOff, wantClamped: []schema.Permission{schema.PermUseCamera},
			wantDetail: "choice=restricted;chosen_by=principal:1;chosen_at=" + ms +
				";off=member.create_public_channels,member.create_private_channels,member.make_member_links,member.see_member_directory;on=;clamped=member.use_camera;profile=private;clamped_limits="},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := setupStore(t)
			if tt.ceiling != nil {
				s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: BoundOf(*tt.ceiling)})
			}
			for _, stmt := range tt.seed {
				if _, err := s.db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			before, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out, err := s.ChooseSetup(ctx, 1, schema.PermissionsSetupRequestV1{Choice: tt.choice, Revision: before.Revision}, at)
			if err != nil {
				t.Fatalf("ChooseSetup: %v", err)
			}
			if out.Document.Revision != tt.wantRev || out.Document.SetupChoice != tt.choice {
				t.Errorf("document revision %d choice %s, want %d %s", out.Document.Revision, out.Document.SetupChoice, tt.wantRev, tt.choice)
			}
			if (len(out.Changes) > 0) != tt.wantChanged {
				t.Errorf("changes = %+v, want changed %v", out.Changes, tt.wantChanged)
			}
			if tt.wantOn == nil {
				tt.wantOn = []schema.Permission{}
			}
			if !equalPerms(out.TurnedOff, tt.wantOff) || !equalPerms(out.TurnedOn, tt.wantOn) || !equalPerms(out.Clamped, tt.wantClamped) {
				t.Errorf("turned off %v on %v clamped %v, want %v %v %v", out.TurnedOff, out.TurnedOn, out.Clamped, tt.wantOff, tt.wantOn, tt.wantClamped)
			}
			// Every configurable cell has a row: the profile's member value
			// as B6 wrote it (open is Community, restricted Private; D-B6-2),
			// clamped, and the operator cell as it stood. A member cell the
			// B6 table does not name (create_temporary_rooms, D-B3-7) stays
			// as it stood: its default, off, on these servers.
			stored := storedCells(t, s)
			profile, _ := setupProfile(tt.choice)
			member := profileB6MemberCells(t, profile)
			for cell := range configurableCells() {
				v, ok := stored[cell]
				if !ok {
					t.Errorf("no row for %s.%s", cell.role, cell.perm)
					continue
				}
				want := beforeCell(before, cell)
				if named, ok := member[cell.perm]; ok && cell.role == schema.PermissionRoleMember {
					want = named && beforeCell(before, permissionCell{schema.PermissionRoleOperator, cell.perm})
					if tt.choice == schema.SetupChoiceRestricted {
						want = want && beforeCell(before, cell)
					}
				}
				if v != want {
					t.Errorf("%s.%s = %v, want %v", cell.role, cell.perm, v, want)
				}
			}
			if len(stored) != len(configurableCells()) {
				t.Errorf("%d rows, want %d: one per configurable cell", len(stored), len(configurableCells()))
			}
			chosen := auditRowsOf(t, s, schema.AuditActionSetupChosen)
			if len(chosen) != 1 || chosen[0].Actor != "principal:1" || chosen[0].Subject != "server" || chosen[0].Detail != tt.wantDetail {
				t.Errorf("setup_chosen rows %+v, want one with detail %q", chosen, tt.wantDetail)
			}
			changed := auditRowsOf(t, s, AuditPermissionsChanged)
			if tt.wantChanged != (len(changed) == 1) || len(changed) > 1 {
				t.Errorf("permissions_changed rows %+v, want one: %v", changed, tt.wantChanged)
			}
			if tt.wantChanged && !strings.HasPrefix(changed[0].Detail, "revision="+strconv.FormatInt(tt.wantRev, 10)+";profile=") {
				t.Errorf("permissions_changed detail %q", changed[0].Detail)
			}
			// The label, the cap and profile_chosen (D-B6-2).
			wantProfile, _ := setupProfile(tt.choice)
			if out.Profile != wantProfile || out.Document.Profile != wantProfile {
				t.Errorf("profile = %q (document %q), want %s", out.Profile, out.Document.Profile, wantProfile)
			}
			if got := storedLimitValue(t, s, schema.LimitChannelsPerMember); got == nil || *got != tt.wantCap {
				t.Errorf("stored channels_per_member = %v, want %d", got, tt.wantCap)
			}
			if rows := auditRowsOf(t, s, schema.AuditActionProfileChosen); len(rows) != 1 ||
				rows[0].Detail != "profile="+string(wantProfile)+";source=setup:"+string(tt.choice)+";set_by=principal:1;set_at="+ms {
				t.Errorf("profile_chosen rows %+v", rows)
			}
			rec, err := s.SetupChoice(ctx)
			if err != nil || rec.Choice != tt.choice || rec.ChosenBy != 1 || !rec.ChosenAt.Equal(at) {
				t.Errorf("setup choice = %+v, %v", rec, err)
			}
			// Once: a second call, by this owner or another, is refused and
			// writes nothing more.
			for _, by := range []int64{1, 12} {
				_, err := s.ChooseSetup(ctx, by, schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceOpen, Revision: out.Document.Revision}, at.Add(time.Minute))
				if !errors.Is(err, ErrSetupAlreadyChosen) {
					t.Errorf("a second choice by %d = %v, want ErrSetupAlreadyChosen", by, err)
				}
			}
			if n := len(auditRowsOf(t, s, schema.AuditActionSetupChosen)); n != 1 {
				t.Errorf("%d setup_chosen rows after the second calls, want 1", n)
			}
		})
	}
}

func beforeCell(doc PermissionsDocument, c permissionCell) bool {
	for _, row := range doc.Rows {
		if row.Permission == c.perm {
			if c.role == schema.PermissionRoleMember {
				return row.Member
			}
			return row.Operator
		}
	}
	return false
}

func equalPerms(a, b []schema.Permission) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestChooseSetupStaleRevision: a stale revision is the existing CAS
// refusal, and nothing is written, the choice included.
func TestChooseSetupStaleRevision(t *testing.T) {
	s := setupStore(t)
	_, err := s.ChooseSetup(context.Background(), 1, schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceOpen, Revision: 7}, time.Now())
	if !errors.Is(err, ErrPermissionsStale) {
		t.Fatalf("ChooseSetup = %v, want ErrPermissionsStale", err)
	}
	assertNothingWritten(t, s)
}

// TestChooseSetupRace: two owners choosing at once (open and open, open and
// restricted): exactly one choice is made and the other is refused with
// ErrSetupAlreadyChosen, whichever goes first. The revision cannot
// serialize them, since open on a default server changes no cell.
func TestChooseSetupRace(t *testing.T) {
	for _, pair := range [][2]schema.SetupChoice{
		{schema.SetupChoiceOpen, schema.SetupChoiceOpen},
		{schema.SetupChoiceOpen, schema.SetupChoiceRestricted},
	} {
		t.Run(string(pair[0])+"/"+string(pair[1]), func(t *testing.T) {
			for round := range 5 {
				s := setupStore(t)
				owners := []int64{1, 12}
				var wg sync.WaitGroup
				errs := make([]error, 2)
				start := make(chan struct{})
				for i, choice := range pair {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, errs[i] = s.ChooseSetup(context.Background(), owners[i],
							schema.PermissionsSetupRequestV1{Choice: choice, Revision: 1}, time.Now())
					}()
				}
				close(start)
				wg.Wait()
				won := -1
				for i, err := range errs {
					switch {
					case err == nil && won == -1:
						won = i
					case errors.Is(err, ErrSetupAlreadyChosen):
					default:
						t.Fatalf("round %d: choice %d = %v", round, i, err)
					}
				}
				if won == -1 {
					t.Fatalf("round %d: both refused", round)
				}
				rec, err := s.SetupChoice(context.Background())
				if won >= len(owners) {
					t.Fatalf("round %d: winner %d", round, won)
				}
				if err != nil || rec.Choice != pair[won] || rec.ChosenBy != owners[won] {
					t.Errorf("round %d: setup choice = %+v, %v; want choice %d's", round, rec, err, won)
				}
				if n := len(auditRowsOf(t, s, schema.AuditActionSetupChosen)); n != 1 {
					t.Errorf("round %d: %d setup_chosen rows, want 1", round, n)
				}
			}
		})
	}
}

// TestBootstrapMembers: the bootstrap's --members goes through the same
// write as the route, in the bootstrap's transaction. On a database whose
// choice is not pending it is refused, and nothing is written, the operator
// included.
func TestBootstrapMembers(t *testing.T) {
	for _, tt := range []struct {
		name    string
		start   schema.SetupChoice
		members schema.SetupChoice
		wantErr error
	}{
		{"open", schema.SetupChoicePending, schema.SetupChoiceOpen, nil},
		{"restricted", schema.SetupChoicePending, schema.SetupChoiceRestricted, nil},
		{"no choice", schema.SetupChoicePending, "", nil},
		{"open on an existing server", schema.SetupChoiceExisting, schema.SetupChoiceOpen, ErrSetupAlreadyChosen},
		{"restricted on a chosen server", schema.SetupChoiceOpen, schema.SetupChoiceRestricted, ErrSetupAlreadyChosen},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			if tt.start != schema.SetupChoicePending {
				// A chosen choice names a principal; a member does.
				if _, err := s.db.Exec(`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at)
					VALUES (50, 'human', 'm', 'm', 'm', 'member', 0, 1, 1, 1)`); err != nil {
					t.Fatal(err)
				}
				setChoice(t, s, tt.start, 50)
			}
			auditBefore := countRows(t, s, "audit_events")
			res, err := s.BootstrapOperatorWith(context.Background(), "root", BootstrapOptions{Members: tt.members})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("bootstrap = %v, want %v", err, tt.wantErr)
			}
			rec, rerr := s.SetupChoice(context.Background())
			if rerr != nil {
				t.Fatal(rerr)
			}
			if tt.wantErr != nil {
				if rec.Choice != tt.start {
					t.Errorf("setup choice = %s, want %s unchanged", rec.Choice, tt.start)
				}
				var ops int
				if err := s.db.QueryRow(`SELECT COUNT(*) FROM principals WHERE role = 'operator'`).Scan(&ops); err != nil || ops != 0 {
					t.Errorf("%d operators, %v; want none: a refused bootstrap writes nothing", ops, err)
				}
				if n := countRows(t, s, "audit_events"); n != auditBefore {
					t.Errorf("%d audit rows, want %d", n, auditBefore)
				}
				return
			}
			want := tt.members
			if want == "" {
				want = schema.SetupChoicePending
			}
			if rec.Choice != want {
				t.Errorf("setup choice = %s, want %s", rec.Choice, want)
			}
			if tt.members == "" {
				if n := countRows(t, s, "role_permissions"); n != 0 {
					t.Errorf("%d cell rows, want none without --members", n)
				}
				return
			}
			if rec.ChosenBy != res.Principal.ID {
				t.Errorf("chosen by %d, want the new owner %d", rec.ChosenBy, res.Principal.ID)
			}
			if n := countRows(t, s, "role_permissions"); n != len(configurableCells()) {
				t.Errorf("%d cell rows, want %d", n, len(configurableCells()))
			}
			if rows := auditRowsOf(t, s, schema.AuditActionSetupChosen); len(rows) != 1 || rows[0].Actor != principalActor(res.Principal.ID) {
				t.Errorf("setup_chosen rows %+v, want one by the new owner", rows)
			}
			if res.SetupChoice.Document.SetupChoice != tt.members {
				t.Errorf("result document choice %s", res.SetupChoice.Document.SetupChoice)
			}
		})
	}
}

// TestSetupChoiceHasOneWriter (the security review of #2674): the
// setup_choice row is written by its migration's INSERT and by
// recordSetupChoiceTx's UPDATE, and by nothing else in the repository's
// code; recordSetupChoiceTx is called by chooseSetupTx alone, which
// re-reads the owner mark in the same transaction first.
func TestSetupChoiceHasOneWriter(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	writers := map[string]int{}
	callers := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "target", ".git", "web", "desktop", "voice", "spikes":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) // #nosec G304,G122 -- the repository's own source, in a test
		if err != nil {
			return err
		}
		text := strings.ToUpper(string(src))
		for _, verb := range []string{"UPDATE SETUP_CHOICE", "INSERT INTO SETUP_CHOICE", "DELETE FROM SETUP_CHOICE", "REPLACE INTO SETUP_CHOICE", "INSERT OR REPLACE INTO SETUP_CHOICE"} {
			if n := strings.Count(text, verb); n > 0 {
				writers[filepath.Base(path)+" "+verb] += n
			}
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "recordSetupChoiceTx" {
						callers[fd.Name.Name]++
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantWriters := map[string]int{
		"setup_choice.go UPDATE SETUP_CHOICE":                2, // the statement, and its mention in a comment
		"setup_choice_migration.go INSERT INTO SETUP_CHOICE": 2, // pending and existing
	}
	for k, n := range writers {
		if wantWriters[k] == 0 {
			t.Errorf("%s writes the setup_choice row (%d): only recordSetupChoiceTx and the migration may", k, n)
		}
	}
	for k := range wantWriters {
		if writers[k] == 0 {
			t.Errorf("no %s: the scan no longer sees the writer, update the test", k)
		}
	}
	if len(callers) != 1 || callers["chooseSetupTx"] != 1 {
		t.Errorf("recordSetupChoiceTx is called from %v, want chooseSetupTx alone, once", callers)
	}
}

// TestChooseSetupNeverRaisesMembersOverOperators is the security review's
// clamp probe of 3585447d, kept: for each of the 64 settings of the operator
// cells that have a member cell beside them, made with the real
// PutPermissions while the choice is pending (a member cell goes off with its
// operator cell, as precedence requires), and for both choices, the choice
// leaves no member cell above its operator cell and no operator cell changed.
// Restricted also leaves no member cell on that was off.
func TestChooseSetupNeverRaisesMembersOverOperators(t *testing.T) {
	paired := []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels,
		schema.PermMakeMemberLinks, schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera}
	type probe struct {
		mask   int
		choice schema.SetupChoice
	}
	var probes []probe
	for mask := 0; mask < 1<<len(paired); mask++ {
		for _, choice := range []schema.SetupChoice{schema.SetupChoiceOpen, schema.SetupChoiceRestricted} {
			probes = append(probes, probe{mask, choice})
		}
	}
	refused := 0
	for _, tt := range probes {
		t.Run(fmt.Sprintf("%s/operators=%06b", tt.choice, tt.mask), func(t *testing.T) {
			s := setupStore(t)
			ctx := context.Background()
			var changes []schema.PermissionChangeV1
			for i, p := range paired {
				on := tt.mask&(1<<i) != 0
				changes = append(changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleOperator, Granted: on})
				if !on {
					changes = append(changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleMember, Granted: false})
				}
			}
			doc, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.PutPermissions(ctx, "principal:1", 1, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}, time.Now()); err != nil {
				// A setting the dependencies refuse is not one a server can
				// be in: there is nothing to choose over.
				if !errors.Is(err, ErrPermissionsConflict) {
					t.Fatalf("PutPermissions: %v", err)
				}
				refused++
				return
			}
			before, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ChooseSetup(ctx, 1, schema.PermissionsSetupRequestV1{Choice: tt.choice, Revision: before.Revision}, time.Now()); err != nil {
				t.Fatalf("ChooseSetup: %v", err)
			}
			after, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range schema.Permissions {
				op := permissionCell{schema.PermissionRoleOperator, p}
				mem := permissionCell{schema.PermissionRoleMember, p}
				if beforeCell(after, op) != beforeCell(before, op) {
					t.Errorf("operator %s %v -> %v: a setup choice changed an operator cell", p, beforeCell(before, op), beforeCell(after, op))
				}
				if beforeCell(after, mem) && !beforeCell(after, op) {
					t.Errorf("member %s on over an operator cell that is off", p)
				}
				if tt.choice == schema.SetupChoiceRestricted && beforeCell(after, mem) && !beforeCell(before, mem) {
					t.Errorf("restricted turned member %s on", p)
				}
			}
		})
	}
	t.Logf("%d of %d probes were settings the dependencies refuse", refused, len(probes))
	if refused == len(probes) {
		t.Fatal("every probe was refused: the probe checked nothing")
	}
}
