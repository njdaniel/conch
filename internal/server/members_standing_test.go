package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestOperatorStandingJoinNotice is issue #3158 end to end over REST: in
// nook, a private channel alice made and manages, opal (an operator holding
// manage_channels) adds herself by PUT and dave by POST, and the AI-admin
// door adds erin. Each add answers as before and writes the membership as
// before; alice, the manager, reads one notice per add on her own sign-in;
// carol, a plain member of nook, reads none and cannot read the audit log.
func TestOperatorStandingJoinNotice(t *testing.T) {
	d := newDoorFixture(t, schema.PermManageChannels)
	ctx := context.Background()
	mk := func(name string) (store.Principal, string) {
		p, err := d.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := d.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	opal, _ := mk("opal")
	if _, err := d.srv.store.SetRole(ctx, fmt.Sprintf("principal:%d", d.root.ID), d.root.ID, opal.ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	// A promotion ends the member's sign-ins; opal gets one as an operator.
	_, opalTok, err := d.srv.store.CreateCredential(ctx, "system", opal.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	carol, carolTok := mk("carol")
	dave, _ := mk("dave")
	erin, _ := mk("erin")
	// Notices are read on a sign-in of the reader's own.
	legacyExec(t, d.srv, "UPDATE credentials SET self_made = 1, issued_by = principal_id WHERE principal_id IN (?, ?)", d.alice.ID, carol.ID)

	var nook store.Channel
	if rec := d.do(t, http.MethodPost, "/v1/channels", d.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	nook, err = d.srv.store.ChannelByName(ctx, "nook")
	if err != nil {
		t.Fatal(err)
	}
	if rec := d.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", carol.ID), d.aliceTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("alice adds carol = %d %s", rec.Code, rec.Body)
	}

	// The adds answer exactly as before.
	if rec := d.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", opal.ID), opalTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("opal adds herself = %d %s", rec.Code, rec.Body)
	}
	rec := d.do(t, http.MethodPost, "/v1/channels/nook/members", opalTok, fmt.Sprintf(`{"id":%d}`, dave.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("opal adds dave = %d %s", rec.Code, rec.Body)
	}
	if doc := decodeBody[schema.ChannelMemberV1](t, rec); (doc.CanDecide != nil && *doc.CanDecide) || doc.PrincipalID != dave.ID {
		t.Errorf("opal's add of dave = %+v, want dave without the right to decide", doc)
	}
	rec = d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionAddChannelMember,
		&schema.AdminTargetV1{Kind: schema.AdminTargetChannel, ID: nook.ID}, fmt.Sprintf(`{"principal_id":%d}`, erin.ID), ""))
	if res := decodeBody[schema.AdminActionResultV1](t, rec); rec.Code != http.StatusOK || res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusCreated {
		t.Fatalf("the door's add of erin = %d %+v", rec.Code, res)
	}
	for _, m := range []struct {
		p         store.Principal
		canDecide bool
	}{{opal, true}, {dave, false}, {erin, false}} {
		if ok, err := d.srv.store.CanDecideApprovals(ctx, nook.ID, m.p.ID); err != nil || ok != m.canDecide {
			t.Errorf("%s can_decide = %t (%v), want %t", m.p.Name, ok, err, m.canDecide)
		}
		if ok, err := d.srv.store.ManagesChannel(ctx, nook.ID, m.p.ID); err != nil || ok {
			t.Errorf("%s manages = %t (%v), want false", m.p.Name, ok, err)
		}
	}

	notices := func(tok string) []schema.AccountNoticeV1 {
		t.Helper()
		rec := d.do(t, http.MethodGet, "/v1/notices/mine", tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("notices = %d %s", rec.Code, rec.Body)
		}
		var out []schema.AccountNoticeV1
		for _, n := range decodeBody[schema.ListAccountNoticesResponseV1](t, rec).Notices {
			if err := n.Validate(); err != nil {
				t.Errorf("notice %+v: %v", n, err)
			}
			if n.Kind == schema.AccountNoticeKindOperatorJoinedByStanding {
				out = append(out, n)
			}
		}
		return out
	}
	got := map[string]bool{}
	for _, n := range notices(d.aliceTok) {
		got[fmt.Sprintf("%s %s %s %s", n.ByName, n.ChannelName, n.MemberName, n.IssuerName)] = true
	}
	// The door's agent acts with a credential the host made: no issuer.
	for _, want := range []string{"opal nook opal ", "opal nook dave ", "helper nook erin "} {
		if !got[want] {
			t.Errorf("alice's notices %v lack %q", got, want)
		}
	}
	if len(got) != 3 {
		t.Errorf("alice's notices = %v, want three", got)
	}
	if n := notices(carolTok); len(n) != 0 {
		t.Errorf("carol, a plain member, reads %+v, want no standing notice", n)
	}
	if rec := d.do(t, http.MethodGet, "/v1/audit", carolTok, ""); rec.Code == http.StatusOK ||
		strings.Contains(rec.Body.String(), schema.AuditActionChannelJoinedByOperatorStanding) {
		t.Errorf("carol reads the audit log: %d %s", rec.Code, rec.Body)
	}
	// The owner reads the rows: one per add, the door's included.
	rec = d.do(t, http.MethodGet, "/v1/audit", d.rootTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("root's audit = %d %s", rec.Code, rec.Body)
	}
	if n := strings.Count(rec.Body.String(), `"`+schema.AuditActionChannelJoinedByOperatorStanding+`"`); n != 3 {
		var pretty json.RawMessage = rec.Body.Bytes()
		t.Errorf("root's audit holds %d standing rows, want 3: %s", n, pretty)
	}
}
