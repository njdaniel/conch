package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The sponsor's voice ceiling at the voice routes (issue #3247): what the
// sponsor loses, the agent it sponsors loses in the same flow, whatever the
// agent is doing at that moment.

// sponsorLosses are the changes to the sponsor, oper, that take ops's voice
// from its agent, by the routes that make them.
var sponsorLosses = []struct {
	name         string
	lose, regain func(t *testing.T, f *presenceFixture)
}{
	{"removed from the channel", func(t *testing.T, f *presenceFixture) {
		f.must(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.ids["oper"]), nil)
	}, func(t *testing.T, f *presenceFixture) {
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops.ID, f.ids["oper"], 0); err != nil {
			t.Fatal(err)
		}
		legacyExec(t, f.srv, "UPDATE channel_members SET via = 'invite' WHERE principal_id = ?", f.ids["oper"])
	}},
	{"its voice switched off", func(t *testing.T, f *presenceFixture) { f.putVoice(t, f.ids["oper"], false) },
		func(t *testing.T, f *presenceFixture) { f.putVoice(t, f.ids["oper"], true) }},
}

// newSponsoredVoiceFixture is newAgentVoiceFixture with robo sponsored by
// oper, an operator and an ordinary member of ops.
func newSponsoredVoiceFixture(t *testing.T) (*presenceFixture, string) {
	t.Helper()
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.addPerson(t, "oper", true)
	f.sponsoredBy(t, "oper")
	f.step(t)
	return f, room
}

// TestSponsorLosesVoiceWhileTheAgentClaims is the race at use: the sponsor
// loses the channel, or voice, while its agent claims the camera or the share.
// The claim is refused, or it lands before the change and is withdrawn before
// the change answers. It never lands after.
func TestSponsorLosesVoiceWhileTheAgentClaims(t *testing.T) {
	granted := func(f *presenceFixture, room string) bool {
		p, ok := f.lk.participant(room, f.identity("robo"))
		return ok && (p.cameraGranted || p.shareGranted)
	}
	for _, src := range agentSources {
		for _, loss := range sponsorLosses {
			// ended is what must hold once the change has answered and the
			// claim has returned.
			ended := func(t *testing.T, f *presenceFixture, room string) {
				t.Helper()
				next := f.room(t, f.ops)
				if next == room || granted(f, room) || granted(f, next) {
					t.Errorf("rotated %v; the agent's %s is granted in the old room %v, in the new %v", next != room, src.name, granted(f, room), granted(f, next))
				}
				if res := src.claim(t, f); res.status/100 == 2 {
					t.Errorf("a claim after it: %d %s", res.status, res.body)
				}
				if res := f.session(t, "robo", "ops"); res.status != http.StatusForbidden {
					t.Errorf("a session after it: %d %s", res.status, res.body)
				}
				if len(f.audits(t, schema.AuditActionAgentGrantSuspended)) == 0 {
					t.Error("no agent_grant_suspended row")
				}
			}
			// The claim is admitted and has not asked LiveKit: the change
			// commits and answers first.
			for _, stage := range []string{"enter", "lock"} {
				t.Run(src.name+"/"+loss.name+"/held at "+stage, func(t *testing.T) {
					f, room := newSponsoredVoiceFixture(t)
					admitted, proceed := make(chan struct{}), make(chan struct{})
					release := sync.OnceFunc(func() { close(proceed) })
					t.Cleanup(release) // or a failure leaves the fixture waiting for the claim
					var once sync.Once
					f.srv.voice.claimSeam = func(at string) {
						if at == stage {
							once.Do(func() { close(admitted); <-proceed })
						}
					}
					done := make(chan wireResult, 1)
					go func() { done <- src.claim(t, f) }()
					waitOr(t, admitted, "the claim")
					loss.lose(t, f)
					release()
					if res := <-done; res.status/100 == 2 {
						t.Errorf("granted after the change answered: %s", res.body)
					}
					if n := len(f.lk.updatesFor(f.identity("robo"))); n != 0 {
						t.Errorf("LiveKit was asked %d times about the agent", n)
					}
					ended(t, f, room)
				})
			}
			// LiveKit is being asked when the change commits: the change
			// waits for the claim and withdraws it, also when the old room
			// cannot be deleted.
			for _, deleteFails := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/inside LiveKit, delete fails %v", src.name, loss.name, deleteFails), func(t *testing.T) {
					f, room := newSponsoredVoiceFixture(t)
					inside, proceed := make(chan struct{}), make(chan struct{})
					release := sync.OnceFunc(func() { close(proceed) })
					t.Cleanup(release)
					var once sync.Once
					hold := func(_, identity string, on bool) {
						if on && identity == f.identity("robo") {
							once.Do(func() { close(inside); <-proceed })
						}
					}
					f.lk.config(func(l *scriptedLiveKit) {
						l.onUpdate, l.onUpdateCamera = hold, hold
						if deleteFails {
							l.deleteFail = map[string]bool{room: true}
						}
					})
					done := make(chan wireResult, 1)
					go func() { done <- src.claim(t, f) }()
					waitOr(t, inside, "the grant to reach LiveKit")
					answered := make(chan struct{})
					go func() { defer close(answered); loss.lose(t, f) }()
					heldAnswer(t, answered, loss.name)
					release()
					<-done
					waitOr(t, answered, "the change")
					if granted(f, room) {
						t.Error("still granted when the change answered")
					}
					ended(t, f, room)
				})
			}
			t.Run(src.name+"/"+loss.name+"/already held, and given back", func(t *testing.T) {
				f, room := newSponsoredVoiceFixture(t)
				accepted(t, "claim", src.claim(t, f))
				f.lk.update(room, f.identity("robo"), src.publish)
				loss.lose(t, f)
				ended(t, f, room)
				f.requireRotations(t, "the loss", "agent_manifest")
				loss.regain(t, f)
				decodeSession(t, f.session(t, "robo", "ops"))
			})
		}
		// The removal is committed and its hook has not run, so the room is
		// still the agent's: the claim's second look, under the room's
		// claims, is what refuses it.
		t.Run(src.name+"/removed, before the hook", func(t *testing.T) {
			f, room := newSponsoredVoiceFixture(t)
			var once sync.Once
			f.srv.voice.claimSeam = func(at string) {
				if at == "lock" {
					once.Do(func() {
						if _, err := f.srv.store.RemoveChannelMember(context.Background(), "system", f.ops.ID, f.ids["oper"]); err != nil {
							t.Error(err)
						}
					})
				}
			}
			if res := src.claim(t, f); res.status/100 == 2 {
				t.Errorf("granted after the removal: %s", res.body)
			}
			if n := len(f.lk.updatesFor(f.identity("robo"))); n != 0 || f.room(t, f.ops) != room {
				t.Errorf("LiveKit was asked %d times about the agent; rotated %v", n, f.room(t, f.ops) != room)
			}
			f.step(t)
			f.requireRotations(t, "the next pass", "agent_manifest")
		})
		// Nothing held: whichever comes first, neither is left behind.
		t.Run(src.name+"/at the same time", func(t *testing.T) {
			for range 12 {
				f, room := newSponsoredVoiceFixture(t)
				f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = map[string]bool{room: true} })
				var wg sync.WaitGroup
				wg.Go(func() { src.claim(t, f) })
				wg.Go(func() { sponsorLosses[0].lose(t, f) })
				wg.Wait()
				if next := f.room(t, f.ops); next == room || granted(f, room) || granted(f, next) {
					t.Fatalf("rotated %v; granted in the old room %v, in the new %v", next != room, granted(f, room), granted(f, next))
				}
			}
		})
	}
}

// TestSponsorCellLossEndsOneUse: use_camera or share_screen switched off ends
// that use by the sponsor's agent, records why, and leaves it its microphone;
// switched on again, the agent claims it again.
func TestSponsorCellLossEndsOneUse(t *testing.T) {
	for i, src := range agentSources {
		t.Run(src.name, func(t *testing.T) {
			f, _ := newSponsoredVoiceFixture(t)
			accepted(t, "claim", src.claim(t, f))
			set := func(on bool) {
				req := schema.PutPermissionsRequestV1{Revision: f.revision(t)}
				for _, role := range bothRoles {
					req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: src.right, Role: role, Granted: on})
				}
				f.must(t, "PUT", "/v1/permissions", req)
			}
			set(false)
			f.requireRotations(t, "the loss", "agent_brake")
			next := f.room(t, f.ops)
			if g := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]; !g.CanPublish || g.Room != next {
				t.Errorf("the agent's next session: %+v", g)
			}
			f.lk.setRoom(next, mustParticipantOrNew(f, next, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000})
			f.step(t)
			if res := src.claim(t, f); res.status != http.StatusForbidden {
				t.Errorf("a claim after it: %d %s", res.status, res.body)
			}
			accepted(t, "the other use", agentSources[1-i].claim(t, f))
			rows := f.audits(t, schema.AuditActionAgentGrantSuspended)
			key := map[string]string{"share": "/voice_talk/screen_share ", "camera": "/voice_talk/camera "}[src.name]
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, key) {
				t.Errorf("agent_grant_suspended rows %+v, want one for %q", rows, key)
			}
			set(true)
			accepted(t, "claim again", src.claim(t, f))
			if rows := f.audits(t, schema.AuditActionAgentGrantRestored); len(rows) != 1 || !strings.Contains(rows[0].Detail, strings.TrimSpace(key)) {
				t.Errorf("agent_grant_restored rows %+v, want one for %q", rows, key)
			}
		})
	}
}

// TestAgentGivesNoAgentVoice: an agent has no standing to give voice, by its
// own token or an AI administrator's, and nothing is raised for it.
func TestAgentGivesNoAgentVoice(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalAgent, "other")
	if err != nil {
		t.Fatal(err)
	}
	// The giver holds all the voice there is, and other has the same sponsor.
	giver := withVoice(schema.PutAgentManifestRequestV1{
		DisplayName: "giver", Tier: schema.AgentTierC, Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
		Channels: []schema.ChannelGrant{{ChannelID: general.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
	}, vListen, vTalk)
	if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.bot.ID, giver); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{f.bot.ID, other.ID} {
		ensureTestSponsor(t, f.srv, id)
	}
	for _, id := range []int64{other.ID, f.bot.ID} {
		rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", id), f.botTok, string(mustJSON(t, giver)))
		assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
	}
	if _, err := f.srv.store.AgentManifestByPrincipal(ctx, other.ID); err == nil {
		t.Error("the other agent has a manifest")
	}
	if events := f.audit(t); slices.ContainsFunc(events, func(e store.AuditEvent) bool { return e.Action == store.AuditApprovalCreated }) {
		t.Error("an approval was raised")
	}
}
