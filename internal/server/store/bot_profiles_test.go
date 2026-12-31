package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Bot profile store (issue #2925, server-chatbots.md §2.1, §2.2(5)).

var botT0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// botPersona is a persona no audit row may ever hold.
const botPersona = "Answers questions about the lighthouse rota."

// botWorld is a store with an agent (bot) and its credential, a person, and
// a channel both are in, the agent with a manifest the server bot rules
// admit.
type botWorld struct {
	s       *Store
	bot     Principal
	botCred int64
	person  Principal
	channel Channel
}

func newBotWorld(t *testing.T) *botWorld {
	t.Helper()
	ctx := context.Background()
	w := &botWorld{s: openTestStore(t)}
	var err error
	if w.bot, err = w.s.CreatePrincipal(ctx, PrincipalAgent, "helper"); err != nil {
		t.Fatal(err)
	}
	if w.person, err = w.s.CreatePrincipal(ctx, PrincipalHuman, "pat"); err != nil {
		t.Fatal(err)
	}
	c, _, err := w.s.CreateCredential(ctx, "system", w.bot.ID, "bot", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.botCred = c.ID
	if w.channel, err = w.s.CreateChannel(ctx, "harbour"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Principal{w.bot, w.person} {
		if _, err := w.s.AddChannelMember(ctx, "system", w.channel.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := w.s.PutAgentManifest(ctx, "system", w.bot.ID, botManifestRequest(w.channel.ID)); err != nil {
		t.Fatal(err)
	}
	return w
}

// sponsored gives the bot an owner for its sponsor, as every bot of a running
// server has one, so what its manifest grants is within the ceiling: the
// frame gate reads it so (issue #3417), and an agent no one sponsors holds
// nothing. The move ended the bot's credential (issue #3416); it gets
// another.
func (w *botWorld) sponsored(t *testing.T) *botWorld {
	t.Helper()
	ctx := context.Background()
	owner := seedSponsorOwner(t, w.s)
	if _, err := w.s.SetAgentSponsor(ctx, "system", 0, w.bot.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	c, _, err := w.s.CreateCredential(ctx, "system", w.bot.ID, "bot, sponsored", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.botCred = c.ID
	return w
}

// botManifestRequest is a manifest the server bot rules admit: every allowed
// capability, read and post in the channels, and each write capability
// limited to its cap per minute.
func botManifestRequest(channelIDs ...int64) schema.PutAgentManifestRequestV1 {
	req := schema.PutAgentManifestRequestV1{
		DisplayName: "helper",
		Tier:        schema.AgentTierC,
		Capabilities: []schema.Capability{
			schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilitySessionsManage, schema.CapabilityRunsManage,
		},
		RateLimits: []schema.RateLimit{
			{Capability: schema.CapabilityMessagesPost, Max: 20, WindowSeconds: 60},
			{Capability: schema.CapabilityRunsManage, Max: 120, WindowSeconds: 60},
			{Capability: schema.CapabilitySessionsManage, Max: 30, WindowSeconds: 60},
		},
	}
	for _, id := range channelIDs {
		req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: id,
			Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}})
	}
	return req
}

func botProfileRequest() schema.PutBotProfileRequestV1 {
	return schema.PutBotProfileRequestV1{
		Enabled:          true,
		Persona:          botPersona,
		ProviderAdapter:  schema.BotAdapterOllama,
		ProviderEndpoint: "HTTP://127.0.0.1:11434",
		ProviderLocality: schema.BotLocalitySelfHosted,
		Model:            "llama3.1:8b",
	}
}

func (w *botWorld) put(t *testing.T, req schema.PutBotProfileRequestV1) BotProfileWrite {
	t.Helper()
	res, err := w.s.PutBotProfile(context.Background(), "system", w.bot.ID, req, botT0)
	if err != nil {
		t.Fatalf("PutBotProfile: %v", err)
	}
	return res
}

func (w *botWorld) audit(t *testing.T) []AuditEvent {
	t.Helper()
	events, err := w.s.ListAuditEvents(context.Background(), 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestCheckBotManifestPolicy(t *testing.T) {
	ok := botManifestRequest(1)
	with := func(edit func(*schema.PutAgentManifestRequestV1)) schema.PutAgentManifestRequestV1 {
		r := botManifestRequest(1)
		edit(&r)
		return r
	}
	limit := func(r *schema.PutAgentManifestRequestV1, c schema.Capability, maxUses, window int) {
		for i := range r.RateLimits {
			if r.RateLimits[i].Capability == c {
				r.RateLimits[i].Max, r.RateLimits[i].WindowSeconds = maxUses, window
			}
		}
	}
	drop := func(r *schema.PutAgentManifestRequestV1, c schema.Capability) {
		var kept []schema.RateLimit
		for _, l := range r.RateLimits {
			if l.Capability != c {
				kept = append(kept, l)
			}
		}
		r.RateLimits = kept
	}
	tests := []struct {
		name string
		req  schema.PutAgentManifestRequestV1
		// want is a fragment of the refusal's reason; "" admits.
		want string
	}{
		{"the full allowance", ok, ""},
		{"nothing at all", schema.PutAgentManifestRequestV1{}, ""},
		{"read only needs no limit", schema.PutAgentManifestRequestV1{Capabilities: []schema.Capability{schema.CapabilityMessagesRead}}, ""},
		{"tighter limits", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilityMessagesPost, 1, 60) }), ""},
		{"admin.act", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityAdminAct)
		}), "admin.act"},
		{"files.upload", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityFilesUpload)
		}), "files.upload"},
		{"approvals.await", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityApprovalsAwait)
		}), "approvals.await"},
		{"approvals.request before phase 3", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityApprovalsRequest)
			r.RateLimits = append(r.RateLimits, schema.RateLimit{Capability: schema.CapabilityApprovalsRequest, Max: 5, WindowSeconds: 60})
		}), "approvals.request"},
		{"approvals.check before phase 3", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityApprovalsCheck)
		}), "approvals.check"},
		{"catalog permissions", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Permissions = []schema.Permission{schema.PermManageMembers}
		}), "operator permissions"},
		{"post_net", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionPostNet)
		}), "post_net"},
		{"whisper_agent", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionWhisperAgent)
		}), "whisper_agent"},
		{"attach", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionAttach)
		}), "attach"},
		{"whisper is allowed", with(func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionWhisper)
		}), ""},
		{"16 channel grants", botManifestRequest(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16), ""},
		{"17 channel grants", botManifestRequest(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17), "at most 16"},
		{"loosened limit", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilityMessagesPost, 21, 60) }), "at most 20"},
		{"loosened runs limit", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilityRunsManage, 121, 60) }), "at most 120"},
		{"loosened sessions limit", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilitySessionsManage, 31, 60) }), "at most 30"},
		{"dropped limit", with(func(r *schema.PutAgentManifestRequestV1) { drop(r, schema.CapabilityMessagesPost) }), "needs a rate limit"},
		{"dropped sessions limit", with(func(r *schema.PutAgentManifestRequestV1) { drop(r, schema.CapabilitySessionsManage) }), "needs a rate limit"},
		{"1 s window", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilityMessagesPost, 1, 1) }), "must be 60 seconds"},
		{"3600 s window", with(func(r *schema.PutAgentManifestRequestV1) { limit(r, schema.CapabilityRunsManage, 120, 3600) }), "must be 60 seconds"},
		{"a replacement without limits", with(func(r *schema.PutAgentManifestRequestV1) { r.RateLimits = nil }), "needs a rate limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckBotManifestPolicy(tt.req.Capabilities, tt.req.Channels, tt.req.RateLimits, tt.req.Permissions, tt.req.Admin)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			var policy *BotManifestPolicyError
			if !errors.As(err, &policy) || !strings.Contains(policy.Reason, tt.want) {
				t.Fatalf("got %v, want a policy refusal naming %q", err, tt.want)
			}
		})
	}
}

// PutBotProfile derives provider_id, counts revisions on every write and
// disclosure versions on a disclosed change, keeps created_at, and audits
// field names only.
func TestPutBotProfileRevisionsAndAudit(t *testing.T) {
	w := newBotWorld(t)
	created := w.put(t, botProfileRequest())
	p := created.Profile
	if !created.Created || p.Revision != 1 || p.DisclosureVersion != 1 {
		t.Fatalf("created = %+v", created)
	}
	if p.ProviderEndpoint != "http://127.0.0.1:11434/" {
		t.Errorf("endpoint %q is not normalized", p.ProviderEndpoint)
	}
	if want := schema.BotProviderID(schema.BotAdapterOllama, schema.BotLocalitySelfHosted, p.ProviderEndpoint); p.ProviderID != want {
		t.Errorf("provider_id %q, want %q", p.ProviderID, want)
	}

	steps := []struct {
		name        string
		edit        func(*schema.PutBotProfileRequestV1)
		changed     string
		revision    int64
		disclosures int64
	}{
		{"the same profile again", func(*schema.PutBotProfileRequestV1) {}, "", 2, 1},
		{"trigger is not disclosed", func(r *schema.PutBotProfileRequestV1) { r.Trigger = schema.BotTriggerAll }, "trigger", 3, 1},
		{"context is not disclosed", func(r *schema.PutBotProfileRequestV1) { n := 5; r.ContextMessages = &n }, "context_messages", 4, 1},
		{"the model is disclosed", func(r *schema.PutBotProfileRequestV1) { r.Model = "qwen" }, "model", 5, 2},
		{"the persona is disclosed", func(r *schema.PutBotProfileRequestV1) { r.Persona = "Other." }, "persona", 6, 3},
		{"the endpoint is disclosed", func(r *schema.PutBotProfileRequestV1) { r.ProviderEndpoint = "http://10.0.0.2:11434/" }, "provider_endpoint", 7, 4},
		{"hosted with retention", func(r *schema.PutBotProfileRequestV1) {
			r.ProviderEndpoint, r.ProviderLocality, r.ProviderRetention = "https://api.example.com/", schema.BotLocalityHosted, "30 days"
		}, "provider_endpoint,provider_locality,provider_retention", 8, 5},
		{"enabled is not disclosed", func(r *schema.PutBotProfileRequestV1) { r.Enabled = false }, "enabled", 9, 5},
	}
	req := botProfileRequest()
	for _, st := range steps {
		st.edit(&req)
		res := w.put(t, req)
		if res.Created {
			t.Fatalf("%s: a replacement reported created", st.name)
		}
		if got := strings.Join(res.Changed, ","); got != st.changed {
			t.Errorf("%s: changed %q, want %q", st.name, got, st.changed)
		}
		if res.Profile.Revision != st.revision || res.Profile.DisclosureVersion != st.disclosures {
			t.Errorf("%s: revision %d disclosure %d, want %d %d", st.name, res.Profile.Revision, res.Profile.DisclosureVersion, st.revision, st.disclosures)
		}
		if !res.Profile.CreatedAt.Time().Equal(p.CreatedAt.Time()) || !res.Profile.UpdatedAt.Time().After(p.CreatedAt.Time()) {
			t.Errorf("%s: created %v updated %v", st.name, res.Profile.CreatedAt, res.Profile.UpdatedAt)
		}
		if res.Profile.ProviderID != schema.BotProviderID(res.Profile.ProviderAdapter, res.Profile.ProviderLocality, res.Profile.ProviderEndpoint) {
			t.Errorf("%s: provider_id not rederived", st.name)
		}
	}
	got, err := w.s.BotProfile(context.Background(), w.bot.ID)
	if err != nil || got.Revision != 9 || got.Enabled {
		t.Fatalf("stored %+v, %v", got, err)
	}

	var created1, replaced, disabled int
	for _, e := range w.audit(t) {
		if strings.Contains(e.Detail, botPersona) || strings.Contains(e.Detail, "Other.") || strings.Contains(e.Detail, "30 days") {
			t.Errorf("audit row %s carries disclosed text: %q", e.Action, e.Detail)
		}
		switch e.Action {
		case schema.AuditActionBotProfileCreated:
			created1++
			if !strings.Contains(e.Detail, "fields=enabled,persona,") || e.Subject != principalActor(w.bot.ID) {
				t.Errorf("created row %+v", e)
			}
		case schema.AuditActionBotProfileReplaced:
			replaced++
		case schema.AuditActionBotProfileDisabled:
			disabled++
		}
	}
	if created1 != 1 || replaced != len(steps) || disabled != 1 {
		t.Errorf("audit rows created %d replaced %d disabled %d", created1, replaced, disabled)
	}
}

func TestPutBotProfileRefusals(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	tests := []struct {
		name   string
		actor  string
		target int64
		want   error
	}{
		{"a person is no bot", "system", w.person.ID, ErrPrincipalNotAgent},
		{"an unknown principal", "system", 9999, ErrPrincipalNotFound},
		{"an agent never writes one", principalActor(w.bot.ID), w.bot.ID, ErrManifestActorNotHuman},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := w.s.PutBotProfile(ctx, tt.actor, tt.target, botProfileRequest(), botT0); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
	t.Run("a member without manage_members", func(t *testing.T) {
		_, err := w.s.PutBotProfile(ctx, principalActor(w.person.ID), w.bot.ID, botProfileRequest(), botT0)
		if !errors.Is(err, ErrPermissionDenied) {
			t.Fatalf("got %v, want a permission refusal", err)
		}
	})
	if st, err := w.s.BotStatus(ctx, w.bot.ID); err != nil || st.Profiled {
		t.Fatalf("a refused write left status %+v, %v", st, err)
	}
}

// A profile is disabled, never deleted: the table refuses a DELETE.
func TestBotProfileCannotBeDeleted(t *testing.T) {
	w := newBotWorld(t)
	w.put(t, botProfileRequest())
	if _, err := w.s.db.Exec("DELETE FROM bot_profiles WHERE principal_id = ?", w.bot.ID); err == nil {
		t.Fatal("a bot profile was deleted")
	}
	if st, err := w.s.BotStatus(context.Background(), w.bot.ID); err != nil || !st.Profiled {
		t.Fatalf("status %+v, %v", st, err)
	}
}

// Joint validation in both orders, in the store: the profile against the
// manifest, and the manifest of a profiled bot against the rules. A refusal
// writes nothing.
func TestBotManifestPolicyBothOrdersInTheStore(t *testing.T) {
	ctx := context.Background()
	loose := func(w *botWorld) schema.PutAgentManifestRequestV1 {
		r := botManifestRequest(w.channel.ID)
		r.RateLimits[0].Max = 21
		return r
	}
	t.Run("profile after a loose manifest", func(t *testing.T) {
		w := newBotWorld(t)
		if _, _, err := w.s.PutAgentManifest(ctx, "system", w.bot.ID, loose(w)); err != nil {
			t.Fatal(err)
		}
		_, err := w.s.PutBotProfile(ctx, "system", w.bot.ID, botProfileRequest(), botT0)
		var policy *BotManifestPolicyError
		if !errors.As(err, &policy) {
			t.Fatalf("got %v, want a policy refusal", err)
		}
		if st, _ := w.s.BotStatus(ctx, w.bot.ID); st.Profiled {
			t.Fatal("the refused profile was stored")
		}
	})
	t.Run("loose manifest after a profile", func(t *testing.T) {
		w := newBotWorld(t)
		w.put(t, botProfileRequest())
		_, _, err := w.s.PutAgentManifest(ctx, "system", w.bot.ID, loose(w))
		var policy *BotManifestPolicyError
		if !errors.As(err, &policy) {
			t.Fatalf("got %v, want a policy refusal", err)
		}
		m, err := w.s.AgentManifestByPrincipal(ctx, w.bot.ID)
		if err != nil || m.RateLimits[0].Max != 20 {
			t.Fatalf("the stored manifest changed: %+v, %v", m.RateLimits, err)
		}
	})
	t.Run("an agent without a profile is unaffected", func(t *testing.T) {
		w := newBotWorld(t)
		if _, _, err := w.s.PutAgentManifest(ctx, "system", w.bot.ID, loose(w)); err != nil {
			t.Fatalf("an unprofiled agent's manifest was refused: %v", err)
		}
	})
}

// A hook never posts as a profiled bot: the insert transaction refuses it,
// whatever the route decided before (the second check of design §2.2(1)).
// A post the bot makes with its own credential is not a hook's and is not
// refused here: deny-all is the route's.
func TestHookInsertRefusesAProfiledBot(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	if _, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.bot.ID, "before", nil, PostingWebhook); err != nil {
		t.Fatalf("a hook post before the profile: %v", err)
	}
	w.put(t, botProfileRequest())
	before, err := w.s.CountMessages(ctx, w.channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.bot.ID, "after", nil, PostingWebhook); !errors.Is(err, ErrHookBotProfiled) {
		t.Fatalf("hook post as a profiled bot: %v, want ErrHookBotProfiled", err)
	}
	if after, _ := w.s.CountMessages(ctx, w.channel.ID); after != before {
		t.Fatalf("messages %d -> %d: the refused post was stored", before, after)
	}
	if _, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "a person's hook", nil, PostingWebhook); err != nil {
		t.Fatalf("a person's hook post: %v", err)
	}
}

// A profiled bot's session fields are the server's, whatever the caller
// said; a disabled bot gets no session; an unprofiled agent keeps its own.
func TestCreateSessionForABot(t *testing.T) {
	asked := SessionParams{Client: "evil\u202e", Runtime: "my-runtime", Model: "my-model", Host: "my-laptop.local"}
	tests := []struct {
		name    string
		profile *schema.PutBotProfileRequestV1
		want    Session
		err     error
	}{
		{"no profile", nil, Session{Client: asked.Client, Runtime: asked.Runtime, Model: asked.Model, Host: asked.Host}, nil},
		{"enabled", func() *schema.PutBotProfileRequestV1 { r := botProfileRequest(); return &r }(),
			Session{Client: BotSessionClient, Runtime: string(schema.BotAdapterOllama), Model: "llama3.1:8b"}, nil},
		{"disabled", func() *schema.PutBotProfileRequestV1 { r := botProfileRequest(); r.Enabled = false; return &r }(), Session{}, ErrBotDisabled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newBotWorld(t)
			if tt.profile != nil {
				w.put(t, *tt.profile)
			}
			p := asked
			p.PrincipalID, p.CredentialID = w.bot.ID, w.botCred
			sess, err := w.s.CreateSession(context.Background(), principalActor(w.bot.ID), p, botT0)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err %v, want %v", err, tt.err)
			}
			if err != nil {
				return
			}
			if sess.Client != tt.want.Client || sess.Runtime != tt.want.Runtime || sess.Model != tt.want.Model || sess.Host != tt.want.Host {
				t.Fatalf("session %q %q %q %q, want %q %q %q %q", sess.Client, sess.Runtime, sess.Model, sess.Host,
					tt.want.Client, tt.want.Runtime, tt.want.Model, tt.want.Host)
			}
		})
	}
}

// Disabling a bot ends its sessions in the disabling transaction, and their
// runs with the fixed outcome; attaching a profile ends the sessions made
// before it.
func TestBotProfileWriteEndsSessions(t *testing.T) {
	ctx := context.Background()
	liveSessions := func(t *testing.T, w *botWorld) int {
		t.Helper()
		var n int
		if err := w.s.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE principal_id = ? AND ended_at IS NULL", w.bot.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("attach", func(t *testing.T) {
		w := newBotWorld(t)
		if _, err := w.s.CreateSession(ctx, "system", SessionParams{PrincipalID: w.bot.ID, CredentialID: w.botCred, Client: "mine"}, botT0); err != nil {
			t.Fatal(err)
		}
		w.put(t, botProfileRequest())
		if n := liveSessions(t, w); n != 0 {
			t.Fatalf("%d sessions outlived the profile's attachment", n)
		}
	})
	t.Run("disable", func(t *testing.T) {
		w := newBotWorld(t).sponsored(t)
		on := w.put(t, botProfileRequest())
		sess, err := w.s.CreateSession(ctx, "system", SessionParams{PrincipalID: w.bot.ID, CredentialID: w.botCred}, botT0)
		if err != nil {
			t.Fatal(err)
		}
		// A bot's run answers a trigger (issue #2926).
		trigger, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "@helper answer", nil, PostingAuthenticated)
		if err != nil {
			t.Fatal(err)
		}
		run, err := w.s.CreateRun(ctx, "system", RunParams{SessionID: sess.ID, CredentialID: w.botCred, ChannelID: w.channel.ID, Task: "answer",
			MessageID: trigger.ID, BotRevision: on.Profile.Revision},
			Reader{PrincipalID: w.bot.ID, Scoped: true}, botT0)
		if err != nil {
			t.Fatal(err)
		}
		off := botProfileRequest()
		off.Enabled = false
		res := w.put(t, off)
		if !res.Disabled {
			t.Fatal("the write did not report the disable")
		}
		if n := liveSessions(t, w); n != 0 {
			t.Fatalf("%d sessions outlived the disable", n)
		}
		var state, outcome string
		if err := w.s.db.QueryRow("SELECT state, outcome FROM runs WHERE id = ?", run.ID).Scan(&state, &outcome); err != nil {
			t.Fatal(err)
		}
		if state != string(schema.RunStateFailed) || outcome != RunOutcomeSessionEnded {
			t.Fatalf("run %s %q, want failed with the fixed outcome", state, outcome)
		}
		found := false
		for _, e := range w.audit(t) {
			if e.Action == AuditSessionEnded && strings.Contains(e.Detail, "cause="+SessionEndedBotDisabled) {
				found = true
			}
		}
		if !found {
			t.Fatal("no session_ended row with cause bot_disabled")
		}
	})
}

// A registration racing a disable never leaves a live session: CreateSession
// reads enabled inside its transaction, and the disable ends sessions inside
// its own, so whichever commits first, none is live afterwards.
func TestCreateSessionRacesADisable(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	on, off := botProfileRequest(), botProfileRequest()
	off.Enabled = false
	for i := range 20 {
		w.put(t, on)
		var wg sync.WaitGroup
		var created, disabled error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, created = w.s.CreateSession(ctx, "system", SessionParams{PrincipalID: w.bot.ID, CredentialID: w.botCred}, botT0)
		}()
		go func() {
			defer wg.Done()
			_, disabled = w.s.PutBotProfile(ctx, "system", w.bot.ID, off, botT0)
		}()
		wg.Wait()
		if disabled != nil {
			t.Fatalf("round %d: disable: %v", i, disabled)
		}
		if created != nil && !errors.Is(created, ErrBotDisabled) {
			t.Fatalf("round %d: create: %v", i, created)
		}
		var live int
		if err := w.s.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE principal_id = ? AND ended_at IS NULL", w.bot.ID).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live != 0 {
			t.Fatalf("round %d: %d live sessions after the disable (create err %v)", i, live, created)
		}
	}
}

func TestBotChannelsAndSharing(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	private, err := w.s.CreateChannel(ctx, "quiet")
	if err != nil {
		t.Fatal(err)
	}
	// A new channel's visibility is the store's default; each is set here.
	if _, err := w.s.db.Exec("UPDATE channels SET visibility = 'private' WHERE id = ?", private.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.db.Exec("UPDATE channels SET visibility = 'public' WHERE id = ?", w.channel.ID); err != nil {
		t.Fatal(err)
	}
	ungranted, err := w.s.CreateChannel(ctx, "ungranted")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Channel{private, ungranted} {
		if _, err := w.s.AddChannelMember(ctx, "system", c.ID, w.bot.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := w.s.PutAgentManifest(ctx, "system", w.bot.ID, botManifestRequest(w.channel.ID, private.ID)); err != nil {
		t.Fatal(err)
	}
	// No channel while nobody sponsors the bot (issue #3148): the seeded
	// bot has no sponsor row. Once an owner sponsors it, its granted ones.
	if got, err := w.s.BotChannels(ctx, w.bot.ID); err != nil || len(got) != 0 {
		t.Fatalf("an unsponsored bot's channels = %+v, %v; want none", got, err)
	}
	owner := seedSponsorOwner(t, w.s)
	if _, err := w.s.SetAgentSponsor(ctx, "system", 0, w.bot.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.BotChannels(ctx, w.bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []schema.BotChannelV1{
		{ID: w.channel.ID, Name: "harbour", Policy: schema.ChannelBotsAny},
		{ID: private.ID, Name: "quiet", Policy: schema.ChannelBotsSelfHostedOnly},
	}
	if len(got) != len(want) {
		t.Fatalf("channels %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("channel %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	stranger, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "stranger")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		viewer int64
		want   bool
	}{{w.person.ID, true}, {stranger.ID, false}, {9999, false}} {
		if got, err := w.s.BotSharesChannel(ctx, w.bot.ID, tt.viewer); err != nil || got != tt.want {
			t.Errorf("shares with %d = %v, %v; want %v", tt.viewer, got, err, tt.want)
		}
	}
}
