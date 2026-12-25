package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Member profiles on the routes (Permissions V2 B6, issue #3159; ADR-014
// amendment B6-A to B6-C).

// TestPermissionsProfileRoute: PUT /v1/permissions with a profile, by each
// writer, and every refusal the route and the store make, in the error
// codes a client already knows. A refusal writes nothing, the label
// included.
func TestPermissionsProfileRoute(t *testing.T) {
	stale, _ := store.MemberProfileValues(schema.ProfileWorkplace)
	stale.Member = stale.Member[1:]
	current, _ := store.MemberProfileValues(schema.ProfileWorkplace)
	for _, tt := range []struct {
		name     string
		cfg      Config
		settings bool // operators hold change_server_settings
		asOp     bool
		req      func(rev int64) schema.PutPermissionsRequestV1
		status   int
		code     string
		want     schema.MemberProfile
	}{
		{name: "the owner chooses Private", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfilePrivate}
		}, status: http.StatusOK, want: schema.ProfilePrivate},
		{name: "a preset chooses the nearest profile", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Preset: schema.PresetGroup}
		}, status: http.StatusOK, want: schema.ProfileCommunity},
		{name: "an operator holding change_server_settings", settings: true, asOp: true, req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfileCommunity}
		}, status: http.StatusOK, want: schema.ProfileCommunity},
		{name: "an operator without it", asOp: true, req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfilePrivate}
		}, status: http.StatusForbidden, code: schema.ErrorCodePermissionDenied},
		{name: "custom is never chosen", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfileCustom}
		}, status: http.StatusBadRequest, code: "invalid_request"},
		{name: "a profile with cells", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfilePrivate, Changes: []schema.PermissionChangeV1{{Permission: schema.PermUseVoice, Role: schema.PermissionRoleMember, Granted: true}}}
		}, status: http.StatusBadRequest, code: "invalid_request"},
		{name: "a stale revision", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev + 1, Profile: schema.ProfilePrivate}
		}, status: http.StatusConflict, code: schema.ErrorCodePermissionsStale},
		{name: "values from a changed table", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfileWorkplace, ProfileValues: &stale}
		}, status: http.StatusConflict, code: schema.ErrorCodePermissionsStale},
		{name: "values that match", req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfileWorkplace, ProfileValues: &current}
		}, status: http.StatusOK, want: schema.ProfileWorkplace},
		{name: "Workplace above the host's cap", cfg: Config{ChannelsPerMember: store.BoundOf(20)}, req: func(rev int64) schema.PutPermissionsRequestV1 {
			return schema.PutPermissionsRequestV1{Revision: rev, Profile: schema.ProfileWorkplace}
		}, status: http.StatusConflict, code: schema.ErrorCodeLimitAboveCeiling},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRestrictedFixture(t, tt.cfg)
			if tt.settings {
				f.setOperatorCells(t, true, schema.PermChangeServerSettings)
			}
			tok := f.rootTok
			if tt.asOp {
				tok = f.opTok
			}
			before := revisionOf(t, f)
			chosen := countAction(f.audit(t), schema.AuditActionProfileChosen)
			res := f.putPermissions(t, tok, tt.req(before))
			if res.code != tt.status {
				t.Fatalf("status = %d %s, want %d", res.code, res.body, tt.status)
			}
			rec, err := f.srv.store.MemberProfile(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if tt.code != "" {
				if res.errorCode(t) != tt.code {
					t.Fatalf("code = %q, want %q (%s)", res.errorCode(t), tt.code, res.body)
				}
				if revisionOf(t, f) != before || rec.Profile != "" || countAction(f.audit(t), schema.AuditActionProfileChosen) != chosen {
					t.Errorf("a refusal wrote: revision %d -> %d, label %q", before, revisionOf(t, f), rec.Profile)
				}
				return
			}
			doc := res.document(t)
			if doc.Profile != tt.want || rec.Profile != tt.want || len(doc.Profiles) != len(schema.MemberProfiles) {
				t.Errorf("answer profile %q (%d profiles), stored %q; want %s", doc.Profile, len(doc.Profiles), rec.Profile, tt.want)
			}
			if doc.Revision != before+1 {
				t.Errorf("revision %d -> %d, want +1", before, doc.Revision)
			}
			if got := countAction(f.audit(t), schema.AuditActionProfileChosen); got != chosen+1 {
				t.Errorf("%d profile_chosen rows written, want 1", got-chosen)
			}
			// The answer's cells are the profile's. A preset leaves a cell
			// chosen by name only at its default, off (D-B3-7).
			values, _ := store.MemberProfileValues(tt.want)
			preset := tt.req(1).Preset != ""
			for _, row := range doc.Rows {
				if row.MemberFixed {
					continue
				}
				want := slices.Contains(values.Member, row.Permission)
				if preset && row.Permission.ChosenByNameOnly() {
					want = false
				}
				if row.Member != want {
					t.Errorf("member.%s = %t, want %t", row.Permission, row.Member, want)
				}
			}
		})
	}
}

// TestPermissionsProfileGetAnswer: GET /v1/permissions carries the label
// and every choosable profile, for any operator.
func TestPermissionsProfileGetAnswer(t *testing.T) {
	f := newRestrictedFixture(t, Config{})
	rec := f.do(t, http.MethodGet, "/v1/permissions", f.opTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	doc := decodeBody[schema.PermissionsResponseV1](t, rec)
	if doc.Profile != "" {
		t.Errorf("a server that stored none answers profile %q", doc.Profile)
	}
	if !slices.EqualFunc(doc.Profiles, store.MemberProfiles(), func(a, b schema.MemberProfileV1) bool {
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return string(x) == string(y)
	}) {
		t.Errorf("profiles = %+v, want the store's table", doc.Profiles)
	}
}

// TestAdminSetPermissionsProfileFullChain is the door's set_permissions
// choosing a profile (ADR-014 amendment B6-A): the request is stored with
// the profile's name and its expansion, so the decider sees what is
// applied; nothing changes until the owner decides; the agent runs it once
// and the label and cells are the profile's; the trail says so in order. A
// preset is stored as it is (D-B3-7): the route chooses the nearest
// profile, and leaves create_temporary_rooms off.
func TestAdminSetPermissionsProfileFullChain(t *testing.T) {
	for _, tt := range []struct {
		name, params string
		want         schema.MemberProfile
		preset       schema.PermissionPreset
	}{
		{"a profile", `{"revision":%d,"profile":"private"}`, schema.ProfilePrivate, ""},
		{"a preset", `{"revision":%d,"preset":"group"}`, schema.ProfileCommunity, schema.PresetGroup},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			d := newDoorFixture(t, schema.PermChangeServerSettings)
			doc, err := d.srv.store.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			id := d.submitGated(t, submitBody(schema.AdminActionSetPermissions, nil, fmt.Sprintf(tt.params, doc.Revision), "shape the server"))
			d.waitNtfy(t, 1, "approval request")
			a, err := d.srv.store.ApprovalByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			values, _ := store.MemberProfileValues(tt.want)
			var shown schema.PutPermissionsRequestV1
			_, params, _ := strings.Cut(a.Body, "Parameters: ")
			params, _, _ = strings.Cut(params, "\n")
			err = json.Unmarshal([]byte(params), &shown)
			switch {
			case tt.preset != "":
				// A preset is shown as it is: as a profile by name it would
				// turn create_temporary_rooms on (D-B3-7).
				if err != nil || shown.Preset != tt.preset || shown.Profile != "" || shown.ProfileValues != nil {
					t.Errorf("approval body does not show the preset %s as it is (%v):\n%s", tt.preset, err, a.Body)
				}
			case err != nil || shown.Profile != tt.want || shown.Preset != "" ||
				shown.ProfileValues == nil || !reflect.DeepEqual(*shown.ProfileValues, values):
				t.Errorf("approval body does not show the profile and its expansion %+v (%v):\n%s", values, err, a.Body)
			}
			if rec, _ := d.srv.store.MemberProfile(ctx); rec.Profile != "" {
				t.Fatalf("label %q before the decision", rec.Profile)
			}
			d.decide(t, id, "run")
			d.waitNtfy(t, 2, "approval resolution")
			rec := d.run(t, id, d.agentTok)
			res := decodeBody[schema.AdminActionResultV1](t, rec)
			if rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK {
				t.Fatalf("run = %d %+v", rec.Code, res)
			}
			var after schema.PermissionsResponseV1
			if err := json.Unmarshal(res.Result, &after); err != nil || after.Profile != tt.want {
				t.Fatalf("run result profile %q, %v; want %s", after.Profile, err, tt.want)
			}
			if stored, err := d.srv.store.MemberProfile(ctx); err != nil || stored.Profile != tt.want || stored.SetBy != d.agent.ID {
				t.Errorf("label %+v, %v; want %s set by the agent", stored, err, tt.want)
			}

			agentA, rootA := fmt.Sprintf("principal:%d", d.agent.ID), fmt.Sprintf("principal:%d", d.root.ID)
			subject := fmt.Sprintf("approval:%d", id)
			var chain []string
			for _, e := range d.audit(t) {
				switch {
				case e.Subject == subject && (e.Action == store.AuditApprovalCreated || e.Action == store.AuditAdminActionRequested ||
					e.Action == "notify_sent" || e.Action == store.AuditDecisionCast || e.Action == store.AuditApprovalResolved ||
					e.Action == store.AuditAdminActionRan || e.Action == store.AuditAdminActionRefused):
					chain = append(chain, e.Action+" "+e.Actor)
				case e.Action == store.AuditPermissionsChanged && strings.Contains(e.Detail, "profile="+string(tt.want)),
					e.Action == schema.AuditActionProfileChosen:
					chain = append(chain, e.Action+" "+e.Actor)
				}
			}
			want := []string{
				store.AuditApprovalCreated + " " + agentA,
				store.AuditAdminActionRequested + " " + agentA,
				"notify_sent system",
				store.AuditDecisionCast + " " + rootA,
				store.AuditApprovalResolved + " system",
				"notify_sent system",
				store.AuditPermissionsChanged + " " + agentA,
				schema.AuditActionProfileChosen + " " + agentA,
				store.AuditAdminActionRan + " " + agentA,
			}
			if strings.Join(chain, "|") != strings.Join(want, "|") {
				t.Errorf("audit chain:\n got %q\nwant %q", chain, want)
			}
		})
	}
}

// TestAdminSetPermissionsCommunityNeedsTemporaryRooms (#3230): Community by
// name turns create_temporary_rooms on for members, and a writer who is not
// an owner may only give what it holds. An AI administrator never holds it
// (it is not agent-grantable), so the door's run of that choice is refused,
// 403 permission_denied naming it, and nothing changes. A preset, which
// leaves the cell alone (D-B3-7), runs (TestAdminSetPermissionsProfileFullChain).
func TestAdminSetPermissionsCommunityNeedsTemporaryRooms(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermChangeServerSettings)
	doc, err := d.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := d.submitGated(t, submitBody(schema.AdminActionSetPermissions, nil, fmt.Sprintf(`{"revision":%d,"profile":"community"}`, doc.Revision), "shape the server"))
	d.waitNtfy(t, 1, "approval request")
	d.decide(t, id, "run")
	d.waitNtfy(t, 2, "approval resolution")
	rec := d.run(t, id, d.agentTok)
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if res.HTTPStatus != http.StatusForbidden {
		t.Fatalf("run = %d %+v, want the route's 403", rec.Code, res)
	}
	var refusal schema.Error
	if err := json.Unmarshal(res.Result, &refusal); err != nil || refusal.Code != schema.ErrorCodePermissionDenied || refusal.Permission != schema.PermCreateTemporaryRooms {
		t.Errorf("refusal %+v, %v; want permission_denied naming create_temporary_rooms", refusal, err)
	}
	if stored, err := d.srv.store.MemberProfile(ctx); err != nil || stored.Profile != "" {
		t.Errorf("label %+v, %v; want none stored", stored, err)
	}
	after, err := d.srv.store.Permissions(ctx)
	if err != nil || after.Revision != doc.Revision {
		t.Errorf("revision %d -> %d, %v; want unchanged", doc.Revision, after.Revision, err)
	}
}
