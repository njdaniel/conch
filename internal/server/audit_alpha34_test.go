package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The alpha.34 audit's findings over REST (issue #3421).

// TestAgentDailyChannelLimitOverREST: with channels_per_day at 1 an agent
// makes one channel and is refused the next, 429 with Retry-After, on a
// server with a lifetime cap and on one without (every upgraded server).
func TestAgentDailyChannelLimitOverREST(t *testing.T) {
	for _, lifetimeCap := range []bool{false, true} {
		t.Run(fmt.Sprintf("lifetime cap=%t", lifetimeCap), func(t *testing.T) {
			f := newMemberGrantFixture(t, schema.CapabilityChannelsCreateOwned)
			if !lifetimeCap {
				legacyExec(t, f.srv, "INSERT INTO permission_limit_no_cap (name, recorded_at) VALUES ('channels_per_member', 1)")
			}
			ctx := context.Background()
			doc, err := f.srv.store.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			one := int64(1)
			if _, err := f.srv.store.PutPermissions(ctx, auditPrincipal(f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision,
				Limits: []schema.PermissionLimitChangeV1{{Limit: schema.LimitChannelsPerDay, Value: &one}}}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, code, body := f.createAs(t, f.agentTok, "first", schema.ChannelPublic); code != http.StatusCreated {
				t.Fatalf("the first channel = %d %s", code, body)
			}
			rec := f.do(t, http.MethodPost, "/v1/channels", f.agentTok, createChannelV1Body("second", schema.ChannelPrivate))
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("the second = %d (Retry-After %q) %s, want 429", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
			}
			if e := decodeBody[schema.Error](t, rec); e.Code != schema.ErrorCodeRateLimited {
				t.Errorf("code = %s, want %s", e.Code, schema.ErrorCodeRateLimited)
			}
		})
	}
}

// TestAddManagerInOneRequestOverREST: PUT .../members/{id} with manages, for
// someone not in the private channel, tells the channel's manager both that
// they were added and that they were made a manager, and audits both, as PUT
// twice does. `conch admin member manage` sends the one request.
func TestAddManagerInOneRequestOverREST(t *testing.T) {
	run := func(t *testing.T, bodies ...string) (kinds []schema.AccountNoticeKind, actions []string) {
		f := newRestrictedFixture(t, Config{})
		ctx := context.Background()
		if rec := f.do(t, http.MethodPost, "/v1/channels", f.memberTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
			t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
		}
		nook, err := f.srv.store.ChannelByName(ctx, "nook")
		if err != nil {
			t.Fatal(err)
		}
		newcomer, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "newcomer")
		if err != nil {
			t.Fatal(err)
		}
		before := len(f.audit(t))
		for _, body := range bodies {
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", newcomer.ID), f.opTok, body); rec.Code != http.StatusNoContent {
				t.Fatalf("put %s = %d %s", body, rec.Code, rec.Body)
			}
		}
		for _, e := range f.audit(t)[before:] {
			if e.Subject == fmt.Sprintf("channel:%d", nook.ID) {
				actions = append(actions, e.Action)
			}
		}
		notices, err := f.srv.store.ListAccountNotices(ctx, f.member.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range notices {
			if n.MemberName == newcomer.Name && n.ChannelName == "nook" {
				kinds = append(kinds, n.Kind)
			}
		}
		return kinds, actions
	}
	oneKinds, oneActions := run(t, `{"manages":true}`)
	twoKinds, twoActions := run(t, `{}`, `{"manages":true}`)
	if !reflect.DeepEqual(oneKinds, twoKinds) || !reflect.DeepEqual(oneActions, twoActions) {
		t.Errorf("one request = %v %v, two = %v %v", oneKinds, oneActions, twoKinds, twoActions)
	}
	// Newest first.
	if want := []schema.AccountNoticeKind{schema.AccountNoticeKindOperatorGrantedManagesByStanding, schema.AccountNoticeKindOperatorJoinedByStanding}; !reflect.DeepEqual(oneKinds, want) {
		t.Errorf("notices = %v, want %v", oneKinds, want)
	}
	if want := []string{store.AuditMemberAdded, schema.AuditActionChannelJoinedByOperatorStanding,
		store.AuditMemberManageGranted, schema.AuditActionChannelManagesGrantedByOperatorStanding}; !reflect.DeepEqual(oneActions, want) {
		t.Errorf("audit = %v, want %v", oneActions, want)
	}
}

// TestViaNeverShownToAIAdministrator: an agent that holds manage_channels
// lists a channel's members, and adds one, through the admin door without
// seeing via or the creator mark, which a person holding the same permission
// is shown (issue #3147; memberDoc).
func TestViaNeverShownToAIAdministrator(t *testing.T) {
	d := newDoorFixture(t, schema.PermManageChannels)
	ctx := context.Background()
	if rec := d.do(t, http.MethodPost, "/v1/channels", d.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	nook, err := d.srv.store.ChannelByName(ctx, "nook")
	if err != nil {
		t.Fatal(err)
	}
	erin, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "erin")
	if err != nil {
		t.Fatal(err)
	}
	target := &schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: nook.ID}
	submit := func(t *testing.T, action schema.AdminAction, params string, wantStatus int) json.RawMessage {
		t.Helper()
		rec := d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(action, target, params, ""))
		res := decodeBody[schema.AdminActionResultV1](t, rec)
		if rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != wantStatus {
			t.Fatalf("%s = %d %+v", action, rec.Code, res)
		}
		return res.Result
	}
	// keys are the names on the rows of a members document or on one row.
	rowsOf := func(t *testing.T, raw json.RawMessage) []map[string]json.RawMessage {
		t.Helper()
		var list struct {
			Members []map[string]json.RawMessage `json:"members"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		if list.Members != nil {
			return list.Members
		}
		var one map[string]json.RawMessage
		if err := json.Unmarshal(raw, &one); err != nil {
			t.Fatal(err)
		}
		return []map[string]json.RawMessage{one}
	}
	added := submit(t, schema.AdminActionAddChannelMember, fmt.Sprintf(`{"principal_id":%d}`, erin.ID), http.StatusCreated)
	listed := submit(t, schema.AdminActionListChannelMembers, "", http.StatusOK)
	person := d.do(t, http.MethodGet, "/v1/channels/nook/members", d.rootTok, "")
	if person.Code != http.StatusOK {
		t.Fatalf("the owner's list = %d %s", person.Code, person.Body)
	}
	tests := []struct {
		name  string
		raw   json.RawMessage
		rows  int
		shown bool
	}{
		{"the agent's list", listed, 2, false},
		{"the agent's add", added, 1, false},
		{"the owner's list", person.Body.Bytes(), 2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := rowsOf(t, tt.raw)
			if len(rows) != tt.rows {
				t.Fatalf("%d rows, want %d: %s", len(rows), tt.rows, tt.raw)
			}
			creators := 0
			for _, m := range rows {
				// role shows the viewer is privileged: only via and the
				// creator mark are held back from an agent.
				if _, ok := m["role"]; !ok {
					t.Errorf("row %s has no role: the viewer is not privileged", m["principal_id"])
				}
				if _, ok := m["via"]; ok != tt.shown {
					t.Errorf("row %s: via present = %t, want %t", m["principal_id"], ok, tt.shown)
				}
				if _, ok := m["creator"]; ok {
					creators++
				}
			}
			if (creators == 1) != tt.shown {
				t.Errorf("%d rows carry creator, want shown %t", creators, tt.shown)
			}
		})
	}
}
