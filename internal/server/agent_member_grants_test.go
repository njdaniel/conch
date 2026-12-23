package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The member-like agent grants at the server (Permissions V2 B5h, issue
// #3152): the six routes an agent uses for channels.create_owned,
// channels.join_public and directory.read, each refused without its grant
// and above its sponsor's ceiling, and none giving an agent moderation or
// reach beyond a member.

// memberGrantFixture is an authFixture with an operator sponsor and its
// agent, whose manifest the sponsor writes, holding messages.read and
// messages.post and the capabilities each test asks for.
type memberGrantFixture struct {
	*authFixture
	sponsor    store.Principal
	sponsorTok string
	agent      store.Principal
	agentTok   string
}

func newMemberGrantFixture(t *testing.T, caps ...schema.Capability) *memberGrantFixture {
	t.Helper()
	f := &memberGrantFixture{authFixture: newAuthFixture(t, AuthRequired)}
	f.sponsor, f.sponsorTok = newOperator(t, f.authFixture)
	f.agent, f.agentTok = f.newAgent(t, "helper", caps...)
	return f
}

// newAgent makes an agent f.sponsor sponsors, with a credential and a
// manifest f.sponsor writes.
func (f *memberGrantFixture) newAgent(t *testing.T, name string, caps ...schema.Capability) (store.Principal, string) {
	t.Helper()
	ctx := context.Background()
	a, err := f.srv.store.CreateAgentSponsoredAs(ctx, "system", name, f.sponsor.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := f.srv.store.CreateCredential(ctx, "system", a.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.putManifest(t, a.ID, caps...)
	return a, tok
}

func (f *memberGrantFixture) putManifest(t *testing.T, agentID int64, caps ...schema.Capability) {
	t.Helper()
	req := schema.PutAgentManifestRequestV1{DisplayName: "helper", Tier: schema.AgentTierA,
		Capabilities: append([]schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost}, caps...)}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", agentID), f.sponsorTok, string(body)); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("the sponsor's manifest = %d %s", rec.Code, rec.Body)
	}
}

// setCells is the owner's write of permission cells.
func (f *memberGrantFixture) setCells(t *testing.T, changes ...schema.PermissionChangeV1) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.srv.store.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutPermissions(ctx, auditPrincipal(f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func createChannelCells(on bool) []schema.PermissionChangeV1 {
	var out []schema.PermissionChangeV1
	for _, r := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
		for _, p := range []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels} {
			out = append(out, schema.PermissionChangeV1{Permission: p, Role: r, Granted: on})
		}
	}
	return out
}

// denied reports whether the trail holds an access_denied row of principalID
// naming capability and reason.
func (f *memberGrantFixture) denied(t *testing.T, principalID int64, capability schema.Capability, reason string) bool {
	t.Helper()
	for _, e := range f.audit(t) {
		if e.Action == "access_denied" && e.Actor == auditPrincipal(principalID) &&
			strings.Contains(e.Detail, "capability="+string(capability)) && strings.Contains(e.Detail, "reason="+reason) {
			return true
		}
	}
	return false
}

// deniedRows is principalID's access_denied details, for a failure message.
func (f *memberGrantFixture) deniedRows(t *testing.T, principalID int64) []string {
	t.Helper()
	var out []string
	for _, e := range f.audit(t) {
		if e.Action == "access_denied" && e.Actor == auditPrincipal(principalID) {
			out = append(out, e.Detail)
		}
	}
	return out
}

// createAs makes a channel as token, returning the answer.
func (f *memberGrantFixture) createAs(t *testing.T, token, name string, v schema.ChannelVisibility) (schema.ChannelV0, int, string) {
	t.Helper()
	rec := f.do(t, "POST", "/v1/channels", token, fmt.Sprintf(`{"name":%q,"visibility":%q}`, name, v))
	if rec.Code != http.StatusCreated {
		return schema.ChannelV0{}, rec.Code, rec.Body.String()
	}
	return decodeBody[schema.CreateChannelResponseV1](t, rec).Channel, rec.Code, ""
}

// TestMemberGrantRoutesWithoutTheGrant: an agent whose manifest lacks the
// route's capability is refused 403 forbidden before anything is looked up,
// audited capability_not_granted with the capability named.
func TestMemberGrantRoutesWithoutTheGrant(t *testing.T) {
	f := newMemberGrantFixture(t)
	tests := []struct {
		method, path, body string
		cap                schema.Capability
	}{
		{"POST", "/v1/channels", `{"name":"x","visibility":"public"}`, schema.CapabilityChannelsCreateOwned},
		{"PUT", fmt.Sprintf("/v1/channels/general/members/%d", f.alice.ID), "", schema.CapabilityChannelsCreateOwned},
		{"GET", "/v1/directory/channels", "", schema.CapabilityChannelsJoinPublic},
		{"POST", "/v1/channels/general/join", "", schema.CapabilityChannelsJoinPublic},
		{"POST", "/v1/channels/never-made/leave", "", schema.CapabilityChannelsJoinPublic},
		{"GET", "/v1/directory/members", "", schema.CapabilityDirectoryRead},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := f.do(t, tt.method, tt.path, f.agentTok, tt.body)
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
			if !f.denied(t, f.agent.ID, tt.cap, "capability_not_granted") {
				t.Errorf("no access_denied row naming %s", tt.cap)
			}
		})
	}
}

// TestAgentOwnedChannelOverREST: with channels.create_owned the agent makes a
// public or private channel, is its creator and not its manager, and reads
// and posts there; when its sponsor loses the permission both the creation
// and the post are refused, audited sponsor_ceiling.
func TestAgentOwnedChannelOverREST(t *testing.T) {
	for _, v := range []schema.ChannelVisibility{schema.ChannelPublic, schema.ChannelPrivate} {
		t.Run(string(v), func(t *testing.T) {
			f := newMemberGrantFixture(t, schema.CapabilityChannelsCreateOwned)
			ch, code, body := f.createAs(t, f.agentTok, "agent-room", v)
			if code != http.StatusCreated {
				t.Fatalf("create = %d %s", code, body)
			}
			if ch.Manages || ch.Visibility != v {
				t.Errorf("channel = %+v, want manages false and %s", ch, v)
			}
			post := func() int {
				return f.do(t, "POST", "/v2/channels/agent-room/messages", f.agentTok, `{"body":"hello"}`).Code
			}
			if got := post(); got != http.StatusCreated {
				t.Fatalf("the creator's post = %d", got)
			}
			if got := f.do(t, "GET", "/v2/channels/agent-room/messages", f.agentTok, "").Code; got != http.StatusOK {
				t.Fatalf("the creator's read = %d", got)
			}
			members := decodeBody[schema.ListChannelMembersResponseV1](t, f.do(t, "GET", "/v1/channels/agent-room/members", f.rootTok, ""))
			for _, m := range members.Members {
				if m.PrincipalID == f.agent.ID && ((m.CanDecide != nil && *m.CanDecide) || (m.Manages != nil && *m.Manages)) {
					t.Errorf("the creator's row = %+v, want can_decide and manages off", m)
				}
			}
			// No moderation: the class refuses its other manager routes.
			if rec := f.do(t, "DELETE", fmt.Sprintf("/v1/channels/agent-room/members/%d", f.agent.ID), f.agentTok, ""); rec.Code != http.StatusForbidden {
				t.Errorf("the creator removes a member = %d", rec.Code)
			}
			if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/agent-room/bans/%d", f.alice.ID), f.agentTok, ""); rec.Code != http.StatusForbidden {
				t.Errorf("the creator bans = %d", rec.Code)
			}

			f.setCells(t, createChannelCells(false)...)
			if got := post(); got != http.StatusForbidden {
				t.Errorf("post above the ceiling = %d, want 403", got)
			}
			if !f.denied(t, f.agent.ID, schema.CapabilityMessagesPost, schema.AccessDeniedReasonSponsorCeiling) {
				t.Errorf("the refused post was not audited sponsor_ceiling: %s", f.deniedRows(t, f.agent.ID))
			}
			if _, code, _ := f.createAs(t, f.agentTok, "agent-room-2", v); code != http.StatusForbidden {
				t.Errorf("create above the ceiling = %d, want 403", code)
			}
			if !f.denied(t, f.agent.ID, schema.CapabilityChannelsCreateOwned, schema.AccessDeniedReasonSponsorCeiling) {
				t.Error("the refused creation was not audited sponsor_ceiling")
			}
		})
	}
}

// TestAgentAddsSameSponsorAgentOverREST: in its own channel the agent adds an
// agent with its sponsor (204), and nobody else: a person and another
// sponsor's agent are the one 404, a channel it did not make 403, and a body
// asking for can_decide or manages 403.
func TestAgentAddsSameSponsorAgentOverREST(t *testing.T) {
	f := newMemberGrantFixture(t, schema.CapabilityChannelsCreateOwned)
	sibling, _ := f.newAgent(t, "sibling")
	if _, code, body := f.createAs(t, f.agentTok, "agent-room", schema.ChannelPrivate); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	if _, err := f.srv.store.AddChannelMember(context.Background(), "system", mustChannel(t, f.srv, "general").ID, f.agent.ID, 0); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		path   string
		body   string
		status int
		code   string
	}{
		{"same sponsor", fmt.Sprintf("/v1/channels/agent-room/members/%d", sibling.ID), "", http.StatusNoContent, ""},
		{"a person", fmt.Sprintf("/v1/channels/agent-room/members/%d", f.alice.ID), "", http.StatusNotFound, "principal_not_found"},
		{"another sponsor's agent", fmt.Sprintf("/v1/channels/agent-room/members/%d", f.bot.ID), "", http.StatusNotFound, "principal_not_found"},
		{"no such principal", "/v1/channels/agent-room/members/9999", "", http.StatusNotFound, "principal_not_found"},
		{"a channel it did not make", fmt.Sprintf("/v1/channels/general/members/%d", sibling.ID), "", http.StatusForbidden, "forbidden"},
		{"a channel that does not exist", fmt.Sprintf("/v1/channels/never-made/members/%d", sibling.ID), "", http.StatusNotFound, "channel_not_found"},
		{"asks for manages", fmt.Sprintf("/v1/channels/agent-room/members/%d", sibling.ID), `{"manages":true}`, http.StatusForbidden, "forbidden"},
		{"asks for can_decide", fmt.Sprintf("/v1/channels/agent-room/members/%d", sibling.ID), `{"can_decide":true}`, http.StatusForbidden, "forbidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, "PUT", tt.path, f.agentTok, tt.body)
			if tt.code == "" {
				if rec.Code != tt.status {
					t.Fatalf("= %d %s, want %d", rec.Code, rec.Body, tt.status)
				}
				return
			}
			assertErrorBody(t, rec, tt.status, tt.code)
		})
	}
	// A person is still never in the agent's channel.
	if in, _ := f.srv.store.IsChannelMember(context.Background(), mustChannel(t, f.srv, "agent-room").ID, f.alice.ID); in {
		t.Error("the agent added a person")
	}
}

func mustChannel(t *testing.T, srv *Server, name string) store.Channel {
	t.Helper()
	ch, err := srv.store.ChannelByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// TestAgentJoinsPublicChannelOverREST: with channels.join_public the agent
// joins a public channel (201), which gives it no read or post there; a
// private channel it is not in is the uniform 404; it leaves what it joined
// (204) and not what a person gave it (403); and a manager removes the
// self-joined agent but not one a person added.
func TestAgentJoinsPublicChannelOverREST(t *testing.T) {
	f := newMemberGrantFixture(t, schema.CapabilityChannelsJoinPublic)
	if _, code, body := f.createAs(t, f.aliceTok, "plaza", schema.ChannelPublic); code != http.StatusCreated {
		t.Fatalf("alice's channel = %d %s", code, body)
	}
	if _, code, body := f.createAs(t, f.aliceTok, "den", schema.ChannelPrivate); code != http.StatusCreated {
		t.Fatalf("alice's private channel = %d %s", code, body)
	}
	if rec := f.do(t, "POST", "/v1/channels/plaza/join", f.agentTok, ""); rec.Code != http.StatusCreated {
		t.Fatalf("join = %d %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.do(t, "GET", "/v2/channels/plaza/messages", f.agentTok, ""), http.StatusForbidden, "forbidden")
	assertErrorBody(t, f.do(t, "POST", "/v2/channels/plaza/messages", f.agentTok, `{"body":"hi"}`), http.StatusForbidden, "forbidden")
	assertErrorBody(t, f.do(t, "POST", "/v1/channels/den/join", f.agentTok, ""), http.StatusNotFound, "channel_not_found")
	assertErrorBody(t, f.do(t, "POST", "/v1/channels/never-made/join", f.agentTok, ""), http.StatusNotFound, "channel_not_found")

	listing := decodeBody[schema.ChannelDirectoryResponseV1](t, f.do(t, "GET", "/v1/directory/channels", f.agentTok, ""))
	var names []string
	for _, c := range listing.Channels {
		names = append(names, c.Name)
		if c.Members != nil || c.Managers != nil {
			t.Errorf("the agent's directory carries counts or managers: %+v", c)
		}
	}
	if !slices.Contains(names, "plaza") || slices.Contains(names, "den") {
		t.Errorf("the agent's channel directory = %v, want plaza and not den", names)
	}
	assertErrorBody(t, f.do(t, "GET", "/v1/directory/channels?scope=all", f.agentTok, ""), http.StatusForbidden, "forbidden")

	// A person's add stays the person's to undo.
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/general/members/%d", f.agent.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("root adds the agent = %d", rec.Code)
	}
	assertErrorBody(t, f.do(t, "POST", "/v1/channels/general/leave", f.agentTok, ""), http.StatusForbidden, "forbidden")
	if rec := f.do(t, "POST", "/v1/channels/plaza/leave", f.agentTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("leave = %d %s", rec.Code, rec.Body)
	}

	// alice manages plaza: she removes the agent that joined itself...
	if rec := f.do(t, "POST", "/v1/channels/plaza/join", f.agentTok, ""); rec.Code != http.StatusCreated {
		t.Fatalf("join again = %d", rec.Code)
	}
	if rec := f.do(t, "DELETE", fmt.Sprintf("/v1/channels/plaza/members/%d", f.agent.ID), f.aliceTok, ""); rec.Code != http.StatusNoContent {
		t.Errorf("the manager removes the self-joined agent = %d %s", rec.Code, rec.Body)
	}
	// ...and not one a person added.
	other, _ := f.newAgent(t, "placed")
	if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/plaza/members/%d", other.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("root adds the agent = %d", rec.Code)
	}
	assertErrorBody(t, f.do(t, "DELETE", fmt.Sprintf("/v1/channels/plaza/members/%d", other.ID), f.aliceTok, ""), http.StatusForbidden, "forbidden")
}

// TestAgentDirectoryOverREST: with directory.read the agent reads its
// sponsor's may-know view, never the operator fields, and, with the member
// cell of see_member_directory off, only the people its sponsor may know,
// though the sponsor itself, an operator, still sees everyone.
func TestAgentDirectoryOverREST(t *testing.T) {
	f := newMemberGrantFixture(t, schema.CapabilityDirectoryRead)
	ctx := context.Background()
	stranger, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "stranger")
	if err != nil {
		t.Fatal(err)
	}
	// The sponsor shares a channel with alice, and none with the stranger.
	if _, code, body := f.createAs(t, f.sponsorTok, "sponsor-room", schema.ChannelPublic); code != http.StatusCreated {
		t.Fatalf("the sponsor's channel = %d %s", code, body)
	}
	if rec := f.do(t, "POST", "/v1/channels/sponsor-room/join", f.aliceTok, ""); rec.Code != http.StatusCreated {
		t.Fatalf("alice joins = %d", rec.Code)
	}
	ids := func(token string) []int64 {
		t.Helper()
		page := decodeBody[schema.ServerMembersResponseV1](t, f.do(t, "GET", "/v1/directory/members?limit=200", token, ""))
		var out []int64
		for _, m := range page.Members {
			if token == f.agentTok && (m.Owner || m.VoiceAllowed != nil || m.MayInvite != nil || m.InvitedBy != nil) {
				t.Errorf("the agent sees operator fields of %d", m.ID)
			}
			out = append(out, m.ID)
		}
		return out
	}
	for _, cellOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("member cell %v", cellOn), func(t *testing.T) {
			f.setCells(t, schema.PermissionChangeV1{Permission: schema.PermSeeMemberDirectory, Role: schema.PermissionRoleMember, Granted: cellOn})
			want, err := f.srv.store.ListDirectory(ctx, store.DirectoryViewer{ID: f.sponsor.ID, SeeAll: cellOn}, 0, 200)
			if err != nil {
				t.Fatal(err)
			}
			var wantIDs []int64
			for _, m := range want.Members {
				wantIDs = append(wantIDs, m.ID)
			}
			got := ids(f.agentTok)
			if !slices.Equal(got, wantIDs) {
				t.Errorf("the agent's directory = %v, want its sponsor's may-know view %v", got, wantIDs)
			}
			if !slices.Contains(ids(f.sponsorTok), stranger.ID) {
				t.Error("the operator sponsor does not see the stranger")
			}
			if !cellOn && slices.Contains(got, stranger.ID) {
				t.Error("the agent sees someone its sponsor may not know")
			}
		})
	}
}

// putCellsREST is the owner's write of permission cells through PUT
// /v1/permissions, so the server's after-write work runs (permissionsWritten).
func (f *memberGrantFixture) putCellsREST(t *testing.T, changes ...schema.PermissionChangeV1) {
	t.Helper()
	doc, err := f.srv.store.Permissions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, "PUT", "/v1/permissions", f.rootTok, string(body)); rec.Code != http.StatusOK {
		t.Fatalf("put permissions = %d %s", rec.Code, rec.Body)
	}
}

// createCellsFor is both roles' cells of one create permission.
func createCellsFor(p schema.Permission, on bool) []schema.PermissionChangeV1 {
	return []schema.PermissionChangeV1{
		{Permission: p, Role: schema.PermissionRoleMember, Granted: on},
		{Permission: p, Role: schema.PermissionRoleOperator, Granted: on},
	}
}

// TestOwnedChannelSocketsCloseWhenTheGrantEnds: the creator's open sockets
// on its own channel close, with a policy violation, as soon as its
// implicit grant there ends without a write of its own: the owner turns
// the channel's create cell off (PUT /v1/permissions), or an operator
// switches the channel to a visibility its sponsor may not create. A
// socket whose grant stands stays open.
func TestOwnedChannelSocketsCloseWhenTheGrantEnds(t *testing.T) {
	tests := []struct {
		name string
		// before runs before the sockets open; end ends the grant.
		before func(t *testing.T, f *memberGrantFixture, ch schema.ChannelV0)
		end    func(t *testing.T, f *memberGrantFixture, ch schema.ChannelV0)
	}{
		{"create cell turned off", nil, func(t *testing.T, f *memberGrantFixture, _ schema.ChannelV0) {
			f.putCellsREST(t, createCellsFor(schema.PermCreatePrivateChannels, false)...)
		}},
		{"visibility switched", func(t *testing.T, f *memberGrantFixture, _ schema.ChannelV0) {
			f.putCellsREST(t, createCellsFor(schema.PermCreatePublicChannels, false)...)
		}, func(t *testing.T, f *memberGrantFixture, ch schema.ChannelV0) {
			if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/%d/settings", ch.ID), f.rootTok, `{"visibility":"public"}`); rec.Code != http.StatusOK {
				t.Fatalf("switch to public = %d %s", rec.Code, rec.Body)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newMemberGrantFixture(t, schema.CapabilityChannelsCreateOwned)
			ch, code, body := f.createAs(t, f.agentTok, "agent-room", schema.ChannelPrivate)
			if code != http.StatusCreated {
				t.Fatalf("create = %d %s", code, body)
			}
			// A channel the agent holds an explicit grant in, whose
			// ceiling the change does not touch.
			if _, code, body := f.createAs(t, f.sponsorTok, "kept", schema.ChannelPublic); code != http.StatusCreated {
				t.Fatalf("the sponsor's channel = %d %s", code, body)
			}
			kept := mustChannel(t, f.srv, "kept")
			if rec := f.do(t, "PUT", fmt.Sprintf("/v1/channels/kept/members/%d", f.agent.ID), f.sponsorTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("seat the agent = %d %s", rec.Code, rec.Body)
			}
			req := schema.PutAgentManifestRequestV1{DisplayName: "helper", Tier: schema.AgentTierA,
				Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost, schema.CapabilityChannelsCreateOwned},
				Channels:     []schema.ChannelGrant{{ChannelID: kept.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}}}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.agent.ID), f.sponsorTok, string(raw)); rec.Code != http.StatusOK {
				t.Fatalf("the sponsor's manifest = %d %s", rec.Code, rec.Body)
			}
			if tt.before != nil {
				tt.before(t, f, ch)
			}

			base := wsTestServer(t, f.srv)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			closed := func(path string) <-chan error {
				conn := dialAs(t, ctx, base, path, f.agentTok)
				done := make(chan error, 1)
				go func() {
					for {
						if _, _, err := conn.Read(ctx); err != nil {
							done <- err
							return
						}
					}
				}()
				return done
			}
			own := map[string]<-chan error{
				"v1": closed("/v1/ws?channel=agent-room"),
				"v2": closed("/v2/ws?channel=agent-room"),
			}
			other := closed("/v1/ws?channel=kept")

			// Neither default path can make the private channel public: both
			// refuse it before setDefaultChannelTx would (issue #987), so
			// the socket stays as it was; the handlers re-check the creator
			// after any change all the same.
			assertErrorBody(t, f.do(t, "PUT", fmt.Sprintf("/v1/channels/%d/settings", ch.ID), f.rootTok, `{"default":true}`),
				http.StatusConflict, schema.ErrorCodeChannelSettingsConflict)
			assertErrorBody(t, f.do(t, "PUT", "/v1/join/settings", f.rootTok, `{"open_channels":["agent-room"]}`),
				http.StatusConflict, schema.ErrorCodeChannelSettingsConflict)
			tt.end(t, f, ch)
			for name, done := range own {
				select {
				case err := <-done:
					if got := websocket.CloseStatus(err); got != websocket.StatusPolicyViolation {
						t.Errorf("the %s socket closed with %v (%v), want a policy violation", name, got, err)
					}
				case <-time.After(5 * time.Second):
					t.Errorf("the %s socket on the agent's channel stayed open after its grant ended", name)
				}
			}
			select {
			case err := <-other:
				t.Errorf("the socket on the channel with an explicit grant closed: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}
