package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A self-join on standing through POST /v1/channels/{channel}/join (issue
// #3220). confirmFixture's operator-1 makes nook, a private channel member-1
// manages, public on standing and joins it: on a Private-profile server the
// unconfirmed join is 409 operator_join_needs_confirmation and writes
// nothing; the confirmed join is written, announced to member-1 and audited.
// plaza, public by its own rules, joins as before.
func TestSelfJoinOnStandingRoute(t *testing.T) {
	type joinCase struct {
		name    string
		profile schema.MemberProfile
		channel string
		body    string
		// wantCode is the join's status; wantNotice whether it is announced
		// to member-1 and audited as on standing.
		wantCode   int
		wantNotice bool
	}
	confirmed := `{"confirm_operator_standing":true}`
	tests := []joinCase{
		{"Private, public on standing, unconfirmed", schema.ProfilePrivate, "nook", "", http.StatusConflict, false},
		{"Private, public on standing, false", schema.ProfilePrivate, "nook", `{"confirm_operator_standing":false}`, http.StatusConflict, false},
		{"Private, public on standing, confirmed", schema.ProfilePrivate, "nook", confirmed, http.StatusCreated, true},
		{"Community, public on standing, unconfirmed", schema.ProfileCommunity, "nook", "", http.StatusCreated, true},
		{"Private, ordinary public, unconfirmed", schema.ProfilePrivate, "plaza", "", http.StatusCreated, false},
		{"Private, ordinary public, empty object", schema.ProfilePrivate, "plaza", `{}`, http.StatusCreated, false},
		{"Private, ordinary public, confirmed", schema.ProfilePrivate, "plaza", confirmed, http.StatusCreated, false},
		{"unknown field", schema.ProfilePrivate, "nook", `{"confirm":true}`, http.StatusBadRequest, false},
		{"not an object", schema.ProfilePrivate, "nook", `null`, http.StatusBadRequest, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := confirmFixture(t, tt.profile)
			nook, err := f.srv.store.ChannelByName(ctx, "nook")
			if err != nil {
				t.Fatal(err)
			}
			public := schema.ChannelPublic
			settings := fmt.Sprintf(`{"visibility":%q}`, public)
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", nook.ID), f.opTok, settings); rec.Code != http.StatusOK {
				t.Fatalf("make nook public = %d %s", rec.Code, rec.Body)
			}
			ch, err := f.srv.store.ChannelByName(ctx, tt.channel)
			if err != nil {
				t.Fatal(err)
			}
			added := countAction(f.audit(t), store.AuditMemberAdded)
			standing := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding)
			rec := f.do(t, http.MethodPost, "/v1/channels/"+tt.channel+"/join", f.opTok, tt.body)
			if rec.Code != tt.wantCode {
				t.Fatalf("join = %d %s, want %d", rec.Code, rec.Body, tt.wantCode)
			}
			isMember, err := f.srv.store.IsChannelMember(ctx, ch.ID, f.op.ID)
			if err != nil {
				t.Fatal(err)
			}
			gotStanding := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding) - standing
			if tt.wantCode != http.StatusCreated {
				if tt.wantCode == http.StatusConflict {
					res := &httpResult{code: rec.Code, body: rec.Body.Bytes()}
					if code := res.errorCode(t); code != schema.ErrorCodeOperatorJoinNeedsConfirmation {
						t.Errorf("error code = %q, want %q", code, schema.ErrorCodeOperatorJoinNeedsConfirmation)
					}
				}
				if isMember || countAction(f.audit(t), store.AuditMemberAdded) != added || gotStanding != 0 {
					t.Error("the refused join wrote something")
				}
				return
			}
			if !isMember {
				t.Fatal("the join did not make operator-1 a member")
			}
			want := 0
			if tt.wantNotice {
				want = 1
			}
			if gotStanding != want {
				t.Errorf("standing audit rows written = %d, want %d", gotStanding, want)
			}
			notices, err := f.srv.store.ListAccountNotices(ctx, f.member.ID)
			if err != nil {
				t.Fatal(err)
			}
			told := 0
			for _, n := range notices {
				if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding && n.ChannelName == tt.channel && n.MemberName == f.op.Name {
					told++
				}
			}
			if told != want {
				t.Errorf("notices to member-1 = %d, want %d", told, want)
			}
		})
	}
}

// TestOwnAddOnStandingRoute is the add routes' side of issue #3220: after
// operator-1 makes nook public on standing, its own PUT or POST add on a
// Private-profile server is 409 operator_join_needs_confirmation and writes
// nothing; confirmed, it is written, announced to member-1 and audited. An
// add of member-2 is written unconfirmed and not announced, as before.
func TestOwnAddOnStandingRoute(t *testing.T) {
	tests := []struct {
		name     string
		self     bool
		put      bool
		confirm  bool
		wantCode int
	}{
		{"PUT self unconfirmed", true, true, false, http.StatusConflict},
		{"PUT self confirmed", true, true, true, http.StatusNoContent},
		{"POST self unconfirmed", true, false, false, http.StatusConflict},
		{"POST self confirmed", true, false, true, http.StatusCreated},
		{"PUT someone else", false, true, false, http.StatusNoContent},
		{"POST someone else", false, false, false, http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			f := confirmFixture(t, schema.ProfilePrivate)
			nook, err := f.srv.store.ChannelByName(ctx, "nook")
			if err != nil {
				t.Fatal(err)
			}
			if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", nook.ID), f.opTok, `{"visibility":"public"}`); rec.Code != http.StatusOK {
				t.Fatalf("make nook public = %d %s", rec.Code, rec.Body)
			}
			target := f.member2
			if tt.self {
				target = f.op
			}
			added := countAction(f.audit(t), store.AuditMemberAdded)
			standing := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding)
			var code int
			if tt.put {
				body := ""
				if tt.confirm {
					body = `{"confirm_operator_standing":true}`
				}
				code = f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", target.ID), f.opTok, body).Code
			} else {
				body := fmt.Sprintf(`{"id":%d}`, target.ID)
				if tt.confirm {
					body = fmt.Sprintf(`{"id":%d,"confirm_operator_standing":true}`, target.ID)
				}
				code = f.do(t, http.MethodPost, "/v1/channels/nook/members", f.opTok, body).Code
			}
			if code != tt.wantCode {
				t.Fatalf("status = %d, want %d", code, tt.wantCode)
			}
			isMember, err := f.srv.store.IsChannelMember(ctx, nook.ID, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			gotStanding := countAction(f.audit(t), schema.AuditActionChannelJoinedByOperatorStanding) - standing
			if code == http.StatusConflict {
				if isMember || countAction(f.audit(t), store.AuditMemberAdded) != added || gotStanding != 0 {
					t.Error("the refused add wrote something")
				}
				return
			}
			if !isMember {
				t.Fatal("the add wrote no membership")
			}
			want := 0
			if tt.self {
				want = 1
			}
			if gotStanding != want {
				t.Errorf("standing audit rows written = %d, want %d", gotStanding, want)
			}
			notices, err := f.srv.store.ListAccountNotices(ctx, f.member.ID)
			if err != nil {
				t.Fatal(err)
			}
			told := 0
			for _, n := range notices {
				if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding && n.ChannelName == "nook" {
					told++
				}
			}
			if told != want {
				t.Errorf("notices to member-1 = %d, want %d", told, want)
			}
		})
	}
}
