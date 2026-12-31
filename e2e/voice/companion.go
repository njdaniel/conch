package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The companion scenario (issue #933, docs/design/voice-control-plane.md §13):
// a person in voice holds one connection, p<id>, and conchd issues a second
// participant under a derived identity: the companion p<id>.screen, which may
// publish a screen and nothing else, and the viewer p<id>.view, which
// publishes nothing. Everything here is checked in LiveKit itself: the claims
// of the signed tokens, the permission LiveKit reports for each connection,
// what it refuses to publish and what it delivers. The scenario then runs
// playback.go's B1/B2 audio-ownership and viewer-displacement checks (#935).

// companionChannel is the original scenario's channel unless a caller names
// another. The optional form keeps that scenario's calls unchanged.
func companionChannel(named []string) string {
	if len(named) > 0 {
		return named[0]
	}
	return "companion"
}

// requestCompanion asks for a companion or viewer token as p and returns the
// decoded answer, or the status and error code of a refusal.
func (h *harness) requestCompanion(p *person, req schema.VoiceCompanionRequestV1, channel ...string) (schema.VoiceCompanionResponseV1, int, string, error) {
	var resp schema.VoiceCompanionResponseV1
	status, data, err := p.api.do(http.MethodPost, "/v1/channels/"+companionChannel(channel)+"/voice/companion", req)
	if err != nil {
		return resp, status, "", err
	}
	if status != http.StatusOK {
		var e schema.Error
		_ = decodeStrict(data, &e)
		return resp, status, e.Code, nil
	}
	if err := decodeStrict(data, &resp); err != nil {
		return resp, status, "", fmt.Errorf("decode the companion response: %w", err)
	}
	h.secret("a companion join token", resp.Token)
	h.room(resp.Room)
	if err := resp.Validate(); err != nil {
		return resp, status, "", fmt.Errorf("the companion response does not satisfy the schema: %w", err)
	}
	if p.d.lk != nil {
		wantID := identity(p.id) + ".screen"
		if req.Publish == schema.VoiceCompanionPublishNone {
			wantID = identity(p.id) + ".view"
		}
		if resp.Identity != wantID || resp.Publish != req.Publish || resp.Subscribe != req.Subscribe {
			return resp, status, "", fmt.Errorf("the companion response names %s publish=%s subscribe=%v, want %s publish=%s subscribe=%v",
				resp.Identity, resp.Publish, resp.Subscribe, wantID, req.Publish, req.Subscribe)
		}
		if err := h.checkCompanionToken(resp.Token, p.d.lk, resp.Identity, resp.Room, req.Publish == schema.VoiceCompanionPublishScreen, req.Subscribe, resp.ExpiresAt.Time(), p.marks()); err != nil {
			return resp, status, "", fmt.Errorf("%s's companion token: %w", p.name, err)
		}
	}
	return resp, status, "", nil
}

// mustCompanion requests a companion and requires it to be granted. While the
// poller has not yet seen the person's own connection a screen companion is
// refused with voice_no_session; that is retried for up to 20 s.
func (h *harness) mustCompanion(p *person, req schema.VoiceCompanionRequestV1, channel ...string) (schema.VoiceCompanionResponseV1, error) {
	var resp schema.VoiceCompanionResponseV1
	err := waitForOrFail(p.name+" to be issued a companion", 20*time.Second, func() (bool, string, error) {
		r, status, code, err := h.requestCompanion(p, req, channel...)
		if err != nil {
			return false, "", err
		}
		if status == http.StatusOK {
			resp = r
			return true, "", nil
		}
		if status == http.StatusConflict && code == schema.ErrorCodeVoiceNoSession {
			return false, fmt.Sprintf("status %d %s", status, code), nil
		}
		return false, "", fmt.Errorf("status %d code %q", status, code)
	})
	return resp, err
}

// removeCompanion calls DELETE and requires 204.
func (p *person) removeCompanion(query string, channel ...string) error {
	status, _, err := p.api.do(http.MethodDelete, "/v1/channels/"+companionChannel(channel)+"/voice/companion"+query, nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("DELETE companion%s: status %d, want 204", query, status)
	}
	return nil
}

// requestCompanionAudio asks, as p, for p's companion to be granted the share's
// sound with scope (PUT /v1/channels/companion/voice/companion/audio, issue
// #898) and returns the decoded answer, or the status and error code of a
// refusal.
func requestCompanionAudio(p *person, scope schema.VoiceShareAudioScope, channel ...string) (schema.VoiceCompanionAudioV1, int, string, error) {
	var audio schema.VoiceCompanionAudioV1
	req := schema.VoiceCompanionAudioRequestV1{Scope: scope}
	status, data, err := p.api.do(http.MethodPut, "/v1/channels/"+companionChannel(channel)+"/voice/companion/audio", req)
	if err != nil || status != http.StatusOK {
		var e schema.Error
		_ = decodeStrict(data, &e)
		return audio, status, e.Code, err
	}
	if err := decodeStrict(data, &audio); err != nil {
		return audio, status, "", fmt.Errorf("decode the companion audio answer: %w", err)
	}
	if err := audio.Validate(); err != nil {
		return audio, status, "", fmt.Errorf("the companion audio answer does not satisfy the schema: %w", err)
	}
	return audio, status, "", nil
}

// checkCompanionPermission compares the permission LiveKit reports for a
// companion or a viewer with exactly its grant, field by field.
func checkCompanionPermission(perm map[string]any, publishScreen, canSubscribe bool) error {
	if publishScreen {
		return checkCompanionSources(perm, canSubscribe, "SCREEN_SHARE")
	}
	return checkCompanionSources(perm, canSubscribe)
}

// checkCompanionSources compares the permission LiveKit reports for a
// companion or a viewer with exactly a grant of the named sources, in order
// (none: a participant that publishes nothing), field by field.
func checkCompanionSources(perm map[string]any, canSubscribe bool, named ...string) error {
	sources := []any{}
	for _, s := range named {
		sources = append(sources, s)
	}
	publishScreen := len(named) > 0
	got := map[string]any{}
	for k, v := range perm {
		got[k] = v
	}
	// An empty source list may be reported as [] or left out.
	if v, ok := got["can_publish_sources"]; !ok || v == nil {
		got["can_publish_sources"] = []any{}
	}
	want := map[string]any{
		"can_subscribe":            canSubscribe,
		"can_publish":              publishScreen,
		"can_publish_data":         false,
		"can_publish_sources":      sources,
		"hidden":                   false,
		"recorder":                 false,
		"can_update_metadata":      false,
		"agent":                    false,
		"can_subscribe_metrics":    false,
		"can_manage_agent_session": false,
		// Reported since LiveKit 1.14.0, as in checkPublishPermission.
		"can_receive_sensitive_data": []any{},
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("permission is %v, want exactly %v", perm, want)
	}
	return nil
}

// lkHasIdentity asks LiveKit for the participant with exactly this identity.
func (l *live) lkHasIdentity(room, id string) (bool, lkit.Participant, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	parts, err := l.adm.ListParticipants(ctx, room)
	if err != nil {
		return false, lkit.Participant{}, err.Error()
	}
	var idents []string
	for _, p := range parts {
		idents = append(idents, p.Identity)
		if p.Identity == id {
			return true, p, ""
		}
	}
	return false, lkit.Participant{}, fmt.Sprintf("LiveKit lists %v", idents)
}

func (l *live) lkWaitHas(what, room, id string, hl *lkit.Headless) error {
	return waitForOrFail("LiveKit to list "+what, 60*time.Second, func() (bool, string, error) {
		ok, _, saw := l.lkHasIdentity(room, id)
		if !ok && hl != nil && hl.Exited() {
			return false, "", errors.New("lk exited: " + hl.Tail())
		}
		return ok, saw, nil
	})
}

func (l *live) lkWaitGone(what, room, id string, within time.Duration) error {
	return waitFor("LiveKit to stop listing "+what, within, func() (bool, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		parts, err := l.adm.ListParticipants(ctx, room)
		if lkit.RoomNotFound(err) {
			return true, ""
		}
		if err != nil {
			return false, err.Error()
		}
		for _, p := range parts {
			if p.Identity == id {
				return false, "LiveKit still lists it"
			}
		}
		return true, ""
	})
}

// companion is the scenario. cam is the person; wes watches.
func (l *live) companion(ctx context.Context) error {
	h, d := l.h, l.d
	channelID, err := d.createChannel("companion")
	if err != nil {
		return err
	}
	subject := fmt.Sprintf("channel:%d", channelID)
	cam, err := h.newPerson(d, "cam", "companion")
	if err != nil {
		return err
	}
	wes, err := h.newPerson(d, "wes", "companion")
	if err != nil {
		return err
	}
	dir, err := h.mkdir("companion-")
	if err != nil {
		return err
	}
	shareAudio := filepath.Join(dir, "share-audio.ogg")
	if err := lkit.WriteSilentOpus(shareAudio, 900); err != nil {
		return err
	}
	hostPort := strings.TrimPrefix(l.srv.WSURL, "ws://")
	screenReq := schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen, Subscribe: true}

	// Before the person has a connection there is nothing to join, and
	// nothing is issued.
	if _, status, code, err := h.requestCompanion(cam, screenReq); err != nil {
		return err
	} else if status != http.StatusConflict || code != schema.ErrorCodeVoiceNoSession {
		return fmt.Errorf("a companion before any session: status %d code %q, want 409 %s", status, code, schema.ErrorCodeVoiceNoSession)
	}

	// cam joins as herself, with a microphone. The session names the identity
	// her companion would have.
	sc, err := h.session(cam, "companion")
	if err != nil {
		return err
	}
	room := sc.Rooms[0].Room
	camHL, err := l.joinHeadless(sc.Rooms[0])
	if err != nil {
		return err
	}
	defer camHL.Stop()
	if err := l.lkWaitHas("cam", room, identity(cam.id), camHL); err != nil {
		return err
	}
	screenID, viewID := identity(cam.id)+".screen", identity(cam.id)+".view"

	// The companion: issued, its claims checked (requestCompanion), connected
	// on that token alone. Gated, so that it publishes only when the share is
	// granted. Both connections stay listed: a second connection under one
	// identity would have displaced the first, and these are two identities.
	comp, err := h.mustCompanion(cam, screenReq)
	if err != nil {
		return err
	}
	if comp.Room != room {
		return errors.New("the companion was given another room than the person's")
	}
	gate := lkit.NewShareFilter(true)
	compLK, err := h.startLK(l.lkBin, hostPort, comp.Token, gate.Filter, "--publish-demo")
	if err != nil {
		return err
	}
	defer compLK.Stop()
	if err := l.lkWaitHas("cam's companion", room, screenID, compLK); err != nil {
		return err
	}
	select {
	case <-gate.Held():
	case <-time.After(30 * time.Second):
		return errors.New("the companion's lk did not try to publish within 30 s")
	}
	// A companion issued while nothing is claimed has its screen withdrawn by
	// the next pass, until the person claims (§13). It is not removed.
	if err := waitFor("the unclaimed companion's screen to be withdrawn", 20*time.Second, func() (bool, string) {
		ok, p, saw := l.lkHasIdentity(room, screenID)
		if !ok {
			return false, saw
		}
		got := p.Permission["can_publish"]
		return got == false, fmt.Sprintf("can_publish=%v", got)
	}); err != nil {
		return err
	}
	if ok, p, saw := l.lkHasIdentity(room, screenID); !ok {
		return fmt.Errorf("the unclaimed companion left the room: %s", saw)
	} else if screen, audio := lkit.ShareTracks(p); screen || audio {
		return fmt.Errorf("the unclaimed companion published %v", p.Sources())
	}
	if ok, _, saw := l.lkHasIdentity(room, identity(cam.id)); !ok {
		return fmt.Errorf("cam's own connection is not listed beside her companion: %s", saw)
	}
	h.say("ok   companion issued: its token's claims are exactly screen_share only, no data, no microphone; both p%d and its .screen stay listed (no DUPLICATE_IDENTITY); unclaimed, its screen is withdrawn and it is not removed", cam.id)

	// cam claims. The claim is hers; the grant reaches her companion.
	before := len(compLK.Relay.IssuedTokens())
	if share, status, code, err := claimShare(cam, "companion"); err != nil {
		return err
	} else if status != http.StatusOK || share.PrincipalID != cam.id {
		return fmt.Errorf("cam claims the share: status %d code %q share %+v", status, code, share)
	}
	if err := waitFor("LiveKit to give cam's companion the screen again", 20*time.Second, func() (bool, string) {
		ok, p, saw := l.lkHasIdentity(room, screenID)
		if !ok {
			return false, saw
		}
		return checkCompanionPermission(p.Permission, true, true) == nil, fmt.Sprint(p.Permission)
	}); err != nil {
		return err
	}
	if err := waitFor("LiveKit to send the companion a token carrying the screen", 10*time.Second, func() (bool, string) {
		return len(compLK.Relay.IssuedTokens()) > before, "no token since the claim"
	}); err != nil {
		return err
	}
	gate.Release()
	if err := waitForOrFail("LiveKit to list the companion's screen", 30*time.Second, func() (bool, string, error) {
		ok, p, saw := l.lkHasIdentity(room, screenID)
		if !ok {
			if compLK.Exited() {
				return false, "", errors.New("lk exited: " + compLK.Tail())
			}
			return false, saw, nil
		}
		screen, audio := lkit.ShareTracks(p)
		if audio {
			return false, "", fmt.Errorf("the companion published share audio: %v", p.Sources())
		}
		return screen, fmt.Sprintf("sources %v", p.Sources()), nil
	}); err != nil {
		return err
	}
	// Presence: the person once, sharing, however many connections.
	if err := waitFor("wes's presence to show cam once, sharing", 30*time.Second, func() (bool, string) {
		doc, err := wes.presence("companion")
		if err != nil {
			return false, err.Error()
		}
		n, sharing := 0, false
		for _, r := range doc.Rooms {
			for _, p := range r.Participants {
				if p.PrincipalID == cam.id {
					n++
					sharing = p.Sharing
				}
			}
		}
		return n == 1 && sharing, fmt.Sprintf("cam listed %d times, sharing=%v", n, sharing)
	}); err != nil {
		return err
	}
	h.say("ok   claimed: the claim gave the companion exactly the screen; it published; presence shows cam once, sharing")

	// A second companion for cam is refused while the first is there.
	if err := waitFor("a second companion to be refused", 20*time.Second, func() (bool, string) {
		_, status, code, err := h.requestCompanion(cam, screenReq)
		if err != nil {
			return false, err.Error()
		}
		return status == http.StatusConflict && code == schema.ErrorCodeVoiceCompanionBusy, fmt.Sprintf("status %d code %q", status, code)
	}); err != nil {
		return err
	}

	// wes, on his own connection, watches cam's screen: it is a track of the
	// companion, found by its source.
	sw, err := h.session(wes, "companion")
	if err != nil {
		return err
	}
	watcher, err := h.startLK(l.lkBin, hostPort, sw.Rooms[0].Token, nil, "--auto-subscribe")
	if err != nil {
		return err
	}
	defer watcher.Stop()
	if err := waitFor("wes to be subscribed to cam's screen", 30*time.Second, func() (bool, string) {
		got := watcher.LogLines("track subscribed", `"participant": "`+screenID+`"`)
		return lkit.ContainsAll(got, `"source": "SCREEN_SHARE",`), fmt.Sprintf("%d subscriptions to the companion's tracks", len(got))
	}); err != nil {
		return err
	}

	// A viewer for cam: no parent needed beyond the entitlement, nothing
	// published, and the share is delivered to it.
	vreq := schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishNone, Subscribe: true}
	view, status, code, err := h.requestCompanion(cam, vreq)
	if err != nil {
		return fmt.Errorf("cam asks for a viewer: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("cam asks for a viewer: status %d code %q", status, code)
	}
	viewLK, err := h.startLK(l.lkBin, hostPort, view.Token, lkit.NewShareFilter(false).Filter, "--auto-subscribe", "--publish-demo")
	if err != nil {
		return err
	}
	defer viewLK.Stop()
	if err := l.lkWaitHas("cam's viewer", room, viewID, viewLK); err != nil {
		return err
	}
	if _, vp, _ := l.lkHasIdentity(room, viewID); true {
		if err := checkCompanionPermission(vp.Permission, false, true); err != nil {
			return fmt.Errorf("LiveKit's permission for the viewer: %w", err)
		}
	}
	if err := waitFor("the viewer to receive cam's screen", 30*time.Second, func() (bool, string) {
		got := viewLK.LogLines("track subscribed", `"participant": "`+screenID+`"`)
		return lkit.ContainsAll(got, `"source": "SCREEN_SHARE",`), fmt.Sprintf("%d subscriptions", len(got))
	}); err != nil {
		return err
	}
	// Its attempt to publish (the demo video, as a screen) is never answered.
	if err := waitForOrFail("the viewer's publish to be refused", 45*time.Second, func() (bool, string, error) {
		if ok, p, _ := l.lkHasIdentity(room, viewID); ok {
			if screen, audio := lkit.ShareTracks(p); screen || audio || len(p.Tracks) > 0 {
				return false, "", fmt.Errorf("the viewer published %v", p.Sources())
			}
		}
		return viewLK.Exited(), "lk is still trying to publish", nil
	}); err != nil {
		return err
	}
	if !strings.Contains(viewLK.Tail(), "timed out publishing track") {
		return fmt.Errorf("the viewer's lk exited without the refusal: %s", viewLK.Tail())
	}
	viewLK.Stop()
	h.say("ok   viewer: its token publishes nothing (LiveKit refused its publish), receives cam's screen; a viewer is not refused while a companion exists")

	// DELETE removes the companion and only it: cam's own connection and her
	// presence are untouched, and the claim stands.
	if err := cam.removeCompanion("?publish=screen"); err != nil {
		return err
	}
	if err := l.lkWaitGone("cam's companion", room, screenID, 20*time.Second); err != nil {
		return err
	}
	if ok, _, saw := l.lkHasIdentity(room, identity(cam.id)); !ok {
		return fmt.Errorf("DELETE removed cam's own connection: %s", saw)
	}
	if ok, _, _ := l.lkHas(room, wes.id); !ok {
		return errors.New("DELETE removed wes")
	}
	if _, status, code, err := h.requestCompanion(cam, schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen}); err != nil {
		return fmt.Errorf("a new publish-only companion after DELETE: %w", err)
	} else if status != http.StatusOK {
		return fmt.Errorf("a new publish-only companion after DELETE: status %d code %q", status, code)
	}
	h.say("ok   removed: DELETE took the companion out of LiveKit and nothing else; a new companion was issued at once")

	// The publish-only companion (sub-model B1): its permission forbids
	// receiving, and it is delivered nothing. It also cannot publish a
	// microphone.
	if err := cam.removeCompanion(""); err != nil {
		return err
	}
	b1, err := h.mustCompanion(cam, schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen})
	if err != nil {
		return err
	}
	b1LK, err := h.startLK(l.lkBin, hostPort, b1.Token, nil, "--auto-subscribe", "--publish", l.ogg)
	if err != nil {
		return err
	}
	defer b1LK.Stop()
	if err := l.lkWaitHas("the publish-only companion", room, screenID, b1LK); err != nil {
		return err
	}
	if _, p, _ := l.lkHasIdentity(room, screenID); true {
		// The share is still cam's, so the grant stands unless a pass took it.
		if p.Permission["can_subscribe"] != false {
			return fmt.Errorf("LiveKit's permission for the publish-only companion lets it receive: %v", p.Permission)
		}
	}
	if err := waitForOrFail("the companion's microphone to be refused", 45*time.Second, func() (bool, string, error) {
		if ok, p, _ := l.lkHasIdentity(room, screenID); ok {
			if _, mic := p.Mic(); mic {
				return false, "", fmt.Errorf("the companion published a microphone: %v", p.Sources())
			}
		}
		return b1LK.Exited(), "lk is still trying to publish", nil
	}); err != nil {
		return err
	}
	if !strings.Contains(b1LK.Tail(), "timed out publishing track") {
		return fmt.Errorf("the publish-only companion's lk exited without the refusal: %s", b1LK.Tail())
	}
	if got := b1LK.LogLines("track subscribed"); len(got) > 0 {
		return fmt.Errorf("the publish-only companion was delivered %d tracks", len(got))
	}
	b1LK.Stop()
	h.say("ok   publish-only companion: LiveKit's permission forbids receiving, it was delivered no track, and its microphone was refused")

	// Share audio is not in the companion's grant either (issue #898): a
	// fresh companion publishing the sound is refused by LiveKit. The same
	// attempt is made before any consent and again after the share stops.
	refuseAudio := func(when string) error {
		if err := cam.removeCompanion(""); err != nil {
			return err
		}
		snd, err := h.mustCompanion(cam, screenReq)
		if err != nil {
			return err
		}
		sndLK, err := h.startLK(l.lkBin, hostPort, snd.Token, lkit.NewShareFilter(false).Filter, "--publish", shareAudio)
		if err != nil {
			return err
		}
		defer sndLK.Stop()
		if err := waitForOrFail("the companion's share audio to be refused "+when, 45*time.Second, func() (bool, string, error) {
			if ok, p, _ := l.lkHasIdentity(room, screenID); ok {
				if _, audio := lkit.ShareTracks(p); audio {
					return false, "", fmt.Errorf("the companion published share audio %s: %v", when, p.Sources())
				}
			}
			return sndLK.Exited(), "lk is still trying to publish", nil
		}); err != nil {
			return err
		}
		if !strings.Contains(sndLK.Tail(), "timed out publishing track") {
			return fmt.Errorf("the companion's lk exited without the refusal %s: %s", when, sndLK.Tail())
		}
		return nil
	}
	if err := refuseAudio("before any consent"); err != nil {
		return err
	}
	h.say("ok   no share audio: LiveKit refused screen_share_audio from the companion before any consent")

	// With the holder's consent (PUT …/companion/audio, issue #898) the
	// connected companion is granted the sound beside the screen: LiveKit's
	// permission names both sources, a refreshed token follows, and the
	// held publish goes through. The consent is part of the share: its
	// answer carries the share's started_at.
	if err := cam.removeCompanion(""); err != nil {
		return err
	}
	aud, err := h.mustCompanion(cam, screenReq)
	if err != nil {
		return err
	}
	audGate := lkit.NewShareFilter(true)
	audLK, err := h.startLK(l.lkBin, hostPort, aud.Token, audGate.Filter, "--publish", shareAudio)
	if err != nil {
		return err
	}
	defer audLK.Stop()
	if err := l.lkWaitHas("the consenting companion", room, screenID, audLK); err != nil {
		return err
	}
	select {
	case <-audGate.Held():
	case <-time.After(30 * time.Second):
		return errors.New("the consenting companion's lk did not try to publish within 30 s")
	}
	// Nothing has been published since the first companion was removed, so
	// cam's share may have ended idle: she claims again (a holder claiming
	// again is answered with the share she holds), and the consent follows
	// at once, within the share's first-track grace.
	share, status, code, err := claimShare(cam, "companion")
	if err != nil {
		return err
	}
	if status != http.StatusOK || share.PrincipalID != cam.id {
		return fmt.Errorf("cam claims the share before consenting: status %d code %q share %+v", status, code, share)
	}
	before = len(audLK.Relay.IssuedTokens())
	var audio schema.VoiceCompanionAudioV1
	// The consent needs the poller to have listed the companion, as the
	// companion request needs the person: refused voice_no_session until then.
	if err := waitForOrFail("cam's consent to share audio to be recorded", 20*time.Second, func() (bool, string, error) {
		a, status, code, err := requestCompanionAudio(cam, schema.VoiceShareAudioScopeApplication)
		if err != nil {
			return false, "", err
		}
		if status == http.StatusOK {
			audio = a
			return true, "", nil
		}
		if status == http.StatusConflict && code == schema.ErrorCodeVoiceNoSession {
			return false, fmt.Sprintf("status %d %s", status, code), nil
		}
		return false, "", fmt.Errorf("status %d code %q", status, code)
	}); err != nil {
		return err
	}
	if audio.Scope != schema.VoiceShareAudioScopeApplication || !audio.StartedAt.Time().Equal(share.StartedAt.Time()) {
		return fmt.Errorf("the consent answered %+v, want scope application and the share's started_at %s", audio, share.StartedAt.Time())
	}
	if err := waitFor("LiveKit to grant the companion the share's sound", 20*time.Second, func() (bool, string) {
		ok, p, saw := l.lkHasIdentity(room, screenID)
		if !ok {
			return false, saw
		}
		return checkCompanionSources(p.Permission, true, "SCREEN_SHARE", "SCREEN_SHARE_AUDIO") == nil, fmt.Sprint(p.Permission)
	}); err != nil {
		return err
	}
	if err := waitFor("LiveKit to send the companion a token carrying the sound", 10*time.Second, func() (bool, string) {
		return len(audLK.Relay.IssuedTokens()) > before, "no token since the consent"
	}); err != nil {
		return err
	}
	audGate.Release()
	if err := waitForOrFail("LiveKit to list the companion's share audio", 30*time.Second, func() (bool, string, error) {
		ok, p, saw := l.lkHasIdentity(room, screenID)
		if !ok {
			if audLK.Exited() {
				return false, "", errors.New("lk exited: " + audLK.Tail())
			}
			return false, saw, nil
		}
		_, audio := lkit.ShareTracks(p)
		return audio, fmt.Sprintf("sources %v", p.Sources()), nil
	}); err != nil {
		return err
	}
	if err := waitFor("wes's presence to show cam sharing with sound", 30*time.Second, func() (bool, string) {
		doc, err := wes.presence("companion")
		if err != nil {
			return false, err.Error()
		}
		for _, r := range doc.Rooms {
			for _, p := range r.Participants {
				if p.PrincipalID == cam.id {
					return p.Sharing && p.SharingAudio, fmt.Sprintf("sharing=%v sharing_audio=%v", p.Sharing, p.SharingAudio)
				}
			}
		}
		return false, "cam not listed"
	}); err != nil {
		return err
	}
	// The same scope again is a no-op; another scope is recorded, and the
	// permission stands.
	for _, scope := range []schema.VoiceShareAudioScope{schema.VoiceShareAudioScopeApplication, schema.VoiceShareAudioScopeSystemExcludingCall} {
		a, status, code, err := requestCompanionAudio(cam, scope)
		if err != nil {
			return err
		}
		if status != http.StatusOK || a.Scope != scope {
			return fmt.Errorf("consenting again with scope %s: status %d code %q answer %+v", scope, status, code, a)
		}
	}
	if ok, p, saw := l.lkHasIdentity(room, screenID); !ok {
		return fmt.Errorf("the companion left after a scope change: %s", saw)
	} else if _, audio := lkit.ShareTracks(p); !audio {
		return fmt.Errorf("a scope change unpublished the companion's sound: %v", p.Sources())
	}
	if err := l.waitAudit("the consent's rows", store.AuditVoiceShareAudioStarted, subject, fmt.Sprintf("principal:%d", cam.id), 2); err != nil {
		return err
	}
	h.say("ok   consented: PUT …/companion/audio granted the companion screen_share and screen_share_audio, it published the sound, presence shows cam sharing with sound, and voice_share_audio_started was written once per scope")

	// The share stops: the sound goes with the screen before the stop
	// answers, and the consent ends with the share (voice_share_audio_stopped).
	if err := cam.api.call(http.MethodDelete, "/v1/channels/companion/voice/share", nil, nil); err != nil {
		return fmt.Errorf("cam stops the share: %w", err)
	}
	if ok, p, saw := l.lkHasIdentity(room, screenID); !ok {
		return fmt.Errorf("the companion left the room when the share stopped: %s", saw)
	} else if screen, audio := lkit.ShareTracks(p); screen || audio {
		return fmt.Errorf("LiveKit still lists the companion's share tracks after the stop answered: %v", p.Sources())
	} else if err := checkCompanionPermission(p.Permission, false, true); err != nil {
		return fmt.Errorf("after the stop, LiveKit's permission for the companion: %w", err)
	}
	if err := l.waitAudit("the consent's end", store.AuditVoiceShareAudioStopped, subject, fmt.Sprintf("principal:%d", cam.id), 1); err != nil {
		return err
	}
	audLK.Stop()
	if err := refuseAudio("after the share stopped"); err != nil {
		return err
	}
	h.say("ok   stopped: the share's stop took the sound with the screen before it answered, voice_share_audio_stopped was written, and a companion publishing the sound again is refused")

	// The person leaving takes the companion with her, after the grace and a
	// pass (voiceCompanionGrace).
	if err := cam.removeCompanion(""); err != nil {
		return err
	}
	last, err := h.mustCompanion(cam, screenReq)
	if err != nil {
		return err
	}
	conn, status, body, err := lkit.DialSignal(ctx, l.srv.WSURL, last.Token)
	if err != nil {
		return fmt.Errorf("the last companion connecting: HTTP %d %s", status, h.redact(body))
	}
	defer conn.Close()
	if err := l.lkWaitHas("the last companion", room, screenID, nil); err != nil {
		return err
	}
	camHL.Stop()
	if err := l.lkWaitGone("cam's companion after cam left", room, screenID, 40*time.Second); err != nil {
		return err
	}
	if err := l.waitAudit("an orphaned companion's removal row", store.AuditVoiceCompanionRemoved, subject, "system", 1); err != nil {
		return err
	}
	h.say("ok   orphaned: when cam's own connection left, the companion was removed within the grace and a pass (voice_companion_removed reason=orphaned)")

	// The audit log: one voice_session_issued row per grant, each naming the
	// identity and the grant, and the removals with their reasons.
	rows, err := d.auditRows(store.AuditVoiceSessionIssued)
	if err != nil {
		return err
	}
	var grants []string
	for _, e := range rows {
		if e.Subject == subject && e.Actor == fmt.Sprintf("principal:%d", cam.id) && strings.Contains(e.Detail, "grants=companion:") {
			grants = append(grants, e.Detail[strings.Index(e.Detail, "identity="):])
		}
	}
	wantGrants := []string{
		"identity=" + screenID + " grants=companion:screen:subscribe",
		"identity=" + viewID + " grants=companion:view",
		"identity=" + screenID + " grants=companion:screen:publish_only",
		"identity=" + screenID + " grants=companion:screen:publish_only",
		"identity=" + screenID + " grants=companion:screen:subscribe", // the sound refused before any consent
		"identity=" + screenID + " grants=companion:screen:subscribe", // the consenting companion
		"identity=" + screenID + " grants=companion:screen:subscribe", // the sound refused after the stop
		"identity=" + screenID + " grants=companion:screen:subscribe", // the last, orphaned
	}
	if strings.Join(grants, "|") != strings.Join(wantGrants, "|") {
		return fmt.Errorf("companion grant rows %q, want %q", grants, wantGrants)
	}
	removals, err := d.auditRows(store.AuditVoiceCompanionRemoved)
	if err != nil {
		return err
	}
	for _, e := range removals {
		if e.Subject != subject {
			continue
		}
		if !strings.Contains(e.Detail, fmt.Sprintf("principal=%d", cam.id)) || !strings.Contains(e.Detail, "participant=screen") ||
			(!strings.HasSuffix(e.Detail, "reason=requested") && !strings.HasSuffix(e.Detail, "reason=orphaned")) {
			return fmt.Errorf("a voice_companion_removed row has detail %q", e.Detail)
		}
	}
	h.say("ok   audited: one voice_session_issued row per companion grant, voice_companion_removed for each removal, and no token or room name (the final scan covers every row)")
	if err := l.companionPerSharer(); err != nil {
		return fmt.Errorf("one companion per sharer: %w", err)
	}
	return l.companionPlayback(ctx)
}

// companionPerSharer: two members share at once, each with a companion of their
// own (issue #1483, design §5.4). Neither companion has the share's sound
// until its own holder consents, one holder's consent never reaches the
// other's companion, a caller who holds no stream is 409 voice_no_session,
// and each stream's end closes its own consent (voice_share_audio_stopped
// before voice_share_stopped) and leaves the other's standing.
func (l *live) companionPerSharer() error {
	h, d := l.h, l.d
	const channel = "companion2"
	channelID, err := d.createChannel(channel)
	if err != nil {
		return err
	}
	subject := fmt.Sprintf("channel:%d", channelID)
	hostPort := strings.TrimPrefix(l.srv.WSURL, "ws://")
	screenReq := schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen, Subscribe: true}
	type pair struct {
		p        *person
		screenID string
		share    schema.VoiceShareV1
		// gate holds the companion's screen publish until the claim is
		// granted, so that each stream is published (an unpublished stream
		// ends idle after 15 s) and nothing is refused.
		gate *lkit.ShareFilter
		clk  *lkit.Headless
	}
	var room string
	var pairs []*pair
	for _, name := range []string{"pat", "quin"} {
		p, err := h.newPerson(d, name, channel)
		if err != nil {
			return err
		}
		sess, err := h.session(p, channel)
		if err != nil {
			return err
		}
		room = sess.Rooms[0].Room
		own, err := l.joinHeadless(sess.Rooms[0])
		if err != nil {
			return err
		}
		defer own.Stop()
		if err := l.lkWaitHas(name, room, identity(p.id), own); err != nil {
			return err
		}
		comp, err := h.mustCompanion(p, screenReq, channel)
		if err != nil {
			return err
		}
		gate := lkit.NewShareFilter(true)
		clk, err := h.startLK(l.lkBin, hostPort, comp.Token, gate.Filter, "--publish-demo")
		if err != nil {
			return err
		}
		defer clk.Stop()
		pr := &pair{p: p, screenID: identity(p.id) + ".screen", gate: gate, clk: clk}
		if err := l.lkWaitHas(name+"'s companion", room, pr.screenID, clk); err != nil {
			return err
		}
		select {
		case <-gate.Held():
		case <-time.After(30 * time.Second):
			return fmt.Errorf("%s's companion did not try to publish within 30 s", name)
		}
		pairs = append(pairs, pr)
	}
	pat, quin := pairs[0], pairs[1]
	// The bystander holds no stream: her consent is refused, whoever else shares.
	bystander, err := h.newPerson(d, "rae", channel)
	if err != nil {
		return err
	}
	if _, err := h.session(bystander, channel); err != nil {
		return err
	}

	// Unclaimed, each companion's screen is withdrawn by a pass (§13); only
	// then does the claim change its permission and LiveKit send it a token.
	for _, pr := range pairs {
		if err := waitFor(pr.p.name+"'s unclaimed companion to be withdrawn", 20*time.Second, func() (bool, string) {
			ok, p, saw := l.lkHasIdentity(room, pr.screenID)
			if !ok {
				return false, saw
			}
			return p.Permission["can_publish"] == false, fmt.Sprintf("can_publish=%v", p.Permission["can_publish"])
		}); err != nil {
			return err
		}
	}
	for _, pr := range pairs {
		before := len(pr.clk.Relay.IssuedTokens())
		share, status, code, err := claimShare(pr.p, channel)
		if err != nil || status != http.StatusOK {
			return fmt.Errorf("%s claims: status %d code %q: %w", pr.p.name, status, code, err)
		}
		pr.share = share
		if err := waitFor("LiveKit to send "+pr.p.name+"'s companion a token carrying the screen", 20*time.Second, func() (bool, string) {
			return len(pr.clk.Relay.IssuedTokens()) > before, "no token since the claim"
		}); err != nil {
			return err
		}
		pr.gate.Release()
	}
	perm := func(pr *pair, wantAudio bool) func() (bool, string) {
		return func() (bool, string) {
			ok, p, saw := l.lkHasIdentity(room, pr.screenID)
			if !ok {
				return false, saw
			}
			if wantAudio {
				return checkCompanionSources(p.Permission, true, "SCREEN_SHARE", "SCREEN_SHARE_AUDIO") == nil, fmt.Sprint(p.Permission)
			}
			return checkCompanionSources(p.Permission, true, "SCREEN_SHARE") == nil, fmt.Sprint(p.Permission)
		}
	}
	for _, pr := range pairs {
		if err := waitFor(pr.p.name+"'s companion to hold the screen alone", 20*time.Second, perm(pr, false)); err != nil {
			return err
		}
	}
	consent := func(pr *pair, scope schema.VoiceShareAudioScope) error {
		return waitForOrFail(pr.p.name+"'s consent to be recorded", 20*time.Second, func() (bool, string, error) {
			a, status, code, err := requestCompanionAudio(pr.p, scope, channel)
			if err != nil {
				return false, "", err
			}
			if status == http.StatusOK {
				if !a.StartedAt.Time().Equal(pr.share.StartedAt.Time()) {
					return false, "", fmt.Errorf("%s's consent carries started_at %s, want their own stream's %s", pr.p.name, a.StartedAt.Time(), pr.share.StartedAt.Time())
				}
				return true, "", nil
			}
			if status == http.StatusConflict && code == schema.ErrorCodeVoiceNoSession {
				return false, fmt.Sprintf("status %d %s", status, code), nil
			}
			return false, "", fmt.Errorf("status %d code %q", status, code)
		})
	}
	if _, status, code, err := requestCompanionAudio(bystander, schema.VoiceShareAudioScopeApplication, channel); err != nil || status != http.StatusConflict || code != schema.ErrorCodeVoiceNoSession {
		return fmt.Errorf("a caller who holds no stream asks for the sound: status %d code %q (%w), want 409 %s", status, code, err, schema.ErrorCodeVoiceNoSession)
	}
	if err := consent(pat, schema.VoiceShareAudioScopeApplication); err != nil {
		return err
	}
	if err := waitFor("pat's companion to be granted the sound", 20*time.Second, perm(pat, true)); err != nil {
		return err
	}
	// Quin's companion is not touched by pat's consent.
	if ok, p, saw := l.lkHasIdentity(room, quin.screenID); !ok {
		return fmt.Errorf("quin's companion is gone: %s", saw)
	} else if err := checkCompanionSources(p.Permission, true, "SCREEN_SHARE"); err != nil {
		return fmt.Errorf("pat's consent reached quin's companion: %w", err)
	}
	if err := consent(quin, schema.VoiceShareAudioScopeSystemExcludingCall); err != nil {
		return err
	}
	if err := waitFor("quin's companion to be granted the sound", 20*time.Second, perm(quin, true)); err != nil {
		return err
	}
	h.say("ok   audio per sharer: pat's consent granted pat's companion the sound and quin's stayed at the screen until quin's own; a caller with no stream was refused voice_no_session")

	// pat's stream ends: pat's consent closes first, her companion is taken
	// back to nothing, and quin's stands.
	if err := releaseShare(pat.p, channel, pat.share.StartedAt); err != nil {
		return err
	}
	if ok, p, saw := l.lkHasIdentity(room, pat.screenID); !ok {
		return fmt.Errorf("pat's companion left when her share stopped: %s", saw)
	} else if err := checkCompanionSources(p.Permission, true); err != nil {
		return fmt.Errorf("after pat's stop, LiveKit's permission for her companion (the sound refused again): %w", err)
	}
	if ok, _ := perm(quin, true)(); !ok {
		_, p, _ := l.lkHasIdentity(room, quin.screenID)
		return fmt.Errorf("pat's stop reached quin's companion: %v", p.Permission)
	}
	all, err := d.audit()
	if err != nil {
		return err
	}
	var got []string
	for _, e := range all {
		if e.Subject != subject || (e.Action != store.AuditVoiceShareAudioStopped && e.Action != store.AuditVoiceShareStopped) {
			continue
		}
		got = append(got, e.Action+" "+strings.TrimPrefix(strings.NewReplacer(fmt.Sprintf("principal=%d", pat.p.id), "principal=pat", fmt.Sprintf("principal=%d", quin.p.id), "principal=quin").Replace(e.Detail), fmt.Sprintf("channel=%d ", channelID)))
	}
	want := []string{store.AuditVoiceShareAudioStopped + " principal=pat reason=self", store.AuditVoiceShareStopped + " principal=pat reason=self"}
	if !slices.Equal(got, want) {
		return fmt.Errorf("rows after pat's stop %q, want %q (quin's consent untouched)", got, want)
	}
	h.say("ok   per stream: pat's stop closed her consent first and took her companion back to nothing; quin's stream and sound stand")
	return releaseShare(quin.p, channel, quin.share.StartedAt)
}
