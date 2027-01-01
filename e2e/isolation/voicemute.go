package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The moderator's mute against tokens from before it (issue #3607,
// docs/design/moderation.md §12.3 and §12.4). LiveKit sends everybody
// connected a token of its own, good for ten minutes, with the permission they
// had. Whoever leaves and joins again with it has a microphone LiveKit lets
// through, until the next pass over the room closes it. This measures how
// long, on a real LiveKit, and holds it to the poller's bound.

// muteJoins is how many times the muted member joins with the old token as a
// bare connection, and mutePublishes how many times with a microphone.
const (
	muteJoins     = 20
	mutePublishes = 5
)

// voiceMute: the manager mutes mel for everyone. Her microphone is closed when
// the answer comes; joining again with a token from before the mute opens it
// for no longer than a pass; a new token never has one; and the lift gives it
// back.
func (m *mod) voiceMute() error {
	w := m.w
	if w.lk == nil {
		return nil
	}
	mel, err := m.person(m.pname("mel"), m.main)
	if err != nil {
		return err
	}
	mute := fmt.Sprintf("/v1/channels/%s/voice/participants/%d/mute", url.PathEscape(m.main), mel.id)
	sess, err := w.session(mel, url.PathEscape(m.main))
	if err != nil {
		return err
	}
	if !sess.Rooms[0].CanPublish {
		return fmt.Errorf("mel may not publish before the mute")
	}
	room := sess.Rooms[0].Room
	conn, err := w.joinSignal(sess.Rooms[0])
	if err != nil {
		return err
	}
	if err := waitFor("LiveKit to send mel a token of its own", modWait, func() (bool, string) {
		return len(conn.IssuedTokens()) > 0, "none yet"
	}); err != nil {
		return err
	}
	old := conn.IssuedTokens()[0]
	w.h.secret("a LiveKit-issued token", old)
	if grant, err := videoGrant(old); err != nil {
		return err
	} else if can, _ := grant["canPublish"].(bool); !can {
		return fmt.Errorf("the token from before the mute grants %v: it would prove nothing", grantKeys(grant))
	}

	if err := m.mia.api.call(http.MethodPut, mute, nil, nil); err != nil {
		return fmt.Errorf("the manager mutes mel: %w", err)
	}
	ok, part, saw := w.lk.has(room, mel.id)
	if !ok {
		return fmt.Errorf("the mute took mel out of the room: %s", saw)
	}
	if part.MayPublishMic() {
		return fmt.Errorf("when the mute was answered, LiveKit still let mel publish a microphone: %v", part.Permission)
	}

	// Each join replaces the connection before it, so what is read must be of
	// the new one: its SID says so.
	grant := schema.VoiceRoomGrant{Room: room, Token: old}
	last := part.SID
	var open []time.Duration
	seenOpen := 0
	for i := range muteJoins {
		c, err := w.joinSignal(grant)
		if err != nil {
			return fmt.Errorf("join %d with the token from before the mute: %w", i+1, err)
		}
		start := time.Now()
		sid := ""
		if err := waitFor("a pass to close the microphone of a token from before the mute", m.bounds.total(), func() (bool, string) {
			ok, part, saw := w.lk.has(room, mel.id)
			if !ok || part.SID == last {
				return false, "the new connection is not listed: " + saw
			}
			if part.MayPublishMic() {
				if sid == "" {
					seenOpen++
				}
				sid = part.SID
				return false, "LiveKit still lets her publish"
			}
			sid = part.SID
			return true, ""
		}); err != nil {
			return err
		}
		open = append(open, time.Since(start))
		last = sid
		c.Close()
	}
	if seenOpen == 0 {
		return fmt.Errorf("the token from before the mute never opened the microphone in %d joins: this measured nothing", muteJoins)
	}
	slices.Sort(open)

	// The same with a microphone that publishes as soon as it is connected.
	published := 0
	for i := range mutePublishes {
		hl, err := w.h.kit.StartLK(w.lk.lkBin, w.lk.hostPort(), old, nil, "--publish", w.lk.ogg)
		if err != nil {
			return err
		}
		until := time.Now().Add(m.bounds.total())
		heard := false
		if err := waitFor("mel's microphone to be closed and stay so", 2*m.bounds.total(), func() (bool, string) {
			ok, part, saw := w.lk.has(room, mel.id)
			if !ok || part.SID == last {
				return false, "the new connection is not listed: " + saw
			}
			_, mic := part.Mic()
			heard = heard || mic
			if time.Now().Before(until) {
				return false, "waiting out the bound"
			}
			return !mic && !part.MayPublishMic(), fmt.Sprintf("a microphone listed %v, permission %v", mic, part.Permission)
		}); err != nil {
			return fmt.Errorf("publishing %d with the token from before the mute: %w", i+1, err)
		}
		if heard {
			published++
		}
		if _, part, _ := w.lk.has(room, mel.id); part.SID != "" {
			last = part.SID
		}
		hl.Stop()
	}

	// A new token has no microphone from the start.
	fresh, err := w.session(mel, url.PathEscape(m.main))
	if err != nil {
		return err
	}
	if fresh.Rooms[0].Room != room {
		return fmt.Errorf("the mute rotated the room")
	}
	if g, err := videoGrant(fresh.Rooms[0].Token); err != nil {
		return err
	} else if can, _ := g["canPublish"].(bool); can || fresh.Rooms[0].CanPublish {
		return fmt.Errorf("a token signed for a muted member lets her publish")
	}
	c, err := w.joinSignal(fresh.Rooms[0])
	if err != nil {
		return err
	}
	defer c.Close()
	if err := waitFor("LiveKit to list mel on a new token", modWait, func() (bool, string) {
		ok, part, saw := w.lk.has(room, mel.id)
		return ok && part.SID != last, saw
	}); err != nil {
		return err
	}
	if err := m.mia.api.call(http.MethodDelete, mute, nil, nil); err != nil {
		return fmt.Errorf("the manager lifts mel's mute: %w", err)
	}
	if ok, part, saw := w.lk.has(room, mel.id); !ok || !part.MayPublishMic() {
		return fmt.Errorf("when the lift was answered, mel had no microphone: %v %s", part.Permission, saw)
	}
	for _, action := range []string{schema.AuditActionVoiceServerMuted, schema.AuditActionVoiceServerUnmuted} {
		n, err := m.auditCount(action, fmt.Sprintf("channel:%d", m.mainID), fmt.Sprintf("principal=%d", mel.id))
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%d %s rows for mel, want 1", n, action)
		}
	}
	m.say("voice mute: the microphone was closed when the mute was answered; joining again with LiveKit's own token from before it, %d times, opened it %d times, for %s at the median and %s at most (bound: %s); publishing at once with it, %d times, LiveKit listed the microphone %d times and never after the bound; the room was not rotated, a new token had no microphone, and the lift gave it back (audited once each)",
		muteJoins, seenOpen, open[len(open)/2].Round(time.Millisecond), open[len(open)-1].Round(time.Millisecond), m.bounds, mutePublishes, published)
	return nil
}
