package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Member profiles (Permissions V2 B6, issue #3159; ADR-014 amendment B6-A
// to B6-C).

// profilesFixtureFile is the hand-written fixture the literal table is
// pinned against: not generated, and not computed by this binary. The table
// as B6 wrote it (asB6) is pinned against profilesB6FixtureFile, which is
// published and stays byte-identical.
const (
	profilesFixtureFile   = "../../../pkg/schema/testdata/member-profiles-b3.json"
	profilesB6FixtureFile = "../../../pkg/schema/testdata/member-profiles-b6.json"
)

// readProfilesFixture decodes one hand-written profiles fixture into tables.
func readProfilesFixture(t *testing.T, file string) []profileTable {
	t.Helper()
	raw, err := os.ReadFile(file) // #nosec G304 -- a constant of this file
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Issue    int    `json:"issue"`
		Comment  string `json:"comment"`
		Profiles []struct {
			Profile string `json:"profile"`
			Member  []struct {
				Permission string `json:"permission"`
				Granted    bool   `json:"granted"`
			} `json:"member"`
			Limits []struct {
				Limit string `json:"limit"`
				Value int64  `json:"value"`
			} `json:"limits"`
		} `json:"profiles"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fixture); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	got := make([]profileTable, 0, len(fixture.Profiles))
	for _, p := range fixture.Profiles {
		pt := profileTable{profile: p.Profile}
		for _, c := range p.Member {
			pt.member = append(pt.member, profileCell{permission: c.Permission, granted: c.Granted})
		}
		for _, l := range p.Limits {
			pt.limits = append(pt.limits, profileLimit{limit: l.Limit, value: l.Value})
		}
		got = append(got, pt)
	}
	return got
}

// TestMemberProfilesAreLiteral: the table equals the checked-in fixture,
// profile for profile and cell for cell, in order, and names every
// member-grantable permission of the catalog (and no operator-only one) and
// only known limits. As B6 wrote it, without the cells chosen by name only,
// it equals B6's published fixture.
func TestMemberProfilesAreLiteral(t *testing.T) {
	if got := readProfilesFixture(t, profilesFixtureFile); !reflect.DeepEqual(got, memberProfilesB6) {
		t.Errorf("memberProfilesB6 = %+v,\nfixture = %+v", memberProfilesB6, got)
	}
	var b6 []profileTable
	for _, pt := range memberProfilesB6 {
		b6 = append(b6, pt.asB6())
	}
	if got := readProfilesFixture(t, profilesB6FixtureFile); !reflect.DeepEqual(got, b6) {
		t.Errorf("memberProfilesB6 as B6 wrote it = %+v,\nB6 fixture = %+v", b6, got)
	}
	if !reflect.DeepEqual(cellsByNameOnly, map[string]bool{"create_temporary_rooms": true}) {
		t.Errorf("cellsByNameOnly = %v, want only create_temporary_rooms (D-B3-7)", cellsByNameOnly)
	}
	// The literal agrees with what clients are told (schema.ChosenByNameOnly).
	for _, p := range schema.Permissions {
		if p.ChosenByNameOnly() != cellsByNameOnly[string(p)] {
			t.Errorf("%s: schema says chosen by name only %v, the table %v", p, p.ChosenByNameOnly(), cellsByNameOnly[string(p)])
		}
	}

	var memberGrantable []string
	for _, p := range schema.Permissions {
		if !p.OperatorOnly() {
			memberGrantable = append(memberGrantable, string(p))
		}
	}
	var order []string
	for i, pt := range memberProfilesB6 {
		order = append(order, pt.profile)
		if schema.MemberProfiles[i] != schema.MemberProfile(pt.profile) {
			t.Errorf("table[%d] is %s, schema.MemberProfiles says %s", i, pt.profile, schema.MemberProfiles[i])
		}
		var cells []string
		for _, c := range pt.member {
			cells = append(cells, c.permission)
		}
		if !slices.Equal(cells, memberGrantable) {
			t.Errorf("%s names member cells %v, want every member-grantable permission in catalog order %v", pt.profile, cells, memberGrantable)
		}
		for _, l := range pt.limits {
			if !schema.PermissionLimit(l.limit).Valid() || l.value < 0 || l.value > schema.MaxPermissionLimitValue {
				t.Errorf("%s sets limit %s=%d, not a known limit and value", pt.profile, l.limit, l.value)
			}
		}
	}
	if !slices.Equal(order, schema.Vocabularies["MemberProfile"][:len(order)]) {
		t.Errorf("profiles %v, vocabulary %v", order, schema.Vocabularies["MemberProfile"])
	}
	// The wire form the answer sends round-trips the table.
	for _, v := range MemberProfiles() {
		pt, ok := profileTableOf(v.Profile)
		if !ok || !sameProfileValues(pt, v) {
			t.Errorf("MemberProfiles()'s %s does not equal its table", v.Profile)
		}
	}
	if _, ok := profileTableOf(schema.ProfileCustom); ok {
		t.Error("custom has a table; it is never chosen")
	}
	if schema.AuditActionProfileChosen != "profile_chosen" {
		t.Errorf("AuditActionProfileChosen = %q", schema.AuditActionProfileChosen)
	}
	if n := slices.Index(MigrationNames(), "member_profile") + 1; n != memberProfileMigration {
		t.Errorf("member_profile is migration %d, memberProfileMigration says %d", n, memberProfileMigration)
	}
}

// TestProfileMigrationSourceIsLiteral: the labelling reads nothing a later
// binary may change, as B1's freeze does.
func TestProfileMigrationSourceIsLiteral(t *testing.T) {
	const file = "profile_migration.go"
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		if strings.Contains(imp.Path.Value, "pkg/schema") {
			t.Errorf("%s imports %s; the labelling must carry its own literals", file, imp.Path.Value)
		}
	}
	banned := map[string]bool{
		"Permissions": true, "Default": true, "Fixed": true, "Requires": true, "OperatorOnly": true,
		"Vocabularies": true, "presets": true, "matchedPreset": true, "MemberProfiles": true,
		"permissionDoc": true, "readPermissionDocTx": true, "principalHolds": true, "presetCells": true,
		"permissionsDocumentTx": true, "permittedTx": true, "cellChanges": true, "readLimitTx": true,
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && banned[id.Name] {
			t.Errorf("%s names %s; the labelling must not read the catalog, its defaults or the limits", file, id.Name)
		}
		return true
	})
}

// profileState is what a profile test compares: every member cell, every
// operator cell, every stored limit, the label and the revision.
type profileState struct {
	member, operator map[schema.Permission]bool
	limits           map[schema.PermissionLimit]*int64
	profile          schema.MemberProfile
	revision         int64
}

func readProfileState(t *testing.T, s *Store) profileState {
	t.Helper()
	doc, err := s.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st := profileState{member: map[schema.Permission]bool{}, operator: map[schema.Permission]bool{},
		limits: map[schema.PermissionLimit]*int64{}, profile: doc.Profile, revision: doc.Revision}
	for _, r := range doc.Rows {
		st.member[r.Permission], st.operator[r.Permission] = r.Member, r.Operator
	}
	for _, l := range schema.PermissionLimits {
		st.limits[l] = storedLimitValue(t, s, l)
	}
	return st
}

// TestProfileExpansion (required test): choosing each profile, from the
// defaults and from each other profile, writes exactly its member cells and
// limits, with an explicit row for every member cell it names, leaves the
// operator column and every other limit, stores the label set by the
// writer, moves the revision on once and audits profile_chosen.
func TestProfileExpansion(t *testing.T) {
	starts := append([]schema.MemberProfile{""}, schema.MemberProfiles...)
	for _, from := range starts {
		for _, to := range schema.MemberProfiles {
			name := fmt.Sprintf("%s from %s", to, from)
			if from == "" {
				name = fmt.Sprintf("%s from the defaults", to)
			}
			t.Run(name, func(t *testing.T) {
				f := newPermFixture(t)
				if from != "" {
					if _, err := f.put("owner", schema.PutPermissionsRequestV1{Revision: f.revision(), Profile: from}); err != nil {
						t.Fatalf("choose %s: %v", from, err)
					}
				}
				before := readProfileState(t, f.s)
				w, err := f.put("owner", schema.PutPermissionsRequestV1{Revision: before.revision, Profile: to})
				if err != nil {
					t.Fatalf("choose %s: %v", to, err)
				}
				after := readProfileState(t, f.s)
				table, _ := profileTableOf(to)
				for _, c := range table.member {
					p := schema.Permission(c.permission)
					if after.member[p] != c.granted {
						t.Errorf("member.%s = %v, want %v", p, after.member[p], c.granted)
					}
					var n int
					if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role = 'member' AND permission = ?`, string(p)).Scan(&n); err != nil || n != 1 {
						t.Errorf("member.%s has %d explicit rows, %v; want 1", p, n, err)
					}
				}
				if !reflect.DeepEqual(after.operator, before.operator) {
					t.Errorf("the operator column moved: %v -> %v", before.operator, after.operator)
				}
				for _, l := range schema.PermissionLimits {
					want := before.limits[l]
					for _, tl := range table.limits {
						if tl.limit == string(l) {
							want = ptr64(tl.value)
						}
					}
					if !reflect.DeepEqual(after.limits[l], want) {
						t.Errorf("stored %s = %v, want %v", l, after.limits[l], want)
					}
				}
				rec, err := f.s.MemberProfile(f.ctx)
				if err != nil || rec.Profile != to || rec.SetBy != f.ids["owner"] || w.Document.Profile != to {
					t.Errorf("label = %+v (answer %q), %v; want %s set by the owner", rec, w.Document.Profile, err, to)
				}
				wantRev := before.revision
				if from != to {
					wantRev++
				}
				if after.revision != wantRev {
					t.Errorf("revision %d -> %d, want %d", before.revision, after.revision, wantRev)
				}
				rows := auditRowsOf(t, f.s, schema.AuditActionProfileChosen)
				if len(rows) == 0 || !strings.HasPrefix(rows[len(rows)-1].Detail, "profile="+string(to)+";source=request;set_by="+principalActor(f.ids["owner"])+";set_at=") {
					t.Errorf("profile_chosen rows %+v", rows)
				}
			})
		}
	}
}

// TestProfileChoiceIsChecked: a profile is checked as the cells and limits
// it expands into, and any refusal keeps nothing, the label included; no
// cell is clamped.
func TestProfileChoiceIsChecked(t *testing.T) {
	values := func(p schema.MemberProfile) *schema.MemberProfileV1 {
		v, _ := MemberProfileValues(p)
		return &v
	}
	stale := values(schema.ProfileWorkplace)
	stale.Limits[0].Value = ptr64(26)
	for _, tt := range []struct {
		name    string
		setup   []schema.PermissionChangeV1
		ceiling *int64
		writer  string
		profile schema.MemberProfile
		values  *schema.MemberProfileV1
		wantErr error
		perm    schema.Permission
	}{
		{name: "workplace while operators cannot create private channels", writer: "owner", profile: schema.ProfileWorkplace,
			setup:   []schema.PermissionChangeV1{member(schema.PermCreatePrivateChannels, false), operatorCell(schema.PermCreatePrivateChannels, false)},
			wantErr: ErrPermissionsConflict, perm: schema.PermCreatePrivateChannels},
		{name: "workplace above the host's cap", writer: "owner", profile: schema.ProfileWorkplace, ceiling: ptr64(20),
			wantErr: ErrLimitAboveCeiling},
		{name: "private under the host's cap", writer: "owner", profile: schema.ProfilePrivate, ceiling: ptr64(20)},
		{name: "an operator who lacks voice turning it on for members", writer: "operator-no-voice", profile: schema.ProfilePrivate,
			setup:   []schema.PermissionChangeV1{operatorCell(schema.PermChangeServerSettings, true), member(schema.PermShareScreen, false), member(schema.PermUseCamera, false), member(schema.PermUseVoice, false)},
			wantErr: ErrPermissionDenied, perm: schema.PermUseVoice},
		{name: "an operator without change_server_settings", writer: "operator-1", profile: schema.ProfileCommunity,
			wantErr: ErrPermissionDenied, perm: schema.PermChangeServerSettings},
		{name: "an operator with change_server_settings", writer: "operator-1", profile: schema.ProfileCommunity,
			setup: []schema.PermissionChangeV1{operatorCell(schema.PermChangeServerSettings, true)}},
		{name: "an agent with no grant", writer: "agent-1", profile: schema.ProfilePrivate,
			wantErr: ErrPermissionDenied, perm: schema.PermChangeServerSettings},
		{name: "values that match the table", writer: "owner", profile: schema.ProfileWorkplace, values: values(schema.ProfileWorkplace)},
		{name: "values from a changed table", writer: "owner", profile: schema.ProfileWorkplace, values: stale, wantErr: ErrPermissionsStale},
		{name: "custom", writer: "owner", profile: schema.ProfileCustom, wantErr: ErrPermissionsInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPermFixture(t)
			if len(tt.setup) > 0 {
				f.ownerSets(tt.setup...)
			}
			if tt.ceiling != nil {
				f.s.SetLimitCeilings(LimitCeilings{schema.LimitChannelsPerMember: BoundOf(*tt.ceiling)})
			}
			before := readProfileState(t, f.s)
			audits := countRows(t, f.s, "audit_events")
			_, err := f.put(tt.writer, schema.PutPermissionsRequestV1{Revision: before.revision, Profile: tt.profile, ProfileValues: tt.values})
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("PutPermissions: %v", err)
				}
				if got := readProfileState(t, f.s).profile; got != tt.profile {
					t.Errorf("label %q, want %s", got, tt.profile)
				}
				return
			}
			var pe *PermissionError
			if !errors.Is(err, tt.wantErr) || (tt.perm != "" && (!errors.As(err, &pe) || pe.Permission != tt.perm)) {
				t.Fatalf("PutPermissions = %v; want %v naming %q", err, tt.wantErr, tt.perm)
			}
			if after := readProfileState(t, f.s); !reflect.DeepEqual(after, before) {
				t.Errorf("a refused choice changed the document: %+v -> %+v", before, after)
			}
			if n := countRows(t, f.s, "audit_events"); n != audits {
				t.Errorf("a refused choice audited %d rows", n-audits)
			}
		})
	}
}

// TestProfileCustomRule: an edit that changes a member cell or a limit the
// stored profile names makes it custom in the same write; an edit to the
// operator column or to another limit leaves it; a server with no label
// gets none.
func TestProfileCustomRule(t *testing.T) {
	setLimit := func(l schema.PermissionLimit, n int64) func(int64) schema.PutPermissionsRequestV1 {
		return func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Limits: []schema.PermissionLimitChangeV1{{Limit: l, Value: &n}}}
		}
	}
	for _, tt := range []struct {
		name    string
		start   schema.MemberProfile
		edit    func(int64) schema.PutPermissionsRequestV1
		want    schema.MemberProfile
		wantTag string
	}{
		{"a member cell of Private", schema.ProfilePrivate, changes(member(schema.PermUseCamera, false)), schema.ProfileCustom, "profile=private->custom"},
		{"a member cell turned on", schema.ProfileCommunity, changes(member(schema.PermCreatePrivateChannels, true)), schema.ProfileCustom, "profile=community->custom"},
		{"the lifetime cap", schema.ProfileWorkplace, setLimit(schema.LimitChannelsPerMember, 5), schema.ProfileCustom, "profile=workplace->custom"},
		{"an operator cell", schema.ProfilePrivate, changes(operatorCell(schema.PermReadAuditLog, true)), schema.ProfilePrivate, ""},
		{"a limit the profile does not name", schema.ProfilePrivate, setLimit(schema.LimitChannelsPerDay, 3), schema.ProfilePrivate, ""},
		{"a write that changes nothing", schema.ProfilePrivate, changes(member(schema.PermUseVoice, true)), schema.ProfilePrivate, ""},
		{"no label", "", changes(member(schema.PermUseCamera, false)), "", ""},
		{"already custom", schema.ProfileCustom, changes(member(schema.PermUseCamera, false)), schema.ProfileCustom, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPermFixture(t)
			switch tt.start {
			case "":
			case schema.ProfileCustom:
				if _, err := f.put("owner", schema.PutPermissionsRequestV1{Revision: f.revision(), Profile: schema.ProfilePrivate}); err != nil {
					t.Fatal(err)
				}
				f.ownerSets(member(schema.PermUseVoice, true), member(schema.PermShareScreen, false))
			default:
				if _, err := f.put("owner", schema.PutPermissionsRequestV1{Revision: f.revision(), Profile: tt.start}); err != nil {
					t.Fatal(err)
				}
			}
			_, audits := lastPermissionsChanged(t, f.s)
			w, err := f.put("owner", tt.edit(f.revision()))
			if err != nil {
				t.Fatalf("edit: %v", err)
			}
			rec, err := f.s.MemberProfile(f.ctx)
			if err != nil || rec.Profile != tt.want || w.Document.Profile != tt.want {
				t.Errorf("label %+v (answer %q), %v; want %q", rec, w.Document.Profile, err, tt.want)
			}
			last, n := lastPermissionsChanged(t, f.s)
			if tt.wantTag != "" && (n != audits+1 || !strings.HasSuffix(last.Detail, ";"+tt.wantTag)) {
				t.Errorf("permissions_changed %q, want it to end %q", last.Detail, tt.wantTag)
			}
			if tt.wantTag == "" && n > audits && strings.Contains(last.Detail, "->custom") {
				t.Errorf("permissions_changed %q names a custom change", last.Detail)
			}
		})
	}
}

// TestProfileChoiceRace (required test): two writers choose different
// profiles on one revision; the write lock orders them, one wins whole and
// the other is stale, and the document is exactly the winner's profile.
func TestProfileChoiceRace(t *testing.T) {
	f := newPermFixture(t)
	f.ownerSets(operatorCell(schema.PermChangeServerSettings, true))
	for round := range 9 {
		// The two profiles the server does not hold, so that both writers
		// change something (choosing the stored profile again moves no
		// revision), in an order that alternates.
		stored := readProfileState(t, f.s).profile
		var pair []schema.MemberProfile
		for _, p := range schema.MemberProfiles {
			if p != stored {
				pair = append(pair, p)
			}
		}
		pair = pair[:2]
		if round%2 == 1 {
			pair[0], pair[1] = pair[1], pair[0]
		}
		rev := f.revision()
		errs := make([]error, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, who := range []string{"owner", "operator-1"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = f.put(who, schema.PutPermissionsRequestV1{Revision: rev, Profile: pair[i]})
			}()
		}
		close(start)
		wg.Wait()
		var want schema.MemberProfile
		for i, err := range errs {
			switch {
			case err == nil:
				if want != "" {
					t.Fatalf("round %d: both won", round)
				}
				want = pair[i]
			case !errors.Is(err, ErrPermissionsStale):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if want == "" {
			t.Fatalf("round %d: neither won: %v", round, errs)
		}
		st := readProfileState(t, f.s)
		table, _ := profileTableOf(want)
		for _, c := range table.member {
			if st.member[schema.Permission(c.permission)] != c.granted {
				t.Errorf("round %d: %s won but member.%s = %v", round, want, c.permission, st.member[schema.Permission(c.permission)])
			}
		}
		if st.profile != want || st.revision != rev+1 || *st.limits[schema.LimitChannelsPerMember] != table.limits[0].value {
			t.Errorf("round %d: label %s revision %d cap %v; want %s, %d, %d", round, st.profile, st.revision,
				*st.limits[schema.LimitChannelsPerMember], want, rev+1, table.limits[0].value)
		}
	}
}

// TestMemberProfileMigration (required test): fixture servers at the
// schema before migration member_profile, labelled by their member cells
// alone; every answer of permittedTx, every limit, the revision and the
// audit trail are unchanged, and reopening changes nothing.
func TestMemberProfileMigration(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	members := func(on ...string) string {
		var vals []string
		for _, c := range freezeB1Snapshot {
			if c.role == "member" {
				vals = append(vals, fmt.Sprintf("('member', '%s', %d, 20)", c.permission, boolInt(slices.Contains(on, c.permission))))
			}
		}
		return `INSERT OR REPLACE INTO role_permissions (role, permission, granted, updated_at) VALUES ` + strings.Join(vals, ", ")
	}
	voice := []string{"use_voice", "share_screen", "use_camera"}
	group := append([]string{"create_public_channels", "create_private_channels", "make_member_links", "see_member_directory"}, voice...)
	community := append([]string{"create_public_channels", "make_member_links", "see_member_directory"}, voice...)
	workplace := append([]string{"create_public_channels", "create_private_channels", "see_member_directory"}, voice...)
	people := append([]string{freezePeople}, freezeAgentsAndGuest...)
	for _, tt := range []struct {
		name string
		seed []string
		want schema.MemberProfile
	}{
		{"equal to Private", append(people, members(voice...)), schema.ProfilePrivate},
		{"equal to Community", append(people, members(community...)), schema.ProfileCommunity},
		{"equal to Workplace", append(people, members(workplace...)), schema.ProfileWorkplace},
		// The Personal preset is Private's member column.
		{"the Personal preset", append(people, members(voice...)), schema.ProfilePrivate},
		// The Group preset turns create_private_channels on; Community has it
		// off.
		{"the Group preset", append(people, members(group...)), schema.ProfileCustom},
		// B1's restricted stored the Personal preset. Limits are not
		// compared, so a cap that is not Private's 0 still labels it Private.
		{"B1 restricted", append(people, members(voice...),
			`UPDATE setup_choice SET choice = 'restricted', chosen_by = 1, chosen_at = 30 WHERE id = 1`,
			`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES ('channels_per_member', 7, 'principal:1', 30)`), schema.ProfilePrivate},
		{"B1 open", append(people, members(group...),
			`UPDATE setup_choice SET choice = 'open', chosen_by = 1, chosen_at = 30 WHERE id = 1`), schema.ProfileCustom},
		{"customised", append(people, members("use_voice", "see_member_directory")), schema.ProfileCustom},
		// A server set up after B1 and still pending: it runs the defaults.
		{"pending with history", people, schema.ProfileCustom},
		{"a server setting alone", []string{`INSERT INTO server_settings (key, value, updated_at) VALUES ('motd', 'hi', 1)`}, schema.ProfileCustom},
		// A database without history gets no label: the setup choice
		// stores one.
		{"an empty database", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conch.db")
			old := storeAtVersion(t, path, memberProfileMigration-1)
			for _, stmt := range tt.seed {
				if _, err := old.db.Exec(stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			ids := everyone
			if len(tt.seed) == 0 || !strings.Contains(tt.seed[0], "principals") {
				ids = nil
			}
			wantAnswers := readPermissionAnswers(t, old, ids)
			wantLimits, err := old.PermissionLimits(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			wantRev, _, err := readPermissionsRevisionTx(context.Background(), old.db)
			if err != nil {
				t.Fatal(err)
			}
			wantAudit := countRows(t, old, "audit_events")
			if err := old.db.Close(); err != nil {
				t.Fatal(err)
			}
			for pass := 1; pass <= 2; pass++ {
				s := openTestStoreAt(t, path)
				rec, err := s.MemberProfile(context.Background())
				if err != nil || rec.Profile != tt.want || rec.SetBy != 0 {
					t.Errorf("pass %d: label %+v, %v; want %q set by no one", pass, rec, err, tt.want)
				}
				if got := readPermissionAnswers(t, s, ids); !reflect.DeepEqual(got, wantAnswers) {
					t.Errorf("pass %d: the labelling changed an answer", pass)
				}
				if got, err := s.PermissionLimits(context.Background()); err != nil || !reflect.DeepEqual(got, wantLimits) {
					t.Errorf("pass %d: limits %+v, %v; want %+v", pass, got, err, wantLimits)
				}
				if rev, _, err := readPermissionsRevisionTx(context.Background(), s.db); err != nil || rev != wantRev {
					t.Errorf("pass %d: revision %d, %v; want %d", pass, rev, err, wantRev)
				}
				if n := countRows(t, s, "audit_events"); n != wantAudit {
					t.Errorf("pass %d: %d audit rows, want %d: the labelling writes none", pass, n, wantAudit)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestMemberProfileDecidesNothing (ADR-014 amendment B6-A): flipping the
// stored label through every value, and through none, changes no answer of
// permittedTx for any principal, permission or context, no cell and no
// limit.
func TestMemberProfileDecidesNothing(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	s := openTestStore(t)
	for _, stmt := range append([]string{freezePeople,
		`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('member', 'see_member_directory', 0, 20)`,
		`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES ('channels_per_member', 3, 'principal:1', 20)`,
	}, freezeAgentsAndGuest...) {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	want := readPermissionAnswers(t, s, everyone)
	wantLimits, err := s.PermissionLimits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(slices.Clone(schema.MemberProfiles), schema.ProfileCustom, "") {
		if p == "" {
			if _, err := s.db.Exec(`DELETE FROM member_profile`); err != nil {
				t.Fatal(err)
			}
		} else if _, err := s.db.Exec(`INSERT OR REPLACE INTO member_profile (id, profile, set_by, set_at) VALUES (1, ?, 1, 5)`, string(p)); err != nil {
			t.Fatal(err)
		}
		if got := readPermissionAnswers(t, s, everyone); !reflect.DeepEqual(got, want) {
			t.Errorf("label %q changed an answer", p)
		}
		if got, err := s.PermissionLimits(ctx); err != nil || !reflect.DeepEqual(got, wantLimits) {
			t.Errorf("label %q changed the limits: %+v, %v", p, got, err)
		}
		if doc, err := s.Permissions(ctx); err != nil || doc.Profile != p {
			t.Errorf("document profile %q, %v; want %q, reported as stored", doc.Profile, err, p)
		}
	}
}

// TestMemberProfileReaders (ADR-014 amendment B6-A): member_profile is read
// and written by profiles.go and the migration only, and memberProfileTx is
// called from the reporting, the custom rule and the choice alone. #3160's
// confirmation adds its one read here by name.
func TestMemberProfileReaders(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	sqlUses := map[string]int{}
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
		upper := strings.ToUpper(string(src))
		for _, verb := range []string{"FROM MEMBER_PROFILE", "INTO MEMBER_PROFILE", "UPDATE MEMBER_PROFILE", "TABLE MEMBER_PROFILE"} {
			if n := strings.Count(upper, verb); n > 0 {
				sqlUses[filepath.Base(path)] += n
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
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "memberProfileTx" {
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
	for file := range sqlUses {
		switch file {
		case "profiles.go", "profile_migration.go":
		default:
			t.Errorf("%s names the member_profile table; only profiles.go and the migration may", file)
		}
	}
	allowed := map[string]bool{"permissionsDocumentTx": true, "MemberProfile": true, "markProfileCustomTx": true, "putProfileTx": true,
		// The confirmation's rule, behind operatorJoinConfirmationTx
		// (#3160) and selfJoinConfirmationTx (#3220).
		"joinConfirmationTx": true}
	for fn := range callers {
		if !allowed[fn] {
			t.Errorf("%s reads the member profile; no authorization check may (allowlist it here by name only for the #3160 confirmation)", fn)
		}
	}
	for fn := range allowed {
		if callers[fn] == 0 {
			t.Errorf("no call from %s: the scan no longer sees the reader, update the test", fn)
		}
	}
}

// TestSetupStoresItsProfile (D-B6-2): the setup card's choices store their
// profile, and a later edit makes it custom.
func TestSetupStoresItsProfile(t *testing.T) {
	for choice, want := range map[schema.SetupChoice]schema.MemberProfile{
		schema.SetupChoiceOpen:       schema.ProfileCommunity,
		schema.SetupChoiceRestricted: schema.ProfilePrivate,
	} {
		t.Run(string(choice), func(t *testing.T) {
			s := setupStore(t)
			ctx := context.Background()
			if rec, err := s.MemberProfile(ctx); err != nil || rec.Profile != "" {
				t.Fatalf("a new server's label = %+v, %v; want none", rec, err)
			}
			doc, err := s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
			if _, err := s.ChooseSetup(ctx, 1, schema.PermissionsSetupRequestV1{Choice: choice, Revision: doc.Revision}, at); err != nil {
				t.Fatal(err)
			}
			rec, err := s.MemberProfile(ctx)
			if err != nil || rec.Profile != want || rec.SetBy != 1 || !rec.SetAt.Equal(at) {
				t.Errorf("label %+v, %v; want %s by 1 at %v", rec, err, want, at)
			}
			table, _ := profileTableOf(want)
			if got := storedLimitValue(t, s, schema.LimitChannelsPerMember); got == nil || *got != table.limits[0].value {
				t.Errorf("stored cap %v, want %d", got, table.limits[0].value)
			}
			doc, err = s.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			n := int64(1)
			if _, err := s.PutPermissions(ctx, principalActor(1), 1, schema.PutPermissionsRequestV1{Revision: doc.Revision,
				Limits: []schema.PermissionLimitChangeV1{{Limit: schema.LimitChannelsPerMember, Value: &n}}}, at); err != nil {
				t.Fatal(err)
			}
			if rec, err := s.MemberProfile(ctx); err != nil || rec.Profile != schema.ProfileCustom {
				t.Errorf("after an edit the label is %+v, %v; want custom", rec, err)
			}
		})
	}
}
