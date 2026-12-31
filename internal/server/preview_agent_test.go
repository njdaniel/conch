package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Preview of an agent (Permissions V2 B7a-3, issue #3252, D-B7-5): the
// agent block, the caller rules for an agent target, the five previewable
// reads as the agent gets them, and that previewing writes nothing of the
// agent's: no budget spent, no audit row naming it.

// agentPreviewWorld is a previewWorld whose bot has a manifest with the
// member-like grants, read and post in general, read in the private channel
// vault, and op2, a member of general, as its sponsor. op2 is not in vault, so the ceiling
// suspends the vault grant (sponsor_not_member).
type agentPreviewWorld struct {
	*previewWorld
	vault store.Channel
}

func newAgentPreviewWorld(t *testing.T, withhold schema.Permission, limits ...schema.RateLimit) *agentPreviewWorld {
	t.Helper()
	ctx := context.Background()
	w := &agentPreviewWorld{previewWorld: newPreviewWorld(t, schema.PresetGroup, withhold)}
	st := w.srv.store
	var err error
	if w.vault, err = st.CreateUnownedChannel(ctx, "system", "vault", schema.ChannelPrivate); err != nil {
		t.Fatal(err)
	}
	req := schema.PutAgentManifestRequestV1{
		DisplayName: "bot", Tier: schema.AgentTierC,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilityChannelsJoinPublic, schema.CapabilityDirectoryRead},
		Channels: []schema.ChannelGrant{
			{ChannelID: w.general.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}},
			{ChannelID: w.vault.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}},
		},
		RateLimits: limits,
	}
	if _, _, err := st.PutAgentManifest(ctx, "system", w.bot.ID, req); err != nil {
		t.Fatalf("PutAgentManifest: %v", err)
	}
	// op2 is in general by an ordinary add, so the general grant is within its ceiling.
	seatOrdinary(t, w.srv, w.general.ID, w.op2.ID)
	if _, err := st.SetAgentSponsor(ctx, "system", 0, w.bot.ID, w.op2.ID); err != nil {
		t.Fatalf("SetAgentSponsor: %v", err)
	}
	w.botTok = newAgentToken(t, w.srv, w.bot.ID)
	return w
}

func decodePreview(t *testing.T, rec *httptest.ResponseRecorder) schema.PreviewResponseV1 {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body.String())
	}
	var resp schema.PreviewResponseV1
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		t.Fatalf("decode preview: %v: %s", err, rec.Body.String())
	}
	if err := resp.Validate(); err != nil {
		t.Fatalf("the preview does not validate: %v", err)
	}
	return resp
}

// TestPreviewAgentBlock: the answer's agent block against a seeded manifest
// with a suspended grant and a sponsor. The suspended list is an owner's and
// the sponsor's, as on the manifest answers; another operator gets the rest.
func TestPreviewAgentBlock(t *testing.T) {
	w := newAgentPreviewWorld(t, "")
	ctx := context.Background()
	other, otherTok := newOperator(t, w.authFixture)
	suspended, err := w.srv.store.AgentSuspendedGrants(ctx, w.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	vaultSuspended := schema.SuspendedGrantV1{ChannelID: w.vault.ID, ChannelPermission: schema.ChannelPermissionRead, Reason: schema.SuspendedGrantSponsorNotMember}
	if !slices.Contains(suspended, vaultSuspended) {
		t.Fatalf("the seeded manifest's suspended grants = %+v, want the vault read among them", suspended)
	}
	for _, tc := range []struct {
		name          string
		token         string
		actor         store.Principal
		seesSuspended bool
	}{
		{"an owner", w.rootTok, w.root, true},
		{"the sponsor", w.op2Tok, w.op2, true},
		{"another operator", otherTok, other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := decodePreview(t, w.preview(t, "/v1/preview", tc.token, id(w.bot)))
			if resp.ID != w.bot.ID || resp.Kind != schema.PrincipalAgent || resp.Name != w.bot.Name || resp.Owner || resp.Simulation != "" {
				t.Errorf("standing = %+v, want the bot's", resp)
			}
			if resp.MayInvite || resp.VoiceAllowed {
				t.Errorf("may_invite %t voice_allowed %t, want false as whoami answers an agent", resp.MayInvite, resp.VoiceAllowed)
			}
			if len(resp.Permissions) != 0 {
				t.Errorf("permissions = %v, want [] for an agent with no grant", resp.Permissions)
			}
			a := resp.Agent
			if a == nil {
				t.Fatal("no agent block")
			}
			wantCaps := []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
				schema.CapabilityChannelsJoinPublic, schema.CapabilityDirectoryRead}
			if !a.Manifest || !slices.Equal(a.Capabilities, wantCaps) || len(a.Permissions) != 0 {
				t.Errorf("manifest %t capabilities %v permissions %v, want the stored manifest's", a.Manifest, a.Capabilities, a.Permissions)
			}
			if len(a.ChannelGrants) != 2 || a.ChannelGrants[0].ChannelID != w.general.ID || a.ChannelGrants[1].ChannelID != w.vault.ID || a.HiddenChannelGrants != 0 {
				t.Errorf("channel grants %+v hidden %d, want general and vault, none hidden (the caller holds manage_channels)", a.ChannelGrants, a.HiddenChannelGrants)
			}
			if a.Brakes.VoiceAllowed {
				t.Error("brakes.voice_allowed = true, want false for an agent")
			}
			if a.Sponsor == nil || a.Sponsor.PrincipalID != w.op2.ID || a.Sponsor.Name != w.op2.Name {
				t.Errorf("sponsor = %+v, want op2", a.Sponsor)
			}
			if tc.seesSuspended && !slices.Equal(a.Suspended, suspended) {
				t.Errorf("suspended = %+v, want %+v", a.Suspended, suspended)
			}
			if !tc.seesSuspended && a.Suspended != nil {
				t.Errorf("suspended = %+v, want none: a reason is a fact about the sponsor", a.Suspended)
			}
		})
	}
	// Every preview read is audited with the administrator as actor.
	var viewed int
	for _, e := range w.audit(t) {
		if e.Action == AuditPreviewViewed && e.Subject == "principal:"+id(w.bot) {
			viewed++
		}
		if e.Actor == "principal:"+id(w.bot) {
			t.Errorf("an audit row names the agent as actor: %+v", e)
		}
	}
	if viewed != 3 {
		t.Errorf("%d preview_viewed rows for the bot, want 3", viewed)
	}
}

// TestPreviewAgentBlockRedaction: channel grants name only the channels the
// caller may see, and the others are counted; a suspended entry in a hidden
// channel is left out. A preview's caller holds manage_channels and so sees
// every channel; the block is built here for actors who do not, so that the
// rule holds for any caller.
func TestPreviewAgentBlockRedaction(t *testing.T) {
	// Operators lack manage_channels, so op2, the sponsor, sees only its
	// own channels.
	w := newAgentPreviewWorld(t, schema.PermManageChannels)
	ctx := context.Background()
	ap, err := w.srv.store.AgentPreview(ctx, w.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		actor         store.Principal
		wantGrants    []int64
		wantHidden    int
		wantSuspended int
	}{
		{"an owner sees every channel", w.root, []int64{w.general.ID, w.vault.ID}, 0, 1},
		{"the sponsor without manage_channels", w.op2, []int64{w.general.ID}, 1, 0},
		{"a member", w.alice, []int64{w.general.ID}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block, err := w.srv.previewAgentBlock(ctx, tc.actor, w.bot, ap)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, g := range block.ChannelGrants {
				got = append(got, g.ChannelID)
			}
			if !slices.Equal(got, tc.wantGrants) || block.HiddenChannelGrants != tc.wantHidden {
				t.Errorf("grants %v hidden %d, want %v hidden %d", got, block.HiddenChannelGrants, tc.wantGrants, tc.wantHidden)
			}
			if len(block.Suspended) != tc.wantSuspended {
				t.Errorf("suspended = %+v, want %d entries", block.Suspended, tc.wantSuspended)
			}
			raw, err := json.Marshal(block)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.wantGrants) < 2 && strings.Contains(string(raw), fmt.Sprintf(`"channel_id":%d`, w.vault.ID)) {
				t.Errorf("the block names the hidden channel: %s", raw)
			}
		})
	}
}

// TestPreviewAgentCallerRules: who may preview an agent and who may not. The
// caller rule is preview's own; the agent's sponsor gains nothing from
// sponsoring it; a hidden or disabled agent is the uniform 404.
func TestPreviewAgentCallerRules(t *testing.T) {
	ok := answer{status: http.StatusOK}
	notFound := answer{http.StatusNotFound, "principal_not_found", ""}
	forbidden := answer{http.StatusForbidden, "forbidden", ""}
	for _, tc := range []struct {
		name     string
		withhold schema.Permission
		token    func(w *agentPreviewWorld) string
		target   func(w *agentPreviewWorld) store.Principal
		want     answer
	}{
		{"an owner", "", func(w *agentPreviewWorld) string { return w.rootTok }, func(w *agentPreviewWorld) store.Principal { return w.bot }, ok},
		{"an operator", "", func(w *agentPreviewWorld) string { return w.op2Tok }, func(w *agentPreviewWorld) store.Principal { return w.bot }, ok},
		{"a member", "", func(w *agentPreviewWorld) string { return w.aliceTok }, func(w *agentPreviewWorld) store.Principal { return w.bot }, forbidden},
		{"a guest", "", func(w *agentPreviewWorld) string { return w.guestTok }, func(w *agentPreviewWorld) store.Principal { return w.bot },
			answer{http.StatusForbidden, schema.ErrorCodeGuestNotAllowed, ""}},
		{"the agent itself", "", func(w *agentPreviewWorld) string { return w.botTok }, func(w *agentPreviewWorld) store.Principal { return w.bot }, forbidden},
		{"the sponsor without manage_members", schema.PermManageMembers, func(w *agentPreviewWorld) string { return w.op2Tok },
			func(w *agentPreviewWorld) store.Principal { return w.bot }, answer{http.StatusForbidden, schema.ErrorCodePermissionDenied, schema.PermManageMembers}},
		{"the sponsor without manage_channels", schema.PermManageChannels, func(w *agentPreviewWorld) string { return w.op2Tok },
			func(w *agentPreviewWorld) store.Principal { return w.bot }, answer{http.StatusForbidden, schema.ErrorCodePermissionDenied, schema.PermManageChannels}},
		{"a hidden agent", "", func(w *agentPreviewWorld) string { return w.rootTok }, func(w *agentPreviewWorld) store.Principal { return w.hiddenAgent }, notFound},
		{"a disabled agent", "", func(w *agentPreviewWorld) string { return w.rootTok }, func(w *agentPreviewWorld) store.Principal { return w.disabledAgent }, notFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newAgentPreviewWorld(t, tc.withhold)
			for _, path := range []string{"/v1/preview", "/v1/channels", "/v1/directory/channels", "/v1/directory/members", "/v1/channels/general/members"} {
				if got := answerOf(t, w.preview(t, path, tc.token(w), id(tc.target(w)))); got != tc.want {
					t.Errorf("%s: %+v, want %+v", path, got, tc.want)
				}
			}
		})
	}
}

// TestPreviewAIAdministratorOwnerOnly pins the owner-only rule: an agent
// whose manifest lists an operator permission is previewed by an owner, and
// a non-owner operator holding both of preview's permissions is refused on
// every previewable read.
func TestPreviewAIAdministratorOwnerOnly(t *testing.T) {
	d := newDoorFixture(t, schema.PermManageMembers)
	op, opTok := newOperator(t, d.authFixture)
	send := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(previewHeader, id(d.agent))
		rec := httptest.NewRecorder()
		d.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	for _, path := range []string{"/v1/preview", "/v1/channels", "/v1/directory/channels", "/v1/directory/members", "/v1/channels/general/members"} {
		rec := send(path, opTok)
		want := `{"code":"forbidden","message":"only an owner may preview an AI administrator"}` + "\n"
		if rec.Code != http.StatusForbidden || rec.Body.String() != want {
			t.Errorf("an operator previews the AI administrator on %s = %d %s, want 403 %s", path, rec.Code, rec.Body.String(), want)
		}
	}
	var denied bool
	for _, e := range d.audit(t) {
		if e.Action == "access_denied" && e.Actor == "principal:"+id(op) && strings.Contains(e.Detail, "preview_as="+id(d.agent)) {
			denied = true
		}
	}
	if !denied {
		t.Error("the refusal wrote no access_denied row naming the operator and the agent")
	}
	resp := decodePreview(t, send("/v1/preview", d.rootTok))
	if resp.Agent == nil || !slices.Equal(resp.Agent.Permissions, []schema.Permission{schema.PermManageMembers}) {
		t.Fatalf("the owner's preview = %+v, want the agent block listing manage_members", resp)
	}
	// The owner-sponsored administrator holds its grant where its grant is
	// authority, so permissions is what the permission check answers.
	if !slices.Equal(resp.Permissions, []schema.Permission{schema.PermManageMembers}) || resp.MayInvite {
		t.Errorf("permissions %v may_invite %t, want [manage_members] and false", resp.Permissions, resp.MayInvite)
	}
}

// TestPreviewAgentReads: each previewable read answers as the agent would be
// answered, byte for byte, with the member-like grants held and without
// them; every other route refuses the header.
func TestPreviewAgentReads(t *testing.T) {
	paths := []string{"/v1/channels", "/v1/directory/channels", "/v1/directory/members",
		"/v1/channels/general/members", "/v1/channels/vault/members", "/v1/directory/channels?scope=all"}
	for _, granted := range []bool{true, false} {
		t.Run(fmt.Sprintf("member-like grants %t", granted), func(t *testing.T) {
			w := newAgentPreviewWorld(t, "")
			if !granted {
				// Nor voice.join, which its sponsor, an operator, delegates
				// only beside a voice grant (issue #3247).
				setAgentManifest(t, w.srv, w.bot.ID, slices.DeleteFunc(withoutMemberLike(schema.Capabilities()),
					func(c schema.Capability) bool { return c == schema.CapabilityVoiceJoin }), w.general.ID)
			}
			for _, path := range paths {
				previewed := w.preview(t, path, w.rootTok, id(w.bot))
				own := w.preview(t, path, w.botTok, "")
				if previewed.Code != own.Code || previewed.Body.String() != own.Body.String() {
					t.Errorf("%s: previewed %d %s, the agent's own %d %s", path, previewed.Code, previewed.Body.String(), own.Code, own.Body.String())
				}
			}
		})
	}
	w := newAgentPreviewWorld(t, "")
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/whoami"},
		{http.MethodGet, "/v1/principals/" + id(w.bot) + "/manifest"},
		{http.MethodPost, "/v1/channels/general/messages"},
		{http.MethodPut, "/v1/principals/" + id(w.bot) + "/manifest"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+w.rootTok)
		req.Header.Set(previewHeader, id(w.bot))
		rec := httptest.NewRecorder()
		w.srv.Handler().ServeHTTP(rec, req)
		if got := answerOf(t, rec); got != (answer{http.StatusForbidden, schema.ErrorCodePreviewReadOnly, ""}) {
			t.Errorf("%s %s previewing the agent = %+v, want 403 preview_read_only", tc.method, tc.path, got)
		}
	}
}

// TestPreviewAgentWritesNothingOfTheAgent: previewing an agent spends none
// of its rate-limit budget, changes no table but the audit log, and every
// row it writes, a refusal of the agent's grant included, names the
// administrator.
func TestPreviewAgentWritesNothingOfTheAgent(t *testing.T) {
	// One directory read a minute: if a preview spent it, the agent's own
	// read after would be refused.
	w := newAgentPreviewWorld(t, "", schema.RateLimit{Capability: schema.CapabilityDirectoryRead, Max: 1, WindowSeconds: 60})
	before := dumpTables(t, w.srv)
	auditBefore := len(w.audit(t))
	for range 3 {
		for _, path := range []string{"/v1/preview", "/v1/channels", "/v1/directory/channels", "/v1/directory/channels?scope=all",
			"/v1/directory/members", "/v1/channels/general/members", "/v1/channels/vault/members"} {
			w.preview(t, path, w.rootTok, id(w.bot))
		}
	}
	after := dumpTables(t, w.srv)
	if !slices.Equal(before, after) {
		t.Errorf("previewing the agent changed the database outside the audit log:\n%s", diffDumps(before, after))
	}
	var refusals int
	for _, e := range w.audit(t)[auditBefore:] {
		if e.Actor != "principal:"+id(w.root) {
			t.Errorf("audit row %+v does not name the administrator as actor", e)
		}
		switch e.Action {
		case AuditPreviewViewed:
		case "access_denied":
			refusals++
			if !strings.Contains(e.Detail, "preview_as="+id(w.bot)) {
				t.Errorf("refusal row %+v does not name the agent as preview_as", e)
			}
		default:
			t.Errorf("previewing the agent wrote an audit row %q", e.Action)
		}
	}
	if refusals == 0 {
		t.Error("no refusal row: the vault and scope=all reads must be refused for the agent")
	}
	if rec := w.preview(t, "/v1/directory/members", w.botTok, ""); rec.Code != http.StatusOK {
		t.Errorf("the agent's own directory read after previews = %d %s: a preview spent its budget", rec.Code, rec.Body.String())
	}
}

// TestPreviewAgentOwnerOnlyOnTheBlockSnapshot: the owner-only rule is checked
// again on the snapshot the agent block is read from, so an agent that became
// an AI administrator after the target step is not shown to a non-owner. The
// handler is called after the swap, as the guard would, for an agent whose
// manifest already lists a permission, and for one whose stored manifest
// does not decode.
func TestPreviewAgentOwnerOnlyOnTheBlockSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt bool
	}{{"lists a permission", false}, {"does not decode", true}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDoorFixture(t, schema.PermManageMembers)
			op, _ := newOperator(t, d.authFixture)
			if tc.corrupt {
				d.grant(t, d.agent.ID)
				if _, err := d.db.Exec("UPDATE agent_manifests SET capabilities = 'not json' WHERE principal_id = ?", d.agent.ID); err != nil {
					t.Fatal(err)
				}
			}
			agent, err := d.srv.store.PrincipalByID(context.Background(), d.agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			call := func(actor store.Principal) *httptest.ResponseRecorder {
				ctx := withPreview(withCaller(context.Background(), agent), previewContext{Actor: actor, Target: agent})
				req := httptest.NewRequest(http.MethodGet, "/v1/preview", nil).WithContext(ctx)
				req.Pattern = "GET /v1/preview"
				rec := httptest.NewRecorder()
				d.srv.handlePreviewAgent(rec, req, previewContext{Actor: actor, Target: agent})
				return rec
			}
			rec := call(op)
			want := `{"code":"forbidden","message":"only an owner may preview an AI administrator"}` + "\n"
			if rec.Code != http.StatusForbidden || rec.Body.String() != want {
				t.Errorf("a non-owner = %d %s, want 403 %s", rec.Code, rec.Body.String(), want)
			}
			var denied, viewed bool
			for _, e := range d.audit(t) {
				if e.Action == "access_denied" && e.Actor == "principal:"+id(op) && strings.Contains(e.Detail, "preview_as="+id(agent)) {
					denied = true
				}
				if e.Action == AuditPreviewViewed && e.Actor == "principal:"+id(op) {
					viewed = true
				}
			}
			if !denied || viewed {
				t.Errorf("audit: refusal row %t, preview_viewed row %t; want a refusal and no view", denied, viewed)
			}
			if !tc.corrupt {
				if rec := call(d.root); rec.Code != http.StatusOK {
					t.Errorf("the owner = %d %s, want 200", rec.Code, rec.Body.String())
				}
			}
		})
	}
}
