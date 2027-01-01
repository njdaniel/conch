package server

import (
	"context"
	"fmt"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// publishInput is what a caller of setPublishPermission knows about the
// participant it writes for.
//
// canPublish is the person's own grant, never more: the room's
// (voiceRoomPublishes) where the caller knows the participant holds it, else
// what LiveKit last reported, so that a listen-only participant is never made
// a publisher by losing a share. It means nothing for a companion or a viewer,
// which the function never lets publish a microphone.
//
// canSubscribe is a companion's or viewer's own, as the pass listed it or as
// GetParticipant answered, false when unknown, so that a publish-only
// participant never gains the right to receive. It means nothing for a person,
// whose permission always receives (it is what the join token grants).
//
// share says the caller is granting the room's screen share to this
// participant (a claim), not withdrawing it. Every withdrawal and rollback
// of the share passes false: they are made because the person does not, or
// must no longer, hold the share, and a caller that is taking back a grant
// while the claim is still recorded (a room rotated under it) must not be
// handed the share again by a read of that claim. A write the camera makes (a
// camera's grant, its stop, a pass's camera withdrawal) is not about the
// share, and passes what the person holds now: shareHeldLocked, read under
// the room's claims, the one place that term is worked out for them, so a
// camera's stop never drops a share (issue #1241).
//
// A listen-only person (canPublish false) is written the join token's own
// listen-only grant: canPublish false with the microphone named, which LiveKit
// reads as nothing to publish (docs/design/webcam-video.md §4.3's "none";
// decided in #1241, so a withdrawal is exactly what the token granted).
//
// audio says the share's holder has consented to their companion publishing
// the share's sound (issue #898): the companion is granted screen_share_audio
// beside the screen. It means nothing without share, and nothing for a
// person, whose share grant always carries the sound (VoiceShareV1.audio).
// Every withdrawal passes false; the consent is read, under the room's
// claims, from the share it belongs to (voiceShare.companionAudio: a consent
// naming the companion, issue #1853), never from a
// snapshot.
type publishInput struct {
	canPublish   bool
	canSubscribe bool
	share        bool
	audio        bool
}

// publishPermission is the one place a permission conchd writes for a
// participant is worked out (ADR-015 decision 5, docs/design/webcam-video.md
// §4.3). It is pure: share and camera are what the participant holds, each
// term adds only its own sources, so the camera never takes the share's
// sources away and the share never takes the camera's.
//
//   - a person who may not publish: no share and no camera, whatever they hold
//     (the bundled form with neither is the join token's, which LiveKit reads
//     as nothing to publish when canPublish is false);
//   - a person in voice: the microphone, with the screen share's two sources
//     while they hold the share, and the camera while they hold a camera claim;
//   - a person a moderator muted for everyone (docs/design/moderation.md
//     §12.3): the same without the microphone, and the listen-only permission
//     when that leaves nothing;
//   - a companion (p<id>.screen): the screen while the person holds the share,
//     and the share's sound as well while they have consented to it (issue
//     #898); nothing otherwise. It never gets the camera until the desktop
//     phase (§9), so camera is not consulted for it;
//   - a viewer (p<id>.view): nothing.
//
// muted is not consulted for the companion and the viewer, which never get a
// microphone.
func publishPermission(role voiceRole, in publishInput, camera, muted bool) livekit.Permission {
	switch role {
	case voiceRolePerson:
		if !in.canPublish || muted && !in.share && !camera {
			return livekit.Permission{}
		}
		return livekit.Permission{CanPublish: true, ScreenShare: in.share, Camera: camera, NoMicrophone: muted}
	case voiceRoleScreen:
		switch {
		case in.share && in.audio:
			return livekit.SourcePermission(in.canSubscribe, true, livekit.SourceScreenShare, livekit.SourceScreenShareAudio)
		case in.share:
			return livekit.SourcePermission(in.canSubscribe, true, livekit.SourceScreenShare)
		}
	}
	return livekit.SourcePermission(in.canSubscribe, false)
}

// setPublishPermission writes the permission of principalID's participant in
// role to roomName: the only call of LiveKit's UpdateParticipant in this
// package (TestUpdateParticipantStaysInThePermissionFunction). LiveKit
// replaces a permission whole, so every grant, withdrawal and rollback is one
// call to this, and a change to one term cannot take another's away.
//
// It sends the permission alone, so an agent keeps the name and the attributes
// that mark it (issue #3244).
//
// The caller holds the room's claims (voiceRoomState.claims), which is what
// serializes every write of one participant's permission. The camera term is
// read here, at the moment of writing, from the person's current claims in r
// (cameraHeldLocked, issue #1241), never from a snapshot a pass carried in,
// so that a share's grant or withdrawal never takes a camera down, and one
// claimed between a pass's plan and its withdrawal stands. r is the room the
// caller holds the claims of, passed down and never looked up again by name:
// a late write for a room a rotation forgot must read that room's claims
// (none: cameraHeldLocked is false once it is retired), not its successor's.
// found is false, with a nil error, when nobody by that identity is in the
// room.
//
// An agent is held here to the grants its manifest has at the moment of
// writing (permissionTerms), whatever in says: a permission is replaced
// whole, so granting a screen to an agent that may only talk must not hand it
// the right to receive, and taking a share from one that may only listen must
// not hand it a microphone. A read that fails writes nothing and is an error,
// which every caller treats as LiveKit not having done it.
//
// Whether a moderator muted the person for everyone is read here too, from the
// database and for the same reason: whoever grants a camera also writes the
// microphone, and no caller has to know about the mute. A mute saved after
// this read and before LiveKit has the permission is not lost: whoever saved
// it calls this function next (applyVoiceMute), and gets the room's claims
// only when this write is done.
func (p *voicePoller) setPublishPermission(ctx context.Context, r *voiceRoomState, principalID int64, role voiceRole, in publishInput) (found bool, err error) {
	terms, err := p.s.permissionTerms(ctx, r.channelID, principalID)
	if err != nil {
		return false, fmt.Errorf("voice: read what the participant may do: %w", err)
	}
	in.canPublish, in.canSubscribe, in.share = in.canPublish && terms.talk, in.canSubscribe && terms.listen, in.share && terms.talk
	muted := false
	if role == voiceRolePerson {
		if muted, err = p.voiceMuted(ctx, r.channelID, principalID); err != nil {
			return false, fmt.Errorf("voice: read whether the participant is muted: %w", err)
		}
	}
	p.mu.Lock()
	camera := p.cameraHeldLocked(r, principalID)
	if role == voiceRolePerson {
		p.noteMuteLocked(r, principalID, muted)
	}
	p.mu.Unlock()
	perm := publishPermission(role, in, camera, muted)
	if !terms.listen {
		perm = perm.WithoutSubscribe()
	}
	if terms.agent {
		// Before the write, so that a loss that comes after it finds it, also
		// when the write fails: LiveKit may have done it all the same.
		p.given.add(r.id, r.channelID, principalID, store.VoiceGiven{
			Listen: terms.listen && (role == voiceRolePerson || in.canSubscribe), Talk: perm.CanPublish,
			Share: perm.CanPublish && in.share, Camera: perm.CanPublish && camera && role == voiceRolePerson,
		})
	}
	return p.s.lk.UpdateParticipant(ctx, r.name, voiceParticipantIdentity(principalID, role), perm)
}
