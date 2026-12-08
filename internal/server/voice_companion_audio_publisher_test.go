package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Tests of the consent that names its publisher (issue #1853,
// docs/design/linux-share-audio.md §8, decision D-3): a consent with
// publisher: person is recorded and audited and asks LiveKit nothing, the
// companion's own sound under it is unclaimed, and every end of the share
// closes it as before.

const (
	audioApplicationPerson    = `{"scope":"application","publisher":"person"}`
	audioApplicationCompanion = `{"scope":"application","publisher":"companion"}`
	audioSystemCompanion      = `{"scope":"system_excluding_call","publisher":"companion"}`
	audioSystemPerson         = `{"scope":"system_excluding_call","publisher":"person"}`
)

// consentBody asks for the share's sound as ann and returns the raw answer,
// requiring 200.
func (f *presenceFixture) consentBody(t *testing.T, body string) string {
	t.Helper()
	res := f.companionAudio(t, "ann", body)
	if res.status != http.StatusOK {
		t.Fatalf("ann consents with %s: %d %s, want 200", body, res.status, res.body)
	}
	return res.body
}

func (f *presenceFixture) companionUpdates() int {
	return len(f.lk.updatesFor(f.screenID("ann")))
}

func TestVoiceCompanionAudioPublisherRefusals(t *testing.T) {
	tests := []struct {
		name   string
		who    string
		body   string
		status int
		code   string
	}{
		{"unknown publisher", "ann", `{"scope":"application","publisher":"both"}`, http.StatusBadRequest, "invalid_request"},
		{"wrong case", "ann", `{"scope":"application","publisher":"Person"}`, http.StatusBadRequest, "invalid_request"},
		{"publisher not a string", "ann", `{"scope":"application","publisher":1}`, http.StatusBadRequest, "invalid_request"},
		{"an older body shape with the field misspelt", "ann", `{"scope":"application","publishers":"person"}`, http.StatusBadRequest, "invalid_request"},
		{"non-member", "bob", audioApplicationPerson, http.StatusNotFound, "channel_not_found"},
		{"not a person", "robo", audioApplicationPerson, http.StatusForbidden, ""},
		{"not the holder", "ann2", audioApplicationPerson, http.StatusConflict, schema.ErrorCodeVoiceNoSession},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := shareWithCompanion(t)
			f.at(1_000)
			f.mustClaim(t, "ann")
			updates := f.lk.count("UpdateParticipant")
			res := f.companionAudio(t, tt.who, tt.body)
			if res.status != tt.status || (tt.code != "" && errCodeIfAny(t, res.body) != tt.code) {
				t.Fatalf("%s with %q: %d %s, want %d %s", tt.who, tt.body, res.status, res.body, tt.status, tt.code)
			}
			if n := f.lk.count("UpdateParticipant"); n != updates {
				t.Errorf("a refusal asked LiveKit (%d calls, had %d)", n, updates)
			}
			if n := len(f.audits(t, store.AuditVoiceShareAudioStarted)); n != 0 {
				t.Errorf("a refusal wrote %d voice_share_audio_started rows", n)
			}
		})
	}
	t.Run("a share nobody holds", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		res := f.companionAudio(t, "ann", audioApplicationPerson)
		if res.status != http.StatusConflict || errCodeIfAny(t, res.body) != schema.ErrorCodeVoiceNoSession {
			t.Fatalf("got %d %s, want 409 voice_no_session", res.status, res.body)
		}
	})
	t.Run("the companion not in the room", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		f.mustClaim(t, "ann")
		f.lk.drop(room, f.screenID("ann"))
		f.at(2_000)
		f.pass(t)
		res := f.companionAudio(t, "ann", audioApplicationPerson)
		if res.status != http.StatusConflict || errCodeIfAny(t, res.body) != schema.ErrorCodeVoiceNoSession {
			t.Fatalf("got %d %s, want 409 voice_no_session", res.status, res.body)
		}
	})
}

func TestVoiceCompanionAudioPublisher(t *testing.T) {
	t.Run("absent means companion, byte for byte", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		f.mustClaim(t, "ann")
		body := f.consentBody(t, audioApplication)
		if strings.Contains(body, "publisher") {
			t.Errorf("an answer to a request naming no publisher carries one: %s", body)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenAndAudio) {
			t.Errorf("the grant set %+v, want %v", up, screenAndAudio)
		}
		want := []string{"ann started audio=true", "ann audio_started scope=application"}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})

	t.Run("companion named: echoed, the same grant and row", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		audio := f.mustConsent(t, audioApplicationCompanion, share)
		if audio.Publisher != schema.VoiceShareAudioPublisherCompanion {
			t.Errorf("publisher = %q, want companion echoed", audio.Publisher)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenAndAudio) {
			t.Errorf("the grant set %+v, want %v", up, screenAndAudio)
		}
		want := []string{"ann started audio=true", "ann audio_started scope=application"}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
		// Absent and companion are the same consent: a no-op.
		f.consentBody(t, audioApplication)
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("after the same consent without the field share rows %q, want %q", got, want)
		}
	})

	t.Run("person: recorded, LiveKit not asked, the companion stays at the screen", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		calls := f.lk.count("UpdateParticipant")
		companion := f.companionUpdates()
		f.at(1_500)
		audio := f.mustConsent(t, audioApplicationPerson, share)
		if audio.Publisher != schema.VoiceShareAudioPublisherPerson {
			t.Errorf("publisher = %q, want person", audio.Publisher)
		}
		if n := f.lk.count("UpdateParticipant"); n != calls {
			t.Errorf("UpdateParticipant calls = %d, want the claim's %d: LiveKit must not be asked", n, calls)
		}
		if n := f.companionUpdates(); n != companion {
			t.Errorf("the companion was updated %d times, want %d", n, companion)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("the companion's grant is %+v, want %v", up, screenOnly)
		}
		want := []string{"ann started audio=true", "ann audio_started scope=application publisher=person"}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}

		// A repeat is a no-op 200.
		f.consentBody(t, audioApplicationPerson)
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("after a repeat share rows %q, want %q", got, want)
		}
		if n := f.lk.count("UpdateParticipant"); n != calls {
			t.Errorf("a repeat asked LiveKit (%d calls)", n)
		}
		// Another scope: recorded, a row, still no LiveKit.
		f.mustConsent(t, audioSystemPerson, share)
		want = append(want, "ann audio_started scope=system_excluding_call publisher=person")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("after a scope change share rows %q, want %q", got, want)
		}
		if n := f.lk.count("UpdateParticipant"); n != calls {
			t.Errorf("a scope change asked LiveKit (%d calls)", n)
		}
	})

	t.Run("person: the sound is the person's, the companion's is unclaimed", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		unclaimed := fmt.Sprintf("channel=%d sources=screen_share_audio participant=screen source=observed", f.ops.ID)

		// The person's own sound counts, consent or not.
		f.publish(room, "ann", true, true)
		f.at(1_500)
		f.pass(t)
		if got := f.sharing(t, f.ops); got != "ann+audio" {
			t.Errorf("presence shows %q, want ann+audio from the person's own track", got)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("the person's sound was audited as unclaimed %d times", n)
		}

		// The companion's sound under a person consent is withdrawn, once.
		f.publishScreen(room, true, true)
		f.at(2_000)
		f.pass(t)
		rows := f.audits(t, store.AuditVoiceShareUnclaimed)
		if len(rows) != 1 || rows[0].Actor != f.actor("ann") || rows[0].Detail != unclaimed {
			t.Fatalf("unclaimed rows = %+v, want one by ann with detail %q", rows, unclaimed)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("the pass set %+v, want %v", up, screenOnly)
		}
		if p, _ := f.lk.participant(room, f.screenID("ann")); !p.screen || p.screenAudio {
			t.Errorf("the companion has %+v, want the screen and no sound", p)
		}
		updates := f.companionUpdates()
		f.at(2_500)
		f.pass(t)
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 1 {
			t.Errorf("unclaimed rows after another pass = %d, want once", n)
		}
		if n := f.companionUpdates(); n != updates {
			t.Errorf("the next pass updated the companion again (%d updates)", n)
		}
		// Claiming again, or consenting again, never restores audio to it.
		f.mustClaim(t, "ann")
		f.consentBody(t, audioApplicationPerson)
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("a claim again set %+v, want %v", up, screenOnly)
		}
		f.publishScreen(room, true, true)
		f.at(3_000)
		f.pass(t)
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 2 {
			t.Errorf("unclaimed rows after the sound came back = %d, want 2", n)
		}
	})

	t.Run("person: a companion that cannot be withdrawn is removed", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		f.publishScreen(room, true, true)
		f.lk.setUpdateStatus(http.StatusInternalServerError)
		f.at(1_500)
		f.pass(t)
		if f.lk.in(room, f.screenID("ann")) {
			t.Fatal("the companion is still connected with an unclaimed sound")
		}
		if !f.lk.in(room, f.identity("ann")) {
			t.Error("ann herself was removed")
		}
	})

	t.Run("person: DELETE clears the consent", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		f.at(2_000)
		if res := f.stopCompanionAudio(t, "ann"); res.status != http.StatusNoContent || res.body != "" {
			t.Fatalf("DELETE: %d %q, want 204 and no body", res.status, res.body)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("DELETE set %+v, want %v", up, screenOnly)
		}
		want := []string{
			"ann started audio=true", "ann audio_started scope=application publisher=person",
			"ann audio_stopped principal=ann reason=self",
		}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
		// Once: another DELETE finds nothing.
		f.stopCompanionAudio(t, "ann")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("after another DELETE share rows %q, want %q", got, want)
		}
		// A consent after it is a first consent again, with the publisher
		// forgotten: the companion's default applies.
		f.mustConsent(t, audioApplication, share)
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenAndAudio) {
			t.Errorf("a companion consent after the DELETE set %+v, want %v", up, screenAndAudio)
		}
	})

	t.Run("changing the publisher on a live consent", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		want := []string{"ann started audio=true", "ann audio_started scope=application"}

		// companion -> person: a row, and the companion's sound withdrawn.
		f.publishScreen(room, true, true)
		f.at(1_500)
		f.pass(t)
		f.mustConsent(t, audioApplicationPerson, share)
		want = append(want, "ann audio_started scope=application publisher=person")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("companion -> person set %+v, want %v", up, screenOnly)
		}
		if p, _ := f.lk.participant(room, f.screenID("ann")); p.screenAudio {
			t.Error("companion -> person left the companion publishing the sound")
		}

		// person -> companion: a row, and the companion granted the sound.
		f.mustConsent(t, audioApplicationCompanion, share)
		want = append(want, "ann audio_started scope=application")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
		if up := f.lastCompanionUpdate(t); !up.canPublish || !slices.Equal(up.sources, screenAndAudio) {
			t.Errorf("person -> companion set %+v, want %v", up, screenAndAudio)
		}
		f.publishScreen(room, true, true)
		f.at(2_000)
		f.pass(t)
		if got := f.sharing(t, f.ops); got != "ann+audio" {
			t.Errorf("presence shows %q, want ann+audio under the companion's consent", got)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("a consented sound was audited as unclaimed %d times", n)
		}

		// The share's end closes it once, with the one stopped row.
		f.at(3_000)
		f.mustStop(t, "ann")
		want = append(want, "ann audio_stopped principal=ann reason=self", "ann stopped principal=ann reason=self")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})

	t.Run("person to companion with LiveKit refusing: the person consent stands", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		res := f.companionAudio(t, "ann", audioApplicationCompanion)
		if res.status != http.StatusServiceUnavailable || errCodeIfAny(t, res.body) != schema.ErrorCodeVoiceUnavailable {
			t.Fatalf("got %d %s, want 503 voice_unavailable", res.status, res.body)
		}
		f.lk.setUpdateFail(f.screenID("ann"), false)
		want := []string{"ann started audio=true", "ann audio_started scope=application publisher=person"}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
		// The person consent still governs: whatever LiveKit may have taken
		// of the grant is withdrawn by the passes, quietly (owed, as on the
		// companion path), and the consent still ends with a stopped row.
		f.publishScreen(room, true, true)
		f.at(1_500)
		f.pass(t)
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("the pass set %+v, want %v", up, screenOnly)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("unclaimed rows = %d, want 0: the withdrawal was owed", n)
		}
		f.at(2_000)
		f.mustStop(t, "ann")
		want = append(want,
			"ann audio_stopped principal=ann reason=self", "ann stopped principal=ann reason=self")
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})
}

// TestVoiceCompanionAudioPersonEndsWithTheShare: every way a share ends also
// ends a consent naming the person, once, with the share's reason and actor,
// and the stopped row precedes voice_share_stopped. The person's own sound is
// the share's until it ends.
func TestVoiceCompanionAudioPersonEndsWithTheShare(t *testing.T) {
	tests := []struct {
		name  string
		end   func(t *testing.T, f *presenceFixture, room string)
		actor string
	}{
		{name: "self", actor: "ann", end: func(t *testing.T, f *presenceFixture, _ string) { f.mustStop(t, "ann") }},
		{name: "operator", actor: "root", end: func(t *testing.T, f *presenceFixture, _ string) {
			if res := f.stopShareOf(t, "root", "ann"); res.status != http.StatusNoContent {
				t.Fatalf("root stops the share: %d %s", res.status, res.body)
			}
		}},
		{name: "left", actor: "ann", end: func(t *testing.T, f *presenceFixture, room string) {
			f.lk.drop(room, f.identity("ann"))
			f.at(3_000)
			f.pass(t)
		}},
		{name: "access_lost", actor: "ann", end: func(t *testing.T, f *presenceFixture, _ string) {
			f.revokeShareScreen(t)
			f.at(3_000)
			f.pass(t)
		}},
		{name: "rotated", actor: "ann", end: func(t *testing.T, f *presenceFixture, _ string) {
			if code := f.doOrdered(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops/members/%d", f.ids["ann"]), f.rootTok); code != http.StatusNoContent {
				t.Fatalf("remove ann from the channel: %d", code)
			}
		}},
		{name: "idle", actor: "ann", end: func(t *testing.T, f *presenceFixture, room string) {
			f.publish(room, "ann", false, false)
			f.publishScreen(room, false, false)
			f.at(8_000)
			f.pass(t)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, room := shareWithCompanion(t)
			f.at(1_000)
			share := f.mustClaim(t, "ann")
			f.mustConsent(t, audioApplicationPerson, share)
			f.publish(room, "ann", true, true)
			f.at(2_000)
			f.pass(t)
			if got := f.sharing(t, f.ops); got != "ann+audio" {
				t.Fatalf("before the end presence shows %q, want ann+audio", got)
			}
			tt.end(t, f, room)
			want := []string{
				"ann started audio=true", "ann audio_started scope=application publisher=person",
				tt.actor + " audio_stopped principal=ann reason=" + tt.name,
				tt.actor + " stopped principal=ann reason=" + tt.name,
			}
			if got := f.shareRows(t); !slices.Equal(got, want) {
				t.Errorf("share rows %q, want %q", got, want)
			}
			if got := f.sharing(t, f.ops); got != "-" {
				t.Errorf("after the end presence shows %q", got)
			}
			f.at(10_000)
			f.pass(t)
			f.stopCompanionAudio(t, "ann")
			if got := f.shareRows(t); !slices.Equal(got, want) {
				t.Errorf("after another pass share rows %q, want %q", got, want)
			}
			if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
				t.Errorf("unclaimed rows = %d, want 0", n)
			}
		})
	}
}

// failAudioStarted makes every voice_share_audio_started row fail to write
// until the returned restore is called; other rows are written as before.
func (f *presenceFixture) failAudioStarted() (restore func()) {
	write := f.srv.voice.appendAuditNow
	f.srv.voice.appendAuditNow = func(ctx context.Context, actor, action, subject, detail string) (store.AuditEvent, error) {
		if action == store.AuditVoiceShareAudioStarted {
			return store.AuditEvent{}, errors.New("disk full")
		}
		return write(ctx, actor, action, subject, detail)
	}
	return func() { f.srv.voice.appendAuditNow = write }
}

// TestVoiceCompanionAudioPersonWithdrawalRefused: a consent that changes from
// the companion to the person asks LiveKit to take the sound back; a refusal
// removes a companion that is publishing the sound (fail closed) and leaves
// the withdrawal owed, quietly, to a companion that is not.
func TestVoiceCompanionAudioPersonWithdrawalRefused(t *testing.T) {
	t.Run("publishing the sound: removed", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		f.publishScreen(room, true, true)
		f.at(1_500)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		f.mustConsent(t, audioApplicationPerson, share)
		if f.lk.in(room, f.screenID("ann")) {
			t.Fatal("the companion is still connected with the sound published and no withdrawal taken")
		}
		if !f.lk.in(room, f.identity("ann")) {
			t.Error("ann herself was removed")
		}
		want := fmt.Sprintf("channel=%d audience=channel principal=%d reason=%s participant=screen source=observed", f.ops.ID, f.ids["ann"], voiceReasonShareNotWithdrawn)
		if got := f.removedRows(t); !slices.Equal(got, []string{want}) {
			t.Errorf("removal rows = %q, want %q", got, want)
		}
		if got := f.shareRows(t); !slices.Equal(got, []string{
			"ann started audio=true", "ann audio_started scope=application", "ann audio_started scope=application publisher=person",
		}) {
			t.Errorf("share rows %q", got)
		}
	})
	t.Run("not publishing: the withdrawal stays owed", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		f.publishScreen(room, true, false)
		f.at(1_500)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		f.mustConsent(t, audioApplicationPerson, share)
		if !f.lk.in(room, f.screenID("ann")) {
			t.Fatal("a companion publishing no sound was removed")
		}
		if got := f.removedRows(t); len(got) != 0 {
			t.Errorf("removal rows = %q, want none", got)
		}
		// LiveKit answers again and the sound appears: the owed withdrawal is
		// made by the pass, without an unclaimed row.
		f.lk.setUpdateFail(f.screenID("ann"), false)
		f.publishScreen(room, true, true)
		f.at(2_000)
		f.pass(t)
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("the pass set %+v, want %v", up, screenOnly)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("a withdrawal the change owed was audited as unclaimed %d times", n)
		}
	})
}

// TestVoiceCompanionAudioStartedRowFails: a voice_share_audio_started row
// that cannot be written is a 500 and the consent is put back as it was, on
// every branch of the route that writes one.
func TestVoiceCompanionAudioStartedRowFails(t *testing.T) {
	status := func(t *testing.T, res wireResult) {
		t.Helper()
		if res.status != http.StatusInternalServerError {
			t.Fatalf("with the row failing: %d %s, want 500", res.status, res.body)
		}
	}
	t.Run("a first person consent is not recorded", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		restore := f.failAudioStarted()
		status(t, f.companionAudio(t, "ann", audioApplicationPerson))
		restore()
		// Nothing was recorded: asking again writes a first row.
		f.mustConsent(t, audioApplicationPerson, share)
		want := []string{"ann started audio=true", "ann audio_started scope=application publisher=person"}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})
	t.Run("a scope change on a person consent is put back", func(t *testing.T) {
		f, _ := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		restore := f.failAudioStarted()
		status(t, f.companionAudio(t, "ann", audioSystemPerson))
		restore()
		// The old scope stands: asking for it is a no-op, the new one a change.
		f.mustConsent(t, audioApplicationPerson, share)
		f.mustConsent(t, audioSystemPerson, share)
		want := []string{
			"ann started audio=true", "ann audio_started scope=application publisher=person",
			"ann audio_started scope=system_excluding_call publisher=person",
		}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})
	t.Run("companion to person puts the companion consent back", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		f.publishScreen(room, true, true)
		f.at(1_500)
		f.pass(t)
		updates := f.companionUpdates()
		restore := f.failAudioStarted()
		status(t, f.companionAudio(t, "ann", audioApplicationPerson))
		restore()
		if n := f.companionUpdates(); n != updates {
			t.Errorf("a failed change updated the companion (%d updates, had %d)", n, updates)
		}
		// The companion's consent still justifies its sound.
		f.at(2_000)
		f.pass(t)
		if got := f.sharing(t, f.ops); got != "ann+audio" {
			t.Errorf("presence shows %q, want ann+audio under the companion's consent", got)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("the companion's consented sound was audited as unclaimed %d times", n)
		}
		// And it is still the recorded consent: a repeat is a no-op, the
		// change goes through once the log takes the row.
		f.mustConsent(t, audioApplication, share)
		f.mustConsent(t, audioApplicationPerson, share)
		want := []string{
			"ann started audio=true", "ann audio_started scope=application",
			"ann audio_started scope=application publisher=person",
		}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})
	t.Run("person to companion puts the person consent back", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		restore := f.failAudioStarted()
		status(t, f.companionAudio(t, "ann", audioApplicationCompanion))
		restore()
		// The grant LiveKit took is taken back at once.
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
			t.Errorf("the failed change left the companion %+v, want %v", up, screenOnly)
		}
		// The person's consent governs: the companion's sound is unclaimed.
		f.publishScreen(room, true, true)
		f.at(1_500)
		f.pass(t)
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 1 {
			t.Errorf("unclaimed rows = %d, want 1", n)
		}
		// A repeat of the person consent is a no-op, and the share's end
		// closes the one consent once.
		f.mustConsent(t, audioApplicationPerson, share)
		f.at(2_000)
		f.mustStop(t, "ann")
		want := []string{
			"ann started audio=true", "ann audio_started scope=application publisher=person",
			"ann unclaimed sources=screen_share_audio participant=screen source=observed",
			"ann audio_stopped principal=ann reason=self", "ann stopped principal=ann reason=self",
		}
		if got := f.shareRows(t); !slices.Equal(got, want) {
			t.Errorf("share rows %q, want %q", got, want)
		}
	})
}

// TestVoiceCompanionAudioConcurrentPublisherChanges: publisher-change PUTs,
// DELETEs and passes racing one another end with the last consent row agreeing
// with the last permission written to the companion.
func TestVoiceCompanionAudioConcurrentPublisherChanges(t *testing.T) {
	f, room := shareWithCompanion(t)
	f.at(1_000)
	f.mustClaim(t, "ann")
	f.publishScreen(room, true, false)

	bodies := []string{audioApplication, audioApplicationPerson, audioSystemPerson, audioSystemCompanion, audioApplicationCompanion}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				switch (i + w) % 4 {
				case 3:
					f.stopCompanionAudio(t, "ann")
				default:
					f.companionAudio(t, "ann", bodies[(i*3+w)%len(bodies)])
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			f.pass(t)
		}
	}()
	wg.Wait()
	f.pass(t)

	// The last consent row, and what it says about the companion.
	var last store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == store.AuditVoiceShareAudioStarted || e.Action == store.AuditVoiceShareAudioStopped {
			last = e
		}
	}
	if last.Action == "" {
		t.Fatal("no consent row was written")
	}
	companionHolds := last.Action == store.AuditVoiceShareAudioStarted && !strings.Contains(last.Detail, "publisher=person")
	up := f.lastCompanionUpdate(t)
	withAudio := slices.Equal(up.sources, screenAndAudio)
	if !withAudio && !slices.Equal(up.sources, screenOnly) {
		t.Fatalf("the last permission written to the companion is %+v", up)
	}
	if withAudio != companionHolds {
		t.Errorf("the last consent row is %s %q but the last permission written is %+v", last.Action, last.Detail, up)
	}
}

// TestVoiceCompanionAudioOwedWithdrawalWithoutSound (issue #1859): a
// withdrawal conchd owes is retried on every pass until LiveKit confirms it,
// whether or not the companion publishes any sound, and is never audited as
// unclaimed.
func TestVoiceCompanionAudioOwedWithdrawalWithoutSound(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, f *presenceFixture, share schema.VoiceShareV1)
	}{
		{"publisher changes to the person", func(t *testing.T, f *presenceFixture, share schema.VoiceShareV1) {
			f.mustConsent(t, audioApplicationPerson, share)
		}},
		{"consent deleted", func(t *testing.T, f *presenceFixture, _ schema.VoiceShareV1) {
			if res := f.stopCompanionAudio(t, "ann"); res.status != http.StatusNoContent {
				t.Fatalf("DELETE: %d %s", res.status, res.body)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, room := shareWithCompanion(t)
			f.at(1_000)
			share := f.mustClaim(t, "ann")
			f.mustConsent(t, audioApplication, share)
			f.publishScreen(room, true, false) // the screen only, no sound track
			f.at(1_500)
			f.pass(t)
			f.lk.setUpdateFail(f.screenID("ann"), true)
			tc.end(t, f, share)
			if !f.lk.in(room, f.screenID("ann")) {
				t.Fatal("a companion publishing no sound was removed")
			}
			before := f.companionUpdates()
			for i := range 3 {
				f.at(2_000 + 500*i)
				f.pass(t)
				if got := f.companionUpdates(); got != before+i+1 {
					t.Fatalf("after pass %d the companion saw %d updates, want %d: the owed withdrawal was dropped", i+1, got, before+i+1)
				}
			}
			// LiveKit takes it: the pass confirms, then stops asking.
			f.lk.setUpdateFail(f.screenID("ann"), false)
			f.at(4_000)
			f.pass(t)
			if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
				t.Errorf("the confirming pass set %+v, want %v", up, screenOnly)
			}
			confirmed := f.companionUpdates()
			for i := range 2 {
				f.at(4_500 + 500*i)
				f.pass(t)
			}
			if got := f.companionUpdates(); got != confirmed {
				t.Errorf("%d updates after confirmation, want none more", got-confirmed)
			}
			if got := f.removedRows(t); len(got) != 0 {
				t.Errorf("removal rows = %q, want none", got)
			}
			if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
				t.Errorf("a withdrawal conchd owed was audited as unclaimed %d times", n)
			}
		})
	}
}

// TestVoiceCompanionAudioDeletePersonConsent (issue #1859): ending a consent
// that names the person writes nothing to LiveKit and removes no one, even
// when LiveKit is failing.
func TestVoiceCompanionAudioDeletePersonConsent(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(f *presenceFixture)
	}{
		{"updates fail", func(f *presenceFixture) { f.lk.setUpdateFail(f.screenID("ann"), true) }},
		{"lookup and updates fail", func(f *presenceFixture) {
			f.lk.setUpdateFail(f.screenID("ann"), true)
			f.lk.setGetStatus(http.StatusServiceUnavailable)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, room := shareWithCompanion(t)
			f.at(1_000)
			share := f.mustClaim(t, "ann")
			f.mustConsent(t, audioApplicationPerson, share)
			f.publishScreen(room, true, false)
			f.at(1_500)
			f.pass(t)
			before := f.companionUpdates()
			tc.fail(f)
			if res := f.stopCompanionAudio(t, "ann"); res.status != http.StatusNoContent {
				t.Fatalf("DELETE: %d %s", res.status, res.body)
			}
			if !f.lk.in(room, f.screenID("ann")) {
				t.Fatal("the screen-only companion was removed")
			}
			if got := f.companionUpdates(); got != before {
				t.Errorf("DELETE made %d LiveKit writes, want none", got-before)
			}
			if got := f.removedRows(t); len(got) != 0 {
				t.Errorf("removal rows = %q, want none", got)
			}
		})
	}
}

// owedScreen reports ann's companion's entry in the room's owed withdrawals.
func (f *presenceFixture) owedScreen(room string) (stamp uint64, owed bool) {
	p := f.srv.voice
	r := p.roomNamed(room)
	p.mu.Lock()
	defer p.mu.Unlock()
	stamp, owed = r.withdrawing[voiceWithdrawKey{f.ids["ann"], voiceRoleScreen}]
	return stamp, owed
}

// requireOwed fails unless ann's companion's withdrawal is owed and
// unconfirmed.
func (f *presenceFixture) requireOwed(t *testing.T, room, when string) {
	t.Helper()
	if stamp, owed := f.owedScreen(room); !owed || stamp != 0 {
		t.Fatalf("%s: withdrawal entry = %d, %v; want owed and unconfirmed", when, stamp, owed)
	}
}

// retryThenConfirm runs three passes with LiveKit refusing, each of which
// must make exactly one write to ann's companion, then lets LiveKit answer:
// the next pass confirms with the screen alone, and the passes after it make
// no more writes and leave no entry. at is the fixture clock to start from.
func (f *presenceFixture) retryThenConfirm(t *testing.T, room string, at int) {
	t.Helper()
	before := f.companionUpdates()
	for i := range 3 {
		f.at(at + 500*i)
		f.pass(t)
		if got := f.companionUpdates(); got != before+i+1 {
			t.Fatalf("pass %d: the companion saw %d writes, want %d", i+1, got, before+i+1)
		}
	}
	f.lk.setUpdateFail(f.screenID("ann"), false)
	f.at(at + 2_000)
	f.pass(t)
	if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenOnly) {
		t.Errorf("the confirming pass set %+v, want %v", up, screenOnly)
	}
	confirmed := f.companionUpdates()
	for i := range 2 {
		f.at(at + 2_500 + 500*i)
		f.pass(t)
	}
	if got := f.companionUpdates(); got != confirmed {
		t.Errorf("%d writes after confirmation, want none", got-confirmed)
	}
	if _, owed := f.owedScreen(room); owed {
		t.Error("the entry outlived its confirmation")
	}
	if got := f.removedRows(t); len(got) != 0 {
		t.Errorf("removal rows = %q, want none", got)
	}
	if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
		t.Errorf("a withdrawal conchd owed was audited as unclaimed %d times", n)
	}
}

// TestVoiceCompanionAudioDeletePersonConsentKeepsOwed (issue #1859): a
// DELETE of a person consent writes nothing, and leaves a withdrawal that an
// earlier change still owes to the passes. They retry it once per pass, write
// only after reading the companion's grant, and stop at LiveKit's confirmation.
func TestVoiceCompanionAudioDeletePersonConsentKeepsOwed(t *testing.T) {
	t.Run("replaced a companion consent still owed", func(t *testing.T) {
		for _, lookupFails := range []bool{false, true} {
			name := "updates fail"
			if lookupFails {
				name = "lookup and updates fail"
			}
			t.Run(name, func(t *testing.T) {
				f, room := shareWithCompanion(t)
				f.at(1_000)
				share := f.mustClaim(t, "ann")
				f.mustConsent(t, audioApplication, share)
				f.publishScreen(room, true, false)
				f.at(1_500)
				f.pass(t)
				f.lk.setUpdateFail(f.screenID("ann"), true)
				f.mustConsent(t, audioApplicationPerson, share)
				f.requireOwed(t, room, "after the change")
				if lookupFails {
					f.lk.setGetStatus(http.StatusServiceUnavailable)
				}
				before := f.companionUpdates()
				if res := f.stopCompanionAudio(t, "ann"); res.status != http.StatusNoContent {
					t.Fatalf("DELETE: %d %s", res.status, res.body)
				}
				if got := f.companionUpdates(); got != before {
					t.Errorf("DELETE made %d LiveKit writes, want none", got-before)
				}
				if !f.lk.in(room, f.screenID("ann")) {
					t.Fatal("the companion was removed")
				}
				f.requireOwed(t, room, "after the DELETE")
				nextPass := 2_000
				if lookupFails {
					lookups := f.lk.count("GetParticipant")
					f.at(nextPass)
					f.pass(t)
					if got := f.lk.count("GetParticipant") - lookups; got != 1 {
						t.Errorf("the pass made %d companion lookups, want 1", got)
					}
					if got := f.companionUpdates() - before; got != 0 {
						t.Errorf("the pass made %d companion writes after the failed lookup, want none", got)
					}
					f.requireOwed(t, room, "after the failed lookup")
					f.lk.setGetStatus(0)
					nextPass += 500
				}
				f.retryThenConfirm(t, room, nextPass)
			})
		}
	})
	t.Run("after a refused person-to-companion grant", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplicationPerson, share)
		f.publishScreen(room, true, false)
		f.at(1_500)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		if res := f.companionAudio(t, "ann", audioApplicationCompanion); res.status == http.StatusOK {
			t.Fatalf("the refused grant was answered 200: %s", res.body)
		}
		f.requireOwed(t, room, "after the refused grant")
		before := f.companionUpdates()
		if res := f.stopCompanionAudio(t, "ann"); res.status != http.StatusNoContent {
			t.Fatalf("DELETE: %d %s", res.status, res.body)
		}
		if got := f.companionUpdates(); got != before {
			t.Errorf("DELETE made %d LiveKit writes, want none", got-before)
		}
		f.requireOwed(t, room, "after the DELETE")
		f.retryThenConfirm(t, room, 2_000)
	})
}

// TestVoiceCompanionAudioOwedWithdrawalStops (issue #1859): an owed
// withdrawal is dropped when the companion leaves the room and when a consent
// naming it is recorded.
func TestVoiceCompanionAudioOwedWithdrawalStops(t *testing.T) {
	t.Run("the companion leaves", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		f.publishScreen(room, true, false)
		f.at(1_500)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		f.mustConsent(t, audioApplicationPerson, share)
		f.at(2_000)
		f.pass(t)
		f.lk.drop(room, f.screenID("ann"))
		before := f.companionUpdates()
		f.at(2_500)
		f.pass(t)
		if _, owed := f.owedScreen(room); owed {
			t.Error("the entry outlived the companion")
		}
		f.at(3_000)
		f.pass(t)
		if got := f.companionUpdates(); got != before {
			t.Errorf("%d writes after the companion left, want none", got-before)
		}
	})
	t.Run("a consent naming the companion", func(t *testing.T) {
		f, room := shareWithCompanion(t)
		f.at(1_000)
		share := f.mustClaim(t, "ann")
		f.mustConsent(t, audioApplication, share)
		f.publishScreen(room, true, false)
		f.at(1_500)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), true)
		f.mustConsent(t, audioApplicationPerson, share)
		f.at(2_000)
		f.pass(t)
		f.lk.setUpdateFail(f.screenID("ann"), false)
		f.mustConsent(t, audioApplicationCompanion, share)
		if _, owed := f.owedScreen(room); owed {
			t.Error("the entry outlived a consent naming the companion")
		}
		before := f.companionUpdates()
		f.publishScreen(room, true, true)
		for i := range 3 {
			f.at(2_500 + 500*i)
			f.pass(t)
		}
		if got := f.companionUpdates(); got != before {
			t.Errorf("%d writes under the new consent, want none; last %+v", got-before, f.lastCompanionUpdate(t))
		}
		if up := f.lastCompanionUpdate(t); !slices.Equal(up.sources, screenAndAudio) {
			t.Errorf("last write %+v, want the sound kept", up)
		}
		if n := len(f.audits(t, store.AuditVoiceShareUnclaimed)); n != 0 {
			t.Errorf("unclaimed rows = %d, want none", n)
		}
		if got := f.removedRows(t); len(got) != 0 {
			t.Errorf("removal rows = %q, want none", got)
		}
	})
}

// TestVoiceCompanionAudioReclaimAfterRefusedWithdrawal (issue #1859): a share
// with a companion consent ends while LiveKit refuses the companion's
// withdrawal, and the person claims again with LiveKit still refusing: the
// claim's own grant fails, so the withdrawal is owed again and the passes
// retry it, quietly, until LiveKit confirms.
func TestVoiceCompanionAudioReclaimAfterRefusedWithdrawal(t *testing.T) {
	f, room := shareWithCompanion(t)
	f.at(1_000)
	share := f.mustClaim(t, "ann")
	f.mustConsent(t, audioApplication, share)
	f.at(1_500)
	f.pass(t)
	f.lk.setUpdateFail(f.screenID("ann"), true)
	f.mustStop(t, "ann")
	if !f.lk.in(room, f.screenID("ann")) {
		t.Fatal("the companion was removed at the stop")
	}
	f.at(1_600)
	f.mustClaim(t, "ann")
	f.requireOwed(t, room, "after the second claim")
	f.retryThenConfirm(t, room, 2_000)
}
