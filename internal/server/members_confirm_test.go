package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The operator-join confirmation on the routes (Permissions V2 B6e, issue
// #3160; D-B6-5). The fixture is A3a's: root the owner, operator-1 holding
// manage_channels, member-1 and member-2. member-1 makes and so manages nook
// (private) and plaza (public), so operator-1 is in neither and would join
// either on standing.

// confirmFixture is a restricted fixture with nook and plaza, and the given
// member profile chosen through the real PUT /v1/permissions ("" chooses
// none).
func confirmFixture(t *testing.T, profile schema.MemberProfile) *restrictedFixture {
	t.Helper()
	f := newRestrictedFixture(t, Config{})
	ctx := context.Background()
	for _, ch := range []struct {
		name string
		vis  schema.ChannelVisibility
	}{{"nook", schema.ChannelPrivate}, {"plaza", schema.ChannelPublic}} {
		if _, err := f.srv.store.CreateChannelV1(ctx, store.ChannelCreate{CallerID: f.member.ID, Name: ch.name, Visibility: ch.vis, Attempts: 30}, time.Now()); err != nil {
			t.Fatalf("create %s: %v", ch.name, err)
		}
	}
	if profile != "" {
		if res := f.putPermissions(t, f.rootTok, schema.PutPermissionsRequestV1{Revision: revisionOf(t, f), Profile: profile}); res.code != http.StatusOK {
			t.Fatalf("choose %s = %d %s", profile, res.code, res.body)
		}
	}
	return f
}

// TestOperatorJoinConfirmationRoutes is the table over the profile, the
// route, who is added, the channel's visibility and the confirmation: only
// the operator's own unconfirmed join of nook on a Private server is
// refused, 409 operator_join_needs_confirmation, and it writes nothing; the
// confirmed join is written, announced to member-1 and audited.
func TestOperatorJoinConfirmationRoutes(t *testing.T) {
	type routeCase struct {
		name string
		// send makes the request for target in channel.
		send func(t *testing.T, f *restrictedFixture, channel string, target store.Principal, confirm bool) int
		// ok is the status of a write that adds someone.
		ok int
	}
	body := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return string(raw)
	}
	routes := []routeCase{
		{"PUT", func(t *testing.T, f *restrictedFixture, channel string, target store.Principal, confirm bool) int {
			b := ""
			if confirm {
				b = body(schema.PutChannelMemberRequestV1{ConfirmOperatorStanding: true})
			}
			return f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", channel, target.ID), f.opTok, b).Code
		}, http.StatusNoContent},
		{"POST", func(t *testing.T, f *restrictedFixture, channel string, target store.Principal, confirm bool) int {
			return f.do(t, http.MethodPost, "/v1/channels/"+channel+"/members", f.opTok,
				body(schema.AddChannelMemberRequestV1{ID: target.ID, ConfirmOperatorStanding: confirm})).Code
		}, http.StatusCreated},
	}
	for _, profile := range []schema.MemberProfile{"", schema.ProfilePrivate, schema.ProfileCommunity, schema.ProfileWorkplace} {
		for _, r := range routes {
			for _, self := range []bool{true, false} {
				for _, channel := range []string{"nook", "plaza"} {
					for _, confirm := range []bool{false, true} {
						name := fmt.Sprintf("%s/%s/self=%t/%s/confirm=%t", orNone(profile), r.name, self, channel, confirm)
						t.Run(name, func(t *testing.T) {
							f := confirmFixture(t, profile)
							target := f.member2
							if self {
								target = f.op
							}
							added := countAction(f.audit(t), store.AuditMemberAdded)
							standing := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding)
							code := r.send(t, f, channel, target, confirm)
							ch, err := f.srv.store.ChannelByName(context.Background(), channel)
							if err != nil {
								t.Fatal(err)
							}
							isMember, err := f.srv.store.IsChannelMember(context.Background(), ch.ID, target.ID)
							if err != nil {
								t.Fatal(err)
							}
							if profile == schema.ProfilePrivate && self && channel == "nook" && !confirm {
								if code != http.StatusConflict {
									t.Fatalf("status = %d, want 409", code)
								}
								if isMember || countAction(f.audit(t), store.AuditMemberAdded) != added ||
									countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding) != standing {
									t.Error("the refused join wrote something")
								}
								return
							}
							if code != r.ok || !isMember {
								t.Fatalf("status = %d, member %t; want %d and a member", code, isMember, r.ok)
							}
							// Every add on standing in nook is announced and
							// audited (issue #3158), the confirmed one too.
							want := 0
							if channel == "nook" {
								want = 1
							}
							if got := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding) - standing; got != want {
								t.Errorf("standing audit rows written = %d, want %d", got, want)
							}
						})
					}
				}
			}
		}
	}
}

// TestOperatorJoinConfirmationAnswer: the refusal names its code and says
// how to confirm, and the confirmed retry adds operator-1 and tells member-1,
// nook's manager, on her own sign-in.
func TestOperatorJoinConfirmationAnswer(t *testing.T) {
	f := confirmFixture(t, schema.ProfilePrivate)
	path := fmt.Sprintf("/v1/channels/nook/members/%d", f.op.ID)
	rec := f.do(t, http.MethodPut, path, f.opTok, "")
	res := &httpResult{code: rec.Code, body: rec.Body.Bytes()}
	if res.code != http.StatusConflict || res.errorCode(t) != schema.ErrorCodeOperatorJoinNeedsConfirmation {
		t.Fatalf("unconfirmed = %d %s, want 409 %s", res.code, res.body, schema.ErrorCodeOperatorJoinNeedsConfirmation)
	}
	// A body with an unknown field is still refused as before.
	if rec := f.do(t, http.MethodPut, path, f.opTok, `{"confirm":true}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field = %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := f.do(t, http.MethodPut, path, f.opTok, `{"confirm_operator_standing":true}`); rec.Code != http.StatusNoContent {
		t.Fatalf("confirmed = %d %s, want 204", rec.Code, rec.Body)
	}
	legacyExec(t, f.srv, "UPDATE credentials SET self_made = 1, issued_by = principal_id WHERE principal_id = ?", f.member.ID)
	rec = f.do(t, http.MethodGet, "/v1/notices/mine", f.memberTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("notices = %d %s", rec.Code, rec.Body)
	}
	var told bool
	for _, n := range decodeBody[schema.ListAccountNoticesResponseV1](t, rec).Notices {
		if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding && n.ChannelName == "nook" && n.MemberName == f.op.Name {
			told = true
		}
	}
	if !told {
		t.Error("member-1, nook's manager, was not told of the confirmed join")
	}
	if !f.auditHas(t, f.op, schema.AuditActionChannelJoinedByOperatorStanding, "") {
		t.Error("the confirmed join is not audited")
	}
}

// orNone names a profile for a subtest, "none" for no stored one.
func orNone(p schema.MemberProfile) string {
	if p == "" {
		return "none"
	}
	return string(p)
}

// TestOperatorJoinConfirmationDoor: on a Private-profile server, a join
// through set_channel_member_rights, an approval-gated action, is confirmed
// by the person's approval (issue #3160). The door refuses an agent acting
// on itself, so the self-add it can make is the act-as one: the agent acts
// with a credential root issued and adds root, which is root's own join.
// The approved run adds root, and the join is announced to the channel's
// manager and audited as on standing.
func TestOperatorJoinConfirmationDoor(t *testing.T) {
	ctx := context.Background()
	d := newDoorFixture(t, schema.PermManageChannels)
	if rec := d.do(t, http.MethodPost, "/v1/channels", d.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	nook, err := d.srv.store.ChannelByName(ctx, "nook")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := d.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	put, _ := json.Marshal(schema.PutPermissionsRequestV1{Revision: doc.Revision, Profile: schema.ProfilePrivate})
	if rec := d.do(t, http.MethodPut, "/v1/permissions", d.rootTok, string(put)); rec.Code != http.StatusOK {
		t.Fatalf("choose Private = %d %s", rec.Code, rec.Body)
	}
	standing := countAction(d.audit(t), schema.AuditActionChannelJoinedByOperatorStanding)
	// The agent's credential is one root issued.
	if _, d.agentTok, err = d.srv.store.CreateCredential(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.agent.ID, "issued by root", nil); err != nil {
		t.Fatal(err)
	}
	legacyExec(t, d.srv, "UPDATE credentials SET issued_by = ? WHERE principal_id = ? AND label = 'issued by root'", d.root.ID, d.agent.ID)
	// Without the door, the same add by PUT is refused: root's own join
	// needs confirming.
	if _, err := d.srv.store.PutChannelMember(ctx, "system", nook.ID, d.root.ID, d.root.ID, nil); !errors.Is(err, store.ErrOperatorJoinNeedsConfirmation) {
		t.Fatalf("root's unconfirmed join = %v, want ErrOperatorJoinNeedsConfirmation", err)
	}

	id := d.submitGated(t, submitBody(schema.AdminActionSetChannelMemberRights,
		&schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: nook.ID}, fmt.Sprintf(`{"principal_id":%d,"manages":false}`, d.root.ID), "root asked to see the incident"))
	d.waitNtfy(t, 1, "approval request")
	if in, err := d.srv.store.IsChannelMember(ctx, nook.ID, d.root.ID); err != nil || in {
		t.Fatalf("root is in nook before the decision (%v)", err)
	}
	d.decide(t, id, "run")
	rec := d.run(t, id, d.agentTok)
	res := decodeBody[schema.AdminActionResultV1](t, rec)
	if rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusNoContent {
		t.Fatalf("run = %d %+v, want the approved add to run", rec.Code, res)
	}
	if in, err := d.srv.store.IsChannelMember(ctx, nook.ID, d.root.ID); err != nil || !in {
		t.Fatalf("the approved run did not add root (%v)", err)
	}
	if got := countAction(d.audit(t), schema.AuditActionChannelJoinedByOperatorStanding) - standing; got != 1 {
		t.Errorf("standing audit rows written = %d, want 1", got)
	}
	notices, err := d.srv.store.ListAccountNotices(ctx, d.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	var told bool
	for _, n := range notices {
		if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding && n.ChannelName == "nook" && n.MemberName == d.root.Name {
			told = true
		}
	}
	if !told {
		t.Errorf("alice, nook's manager, was not told: %+v", notices)
	}

	// A human at the door is gated by nothing, so nothing confirms: root's
	// own set_channel_member_rights into den, another private channel, is
	// refused as on the REST route, and writes nothing.
	// den has no manager: members may not make private channels on Private.
	den, err := d.srv.store.CreateUnownedChannel(ctx, "system", "den", schema.ChannelPrivate)
	if err != nil {
		t.Fatal(err)
	}
	rec = d.do(t, http.MethodPost, "/v1/admin/actions", d.rootTok, submitBody(schema.AdminActionSetChannelMemberRights,
		&schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: den.ID}, fmt.Sprintf(`{"principal_id":%d,"manages":false}`, d.root.ID), ""))
	var refusal schema.Error
	if code := rec.Code; code == http.StatusOK {
		res := decodeBody[schema.AdminActionResultV1](t, rec)
		if res.HTTPStatus != http.StatusConflict || json.Unmarshal(res.Result, &refusal) != nil {
			t.Fatalf("a human's door self-add = %+v, want the route's 409", res)
		}
	} else if code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &refusal) != nil {
		t.Fatalf("a human's door self-add = %d %s, want 409", code, rec.Body)
	}
	if refusal.Code != schema.ErrorCodeOperatorJoinNeedsConfirmation {
		t.Errorf("refusal code = %q, want %s", refusal.Code, schema.ErrorCodeOperatorJoinNeedsConfirmation)
	}
	if in, err := d.srv.store.IsChannelMember(ctx, den.ID, d.root.ID); err != nil || in {
		t.Errorf("the refused door self-add wrote a membership (%v)", err)
	}
}
