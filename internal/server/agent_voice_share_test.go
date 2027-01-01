package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// An agent that loses the right to a share or a camera while it is in voice
// (issue #3573), over the scripted LiveKit as in agent_voice_passes_test.go.

// agentSource is a screen share or a camera, as these tests handle it.
type agentSource struct {
	name         string
	right, other schema.Permission
	claim, stop  func(t *testing.T, f *presenceFixture) wireResult
	publish      func(p *fakeParticipant)
}

var agentSources = []agentSource{
	{
		name: "share", right: schema.PermShareScreen, other: schema.PermUseCamera,
		claim:   func(t *testing.T, f *presenceFixture) wireResult { return f.claimShare(t, "robo", "ops") },
		stop:    func(t *testing.T, f *presenceFixture) wireResult { return f.stopShare(t, "robo", "ops") },
		publish: func(p *fakeParticipant) { p.screen = true },
	},
	{
		name: "camera", right: schema.PermUseCamera, other: schema.PermShareScreen,
		claim:   func(t *testing.T, f *presenceFixture) wireResult { return f.camera(t, "POST", "robo", "ops", "") },
		stop:    func(t *testing.T, f *presenceFixture) wireResult { return f.camera(t, "DELETE", "robo", "ops", "") },
		publish: func(p *fakeParticipant) { p.camera = true },
	},
}

// accepted requires a 2xx.
func accepted(t *testing.T, what string, res wireResult) {
	t.Helper()
	if res.status/100 != 2 {
		t.Fatalf("%s: %d %s", what, res.status, res.body)
	}
}

// step moves the clock by one pass gap and runs a pass.
func (f *presenceFixture) step(t *testing.T) {
	t.Helper()
	f.clock.Advance(testPassGap)
	f.pass(t)
}

// lose turns perms off for members: by the route, or underneath it.
func (f *presenceFixture) lose(t *testing.T, byRoute bool, perms ...schema.Permission) {
	t.Helper()
	if byRoute {
		f.must(t, "PUT", "/v1/permissions", f.cellsOff(t, perms...))
		return
	}
	f.setCells(t, perms, schema.PermissionRoleMember)
}

// TestAgentLosesShareOrCamera is the issue's table. A room is rotated, once,
// for an agent that lost the right to a source it was given there, whether it
// still has it or not; keeping the right rotates nothing, whatever became of
// the claim. After a restart only what LiveKit lists is known, so a claim that
// ended before it is not.
func TestAgentLosesShareOrCamera(t *testing.T) {
	const held, ended, ranOut, never = "held", "ended by the agent", "run out", "never made"
	for _, src := range agentSources {
		for _, claim := range []string{held, ended, ranOut, never} {
			for _, finder := range []string{"the route", "a pass", "the sweep"} {
				for _, restart := range []bool{false, true} {
					for _, lost := range []bool{true, false} {
						name := fmt.Sprintf("%s %s, found by %s, restart %v, right lost %v", src.name, claim, finder, restart, lost)
						t.Run(name, func(t *testing.T) {
							f, room := newAgentVoiceFixture(t, vListen, vTalk)
							f.step(t)
							if claim != never {
								accepted(t, "claim", src.claim(t, f))
							}
							switch claim {
							case held:
								f.lk.update(room, f.identity("robo"), src.publish)
							case ended:
								accepted(t, "stop", src.stop(t, f))
							case ranOut:
								f.clock.Advance(voiceShareFirstTrack)
								f.step(t)
							}
							f.step(t)
							if restart {
								f.restart()
								f.sweep(t)
								f.step(t)
							}
							p, _ := f.lk.participant(room, f.identity("robo"))
							if has := p.shareGranted || p.cameraGranted; has != (claim == held && !restart) {
								t.Fatalf("LiveKit has a source granted: %v", has)
							}
							if finder == "the sweep" { // the agent has gone, with its token
								f.lk.drop(room, f.identity("robo"))
								f.step(t)
							}
							f.requireRotations(t, "before")

							perm := src.right
							if !lost {
								perm = src.other // not a thing it was given
							}
							f.lose(t, finder == "the route", perm)
							switch finder {
							case "a pass":
								f.step(t)
							case "the sweep":
								f.sweep(t)
							}
							var want []string
							if lost && (claim == held || claim != never && !restart) {
								want = []string{"agent_brake"}
							}
							if rotated := f.room(t, f.ops) != room; rotated != (want != nil) || f.lk.has(room) == rotated {
								t.Errorf("rotated %v, want %v; the old room is in LiveKit: %v", rotated, want != nil, f.lk.has(room))
							}
							f.requireRotations(t, "the change", want...)

							// Voice is still its own, and a person's.
							g := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]
							if !g.CanPublish || g.Room != f.room(t, f.ops) {
								t.Errorf("the agent's next session: %+v", g)
							}
							decodeSession(t, f.session(t, "ann", "ops"))
							f.requireRotations(t, "both have asked again", want...)
						})
					}
				}
			}
		}
	}
}

// TestAgentShareLossOnce: one loss is one rotation, however it comes and
// whoever sees it, and nothing an agent does by itself is a loss.
func TestAgentShareLossOnce(t *testing.T) {
	ctx := context.Background()
	share, camera := agentSources[0], agentSources[1]
	// in is an agent in ops that a pass has seen.
	in := func(t *testing.T) (*presenceFixture, string) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.step(t)
		return f, room
	}
	// again puts the agent into the channel's present room.
	again := func(t *testing.T, f *presenceFixture, more func(p *fakeParticipant)) string {
		t.Helper()
		next := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Room
		p := fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000}
		if more != nil {
			more(&p)
		}
		f.lk.setRoom(next, mustParticipantOrNew(f, next, "ann"), mustParticipantOrNew(f, next, "ann2"), p)
		return next
	}
	withScreen := func(t *testing.T, f *presenceFixture, room string) {
		t.Helper()
		decodeCompanion(t, f.companion(t, "robo", "ops", companionPublish))
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"),
			fakeParticipant{identity: f.screenID("robo"), joinedMs: 4_000, noSubscribe: true, shareGranted: true})
		f.step(t)
	}

	for _, src := range agentSources {
		for _, byRoute := range []bool{true, false} {
			t.Run(fmt.Sprintf("the answer to the %s grant was lost, by the route %v", src.name, byRoute), func(t *testing.T) {
				f, _ := in(t)
				f.lk.config(func(l *scriptedLiveKit) { l.updateStatus = http.StatusInternalServerError })
				if res := src.claim(t, f); res.status/100 == 2 {
					t.Fatal("the claim was granted")
				}
				f.lk.config(func(l *scriptedLiveKit) { l.updateStatus = 0 })
				f.lose(t, byRoute, src.right)
				if !byRoute {
					f.step(t)
				}
				f.requireRotations(t, "the loss", "agent_brake")
			})
		}
		t.Run("the right goes while LiveKit answers the "+src.name+" grant", func(t *testing.T) {
			f, room := in(t)
			committed, answered := make(chan struct{}), make(chan struct{})
			f.srv.afterPermissionsCommit = func() { close(committed) }
			var once sync.Once
			req := f.cellsOff(t, src.right)
			grant := func(_, identity string, granted bool) {
				if !granted || identity != f.identity("robo") {
					return
				}
				once.Do(func() {
					go func() {
						defer close(answered)
						if res := f.putPermissionsREST(t, req); res.code != http.StatusOK {
							t.Errorf("PUT: %d %s", res.code, res.body)
						}
					}()
					<-committed
				})
			}
			f.lk.config(func(l *scriptedLiveKit) {
				if src.name == "share" {
					l.onUpdate = grant
				} else {
					l.onUpdateCamera = grant
				}
			})
			src.claim(t, f)
			<-answered
			if f.room(t, f.ops) == room || f.lk.has(room) {
				t.Error("the change was answered with the old room still there")
			}
			f.requireRotations(t, "the loss", "agent_brake")
		})
		t.Run("back after a restart on a token from the "+src.name, func(t *testing.T) {
			f, room := in(t)
			accepted(t, "claim", src.claim(t, f))
			accepted(t, "stop", src.stop(t, f))
			f.restart()
			f.sweep(t)
			f.step(t)
			f.lose(t, true, src.right)
			f.requireRotations(t, "nobody knows what it had")
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) {
				p.shareGranted, p.cameraGranted = src.name == "share", src.name == "camera"
			})
			f.step(t)
			if f.lk.has(room) {
				t.Error("the pass that saw it did not rotate the room")
			}
			f.requireRotations(t, "it was seen", "agent_brake")
		})
		t.Run("the right goes after a restart and before the first pass: "+src.name, func(t *testing.T) {
			f, room := in(t)
			accepted(t, "claim", src.claim(t, f))
			f.restart()
			f.lose(t, true, src.right)
			f.sweep(t)
			f.step(t)
			if f.lk.has(room) {
				t.Error("the first pass did not rotate the room")
			}
			f.requireRotations(t, "the first pass", "agent_brake")
		})
		t.Run("a list after a restart with the track and no permission: "+src.name, func(t *testing.T) {
			f, room := in(t)
			f.restart()
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.noPermission = true; src.publish(p) })
			f.sweep(t)
			f.step(t)
			f.lose(t, true, src.right)
			f.requireRotations(t, "the loss", "agent_brake")
		})
		t.Run("the first pass after a restart cannot tell the agents: "+src.name, func(t *testing.T) {
			f, _ := in(t)
			accepted(t, "claim", src.claim(t, f))
			f.restart()
			f.sweep(t)
			real := f.srv.voice.agentsAmong
			f.srv.voice.agentsAmong = func(context.Context, []int64) ([]int64, error) { return nil, errors.New("the disk is away") }
			f.step(t) // it takes the source away, which nobody claims any more
			f.srv.voice.agentsAmong = real
			f.step(t)
			f.requireRotations(t, "the right is still there")
			f.lose(t, true, src.right)
			f.requireRotations(t, "the loss", "agent_brake")
		})
	}
	t.Run("both, and voice_talk, in one look", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		accepted(t, "camera", camera.claim(t, f))
		f.grantVoice(t, vListen) // underneath; the hook of the cells finds all three
		f.lose(t, true, schema.PermShareScreen, schema.PermUseCamera)
		f.requireRotations(t, "three losses", "agent_manifest")
	})
	t.Run("all of voice", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		f.putVoice(t, f.ids["robo"], false)
		f.requireRotations(t, "the agent's switch", "agent_brake")
	})
	t.Run("the share, and the camera a moment later", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		accepted(t, "camera", camera.claim(t, f))
		f.lose(t, true, schema.PermShareScreen)
		again(t, f, nil)
		f.lose(t, true, schema.PermUseCamera)
		f.requireRotations(t, "the camera was in the old room", "agent_brake")
	})
	t.Run("the share, and a camera claimed again in the new room", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		f.lose(t, true, schema.PermShareScreen)
		again(t, f, nil)
		f.step(t)
		accepted(t, "camera", camera.claim(t, f))
		f.lose(t, true, schema.PermUseCamera)
		f.requireRotations(t, "two losses in two rooms", "agent_brake", "agent_brake")
	})
	t.Run("a session and its companion", func(t *testing.T) {
		f, room := in(t)
		withScreen(t, f, room)
		accepted(t, "share", share.claim(t, f))
		f.lk.update(room, f.screenID("robo"), func(p *fakeParticipant) { p.screen = true })
		f.step(t)
		f.lose(t, false, schema.PermShareScreen)
		f.step(t)
		f.requireRotations(t, "the loss", "agent_brake")
	})
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("a companion's token, nothing claimed, restart %v", restart), func(t *testing.T) {
			f, room := in(t)
			if restart {
				withScreen(t, f, room)
				f.lk.update(room, f.screenID("robo"), func(p *fakeParticipant) { p.shareGranted, p.listenOnly = true, false })
				f.restart()
				f.sweep(t)
				f.step(t)
			} else {
				decodeCompanion(t, f.companion(t, "robo", "ops", companionPublish)) // it has not connected
			}
			f.lose(t, true, schema.PermShareScreen)
			f.requireRotations(t, "the loss", "agent_brake")
		})
	}
	t.Run("the route, passes and sweeps at once", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		accepted(t, "camera", camera.claim(t, f))
		req := f.cellsOff(t, schema.PermShareScreen, schema.PermUseCamera)
		var wg sync.WaitGroup
		wg.Go(func() {
			if res := f.putPermissionsREST(t, req); res.code != http.StatusOK {
				t.Errorf("PUT: %d %s", res.code, res.body)
			}
		})
		for range 3 {
			wg.Go(func() { f.srv.voice.runPass(ctx) })
		}
		// One after another: the poller's loop is the only one that sweeps.
		wg.Go(func() {
			for range 3 {
				f.srv.voice.runSweep(ctx)
			}
		})
		wg.Wait()
		f.requireRotations(t, "the loss", "agent_brake")
	})
	t.Run("another agent cannot be read", func(t *testing.T) {
		f, room := in(t)
		f.addAgent(t, "robo2")
		req := f.voiceManifest()
		req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.ops2.ID, Permissions: []schema.ChannelPermission{vListen, vTalk}})
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops2.ID, f.ids["robo2"], 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.ids["robo2"], req); err != nil {
			t.Fatal(err)
		}
		theirs := decodeSession(t, f.session(t, "robo2", "ops2")).Rooms[0].Room
		f.lk.setRoom(theirs, fakeParticipant{identity: f.identity("robo2"), joinedMs: 3_500})
		f.step(t)
		accepted(t, "share", f.claimShare(t, "robo2", "ops2"))
		accepted(t, "share", share.claim(t, f))
		f.lose(t, false, schema.PermShareScreen)
		mend := f.unreadable(t)
		f.srv.agentVoiceMoved(ctx)
		if f.room(t, f.ops2) == theirs || f.room(t, f.ops) != room {
			t.Errorf("rotated: the room of the agent that lost it %v, the room of the one that cannot be read %v", f.room(t, f.ops2) != theirs, f.room(t, f.ops) != room)
		}
		mend()
		f.sweep(t)
		f.requireRotations(t, "it can be read", "agent_brake", "agent_brake")
	})
	t.Run("claiming and ending, over and over", func(t *testing.T) {
		f, room := in(t)
		for range 5 {
			accepted(t, "share", share.claim(t, f))
			accepted(t, "camera", camera.claim(t, f))
			decodeCompanion(t, f.companion(t, "robo", "ops", companionPublish))
			f.step(t)
			accepted(t, "share stop", share.stop(t, f))
			accepted(t, "camera stop", camera.stop(t, f))
			accepted(t, "companion removal", f.call(t, "robo", agentRoute{method: http.MethodDelete, path: "/v1/channels/ops/voice/companion"}))
			f.step(t)
			f.clock.Advance(voiceSweepInterval)
			f.sweep(t)
			f.srv.agentVoiceMoved(ctx) // as after any change to the permissions
		}
		f.requireRotations(t, "five rounds")
		if f.room(t, f.ops) != room {
			t.Error("the room is another")
		}
	})
	t.Run("LiveKit lists a share that was never given", func(t *testing.T) {
		f, _ := in(t)
		accepted(t, "share", share.claim(t, f))
		f.lose(t, true, schema.PermShareScreen)
		for i := range int64(3) {
			// A connection of its own each time: a removal is audited once for each.
			next := again(t, f, func(p *fakeParticipant) { p.shareGranted, p.joinedMs = true, 9_000+i })
			f.step(t)
			if f.lk.in(next, f.identity("robo")) || !f.lk.in(next, f.identity("ann")) {
				t.Errorf("in the room: the agent %v, a person %v; want the person alone", f.lk.in(next, f.identity("robo")), f.lk.in(next, f.identity("ann")))
			}
		}
		f.requireRotations(t, "the list was wrong three times", "agent_brake")
		if got, want := f.removals(t), []string{"robo agent_brake", "robo agent_brake", "robo agent_brake"}; !slices.Equal(got, want) {
			t.Errorf("removals %q, want %q", got, want)
		}
	})
	t.Run("people in the room lose it, and the agent never had it", func(t *testing.T) {
		f, room := in(t)
		accepted(t, "ann's share", f.claimShare(t, "ann", "ops"))
		accepted(t, "ann's camera", f.camera(t, "POST", "ann", "ops", ""))
		f.lose(t, true, schema.PermShareScreen, schema.PermUseCamera)
		f.requireRotations(t, "a person's loss")
		if f.room(t, f.ops) != room || !f.lk.in(room, f.identity("ann")) {
			t.Error("a person's loss of a share moved the room or the person")
		}
	})
}

// TestAgentScreenCompanionNeedsShareScreen: an agent is given a companion's
// token to publish a screen, which names the source before any claim, only
// while it holds share_screen. So it does not get the screen back by asking,
// and asking rotates nothing. The answer and the audit row name share_screen.
// People get one as before.
func TestAgentScreenCompanionNeedsShareScreen(t *testing.T) {
	refused := func(t *testing.T, f *presenceFixture, body string) {
		t.Helper()
		issued, denied := len(f.audits(t, store.AuditVoiceSessionIssued)), len(f.audits(t, "access_denied"))
		f.clock.Advance(2 * time.Minute) // past any coalescing
		f.srv.now = f.clock.Now
		res := f.companion(t, "robo", "ops", body)
		var answer schema.Error
		if err := json.Unmarshal([]byte(res.body), &answer); err != nil {
			t.Fatal(err)
		}
		if res.status != http.StatusForbidden || answer.Code != schema.ErrorCodeVoiceNotAllowed || answer.Permission != schema.PermShareScreen {
			t.Errorf("%d %s, want 403 voice_not_allowed naming share_screen", res.status, res.body)
		}
		rows := f.audits(t, "access_denied")[denied:]
		if len(rows) != 1 || rows[0].Actor != fmt.Sprintf("principal:%d", f.ids["robo"]) ||
			rows[0].Detail != "voice_not_allowed permission=share_screen" {
			t.Errorf("audited %+v, want one access_denied row of the agent: voice_not_allowed permission=share_screen", rows)
		}
		if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != issued {
			t.Errorf("%d more tokens issued", n-issued)
		}
	}
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("without it, restart %v", restart), func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, vListen, vTalk)
			f.lose(t, true, schema.PermShareScreen)
			if restart {
				f.restart()
				f.sweep(t)
			}
			refused(t, f, companionPublish) // before anything is asked of its place in the room
			for range 3 {
				f.step(t)
				refused(t, f, companionPublish)
				refused(t, f, companionScreen)
			}
			decodeCompanion(t, f.companion(t, "robo", "ops", companionViewerBody))
			decodeCompanion(t, f.companion(t, "ann", "ops", companionPublish))
			f.requireRotations(t, "the agent asked")
		})
	}
	t.Run("lost while LiveKit makes the room", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.step(t)
		lost := false
		f.lk.setOnCreate(func(string) {
			if !lost {
				lost = true
				f.lose(t, false, schema.PermShareScreen)
			}
		})
		refused(t, f, companionPublish)
		if !lost {
			t.Fatal("LiveKit was not asked for the room")
		}
	})
}

// TestGivenOutlivesItsSource: what an agent was given stays in memory when the
// source ends, and goes with the room.
func TestGivenOutlivesItsSource(t *testing.T) {
	f, _ := newAgentVoiceFixture(t, vListen, vTalk)
	f.step(t)
	given := func(when string, want store.VoiceGiven) {
		t.Helper()
		stored, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.srv.voice.given.of(stored.ID, f.ops.ID, f.ids["robo"]); got != want {
			t.Errorf("%s: %+v, want %+v", when, got, want)
		}
	}
	both := store.VoiceGiven{Listen: true, Talk: true}
	given("a session", both)
	for _, src := range agentSources {
		accepted(t, "claim", src.claim(t, f))
		accepted(t, "stop", src.stop(t, f))
		f.step(t)
		if src.name == "share" {
			both.Share = true
		} else {
			both.Camera = true
		}
		given("after the "+src.name, both)
	}
	f.lose(t, true, schema.PermUseCamera)
	given("the next room", store.VoiceGiven{})
	if n := len(f.srv.voice.given.all()); n != 0 {
		t.Errorf("%d agents remembered of a room that is gone", n)
	}
	if got := f.rotations(t); !slices.Equal(got, []string{"agent_brake"}) {
		t.Errorf("rotations %q", got)
	}
}
