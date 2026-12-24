package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Dry runs of permission writes (Permissions V2 B7a, issue #3250): the four
// rules (same guard, strict parsing, no side effects, redaction) over the
// three routes, each consequence against a real write, and a dry run racing
// a real write.

// dumpAllTables is every table's rows, the audit log and sqlite_sequence
// included, one string per table: what "byte-identical" compares.
func dumpAllTables(t *testing.T, srv *Server) []string {
	t.Helper()
	db := openTestDB(t, srv)
	ctx := context.Background()
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = rows.Close()
	var out []string
	for _, n := range names {
		r, err := db.QueryContext(ctx, `SELECT * FROM "`+n+`"`) //nolint:gosec // n is a table name read from sqlite_master
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		var b strings.Builder
		b.WriteString(n + ":")
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "\n  %v", vals)
		}
		_ = r.Close()
		out = append(out, b.String())
	}
	return out
}

// withoutAudit is a dump without the audit log and its sequence.
func withoutAudit(dump []string) []string {
	var out []string
	for _, d := range dump {
		if !strings.HasPrefix(d, "audit_events:") && !strings.HasPrefix(d, "sqlite_sequence:") {
			out = append(out, d)
		}
	}
	return out
}

// openTestDB opens a second connection to srv's database file.
func openTestDB(t *testing.T, srv *Server) *sql.DB {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// auditActions is every audit row's action, in order.
func auditActions(t *testing.T, f *authFixture) []string {
	t.Helper()
	var out []string
	for _, e := range f.audit(t) {
		out = append(out, e.Action)
	}
	return out
}

// dryRoute is one of the three routes, with a body that changes something.
type dryRoute struct {
	name string
	path func(target int64) string
	body func(t *testing.T, srv *Server) string
}

func dryRoutes() []dryRoute {
	return []dryRoute{
		{"permissions", func(int64) string { return "/v1/permissions" }, func(t *testing.T, srv *Server) string {
			t.Helper()
			doc, err := srv.store.Permissions(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"use_camera","role":"member","granted":false}]}`, doc.Revision)
		}},
		{"invite-permission", func(id int64) string { return fmt.Sprintf("/v1/principals/%d/invite-permission", id) },
			func(*testing.T, *Server) string { return `{"may_invite":true}` }},
		{"voice-permission", func(id int64) string { return fmt.Sprintf("/v1/principals/%d/voice-permission", id) },
			func(*testing.T, *Server) string { return `{"voice_allowed":false}` }},
	}
}

// Same guard: a dry run is refused exactly as the real write is, with the
// same status, body and audit rows, and accepted where it is accepted, with
// nothing written but what a refusal audits.
func TestPermissionDryRunSameGuard(t *testing.T) {
	type caller struct {
		name string
		tok  func(f *restrictedFixture) string
		// refused lists the routes the real write refuses this caller.
		refused []string
	}
	all := []string{"permissions", "invite-permission", "voice-permission"}
	callers := []caller{
		{"owner", func(f *restrictedFixture) string { return f.rootTok }, nil},
		// operator-1 holds manage_members, not change_server_settings.
		{"operator without change_server_settings", func(f *restrictedFixture) string { return f.opTok }, []string{"permissions"}},
		{"member", func(f *restrictedFixture) string { return f.memberTok }, all},
		{"agent", func(f *restrictedFixture) string { return f.agTok }, all},
	}
	for _, c := range callers {
		for _, route := range dryRoutes() {
			t.Run(c.name+"/"+route.name, func(t *testing.T) {
				f := newRestrictedFixture(t, Config{})
				path, body, tok := route.path(f.member2.ID), route.body(t, f.srv), c.tok(f)
				tables, audit := withoutAudit(dumpAllTables(t, f.srv)), auditActions(t, f.authFixture)

				dry := f.do(t, http.MethodPut, path+"?dry_run=1", tok, body)
				if got := withoutAudit(dumpAllTables(t, f.srv)); !slices.Equal(got, tables) {
					t.Fatalf("the dry run wrote:\n%s", diffDumps(tables, got))
				}
				dryAudit := auditActions(t, f.authFixture)[len(audit):]

				real := f.do(t, http.MethodPut, path, tok, body)
				realAudit := auditActions(t, f.authFixture)[len(audit)+len(dryAudit):]
				refused := slices.Contains(c.refused, route.name)
				if refused != (real.Code >= 300) {
					t.Fatalf("the real write = %d %s; refused %v expected", real.Code, real.Body, refused)
				}
				if refused {
					if dry.Code != real.Code || dry.Body.String() != real.Body.String() {
						t.Errorf("dry run = %d %s, real write = %d %s; want the same answer", dry.Code, dry.Body, real.Code, real.Body)
					}
					if !slices.Equal(dryAudit, realAudit) {
						t.Errorf("dry run audited %v, the real write %v; want the same refusal", dryAudit, realAudit)
					}
					return
				}
				if dry.Code != http.StatusOK || len(dryAudit) != 0 {
					t.Fatalf("dry run = %d %s, audited %v; want 200 and no row", dry.Code, dry.Body, dryAudit)
				}
				var answer struct {
					DryRun bool `json:"dry_run"`
				}
				if err := json.Unmarshal(dry.Body.Bytes(), &answer); err != nil || !answer.DryRun {
					t.Errorf("dry run answer %s is not a dry run's", dry.Body)
				}
			})
		}
	}
}

// Same guard, recent authentication: an operator's browser session whose
// proof ran out is asked for one on a dry run as on the real write.
func TestPermissionDryRunNeedsRecentAuth(t *testing.T) {
	for _, route := range dryRoutes() {
		t.Run(route.name, func(t *testing.T) {
			f := newOperatorFixture(t)
			target, err := f.srv.store.CreatePrincipal(context.Background(), store.PrincipalHuman, "target")
			if err != nil {
				t.Fatal(err)
			}
			session, _ := sessionWithoutProof(t, f)
			path, body := route.path(target.ID), route.body(t, f.srv)
			before := dumpAllTables(t, f.srv)
			dry := f.send(t, http.MethodPut, path+"?dry_run=1", session, body, "")
			afterDry := dumpAllTables(t, f.srv)
			real := f.send(t, http.MethodPut, path, session, body, "")
			assertErrorBody(t, dry, http.StatusForbidden, schema.ErrorCodeReauthRequired)
			if real.Code != dry.Code || real.Body.String() != dry.Body.String() {
				t.Errorf("real write = %d %s, dry run = %d %s; want the same", real.Code, real.Body, dry.Code, dry.Body)
			}
			if got := withoutAudit(afterDry); !slices.Equal(got, withoutAudit(before)) {
				t.Errorf("the refused dry run wrote:\n%s", diffDumps(withoutAudit(before), got))
			}
		})
	}
}

// Strict parsing: any query but one dry_run=1 or dry_run=true is 400
// invalid_request, and nothing at all is written, not even an audit row.
func TestPermissionDryRunStrictParsing(t *testing.T) {
	queries := []string{"dry_run=2", "dry_run=", "dry_run", "dry_run=1&dry_run=1", "dry_run=1&dry_run=true",
		"dry_run=1&x=1", "x=1", "DRY_RUN=1", "dry_run=yes", "%zz"}
	f := newRestrictedFixture(t, Config{})
	for _, route := range dryRoutes() {
		for _, q := range queries {
			t.Run(route.name+"/"+q, func(t *testing.T) {
				path, body := route.path(f.member2.ID), route.body(t, f.srv)
				before := dumpAllTables(t, f.srv)
				rec := f.do(t, http.MethodPut, path+"?"+q, f.rootTok, body)
				assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
				if got := dumpAllTables(t, f.srv); !slices.Equal(got, before) {
					t.Errorf("a refused query wrote:\n%s", diffDumps(before, got))
				}
			})
		}
	}
	// Both spellings are dry runs.
	for _, q := range []string{"dry_run=1", "dry_run=true"} {
		rec := f.do(t, http.MethodPut, "/v1/permissions?"+q, f.rootTok, dryRoutes()[0].body(t, f.srv))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dry_run":true`) {
			t.Errorf("%s = %d %s, want a dry run", q, rec.Code, rec.Body)
		}
	}
}

// dryRunFixture is a restricted fixture with voice configured against the
// fake LiveKit, member-1 allowed to invite with an open member link, and
// member-1 in a voice room, sharing a screen and holding a camera.
type dryRunFixture struct {
	*restrictedFixture
	lk   *fakeLiveKitServer
	link int64
	code string
}

// linkStands reports whether member-1's link can be previewed now.
func (f *dryRunFixture) linkStands(t *testing.T) bool {
	t.Helper()
	_, err := f.srv.store.PreviewMemberLink(context.Background(), store.HashInviteCode(f.code), f.srv.now())
	return err == nil
}

func newDryRunFixture(t *testing.T) *dryRunFixture {
	t.Helper()
	ctx := context.Background()
	lk := newFakeLiveKit(t, http.StatusOK)
	f := &dryRunFixture{restrictedFixture: newRestrictedFixture(t, Config{LiveKit: voiceConfig(t, lk.URL)}), lk: lk}
	if _, err := f.srv.store.SetMayInvite(ctx, auditPrincipal(f.root.ID), f.member.ID, true); err != nil {
		t.Fatal(err)
	}
	link, err := f.srv.store.CreateMemberLink(ctx, auditPrincipal(f.member.ID), f.member.ID,
		schema.CreateInviteRequestV2{Kind: schema.InviteKindMember}, store.InviteOptions{}, f.srv.now())
	if err != nil {
		t.Fatalf("member-1's link: %v", err)
	}
	f.link, f.code = link.Invite.ID, link.Code
	f.srv.voice.mu.Lock()
	r := f.srv.voice.roomLocked(store.VoiceRoom{RoomName: "conch-dry-run-test", ChannelID: f.chanB.ID})
	r.participants[f.member.ID], r.participants[f.member2.ID] = voiceSeen{}, voiceSeen{}
	r.shares[f.member.ID] = &voiceShare{}
	r.cameras[f.member.ID] = &voiceCamera{}
	f.srv.voice.mu.Unlock()
	return f
}

// No side effects: after an accepted dry run of each route the database is
// identical, the audit log included; no events socket is owed
// conch.permissions_changed.v1; LiveKit saw no call; and the voice room the
// poller holds is as it was.
func TestPermissionDryRunNoSideEffects(t *testing.T) {
	for _, tt := range []struct {
		name string
		path func(f *dryRunFixture) string
		body func(t *testing.T, f *dryRunFixture) string
	}{
		{"permissions: members lose voice", func(*dryRunFixture) string { return "/v1/permissions" }, func(t *testing.T, f *dryRunFixture) string {
			return fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"use_voice","role":"member","granted":false},`+
				`{"permission":"share_screen","role":"member","granted":false},{"permission":"use_camera","role":"member","granted":false},`+
				`{"permission":"make_member_links","role":"member","granted":false}]}`, revisionOf(t, f.restrictedFixture))
		}},
		{"invite brake", func(f *dryRunFixture) string { return fmt.Sprintf("/v1/principals/%d/invite-permission", f.member.ID) },
			func(*testing.T, *dryRunFixture) string { return `{"may_invite":false}` }},
		{"voice brake", func(f *dryRunFixture) string { return fmt.Sprintf("/v1/principals/%d/voice-permission", f.member.ID) },
			func(*testing.T, *dryRunFixture) string { return `{"voice_allowed":false}` }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDryRunFixture(t)
			subs := map[string]*eventsSub{}
			for name, p := range map[string]store.Principal{"root": f.root, "member-1": f.member, "member-2": f.member2} {
				subs[name] = f.srv.events.subscribeKind(f.chanB.ID, p.ID, 0, true)
				subs[name].takePermissions()
				subs[name].takeDirectory()
			}
			calls, _ := f.lk.requests()
			before := dumpAllTables(t, f.srv)

			rec := f.do(t, http.MethodPut, tt.path(f)+"?dry_run=1", f.rootTok, tt.body(t, f))
			if rec.Code != http.StatusOK {
				t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
			}
			if got := dumpAllTables(t, f.srv); !slices.Equal(got, before) {
				t.Errorf("the dry run wrote:\n%s", diffDumps(before, got))
			}
			for name, sub := range subs {
				if sub.takePermissions() || sub.takeDirectory() {
					t.Errorf("%s was owed a frame by a dry run", name)
				}
			}
			if got, _ := f.lk.requests(); got != calls {
				t.Errorf("LiveKit saw %d calls during the dry run, want none", got-calls)
			}
			f.srv.voice.mu.Lock()
			r := f.srv.voice.rooms["conch-dry-run-test"]
			_, inVoice := r.participants[f.member.ID]
			_, sharing := r.shares[f.member.ID]
			f.srv.voice.mu.Unlock()
			if !inVoice || !sharing {
				t.Errorf("the dry run touched the voice room: in voice %v, sharing %v", inVoice, sharing)
			}
			// And the dry run said what the real write ends live.
			var cons schema.PermissionConsequencesV1
			if strings.HasPrefix(tt.path(f), "/v1/permissions") {
				cons = decodeBody[schema.PermissionsDryRunResponseV1](t, rec).Consequences
			} else {
				cons = decodeBody[schema.PrincipalBrakeDryRunResponseV1](t, rec).Consequences
			}
			if tt.name == "invite brake" {
				if cons.MemberLinksSuspended.Links != 1 || cons.VoiceSessionsEnded.Count != 0 {
					t.Errorf("invite brake consequences %+v, want member-1's one link and no media", cons)
				}
				return
			}
			if !namedOnly(cons.VoiceSessionsEnded, f.member.ID) && tt.name == "voice brake" ||
				!namedOnly(cons.SharesEnded, f.member.ID) || !namedOnly(cons.CamerasEnded, f.member.ID) {
				t.Errorf("live media consequences %+v / %+v / %+v, want member-1's session, share and camera",
					cons.VoiceSessionsEnded, cons.SharesEnded, cons.CamerasEnded)
			}
		})
	}
}

// namedOnly reports whether p names exactly ids, in order, and counts no one
// else.
func namedOnly(p schema.PermissionPeopleV1, ids ...int64) bool {
	got := make([]int64, 0, len(p.Named))
	for _, n := range p.Named {
		got = append(got, n.ID)
	}
	return p.Others == 0 && p.Count == len(ids) && slices.Equal(got, ids)
}

// humanIDs is every enabled, visible human's id, in order.
func humanIDs(t *testing.T, srv *Server) []int64 {
	t.Helper()
	rows, err := openTestDB(t, srv).Query("SELECT id FROM principals WHERE kind = 'human' AND disabled_at IS NULL AND hidden_at IS NULL ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// holders is who of ids holds perm now.
func holders(t *testing.T, srv *Server, ids []int64, perm schema.Permission) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	for _, id := range ids {
		ok, err := srv.store.Permitted(context.Background(), id, perm)
		if err != nil {
			t.Fatal(err)
		}
		out[id] = ok
	}
	return out
}

// lost is who held perm before and not after, in id order.
func lost(ids []int64, before, after map[int64]bool) []int64 {
	var out []int64
	for _, id := range ids {
		if before[id] && !after[id] {
			out = append(out, id)
		}
	}
	return out
}

// Consequence correctness: each kind of consequence a PUT /v1/permissions
// reports, against a seeded server, and then the real write produces exactly
// the predicted effects.
func TestPermissionDryRunConsequencesMatchTheWrite(t *testing.T) {
	cells := func(changes ...string) func(t *testing.T, f *dryRunFixture) string {
		return func(t *testing.T, f *dryRunFixture) string {
			return fmt.Sprintf(`{"revision":%d,"changes":[%s]}`, revisionOf(t, f.restrictedFixture), strings.Join(changes, ","))
		}
	}
	off := func(perm schema.Permission) string {
		return fmt.Sprintf(`{"permission":%q,"role":"member","granted":false}`, perm)
	}
	people := []struct {
		perm schema.Permission
		got  func(c schema.PermissionConsequencesV1) schema.PermissionPeopleV1
	}{
		{schema.PermUseVoice, func(c schema.PermissionConsequencesV1) schema.PermissionPeopleV1 { return c.LoseVoice }},
		{schema.PermShareScreen, func(c schema.PermissionConsequencesV1) schema.PermissionPeopleV1 { return c.LoseShare }},
		{schema.PermUseCamera, func(c schema.PermissionConsequencesV1) schema.PermissionPeopleV1 { return c.LoseCamera }},
		{schema.PermSeeMemberDirectory, func(c schema.PermissionConsequencesV1) schema.PermissionPeopleV1 { return c.DirectoryNarrowed }},
	}
	for _, tt := range []struct {
		name string
		body func(t *testing.T, f *dryRunFixture) string
		// check compares the consequences with what the real write did,
		// given the fixture before and after it.
		check func(t *testing.T, f *dryRunFixture, c schema.PermissionConsequencesV1, before, after schema.PermissionsResponseV1)
	}{
		{"voice, share and camera", cells(off(schema.PermUseVoice), off(schema.PermShareScreen), off(schema.PermUseCamera)), nil},
		{"the directory", cells(off(schema.PermSeeMemberDirectory)), nil},
		{"member links", cells(off(schema.PermMakeMemberLinks)), func(t *testing.T, f *dryRunFixture, c schema.PermissionConsequencesV1, _, _ schema.PermissionsResponseV1) {
			if c.MemberLinksSuspended.Links != 1 || !namedOnly(c.MemberLinksSuspended.Makers, f.member.ID) || f.linkStands(t) {
				t.Errorf("predicted %+v; member-1's link stands after the write: %v", c.MemberLinksSuspended, f.linkStands(t))
			}
		}},
		{"a limit", func(t *testing.T, f *dryRunFixture) string {
			return fmt.Sprintf(`{"revision":%d,"limits":[{"limit":"channels_per_day","value":3}]}`, revisionOf(t, f.restrictedFixture))
		}, func(t *testing.T, _ *dryRunFixture, c schema.PermissionConsequencesV1, before, after schema.PermissionsResponseV1) {
			effective := func(d schema.PermissionsResponseV1) *int64 {
				for _, l := range d.Limits {
					if l.Limit == schema.LimitChannelsPerDay {
						return l.Effective
					}
				}
				return nil
			}
			if len(c.Limits) != 1 || c.Limits[0].Limit != schema.LimitChannelsPerDay ||
				*c.Limits[0].Old != *effective(before) || *c.Limits[0].New != *effective(after) || *c.Limits[0].New != 3 {
				t.Errorf("predicted %+v; effective before %d, after %d", c.Limits, *effective(before), *effective(after))
			}
		}},
		{"a profile", func(t *testing.T, f *dryRunFixture) string {
			return fmt.Sprintf(`{"revision":%d,"profile":"private"}`, revisionOf(t, f.restrictedFixture))
		}, func(t *testing.T, _ *dryRunFixture, c schema.PermissionConsequencesV1, before, after schema.PermissionsResponseV1) {
			if c.Profile == nil || c.Profile.From != before.Profile || c.Profile.To != after.Profile || after.Profile != schema.ProfilePrivate {
				t.Errorf("predicted %+v; profile before %q, after %q", c.Profile, before.Profile, after.Profile)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDryRunFixture(t)
			if !f.linkStands(t) {
				t.Fatal("member-1's link does not stand before the write")
			}
			ids := humanIDs(t, f.srv)
			held := map[schema.Permission]map[int64]bool{}
			for _, p := range people {
				held[p.perm] = holders(t, f.srv, ids, p.perm)
			}
			before := decodeBody[schema.PermissionsResponseV1](t, f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, ""))
			body := tt.body(t, f)
			rec := f.do(t, http.MethodPut, "/v1/permissions?dry_run=1", f.rootTok, body)
			if rec.Code != http.StatusOK {
				t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
			}
			dry := decodeBody[schema.PermissionsDryRunResponseV1](t, rec)
			real := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, body)
			if real.Code != http.StatusOK {
				t.Fatalf("real write = %d %s", real.Code, real.Body)
			}
			after := decodeBody[schema.PermissionsResponseV1](t, real)
			// The document the dry run predicted is the one the write made.
			predicted := dry.Document
			predicted.UpdatedAt, after.UpdatedAt = schema.Timestamp{}, schema.Timestamp{}
			if a, b := string(mustJSON(t, predicted)), string(mustJSON(t, after)); a != b {
				t.Errorf("predicted document\n%s\nthe write's\n%s", a, b)
			}
			for _, p := range people {
				want := lost(ids, held[p.perm], holders(t, f.srv, ids, p.perm))
				if got := p.got(dry.Consequences); !namedOnly(got, want...) {
					t.Errorf("%s: predicted %+v, the write took it from %v", p.perm, got, want)
				}
			}
			if tt.check != nil {
				tt.check(t, f, dry.Consequences, before, after)
			}
		})
	}
}

// The brakes' consequences: that person's open links, and their voice,
// share and camera, live; then the real write does exactly that.
func TestPermissionDryRunBrakeConsequences(t *testing.T) {
	t.Run("invite", func(t *testing.T) {
		f := newDryRunFixture(t)
		path := fmt.Sprintf("/v1/principals/%d/invite-permission", f.member.ID)
		rec := f.do(t, http.MethodPut, path+"?dry_run=1", f.rootTok, `{"may_invite":false}`)
		dry := decodeBody[schema.PrincipalBrakeDryRunResponseV1](t, rec)
		if rec.Code != http.StatusOK || !dry.DryRun || !dry.Changed || dry.MayInvite == nil || *dry.MayInvite || dry.VoiceAllowed != nil {
			t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
		}
		if dry.Consequences.MemberLinksSuspended.Links != 1 || !namedOnly(dry.Consequences.MemberLinksSuspended.Makers, f.member.ID) {
			t.Errorf("predicted %+v, want member-1's one link", dry.Consequences.MemberLinksSuspended)
		}
		if rec := f.do(t, http.MethodPut, path, f.rootTok, `{"may_invite":false}`); rec.Code != http.StatusNoContent {
			t.Fatalf("real write = %d %s", rec.Code, rec.Body)
		}
		closed := auditRows(t, f.authFixture, store.AuditInviteClosed)
		if len(closed) != 1 || closed[0].Subject != fmt.Sprintf("invite:%d", f.link) {
			t.Errorf("the brake closed %+v, want member-1's one link", closed)
		}
	})
	t.Run("voice", func(t *testing.T) {
		f := newDryRunFixture(t)
		path := fmt.Sprintf("/v1/principals/%d/voice-permission", f.member.ID)
		rec := f.do(t, http.MethodPut, path+"?dry_run=1", f.rootTok, `{"voice_allowed":false}`)
		dry := decodeBody[schema.PrincipalBrakeDryRunResponseV1](t, rec)
		if rec.Code != http.StatusOK || !dry.Changed || dry.VoiceAllowed == nil || *dry.VoiceAllowed {
			t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
		}
		c := dry.Consequences
		for name, p := range map[string]schema.PermissionPeopleV1{"voice": c.LoseVoice, "share": c.LoseShare, "camera": c.LoseCamera,
			"session": c.VoiceSessionsEnded, "share ended": c.SharesEnded, "camera ended": c.CamerasEnded} {
			if !namedOnly(p, f.member.ID) {
				t.Errorf("%s: predicted %+v, want member-1 alone", name, p)
			}
		}
		if c.MemberLinksSuspended.Links != 0 {
			t.Errorf("the voice brake would stop %d links, want none", c.MemberLinksSuspended.Links)
		}
		if rec := f.do(t, http.MethodPut, path, f.rootTok, `{"voice_allowed":false}`); rec.Code != http.StatusOK {
			t.Fatalf("real write = %d %s", rec.Code, rec.Body)
		}
		for _, perm := range []schema.Permission{schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera} {
			if held := holders(t, f.srv, []int64{f.member.ID, f.member2.ID}, perm); held[f.member.ID] || !held[f.member2.ID] {
				t.Errorf("%s after the brake: %v, want member-1 without it and member-2 with it", perm, held)
			}
		}
	})
	t.Run("a repeat changes nothing", func(t *testing.T) {
		f := newDryRunFixture(t)
		rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/voice-permission?dry_run=1", f.member.ID), f.rootTok, `{"voice_allowed":true}`)
		dry := decodeBody[schema.PrincipalBrakeDryRunResponseV1](t, rec)
		if rec.Code != http.StatusOK || dry.Changed || dry.Consequences.LoseVoice.Count != 0 {
			t.Errorf("a dry run of the value that stands = %d %s", rec.Code, rec.Body)
		}
	})
}

// The agents whose grants a cell suspends over their sponsor's ceiling (B5):
// an AI administrator granted manage_channels, sponsored by an operator, when
// the owner turns manage_channels off for operators.
func TestPermissionDryRunAgentGrants(t *testing.T) {
	d := newDoorFixture(t, schema.PermManageChannels)
	sponsor, _ := newOperator(t, d.authFixture)
	if rec := d.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/sponsor", d.agent.ID), d.rootTok,
		fmt.Sprintf(`{"sponsor_id":%d}`, sponsor.ID)); rec.Code != http.StatusOK {
		t.Fatalf("reassign = %d %s", rec.Code, rec.Body)
	}
	doc, err := d.srv.store.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"manage_channels","role":"operator","granted":false}]}`, doc.Revision)
	rec := d.do(t, http.MethodPut, "/v1/permissions?dry_run=1", d.rootTok, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry run = %d %s", rec.Code, rec.Body)
	}
	g := decodeBody[schema.PermissionsDryRunResponseV1](t, rec).Consequences.AgentGrantsSuspended
	if g.Grants != 1 || !namedOnly(g.Agents, d.agent.ID) {
		t.Errorf("predicted %+v, want helper's one grant", g)
	}
	already := len(auditRows(t, d.authFixture, schema.AuditActionAgentGrantSuspended))
	if rec := d.do(t, http.MethodPut, "/v1/permissions", d.rootTok, body); rec.Code != http.StatusOK {
		t.Fatalf("real write = %d %s", rec.Code, rec.Body)
	}
	if rows := auditRows(t, d.authFixture, schema.AuditActionAgentGrantSuspended)[already:]; len(rows) != g.Grants || len(rows) == 0 ||
		!strings.Contains(rows[0].Detail, "grant=permission:manage_channels") {
		t.Errorf("the write suspended %d grants, the dry run predicted %d", len(rows), g.Grants)
	}
}

// A race: dry runs alongside real writes. Each real write turns two member
// cells off or on together, so a dry run that saw half of one would answer a
// document where they differ. Dry runs never move the revision, so every
// real write (each reading the revision it writes) goes through.
func TestPermissionDryRunRacesARealWrite(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	const rounds = 8
	// revision reads the document's revision without failing the test from
	// a goroutine.
	revision := func() int64 {
		doc, err := f.srv.store.Permissions(context.Background())
		if err != nil {
			return 0
		}
		return doc.Revision
	}
	var wg sync.WaitGroup
	errs := make(chan string, 4*rounds)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range rounds {
			on := i%2 == 1
			body := fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"use_camera","role":"member","granted":%t},{"permission":"see_member_directory","role":"member","granted":%t}]}`,
				revision(), on, on)
			if rec := f.do(t, http.MethodPut, "/v1/permissions", f.rootTok, body); rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("real write %d = %d %s", i, rec.Code, rec.Body)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 2 * rounds {
			rev := revision()
			body := fmt.Sprintf(`{"revision":%d,"changes":[{"permission":"create_private_channels","role":"member","granted":false}]}`, rev)
			rec := f.do(t, http.MethodPut, "/v1/permissions?dry_run=1", f.rootTok, body)
			if rec.Code == http.StatusConflict {
				continue // the real write moved the revision first: stale, as for any write
			}
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("dry run = %d %s", rec.Code, rec.Body)
				continue
			}
			var dry schema.PermissionsDryRunResponseV1
			if err := json.Unmarshal(rec.Body.Bytes(), &dry); err != nil {
				errs <- err.Error()
				continue
			}
			camera, directory := memberCell(dry.Document.Rows, schema.PermUseCamera), memberCell(dry.Document.Rows, schema.PermSeeMemberDirectory)
			if camera != directory || dry.Document.Revision != rev+1 {
				errs <- fmt.Sprintf("a dry run saw a half-written document: camera %v, directory %v, revision %d of %d", camera, directory, dry.Document.Revision, rev)
			}
		}
	}()
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if got := revisionOf(t, f); got != 1+rounds {
		t.Errorf("revision = %d after %d real writes, want %d: a dry run moved it", got, rounds, 1+rounds)
	}
}
