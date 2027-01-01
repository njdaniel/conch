package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/pkg/schema"
)

// The moderator's mute (issue #3607, docs/design/moderation.md §12). lena has
// her camera and her microphone on, and otto, a real conch-voice, hears her.
// The operator mutes her for everyone: the sound stops and the camera goes on,
// on the same connection and as the same track. She joins again, with the
// token LiveKit sent her before the mute and with a new one, and stays silent.
// After the lift she presses her key again and otto hears her.

func (l *live) mutedForEveryone(ctx context.Context) error {
	h, d := l.h, l.d
	if l.voiceBin == "" {
		h.say("SKIP muted for everyone (it needs a listener): %s", l.voiceSkip)
		return nil
	}
	channelID, err := d.createChannel("hush")
	if err != nil {
		return err
	}
	lena, err := h.newPerson(d, "lena", "hush")
	if err != nil {
		return err
	}
	otto, err := h.newPerson(d, "otto", "hush")
	if err != nil {
		return err
	}
	dir, err := h.mkdir("servermute-")
	if err != nil {
		return err
	}
	tone := filepath.Join(dir, "tone.ogg")
	if err := writePlaybackTone(tone, 600); err != nil {
		return err
	}
	hostPort := strings.TrimPrefix(l.srv.WSURL, "ws://")

	started := time.Now()
	ears, err := l.startVoiceClient(otto, "hush", "none", 0)
	if err != nil {
		return err
	}
	if _, err := ears.wait("connected", 60*time.Second, started, connectionConnected); err != nil {
		return err
	}
	// hears checks three seconds of what otto hears, from now.
	hears := func(what string, want map[string]int) error {
		from := time.Now().Add(hearMargin)
		to, err := ears.waitStats(3, from)
		if err != nil {
			return err
		}
		return ears.heard(what, from, to, 3, want)
	}

	// lena: a tone for a microphone and lk's demo video for a camera.
	sess, err := h.session(lena, "hush")
	if err != nil {
		return err
	}
	room := sess.Rooms[0].Room
	gate := newTrackFilter(true, sources(map[string]uint64{"demo": lkSourceCamera}))
	lk, err := h.startLK(l.lkBin, hostPort, sess.Rooms[0].Token, gate.Filter, "--publish-demo", "--publish", tone)
	if err != nil {
		return err
	}
	defer lk.Stop()
	select {
	case <-gate.Held():
	case <-time.After(60 * time.Second):
		return errors.New("lena's lk did not try to publish its camera within 60 s")
	case <-ctx.Done():
		return errInterrupted
	}
	if _, err := mustCamera(lena, "hush", ""); err != nil {
		return err
	}
	gate.Release()
	var before lkit.Participant
	var camera lkit.Track
	if err := waitForOrFail("lena's camera and microphone", 60*time.Second, func() (bool, string, error) {
		ok, p, saw := l.lkHas(room, lena.id)
		if !ok {
			if lk.Exited() {
				return false, "", errors.New("lk exited: " + lk.Tail())
			}
			return false, saw, nil
		}
		cam, has := lkTrack(p, "CAMERA", lkSourceCamera)
		_, mic := p.Mic()
		before, camera = p, cam
		return has && mic, fmt.Sprintf("sources %v", p.Sources()), nil
	}); err != nil {
		return err
	}
	speaking := map[string]int{identity(lena.id): toneShare}
	if err := waitFor("otto to hear lena at all", 30*time.Second, func() (bool, string) {
		now := time.Now()
		return ears.heard("", now.Add(-2500*time.Millisecond), now, 1, speaking) == nil, "not yet"
	}); err != nil {
		return err
	}
	if err := hears("before the mute", speaking); err != nil {
		return err
	}

	mute := fmt.Sprintf("/v1/channels/hush/voice/participants/%d/mute", lena.id)
	rotated, err := l.rotations()
	if err != nil {
		return err
	}
	tokens := lk.Relay.IssuedTokens()
	if len(tokens) == 0 {
		return errors.New("LiveKit sent lena no token of its own before the mute")
	}
	old := tokens[len(tokens)-1]
	if err := h.checkLiveKitTokenGrant(old, d.lk, identity(lena.id), room, false, true); err != nil {
		return fmt.Errorf("LiveKit's token for lena before the mute, which must have her microphone: %w", err)
	}
	if err := expectRefusal("a plain member muting lena", otto.api, http.MethodPut, mute, http.StatusForbidden, "forbidden"); err != nil {
		return err
	}
	if err := hears("after a refused mute", speaking); err != nil {
		return err
	}

	// The mute. The answer comes after LiveKit has taken the microphone.
	asked := time.Now()
	if err := d.operator.call(http.MethodPut, mute, nil, nil); err != nil {
		return fmt.Errorf("mute lena: %w", err)
	}
	took := time.Since(asked)
	ok, p, saw := l.lkHas(room, lena.id)
	if !ok || p.SID != before.SID {
		return fmt.Errorf("the mute broke lena's connection (%s)", saw)
	}
	if _, mic := p.Mic(); mic {
		return fmt.Errorf("LiveKit still lists lena's microphone after the mute: sources %v", p.Sources())
	}
	if err := checkMutedPermission(p.Permission); err != nil {
		return fmt.Errorf("a muted lena with a camera: %w", err)
	}
	if err := hears("while lena is muted", nil); err != nil {
		return err
	}
	// The camera is the same track of the same connection, also after the
	// passes that follow (one comes at least every 5 s).
	for range 3 {
		ok, p, saw := l.lkHas(room, lena.id)
		if cam, has := lkTrack(p, "CAMERA", lkSourceCamera); !ok || p.SID != before.SID || !has || cam.SID != camera.SID || cam.Muted {
			return fmt.Errorf("the mute touched lena's camera: %s, sources %v", saw, p.Sources())
		}
		if err := checkMutedPermission(p.Permission); err != nil {
			return fmt.Errorf("a muted lena with a camera, later: %w", err)
		}
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return errInterrupted
		}
	}
	if shown, _, err := presenceMuted(otto, "hush", lena.id); err != nil {
		return err
	} else if !shown {
		return errors.New("presence v3 does not show lena as muted by a moderator")
	}
	h.say("ok   muted for everyone: otto heard lena's tone; a plain member's mute was 403; the operator's was answered in %s with lena's microphone gone from LiveKit, otto heard nothing, and her camera went on as the same track of the same connection (permission: camera only)", took.Round(time.Millisecond))

	// She leaves and joins again on LiveKit's token from before
	// the mute: a pass closes the microphone.
	lk.Stop()
	if err := waitFor("lena to be gone", 60*time.Second, func() (bool, string) { return l.lkGone(room, lena.id) }); err != nil {
		return err
	}
	again, err := h.startLK(l.lkBin, hostPort, old, nil, "--publish", tone)
	if err != nil {
		return err
	}
	defer again.Stop()
	joined, opened := time.Time{}, 0
	if err := waitForOrFail("a pass to close lena's microphone after she joined again on the old token", 60*time.Second, func() (bool, string, error) {
		ok, p, saw := l.lkHas(room, lena.id)
		if !ok {
			if again.Exited() {
				return false, "", errors.New("lk exited: " + again.Tail())
			}
			return false, saw, nil
		}
		if joined.IsZero() {
			joined = time.Now()
		}
		_, mic := p.Mic()
		if mic || p.MayPublishMic() {
			opened++
		}
		// Not no permission at all: her camera's claim outlives her
		// connection by a few seconds.
		return !mic && !p.MayPublishMic(), fmt.Sprintf("permission %v", p.Permission), nil
	}); err != nil {
		return err
	}
	closed := time.Since(joined)
	if err := hears("after lena joined again on the token from before the mute", nil); err != nil {
		return err
	}
	again.Stop()
	if err := waitFor("lena to be gone again", 60*time.Second, func() (bool, string) { return l.lkGone(room, lena.id) }); err != nil {
		return err
	}

	// A new session: the token has no microphone, and LiveKit refuses one for
	// as long as lk tries.
	fresh, err := h.session(lena, "hush")
	if err != nil {
		return err
	}
	if fresh.Rooms[0].CanPublish || fresh.Rooms[0].Room != room {
		return fmt.Errorf("a muted lena's new session: can_publish=%v, same room=%v; want no microphone in the same room", fresh.Rooms[0].CanPublish, fresh.Rooms[0].Room == room)
	}
	third, err := h.startLK(l.lkBin, hostPort, fresh.Rooms[0].Token, nil, "--publish", tone)
	if err != nil {
		return err
	}
	defer third.Stop()
	if err := waitFor("LiveKit to list lena on her new token", 60*time.Second, func() (bool, string) {
		ok, _, saw := l.lkHas(room, lena.id)
		return ok, saw
	}); err != nil {
		return err
	}
	if err := hears("after lena joined again with a new session", nil); err != nil {
		return err
	}
	if ok, p, _ := l.lkHas(room, lena.id); ok {
		if _, mic := p.Mic(); mic {
			return errors.New("a muted lena published a microphone on a new token")
		}
	}
	third.Stop()
	if err := waitFor("lena to be gone a third time", 60*time.Second, func() (bool, string) { return l.lkGone(room, lena.id) }); err != nil {
		return err
	}
	h.say("ok   muted for everyone: lena stayed silent after joining again, on LiveKit's own token from before the mute (its microphone was closed %s after LiveKit listed her; %d looks at LiveKit before that saw it open) and on a new session, whose token has no microphone", closed.Round(10*time.Millisecond), opened)

	// The lift, and a real client's press.
	if err := d.operator.call(http.MethodDelete, mute, nil, nil); err != nil {
		return fmt.Errorf("lift lena's mute: %w", err)
	}
	started = time.Now()
	voice, err := l.startVoiceClient(lena, "hush", fmt.Sprintf("tone:%d", toneAnn), toneAnn)
	if err != nil {
		return err
	}
	if _, err := voice.wait("ready to talk", 60*time.Second, started, readyToTalk); err != nil {
		return err
	}
	if err := waitFor("presence v3 to list lena, and not as muted", 30*time.Second, func() (bool, string) {
		muted, listed, err := presenceMuted(otto, "hush", lena.id)
		return err == nil && listed && !muted, fmt.Sprintf("listed %v, muted %v (%s)", listed, muted, exitText(err))
	}); err != nil {
		return err
	}
	if err := hears("after the lift, with no key held", nil); err != nil {
		return err
	}
	if err := voice.say("down"); err != nil {
		return err
	}
	if err := hears("after the lift, while lena holds her key", map[string]int{identity(lena.id): toneAnn}); err != nil {
		return err
	}
	if err := voice.say("up"); err != nil {
		return err
	}
	for _, c := range []*voiceClient{voice, ears} {
		if err := c.say("quit"); err != nil {
			return err
		}
		select {
		case <-c.done:
		case <-time.After(30 * time.Second):
			return fmt.Errorf("%s's conch-voice was still running 30 s after quit", c.who.name)
		}
	}

	if n, err := l.rotations(); err != nil || n != rotated {
		return fmt.Errorf("the mute rotated a room: %d rotations, was %d (%s)", n, rotated, exitText(err))
	}
	for _, action := range []string{schema.AuditActionVoiceServerMuted, schema.AuditActionVoiceServerUnmuted} {
		rows, err := d.auditRows(action)
		if err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].Subject != fmt.Sprintf("channel:%d", channelID) || !strings.Contains(rows[0].Detail, fmt.Sprintf("principal=%d", lena.id)) {
			return fmt.Errorf("%s rows are %+v, want one for lena", action, rows)
		}
	}
	h.say("ok   muted for everyone: after the lift lena pressed her key in conch-voice and otto heard her; one voice_server_muted and one voice_server_unmuted row, and no room rotated")
	return nil
}

// presenceMuted reads version 3 of channel's presence as viewer: whether it
// shows the principal as muted by a moderator, and at all.
func presenceMuted(viewer *person, channel string, id int64) (muted, listed bool, err error) {
	var doc schema.VoicePresenceV3
	path := "/v1/channels/" + channel + "/voice?" + schema.VoicePresenceSchemaParam + "=" + schema.VoicePresenceSchemaV3
	if err := viewer.api.call(http.MethodGet, path, nil, &doc); err != nil {
		return false, false, err
	}
	for _, r := range doc.Rooms {
		for _, p := range r.Participants {
			if p.PrincipalID == id {
				return p.ServerMuted, true, nil
			}
		}
	}
	return false, false, nil
}
