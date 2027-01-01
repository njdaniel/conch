package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The store half of the profiled-bot read contract (issue #2926,
// server-chatbots.md §2.2, §2.4, §2.5).

func countBotAudit(t *testing.T, w *botWorld, action string) int {
	t.Helper()
	n := 0
	for _, e := range w.audit(t) {
		if e.Action == action {
			n++
		}
	}
	return n
}

// The channel bot policy: defaults by visibility until written; a write
// that changes something is stored and audited once, one that changes
// nothing writes nothing; an opt-in must name a server bot; the write
// reports the channel's member bots, whose sockets the server drops.
func TestChannelBotPolicyWrites(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	w.put(t, botProfileRequest())
	for _, tt := range []struct {
		visibility string
		want       schema.ChannelBotsPolicy
	}{
		{"public", schema.ChannelBotsAny},
		{"private", schema.ChannelBotsSelfHostedOnly},
	} {
		t.Run("default "+tt.visibility, func(t *testing.T) {
			if _, err := w.s.db.Exec("UPDATE channels SET visibility = ? WHERE id = ?", tt.visibility, w.channel.ID); err != nil {
				t.Fatal(err)
			}
			got, err := w.s.ChannelBotPolicy(ctx, w.channel.ID)
			if err != nil || got.Bots != tt.want || got.ChannelID != w.channel.ID {
				t.Fatalf("policy %+v, %v; want %s", got, err, tt.want)
			}
		})
	}
	if _, err := w.s.ChannelBotPolicy(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown channel: %v, want ErrNotFound", err)
	}

	res, err := w.s.PutChannelBotPolicy(ctx, "principal:1", w.channel.ID, schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsOff, AlwaysOn: true}, botT0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || len(res.Bots) != 1 || res.Bots[0] != w.bot.ID {
		t.Fatalf("write %+v, want changed with the bot", res)
	}
	again, err := w.s.PutChannelBotPolicy(ctx, "principal:1", w.channel.ID, schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsOff, AlwaysOn: true}, botT0)
	if err != nil || again.Changed {
		t.Fatalf("the same write again: %+v, %v", again, err)
	}
	if n := countBotAudit(t, w, schema.AuditActionBotChannelPolicyChanged); n != 1 {
		t.Fatalf("%d policy audit rows, want 1", n)
	}
	if _, err := w.s.PutChannelBotPolicy(ctx, "principal:1", w.channel.ID, schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsAny,
		HostedOptIns: []schema.BotHostedOptInV1{{BotID: w.person.ID, ProviderID: "p"}}}, botT0); !errors.Is(err, ErrBotOptInNotBot) {
		t.Fatalf("an opt-in for a person: %v, want ErrBotOptInNotBot", err)
	}
	if got, _ := w.s.ChannelBotPolicy(ctx, w.channel.ID); got.Bots != schema.ChannelBotsOff {
		t.Fatalf("a refused write changed the policy: %+v", got)
	}
}

// Changing a bot's provider_id voids its hosted opt-ins, each voiding
// audited (design §2.5); any other profile change keeps them.
func TestBotProviderChangeVoidsOptIns(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	first := w.put(t, botProfileRequest())
	optIn := schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsAny,
		HostedOptIns: []schema.BotHostedOptInV1{{BotID: w.bot.ID, ProviderID: first.Profile.ProviderID}}}
	if _, err := w.s.PutChannelBotPolicy(ctx, "system", w.channel.ID, optIn, botT0); err != nil {
		t.Fatal(err)
	}
	persona := botProfileRequest()
	persona.Persona = "a new persona"
	if res := w.put(t, persona); len(res.VoidedOptIns) != 0 {
		t.Fatalf("a persona change voided %v", res.VoidedOptIns)
	}
	moved := botProfileRequest()
	moved.ProviderEndpoint = "http://10.0.0.9:11434"
	res := w.put(t, moved)
	if res.Profile.ProviderID == first.Profile.ProviderID {
		t.Fatal("the endpoint change kept the provider_id")
	}
	if len(res.VoidedOptIns) != 1 || res.VoidedOptIns[0] != w.channel.ID {
		t.Fatalf("voided %v, want the channel", res.VoidedOptIns)
	}
	got, err := w.s.ChannelBotPolicy(ctx, w.channel.ID)
	if err != nil || len(got.HostedOptIns) != 0 {
		t.Fatalf("opt-ins after the change: %+v, %v", got, err)
	}
	voided := false
	for _, e := range w.audit(t) {
		if e.Action == schema.AuditActionBotChannelPolicyChanged && strings.Contains(e.Detail, "reason=provider_id_changed") {
			voided = true
		}
	}
	if !voided {
		t.Fatal("the voiding was not audited")
	}
}

// The cursor (design §2.4): bootstrapped at the tail on the first start and
// read back after; every write is conditional on the membership epoch, so
// a socket of an old membership cannot recreate or move it; the removal
// deletes it in its transaction; a re-add is a new epoch that starts at the
// tail.
func TestBotCursorEpochs(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	w.put(t, botProfileRequest())
	first, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "one", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := w.s.BotMembershipEpoch(ctx, w.bot.ID, w.channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	cursor, boot, err := w.s.BotCursorStart(ctx, w.bot.ID, w.channel.ID, epoch, botT0)
	if err != nil || !boot || cursor != first.ID {
		t.Fatalf("bootstrap = %d %v %v, want the tail %d", cursor, boot, err, first.ID)
	}
	second, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "two", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.AdvanceBotCursor(ctx, w.bot.ID, w.channel.ID, epoch, second.ID, botT0); err != nil {
		t.Fatal(err)
	}
	// Never backwards.
	if err := w.s.AdvanceBotCursor(ctx, w.bot.ID, w.channel.ID, epoch, first.ID, botT0); err != nil {
		t.Fatal(err)
	}
	if cursor, boot, err := w.s.BotCursorStart(ctx, w.bot.ID, w.channel.ID, epoch, botT0); err != nil || boot || cursor != second.ID {
		t.Fatalf("resume = %d %v %v, want %d", cursor, boot, err, second.ID)
	}
	if _, err := w.s.RemoveChannelMember(ctx, "system", w.channel.ID, w.bot.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.s.db.QueryRow("SELECT COUNT(*) FROM bot_cursors WHERE bot_id = ?", w.bot.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d cursors outlived the removal (%v)", n, err)
	}
	for name, err := range map[string]error{
		"start":   func() error { _, _, err := w.s.BotCursorStart(ctx, w.bot.ID, w.channel.ID, epoch, botT0); return err }(),
		"advance": w.s.AdvanceBotCursor(ctx, w.bot.ID, w.channel.ID, epoch, second.ID, botT0),
	} {
		if !errors.Is(err, ErrBotCursorStale) {
			t.Errorf("%s with the old epoch, not a member: %v, want ErrBotCursorStale", name, err)
		}
	}
	third, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "three", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.AddChannelMember(ctx, "system", w.channel.ID, w.bot.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.s.BotCursorStart(ctx, w.bot.ID, w.channel.ID, epoch, botT0); !errors.Is(err, ErrBotCursorStale) {
		t.Fatalf("the old epoch after the re-add: %v, want ErrBotCursorStale", err)
	}
	next, err := w.s.BotMembershipEpoch(ctx, w.bot.ID, w.channel.ID)
	if err != nil || next <= epoch {
		t.Fatalf("epoch after the re-add = %d (%v), want above %d", next, err, epoch)
	}
	if cursor, boot, err := w.s.BotCursorStart(ctx, w.bot.ID, w.channel.ID, next, botT0); err != nil || !boot || cursor != third.ID {
		t.Fatalf("re-add bootstrap = %d %v %v, want the tail %d", cursor, boot, err, third.ID)
	}
}

// One reply per trigger, held by the store whichever way the write comes:
// a second InsertBotReply, and a direct second binding, are refused.
func TestBotOneReplyPerTrigger(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t).sponsored(t)
	rev := w.put(t, botProfileRequest()).Profile.Revision
	trigger, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "@helper hi", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	reply := BotReply{BotID: w.bot.ID, ChannelID: w.channel.ID, TriggerID: trigger.ID, Revision: rev, Body: "hello"}
	first, _, err := w.s.InsertBotReply(ctx, reply)
	if err != nil {
		t.Fatal(err)
	}
	if first.ThreadRootID != trigger.ID {
		t.Fatalf("reply root %d, want %d", first.ThreadRootID, trigger.ID)
	}
	if _, _, err := w.s.InsertBotReply(ctx, reply); !errors.Is(err, ErrBotAlreadyReplied) {
		t.Fatalf("second reply: %v, want ErrBotAlreadyReplied", err)
	}
	other, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.bot.ID, "by hand", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.db.Exec("UPDATE messages SET bot_in_reply_to = ? WHERE id = ?", trigger.ID, other.ID); err == nil {
		t.Fatal("a second binding to the trigger was stored")
	}
	if _, err := w.s.db.Exec("UPDATE messages SET bot_in_reply_to = NULL WHERE id = ?", first.ID); err == nil {
		t.Fatal("a reply's binding was cleared")
	}
}

// The sweep skips a trigger older than the stale window, an edited message
// and one that does not invoke, while examining past them; a policy of off
// passes nothing and examines the whole range.
func TestBotSweep(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t).sponsored(t)
	w.put(t, botProfileRequest())
	post := func(body string) Message {
		t.Helper()
		m, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, body, nil, PostingAuthenticated)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	old := post("@helper old")
	// The stale window ends between the old trigger and the rest.
	time.Sleep(5 * time.Millisecond)
	stale := time.Now()
	time.Sleep(5 * time.Millisecond)
	plain := post("not for the bot")
	edited := post("@helper edited")
	if _, err := w.s.EditOwnMessage(ctx, w.channel.ID, Reader{PrincipalID: w.person.ID, Scoped: true}, edited.ID, "@helper edited again", time.Now); err != nil {
		t.Fatal(err)
	}
	trigger := post("@helper now")
	frames, examined, err := w.s.BotSweep(ctx, w.bot.ID, w.channel.ID, 0, trigger.ID, 100, stale)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0].ID != trigger.ID || examined != trigger.ID {
		t.Fatalf("sweep = %v up to %d, want only %d up to %d (not %d, %d, %d)", frames, examined, trigger.ID, trigger.ID, old.ID, plain.ID, edited.ID)
	}
	// A page: the limit stops at the last row read.
	if _, examined, err := w.s.BotSweep(ctx, w.bot.ID, w.channel.ID, 0, trigger.ID, 1, stale); err != nil || examined != old.ID {
		t.Fatalf("one-row page examined %d (%v), want %d", examined, err, old.ID)
	}
	if _, err := w.s.PutChannelBotPolicy(ctx, "system", w.channel.ID, schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsOff}, botT0); err != nil {
		t.Fatal(err)
	}
	if frames, examined, err := w.s.BotSweep(ctx, w.bot.ID, w.channel.ID, 0, trigger.ID, 1, stale); err != nil || len(frames) != 0 || examined != trigger.ID {
		t.Fatalf("policy off: %v up to %d (%v), want nothing up to %d", frames, examined, err, trigger.ID)
	}
}

// A bot's poll lists the cancels on its runs and no other kind, even one
// stored on them (a session declared before the narrowing, say).
func TestListSessionCancels(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t).sponsored(t)
	rev := w.put(t, botProfileRequest()).Profile.Revision
	sess, err := w.s.CreateSession(ctx, "system", SessionParams{PrincipalID: w.bot.ID, CredentialID: w.botCred,
		Interventions: []schema.InterventionKind{schema.InterventionKindMessage, schema.InterventionKindCancel}}, botT0)
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.Interventions) != 1 || sess.Interventions[0] != schema.InterventionKindCancel {
		t.Fatalf("a bot session declares %v, want [cancel]", sess.Interventions)
	}
	trigger, err := w.s.InsertMessageV1(ctx, w.channel.ID, w.person.ID, "@helper go", nil, PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	reader := Reader{PrincipalID: w.bot.ID, Scoped: true}
	run, err := w.s.CreateRun(ctx, "system", RunParams{SessionID: sess.ID, CredentialID: w.botCred, ChannelID: w.channel.ID, Task: "t",
		MessageID: trigger.ID, BotRevision: rev}, reader, botT0)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"message", "cancel", "pause"} {
		if _, err := w.s.db.Exec(`INSERT INTO interventions (run_id, kind, body, state, requested_by, requested_at, reason)
			VALUES (?, ?, CASE WHEN ? = 'message' THEN 'b' ELSE '' END, 'requested', ?, ?, '')`, run.ID, kind, kind, w.person.ID, botT0.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	all, err := w.s.ListSessionInterventions(ctx, sess.ID, w.botCred, reader, "", 0, 10)
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %d, %v", len(all), err)
	}
	cancels, err := w.s.ListSessionCancels(ctx, sess.ID, w.botCred, reader, "", 0, 10)
	if err != nil || len(cancels) != 1 || cancels[0].Kind != schema.InterventionKindCancel {
		t.Fatalf("cancels = %+v, %v", cancels, err)
	}
}

// The bot's standing (botStandingTx, issue #3417): with a read grant within
// its sponsor's ceiling the bot is given the frame, the context, the sweep
// and its reply; not in the channel, without the read grant, or with one the
// ceiling suspends now, it is given none of them. The mention and the
// whisper triggers alike. Each change is made in the store, with no socket
// dropped and no route's own check before it.
func TestBotStandingHoldsEveryRead(t *testing.T) {
	ctx := context.Background()
	exec := func(query string, arg func(f *ceilingFixture, bot Principal) []any) func(*testing.T, *ceilingFixture, Principal) {
		return func(t *testing.T, f *ceilingFixture, bot Principal) {
			t.Helper()
			res, err := f.s.db.Exec(query, arg(f, bot)...)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("%q changed %d rows (%v), want 1", query, n, err)
			}
		}
	}
	remanifest := func(edit func(m *schema.PutAgentManifestRequestV1)) func(*testing.T, *ceilingFixture, Principal) {
		return func(t *testing.T, f *ceilingFixture, bot Principal) {
			t.Helper()
			m := botManifestRequest(f.c.ID)
			edit(&m)
			if _, _, err := f.s.PutAgentManifest(ctx, "system", bot.ID, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, f *ceilingFixture, bot Principal)
		want   error
		// suspended: the refusal is the ceiling's, not the manifest's.
		suspended bool
	}{
		{"granted, the sponsor an ordinary member", nil, nil, false},
		{"granted, the sponsor an owner outside the channel", func(t *testing.T, f *ceilingFixture, bot Principal) {
			if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, bot.ID, f.owner2.ID); err != nil {
				t.Fatal(err)
			}
		}, nil, false},
		{"the bot is not a member", func(t *testing.T, f *ceilingFixture, bot Principal) {
			if _, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, bot.ID); err != nil {
				t.Fatal(err)
			}
		}, ErrNotChannelMember, false},
		{"a hosted bot is not a member", func(t *testing.T, f *ceilingFixture, bot Principal) {
			hosted := botProfileRequest()
			hosted.ProviderLocality, hosted.ProviderEndpoint, hosted.ProviderRetention = schema.BotLocalityHosted, "https://api.example.com", "kept 30 days"
			if _, err := f.s.PutBotProfile(ctx, "system", bot.ID, hosted, botT0); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, bot.ID); err != nil {
				t.Fatal(err)
			}
		}, ErrNotChannelMember, false},
		{"no read in the channel", remanifest(func(m *schema.PutAgentManifestRequestV1) {
			m.Channels[0].Permissions = []schema.ChannelPermission{schema.ChannelPermissionPost}
		}), ErrBotNoReadGrant, false},
		{"no messages.read", remanifest(func(m *schema.PutAgentManifestRequestV1) {
			m.Capabilities = slices.DeleteFunc(m.Capabilities, func(c schema.Capability) bool { return c == schema.CapabilityMessagesRead })
		}), ErrBotNoReadGrant, false},
		{"no manifest", exec("DELETE FROM agent_manifests WHERE principal_id = ?", func(_ *ceilingFixture, bot Principal) []any {
			return []any{bot.ID}
		}), ErrBotNoReadGrant, false},
		{"suspended, the sponsor left the channel", func(t *testing.T, f *ceilingFixture, _ Principal) {
			if _, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.op.ID); err != nil {
				t.Fatal(err)
			}
		}, ErrBotNoReadGrant, true},
		{"suspended, the sponsor in the channel by operator standing", func(t *testing.T, f *ceilingFixture, _ Principal) {
			if _, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.op.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.AddChannelMember(ctx, "system", f.c.ID, f.op.ID, 0); err != nil {
				t.Fatal(err)
			}
		}, ErrBotNoReadGrant, true},
		// By hand: the store's own demotion also disables the bot
		// (pauseAgentsOfLostSponsorTx), which is refused before the grant.
		{"suspended, the sponsor may not sponsor", exec("UPDATE principals SET role = 'member' WHERE id = ?", func(f *ceilingFixture, _ Principal) []any {
			return []any{f.op.ID}
		}), ErrBotNoReadGrant, true},
		// By hand: only an agent made before the server had an owner has none.
		{"suspended, the bot has no sponsor", exec("DELETE FROM agent_sponsors WHERE agent_id = ?", func(_ *ceilingFixture, bot Principal) []any {
			return []any{bot.ID}
		}), ErrBotNoReadGrant, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCeilingFixture(t)
			bot := f.agentOf(t, "botty", f.op.ID)
			for _, id := range []int64{bot.ID, f.alice.ID} {
				if _, err := f.s.AddChannelMember(ctx, "system", f.c.ID, id, 0); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := f.s.PutAgentManifest(ctx, "system", bot.ID, botManifestRequest(f.c.ID)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.PutBotProfile(ctx, "system", bot.ID, botProfileRequest(), botT0); err != nil {
				t.Fatal(err)
			}
			mention, err := f.s.InsertMessageV1(ctx, f.c.ID, f.alice.ID, "@botty hello", nil, PostingAuthenticated)
			if err != nil {
				t.Fatal(err)
			}
			whisper, _, err := f.s.InsertScopedMessage(ctx, ScopedPost{ChannelID: f.c.ID, AuthorID: f.alice.ID, Body: "psst",
				Audience: schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{f.alice.ID, bot.ID}}, Origin: PostingAuthenticated})
			if err != nil {
				t.Fatal(err)
			}
			if tt.change != nil {
				tt.change(t, f, bot)
			}
			profile, err := f.s.BotProfile(ctx, bot.ID)
			if err != nil {
				t.Fatal(err)
			}
			refused := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, tt.want) || errors.Is(err, ErrBotReadSuspended) != tt.suspended {
					t.Errorf("%s: %v, want %v (suspended %v)", what, err, tt.want, tt.suspended)
				}
			}
			refused("standing", f.s.BotStanding(ctx, bot.ID, f.c.ID))
			for _, trigger := range []struct {
				name string
				id   int64
			}{{"mention", mention.ID}, {"whisper", whisper.ID}} {
				frame, err := f.s.BotFrame(ctx, bot.ID, f.c.ID, trigger.id)
				refused(trigger.name+" frame", err)
				if given := frame.ID != 0 || frame.Body != ""; given != (tt.want == nil) {
					t.Errorf("%s frame %+v given: %v", trigger.name, frame, given)
				}
				got, err := f.s.BotContext(ctx, bot.ID, f.c.ID, trigger.id, profile.Revision, 0, time.Now())
				refused(trigger.name+" context", err)
				if given := got.Trigger.ID != 0 || len(got.Messages) != 0 || len(got.Authors) != 0; given != (tt.want == nil) {
					t.Errorf("%s context %+v given: %v", trigger.name, got, given)
				}
			}
			frames, _, err := f.s.BotSweep(ctx, bot.ID, f.c.ID, 0, whisper.ID, 100, time.Time{})
			refused("sweep", err)
			if want := map[bool]int{true: 2, false: 0}[tt.want == nil]; len(frames) != want {
				t.Errorf("the sweep gave %d frames, want %d", len(frames), want)
			}
			before, err := f.s.CountMessages(ctx, f.c.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = f.s.InsertBotReply(ctx, BotReply{BotID: bot.ID, ChannelID: f.c.ID, TriggerID: mention.ID, Revision: profile.Revision, Body: "hi"})
			refused("reply", err)
			after, err := f.s.CountMessages(ctx, f.c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored := after - before; (stored == 1) != (tt.want == nil) {
				t.Errorf("the reply stored %d messages", stored)
			}
		})
	}
}
