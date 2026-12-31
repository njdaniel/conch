package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The voice rows of the sponsor ceiling (issue #3247): voice_listen,
// voice_talk and voice.join, and the camera and the screen share of a
// voice_talk, at each of the ceiling's three moments.

// putCells sets the members' and the operators' cells of perms by the matrix's
// own write, which never leaves members one that operators have not.
func (f *scopeFixture) putCells(t *testing.T, on bool, perms ...schema.Permission) {
	t.Helper()
	ctx := context.Background()
	doc, err := f.s.Permissions(ctx)
	mustDo(t, err)
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
	for _, p := range perms {
		for _, role := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
			req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: role, Granted: on})
		}
	}
	_, err = f.s.PutPermissions(ctx, f.ownerA, f.owner.ID, req, time.Now())
	mustDo(t, err)
}

// suspensionDetails are the audit details of action's rows about the agent,
// oldest first, after the first skip of them.
func (f *scopeFixture) suspensionDetails(t *testing.T, action string, skip int) []string {
	t.Helper()
	var out []string
	for _, e := range auditRowsOf(t, f.s, action) {
		if e.Subject == principalActor(f.agent.ID) {
			out = append(out, e.Detail)
		}
	}
	slices.Sort(out[skip:])
	return out[skip:]
}

// overNotices counts id's notices that the agent's grants went over the
// ceiling.
func (f *scopeFixture) overNotices(t *testing.T, id int64) int {
	t.Helper()
	list, err := f.s.ListAccountNotices(context.Background(), id)
	mustDo(t, err)
	n := 0
	for _, x := range list {
		if x.Kind == schema.AccountNoticeKindAgentGrantsOverCeiling && x.AgentName == f.agent.Name {
			n++
		}
	}
	return n
}

const (
	noVoice  = schema.SuspendedGrantSponsorLacksUseVoice
	noCamera = schema.SuspendedGrantSponsorLacksUseCamera
	noShare  = schema.SuspendedGrantSponsorLacksShareScreen
)

var allMediaPerms = []schema.Permission{schema.PermUseVoice, schema.PermUseCamera, schema.PermShareScreen}

// allVoicePerms is use_voice and everything that needs it.
var allVoicePerms = append([]schema.Permission{schema.PermCreateTemporaryRooms}, allMediaPerms...)

// TestVoiceCeilingTable: each voice grant for each kind of sponsor, at write,
// at use and on change.
func TestVoiceCeilingTable(t *testing.T) {
	ctx := context.Background()
	none := func(*testing.T, *scopeFixture) {}
	// The operators' cell alone, underneath the matrix. A member holds nothing
	// operators do not, so with it the agent lacks the permission for its own
	// part too; "voice switched off" is the sponsor's loss alone.
	cells := func(perms ...schema.Permission) func(*testing.T, *scopeFixture) {
		return func(t *testing.T, f *scopeFixture) {
			for _, p := range perms {
				f.setCell(t, schema.PermissionRoleOperator, p, false)
			}
		}
	}
	// only is a manifest with one voice grant and nothing else in ch.
	only := func(ch Channel, half schema.ChannelPermission) schema.PutAgentManifestRequestV1 {
		return grantReq(schema.ChannelGrant{ChannelID: ch.ID, Permissions: []schema.ChannelPermission{half}})
	}
	inC := func(f *scopeFixture) Channel { return f.c }
	for _, sc := range []struct {
		name string
		// owned: an owner sponsors, not op.
		owned   bool
		channel func(f *scopeFixture) Channel
		set     func(t *testing.T, f *scopeFixture)
		// grant is why a voice grant is above the ceiling, join why
		// voice.join is and uses why a voice_talk's camera and share are; ""
		// and nil when they are not.
		grant, join schema.SuspendedGrantReason
		uses        []schema.SuspendedGrantReason
	}{
		{name: "owner, in no channel", owned: true, channel: func(f *scopeFixture) Channel { return f.outside }, set: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.owner.ID)
		}},
		{name: "operator, ordinary member", channel: inC, set: none},
		{name: "operator, by operator standing", channel: func(f *scopeFixture) Channel { return f.standing }, set: none,
			grant: schema.SuspendedGrantSponsorMembershipByOperatorStanding},
		{name: "operator, not a member", channel: func(f *scopeFixture) Channel { return f.outside }, set: none,
			grant: schema.SuspendedGrantSponsorNotMember},
		{name: "operator, no use_voice", channel: inC, set: cells(allMediaPerms...), grant: noVoice, join: noVoice,
			uses: []schema.SuspendedGrantReason{noCamera, noShare}},
		{name: "operator, voice switched off", channel: inC, set: func(t *testing.T, f *scopeFixture) {
			_, err := f.s.SetVoiceAllowed(ctx, f.ownerA, f.owner.ID, f.op.ID, false)
			mustDo(t, err)
		}, grant: noVoice, join: noVoice, uses: []schema.SuspendedGrantReason{noCamera, noShare}},
		{name: "operator, no use_camera", channel: inC, set: cells(schema.PermUseCamera), uses: []schema.SuspendedGrantReason{noCamera}},
		{name: "operator, no share_screen", channel: inC, set: cells(schema.PermShareScreen), uses: []schema.SuspendedGrantReason{noShare}},
		{name: "operator, neither camera nor share", channel: inC, set: cells(schema.PermUseCamera, schema.PermShareScreen),
			uses: []schema.SuspendedGrantReason{noCamera, noShare}},
		{name: "operator, no post right", channel: inC, set: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "UPDATE channels SET posting = 'managers' WHERE id = ?", f.c.ID)
		}},
	} {
		for _, half := range []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk} {
			sponsor := func(f *scopeFixture) Principal {
				if sc.owned {
					return f.owner
				}
				return f.op
			}
			t.Run(sc.name+"/"+string(half)+"/write", func(t *testing.T) {
				f := newScopeFixture(t)
				if sc.owned {
					f.ownerSponsors(t)
				}
				ch := sc.channel(f)
				sc.set(t, f)
				_, _, err := f.s.PutAgentManifest(ctx, principalActor(sponsor(f).ID), f.agent.ID, withVoiceJoin(only(ch, half)))
				var exceeds *DelegationExceedsSponsorError
				switch {
				case sc.owned:
					mustDo(t, err)
				case sc.grant == "":
					if !errors.Is(err, ErrAgentScopeRequestNeeded) {
						t.Errorf("write = %v, want it held for approval", err)
					}
				case !errors.As(err, &exceeds):
					t.Errorf("write = %v, want DelegationExceedsSponsorError", err)
				case sc.join != "":
					if exceeds.Grant != (schema.SuspendedGrantV1{Capability: schema.CapabilityVoiceJoin}) {
						t.Errorf("refusal names %+v, want voice.join", exceeds.Grant)
					}
				case exceeds.Grant != (schema.SuspendedGrantV1{ChannelID: ch.ID, ChannelPermission: half}):
					t.Errorf("refusal names %+v, want %s in the channel, and no reason", exceeds.Grant, half)
				}
				// The grant without the capability is held to its own row.
				_, _, err = f.s.PutAgentManifest(ctx, principalActor(sponsor(f).ID), f.agent.ID, only(ch, half))
				if over := errors.As(err, &exceeds); !sc.owned && over != (sc.grant != "") {
					t.Errorf("the grant alone = %v, want above the ceiling: %v", err, sc.grant != "")
				}
			})
			t.Run(sc.name+"/"+string(half)+"/use and change", func(t *testing.T) {
				f := newScopeFixture(t)
				ch := sc.channel(f)
				// Written within an owner's ceiling, which is none, then
				// moved to the sponsor under test: the move is the change.
				f.ownerSponsors(t)
				f.hostWrites(t, withVoiceJoin(only(ch, half)))
				_, err := f.s.AddChannelMember(ctx, "system", ch.ID, f.agent.ID, 0)
				mustDo(t, err)
				sc.set(t, f)
				if !sc.owned {
					_, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, f.agent.ID, f.op.ID)
					mustDo(t, err)
				}
				cred := f.hostCred(t, f.agent.ID)

				var list []schema.SuspendedGrantV1
				var rows []string
				add := func(g schema.SuspendedGrantV1, key string) {
					list = append(list, g)
					rows = append(rows, fmt.Sprintf("grant=%s reason=%s sponsor=%s", key, g.Reason, principalActor(f.op.ID)))
				}
				key := fmt.Sprintf("channel:%d/%s", ch.ID, half)
				if sc.grant != "" {
					add(schema.SuspendedGrantV1{ChannelID: ch.ID, ChannelPermission: half, Reason: sc.grant}, key)
				}
				if half == schema.ChannelPermissionVoiceTalk {
					for _, use := range sc.uses {
						add(schema.SuspendedGrantV1{ChannelID: ch.ID, ChannelPermission: half, Reason: use},
							key+map[schema.SuspendedGrantReason]string{noCamera: "/camera", noShare: "/screen_share"}[use])
					}
				}
				if sc.join != "" {
					add(schema.SuspendedGrantV1{Capability: schema.CapabilityVoiceJoin, Reason: sc.join}, "capability:voice.join")
				}
				slices.Sort(rows)

				got, err := f.s.AgentSuspendedGrants(ctx, f.agent.ID)
				mustDo(t, err)
				if !reflect.DeepEqual(got, list) {
					t.Errorf("suspended = %+v, want %+v", got, list)
				}
				if audited := f.suspensionDetails(t, schema.AuditActionAgentGrantSuspended, 0); !slices.Equal(audited, rows) {
					t.Errorf("agent_grant_suspended rows %q, want %q", audited, rows)
				}
				v, err := f.s.AgentVoiceIn(ctx, f.agent.ID, ch.ID, cred)
				mustDo(t, err)
				in := sc.grant == ""
				if v.Listen != (in && half == schema.ChannelPermissionVoiceListen) || v.Talk != (in && half == schema.ChannelPermissionVoiceTalk) {
					t.Errorf("voice = %+v, want %s: %v", v, half, in)
				}
				for perm, lacks := range map[schema.Permission]schema.SuspendedGrantReason{schema.PermUseCamera: noCamera, schema.PermShareScreen: noShare} {
					held, err := f.s.AgentMediaHeld(ctx, f.agent.ID, perm)
					mustDo(t, err)
					if want := !slices.Contains(sc.uses, lacks); held != want {
						t.Errorf("the agent holds %s: %v, want %v", perm, held, want)
					}
				}
			})
		}
	}
}

// TestVoiceJoinNeedsAVoiceGrant: voice.join is added only beside a voice grant
// within the ceiling, whoever writes, and by an owner who sponsors as it is.
func TestVoiceJoinNeedsAVoiceGrant(t *testing.T) {
	ctx := context.Background()
	talk := schema.ChannelPermissionVoiceTalk
	for _, tt := range []struct {
		name  string
		owned bool
		req   func(f *scopeFixture) schema.PutAgentManifestRequestV1
		over  bool
	}{
		{"alone", false, func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(grantReq(rw(f.c.ID))) }, true},
		{"with a grant in the ceiling", false, func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID, talk)) }, false},
		{"alone, an owner sponsoring", true, func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(grantReq(rw(f.c.ID))) }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			if tt.owned {
				f.ownerSponsors(t)
			}
			for _, actor := range []string{f.ownerA, "system"} {
				_, _, err := f.s.PutAgentManifest(ctx, actor, f.agent.ID, tt.req(f))
				var exceeds *DelegationExceedsSponsorError
				if over := errors.As(err, &exceeds); over != tt.over || (!over && err != nil) {
					t.Fatalf("%s writes: %v, want above the ceiling %v", actor, err, tt.over)
				}
				if tt.over && exceeds.Grant.Capability != schema.CapabilityVoiceJoin {
					t.Errorf("the refusal names %+v", exceeds.Grant)
				}
			}
		})
	}
	t.Run("a stored voice grant is enough once the sponsor is in", func(t *testing.T) {
		f := newScopeFixture(t)
		f.hostWrites(t, voiceReq(f.c.ID, talk))
		_, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID)
		mustDo(t, err)
		var exceeds *DelegationExceedsSponsorError
		if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, withVoiceJoin(voiceReq(f.c.ID, talk))); !errors.As(err, &exceeds) {
			t.Fatalf("beside a suspended grant = %v, want above the ceiling", err)
		}
		_, err = f.s.JoinChannel(ctx, f.c.ID, f.op.ID, time.Now())
		mustDo(t, err)
		_, _, err = f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, withVoiceJoin(voiceReq(f.c.ID, talk)))
		mustDo(t, err)
	})
}

// TestSponsorVoiceChanges: each change that takes voice, the camera or the
// share from a sponsor suspends that and nothing else, audited and noticed in
// the change's transaction, and the change that gives it back restores it.
func TestSponsorVoiceChanges(t *testing.T) {
	ctx := context.Background()
	voice := func(on bool) func(*testing.T, *scopeFixture) {
		return func(t *testing.T, f *scopeFixture) {
			_, err := f.s.SetVoiceAllowed(ctx, f.ownerA, f.owner.ID, f.op.ID, on)
			mustDo(t, err)
		}
	}
	cells := func(on bool, perms ...schema.Permission) func(*testing.T, *scopeFixture) {
		return func(t *testing.T, f *scopeFixture) { f.putCells(t, on, perms...) }
	}
	for _, tt := range []struct {
		name         string
		lose, regain func(t *testing.T, f *scopeFixture)
		// lost and back are the grants of the audit rows, "c" for the
		// channel's; back is lost when nil.
		lost, back []string
		// voice, camera and share are what the agent has left.
		voice, camera, share bool
	}{
		{name: "the channel", lose: func(t *testing.T, f *scopeFixture) {
			_, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID)
			mustDo(t, err)
			// An operator's standing brings nothing back.
			_, err = f.s.AddChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, 0)
			mustDo(t, err)
		}, regain: func(t *testing.T, f *scopeFixture) {
			_, err := f.s.RemoveChannelMember(ctx, f.ownerA, f.c.ID, f.op.ID, f.owner.ID)
			mustDo(t, err)
			_, err = f.s.JoinChannel(ctx, f.c.ID, f.op.ID, time.Now())
			mustDo(t, err)
		}, lost: []string{"c/read", "c/voice_listen", "c/voice_talk"}, camera: true, share: true},
		{name: "the voice switch", lose: voice(false), regain: voice(true),
			lost: []string{"capability:voice.join", "c/voice_listen", "c/voice_talk", "c/voice_talk/camera", "c/voice_talk/screen_share"}},
		{name: "every cell", lose: cells(false, allVoicePerms...), regain: cells(true, allVoicePerms...),
			lost: []string{"capability:voice.join", "c/voice_listen", "c/voice_talk", "c/voice_talk/camera", "c/voice_talk/screen_share"}},
		{name: "use_camera", lose: cells(false, schema.PermUseCamera), regain: cells(true, schema.PermUseCamera),
			lost: []string{"c/voice_talk/camera"}, voice: true, share: true},
		{name: "share_screen", lose: cells(false, schema.PermShareScreen), regain: cells(true, schema.PermShareScreen),
			lost: []string{"c/voice_talk/screen_share"}, voice: true, camera: true},
		// Both are recorded, and each is lifted for itself.
		{name: "both, and only the share given back", lose: cells(false, schema.PermUseCamera, schema.PermShareScreen),
			regain: cells(true, schema.PermShareScreen), voice: true,
			lost: []string{"c/voice_talk/camera", "c/voice_talk/screen_share"}, back: []string{"c/voice_talk/screen_share"}},
		{name: "both, and only the camera given back", lose: cells(false, schema.PermUseCamera, schema.PermShareScreen),
			regain: cells(true, schema.PermUseCamera), voice: true,
			lost: []string{"c/voice_talk/camera", "c/voice_talk/screen_share"}, back: []string{"c/voice_talk/camera"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			cred := f.voiceAgent(t, withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)))
			requireHeld := func(when string, voice, camera, share bool) {
				t.Helper()
				v, err := f.s.AgentVoiceIn(ctx, f.agent.ID, f.c.ID, cred)
				mustDo(t, err)
				if v.Listen != voice || v.Talk != voice {
					t.Errorf("%s: voice = %+v, want %v", when, v, voice)
				}
				for perm, want := range map[schema.Permission]bool{schema.PermUseCamera: camera, schema.PermShareScreen: share} {
					if held, err := f.s.AgentMediaHeld(ctx, f.agent.ID, perm); err != nil || held != want {
						t.Errorf("%s: the agent holds %s: %v (%v), want %v", when, perm, held, err, want)
					}
				}
			}
			grants := func(action string, keys []string) {
				t.Helper()
				var out []string
				for _, d := range f.suspensionDetails(t, action, 0) {
					g, _, _ := strings.Cut(strings.TrimPrefix(d, "grant="), " ")
					out = append(out, strings.Replace(g, fmt.Sprintf("channel:%d/", f.c.ID), "c/", 1))
				}
				if !slices.Equal(out, keys) {
					t.Errorf("%s rows for %q, want %q", action, out, keys)
				}
			}
			requireHeld("before", true, true, true)
			grants(schema.AuditActionAgentGrantSuspended, nil)

			tt.lose(t, f)
			requireHeld("after the loss", tt.voice, tt.camera, tt.share)
			grants(schema.AuditActionAgentGrantSuspended, tt.lost)
			grants(schema.AuditActionAgentGrantRestored, nil)
			for _, who := range []Principal{f.owner, f.owner2, f.op} {
				if n := f.overNotices(t, who.ID); n != 1 {
					t.Errorf("%s has %d notices, want 1", who.Name, n)
				}
			}
			if n := f.overNotices(t, f.op2.ID); n != 0 {
				t.Errorf("an operator with no part in it was told")
			}

			back := tt.back
			if back == nil {
				back = tt.lost
			}
			tt.regain(t, f)
			grants(schema.AuditActionAgentGrantSuspended, tt.lost)
			grants(schema.AuditActionAgentGrantRestored, back)
			requireHeld("after the return", true, slices.Contains(back, "c/voice_talk/camera") || tt.camera, slices.Contains(back, "c/voice_talk/screen_share") || tt.share)
			left, err := f.s.AgentSuspendedGrants(ctx, f.agent.ID)
			mustDo(t, err)
			if len(left) != len(tt.lost)-len(back) {
				t.Errorf("still suspended: %+v, want %d", left, len(tt.lost)-len(back))
			}
		})
	}
}

// TestVoiceSuspensionsInADryRun: a dry run counts the grants a change would
// suspend, a voice_talk once however many of its uses go, and suspends none.
func TestVoiceSuspensionsInADryRun(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// off is the cells taken; nil is the sponsor's voice switch.
		off  []schema.Permission
		want int
	}{
		{"the camera", []schema.Permission{schema.PermUseCamera}, 1},
		{"the camera and the share", []schema.Permission{schema.PermUseCamera, schema.PermShareScreen}, 1},
		{"voice", allVoicePerms, 3},
		{"the sponsor's switch", nil, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			f.hostWrites(t, withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)))
			var got DryRunConsequences
			if tt.off == nil {
				_, c, err := f.s.SetVoiceAllowedDry(ctx, f.ownerA, f.owner.ID, f.op.ID, false)
				mustDo(t, err)
				got = c
			} else {
				doc, err := f.s.Permissions(ctx)
				mustDo(t, err)
				req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
				for _, p := range tt.off {
					for _, role := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
						req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: role})
					}
				}
				dry, err := f.s.PutPermissionsDry(ctx, f.ownerA, f.owner.ID, req, time.Now())
				mustDo(t, err)
				got = dry.Consequences
			}
			if got.AgentGrants != tt.want || !slices.Equal(got.GrantAgents, []int64{f.agent.ID}) {
				t.Errorf("%d grants of agents %v, want %d of the agent's", got.AgentGrants, got.GrantAgents, tt.want)
			}
			if rows := f.suspensionDetails(t, schema.AuditActionAgentGrantSuspended, 0); len(rows) != 0 {
				t.Errorf("the dry run suspended %q", rows)
			}
		})
	}
}
