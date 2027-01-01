package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestVoiceGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "session, one channel-wide grant", file: "voice-session-response-v1.json", new: func() any { return new(VoiceSessionResponseV1) }},
		{name: "session, channel grant and listen-only net grant", file: "voice-session-response-v1-net.json", new: func() any { return new(VoiceSessionResponseV1) }},
		// The join a session is for (issue #3879).
		{name: "session request, a press of Join", file: "voice-session-request-v1.json", new: func() any { return new(VoiceSessionRequestV1) }},
		{name: "session request, a rejoin", file: "voice-session-request-v1-rejoin.json", new: func() any { return new(VoiceSessionRequestV1) }},
		{name: "session request, no join named", file: "voice-session-request-v1-empty.json", new: func() any { return new(VoiceSessionRequestV1) }},
		{name: "presence, not configured", file: "voice-presence-v1-not-configured.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "presence, configured but unavailable", file: "voice-presence-v1-unavailable.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "presence, two participants, one transmitting", file: "voice-presence-v1.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "transmit report, started, channel-wide", file: "voice-transmit-report-v1-started.json", new: func() any { return new(VoiceTransmitReportV1) }},
		{name: "transmit report, stopped, channel-wide", file: "voice-transmit-report-v1-stopped.json", new: func() any { return new(VoiceTransmitReportV1) }},
		{name: "transmit report, started, net audience", file: "voice-transmit-report-v1-net.json", new: func() any { return new(VoiceTransmitReportV1) }},
		{name: "presence, one participant sharing with sound", file: "voice-presence-v1-sharing.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "share claim", file: "voice-share-v1.json", new: func() any { return new(VoiceShareV1) }},
		{name: "presence, as the sharer reads it after an operator stopped the share", file: "voice-presence-v1-share-ended.json", new: func() any { return new(VoicePresenceV1) }},
		// The camera (ADR-015, issue #1238).
		{name: "camera claim", file: "voice-camera-v1.json", new: func() any { return new(VoiceCameraV1) }},
		{name: "presence, two cameras and a share", file: "voice-presence-v1-camera.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "presence, as the person reads it after an operator stopped their camera", file: "voice-presence-v1-camera-ended.json", new: func() any { return new(VoicePresenceV1) }},
		// Several shares at once (issue #1483, docs/design/voice-multi-share.md
		// §9.1): the v2 document, the v1 document built from the same
		// two-sharer state, the quality on the wire.
		{name: "presence v2, two sharers, one with quality and sound, one undeclared, a camera", file: "voice-presence-v2.json", new: func() any { return new(VoicePresenceV2) }},
		{name: "presence v2, mute and deafen", file: "voice-presence-v2-silence.json", new: func() any { return new(VoicePresenceV2) }},
		{name: "presence v2, as a sharer reads it after stopping while another shares on", file: "voice-presence-v2-share-ended.json", new: func() any { return new(VoicePresenceV2) }},
		{name: "presence v1, degraded from two sharers to the earliest-started, v1's fields only", file: "voice-presence-v1-degraded.json", new: func() any { return new(VoicePresenceV1) }},
		{name: "share request, a declared quality", file: "voice-share-request-v1.json", new: func() any { return new(VoiceShareRequestV1) }},
		{name: "share request, nothing declared", file: "voice-share-request-v1-empty.json", new: func() any { return new(VoiceShareRequestV1) }},
		{name: "share request, continuing a named claim", file: "voice-share-request-v1-named.json", new: func() any { return new(VoiceShareRequestV1) }},
		{name: "share claim v2, echoing the declared quality", file: "voice-share-v2.json", new: func() any { return new(VoiceShareV2) }},
		{name: "presence v3, 480p and 1440p shares", file: "voice-presence-v3.json", new: func() any { return new(VoicePresenceV3) }},
		{name: "presence v3, mute and deafen", file: "voice-presence-v3-silence.json", new: func() any { return new(VoicePresenceV3) }},
		// A moderator's voice mute (issue #3606): alone beside a speaker, with a
		// camera and with their own mute, and with a share.
		{name: "presence v3, muted by a moderator", file: "voice-presence-v3-server-muted.json", new: func() any { return new(VoicePresenceV3) }},
		{name: "presence v3, muted by a moderator with a camera", file: "voice-presence-v3-server-muted-camera.json", new: func() any { return new(VoicePresenceV3) }},
		{name: "presence v3, muted by a moderator with a share", file: "voice-presence-v3-server-muted-share.json", new: func() any { return new(VoicePresenceV3) }},
		{name: "presence state update, both controls on", file: "voice-presence-state-v1.json", new: func() any { return new(VoicePresenceStateV1) }},
		{name: "presence state update, both controls cleared", file: "voice-presence-state-v1-clear.json", new: func() any { return new(VoicePresenceStateV1) }},
		{name: "share request v2, 480p quality", file: "voice-share-request-v2.json", new: func() any { return new(VoiceShareRequestV2) }},
		{name: "share request v2, continuing a named claim", file: "voice-share-request-v2-named.json", new: func() any { return new(VoiceShareRequestV2) }},
		{name: "share claim v3, 1440p quality", file: "voice-share-v3.json", new: func() any { return new(VoiceShareV3) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			assertFixtureValidates(t, tt.file, tt.new)
		})
	}
}

func TestVoicePresenceSchemaName(t *testing.T) {
	if VoicePresenceSchemaV1 != "conch.voice_presence.v1" {
		t.Fatalf("VoicePresenceSchemaV1 = %q", VoicePresenceSchemaV1)
	}
	if VoicePresenceSchemaV2 != "conch.voice_presence.v2" {
		t.Fatalf("VoicePresenceSchemaV2 = %q", VoicePresenceSchemaV2)
	}
}

func TestVoiceErrorCodes(t *testing.T) {
	tests := []struct {
		got  string
		want string
	}{
		{ErrorCodeVoiceNotConfigured, "voice_not_configured"},
		{ErrorCodeVoiceUnavailable, "voice_unavailable"},
		{ErrorCodeVoiceRequiresAuth, "voice_requires_auth"},
		{ErrorCodeVoiceNoSession, "voice_no_session"},
		{ErrorCodeVoiceReportRateLimited, "voice_report_rate_limited"},
		{ErrorCodeVoicePresenceStateRateLimited, "voice_presence_state_rate_limited"},
		{ErrorCodeVoicePresenceStateStale, "voice_presence_state_stale"},
		{ErrorCodeVoiceNotAllowed, "voice_not_allowed"},
		{ErrorCodeVoiceShareBusy, "voice_share_busy"},
		{ErrorCodeVoiceShareStale, "voice_share_stale"},
		{ErrorCodeVoiceCameraFull, "voice_camera_full"},
		{ErrorCodeVoiceCameraStale, "voice_camera_stale"},
		{ErrorCodeVoiceCameraRateLimited, "voice_camera_rate_limited"},
		{ErrorCodeVoiceShareFull, "voice_share_full"},
		{ErrorCodeVoiceSessionReplaced, "voice_session_replaced"},
		{ErrorCodeVoiceSessionUnknown, "voice_session_unknown"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("error code = %q, want %q", tt.got, tt.want)
		}
		// The codes travel in the existing Error body, so they must survive
		// it unchanged.
		raw, err := json.Marshal(Error{Code: tt.got, Message: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"code":"`+tt.want+`"`) {
			t.Errorf("Error with code %q encodes as %s", tt.got, raw)
		}
	}
}

func TestDecodeVoicePresenceStateV1(t *testing.T) {
	for _, suffix := range []string{`,"muted":null}`, `,"deafened":null}`} {
		input := `{"participant_sid":"PA_mic","revision":1` + suffix
		if _, err := DecodeVoicePresenceStateV1(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

var voiceExpiresAt = NewTimestamp(time.Date(2026, 10, 9, 12, 0, 45, 0, time.UTC))

func validVoiceRoomGrant() VoiceRoomGrant {
	return VoiceRoomGrant{
		Room:       "conch-k3m7q2x9v4t1b8n6w5z0r2c4e6",
		Token:      "fixture-token-not-a-real-credential",
		CanPublish: true,
		ExpiresAt:  voiceExpiresAt,
	}
}

func TestVoiceRoomGrantValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceRoomGrant)
		wantErr string
	}{
		{name: "valid channel-wide publishing grant", mutate: func(*VoiceRoomGrant) {}},
		{name: "valid listen-only grant", mutate: func(g *VoiceRoomGrant) { g.CanPublish = false }},
		{name: "valid net audience", mutate: func(g *VoiceRoomGrant) { g.Audience = &Audience{Kind: AudienceKindNet, NetID: 3} }},
		{
			// Whisper mapping is undecided (ADR-004); the schema does not
			// pre-empt it by refusing a principals audience on a grant.
			name: "valid principals audience",
			mutate: func(g *VoiceRoomGrant) {
				g.Audience = &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 7}}
			},
		},
		{name: "room names are opaque: any non-empty string", mutate: func(g *VoiceRoomGrant) { g.Room = "x" }},
		{name: "tokens are opaque: any non-empty string", mutate: func(g *VoiceRoomGrant) { g.Token = "." }},

		{name: "empty room", mutate: func(g *VoiceRoomGrant) { g.Room = "" }, wantErr: "voice room grant room is required"},
		{name: "empty token", mutate: func(g *VoiceRoomGrant) { g.Token = "" }, wantErr: "voice room grant token is required"},
		{name: "zero expires_at", mutate: func(g *VoiceRoomGrant) { g.ExpiresAt = Timestamp{} }, wantErr: "voice room grant expires_at is required"},
		{name: "audience unknown kind", mutate: func(g *VoiceRoomGrant) { g.Audience = &Audience{Kind: "channel"} }, wantErr: `audience kind "channel" is not one of net, principals`},
		{name: "audience empty kind", mutate: func(g *VoiceRoomGrant) { g.Audience = &Audience{} }, wantErr: `audience kind "" is not one of net, principals`},
		{name: "audience net without net_id", mutate: func(g *VoiceRoomGrant) { g.Audience = &Audience{Kind: AudienceKindNet} }, wantErr: "audience net_id must be positive, got 0"},
		{
			name: "audience net with principal_ids",
			mutate: func(g *VoiceRoomGrant) {
				g.Audience = &Audience{Kind: AudienceKindNet, NetID: 3, PrincipalIDs: []int64{3}}
			},
			wantErr: "audience of kind net must not list principal_ids",
		},
		{
			name:    "audience principals without ids",
			mutate:  func(g *VoiceRoomGrant) { g.Audience = &Audience{Kind: AudienceKindPrincipals} },
			wantErr: "audience of kind principals must list at least one principal_id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := validVoiceRoomGrant()
			tt.mutate(&g)
			assertValidation(t, g.Validate(), tt.wantErr)
		})
	}
}

func validVoiceSessionResponseV1() VoiceSessionResponseV1 {
	return VoiceSessionResponseV1{
		LivekitURL: "wss://voice.example",
		Identity:   "p7",
		Rooms:      []VoiceRoomGrant{validVoiceRoomGrant()},
	}
}

func TestVoiceSessionResponseV1Validate(t *testing.T) {
	listenOnlyNet := validVoiceRoomGrant()
	listenOnlyNet.Room = "conch-a1s2d3f4g5h6j7k8l9q0w1e2r3"
	listenOnlyNet.CanPublish = false
	listenOnlyNet.Audience = &Audience{Kind: AudienceKindNet, NetID: 3}

	badGrant := validVoiceRoomGrant()
	badGrant.Token = ""

	tests := []struct {
		name    string
		mutate  func(*VoiceSessionResponseV1)
		wantErr string
	}{
		{name: "valid, one channel-wide grant", mutate: func(*VoiceSessionResponseV1) {}},
		{name: "valid, channel grant and listen-only net grant", mutate: func(r *VoiceSessionResponseV1) { r.Rooms = append(r.Rooms, listenOnlyNet) }},
		{name: "valid, ws scheme", mutate: func(r *VoiceSessionResponseV1) { r.LivekitURL = "ws://localhost:7880" }},
		{name: "address is returned as configured, not parsed", mutate: func(r *VoiceSessionResponseV1) { r.LivekitURL = "not a url" }},

		{name: "empty livekit_url", mutate: func(r *VoiceSessionResponseV1) { r.LivekitURL = "" }, wantErr: "voice session livekit_url is required"},
		{name: "empty identity", mutate: func(r *VoiceSessionResponseV1) { r.Identity = "" }, wantErr: "voice session identity is required"},
		{name: "nil rooms", mutate: func(r *VoiceSessionResponseV1) { r.Rooms = nil }, wantErr: "voice session rooms must list at least one grant"},
		{name: "empty rooms", mutate: func(r *VoiceSessionResponseV1) { r.Rooms = []VoiceRoomGrant{} }, wantErr: "voice session rooms must list at least one grant"},
		{name: "first grant invalid", mutate: func(r *VoiceSessionResponseV1) { r.Rooms = []VoiceRoomGrant{badGrant} }, wantErr: "voice room grant token is required"},
		{
			name:    "later grant invalid",
			mutate:  func(r *VoiceSessionResponseV1) { r.Rooms = append(r.Rooms, badGrant) },
			wantErr: "voice room grant token is required",
		},
		{
			name: "grant with malformed audience",
			mutate: func(r *VoiceSessionResponseV1) {
				r.Rooms[0].Audience = &Audience{Kind: AudienceKindNet}
			},
			wantErr: "audience net_id must be positive, got 0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validVoiceSessionResponseV1()
			tt.mutate(&r)
			assertValidation(t, r.Validate(), tt.wantErr)
		})
	}
}

var voiceJoinedAt = NewTimestamp(time.Date(2026, 10, 9, 11, 58, 2, 250_000_000, time.UTC))

func validVoiceParticipant() VoiceParticipant {
	return VoiceParticipant{PrincipalID: 3, CanPublish: true, Transmitting: true, JoinedAt: voiceJoinedAt}
}

func TestVoiceParticipantValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceParticipant)
		wantErr string
	}{
		{name: "valid, publishing and transmitting", mutate: func(*VoiceParticipant) {}},
		{name: "valid, publishing and silent", mutate: func(p *VoiceParticipant) { p.Transmitting = false }},
		{name: "valid, listen-only and silent", mutate: func(p *VoiceParticipant) { p.CanPublish, p.Transmitting = false, false }},

		{name: "zero principal", mutate: func(p *VoiceParticipant) { p.PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "negative principal", mutate: func(p *VoiceParticipant) { p.PrincipalID = -3 }, wantErr: "voice participant principal_id must be positive, got -3"},
		{
			name:    "listen-only but transmitting",
			mutate:  func(p *VoiceParticipant) { p.CanPublish = false },
			wantErr: "voice participant 3 cannot be transmitting without can_publish",
		},
		{name: "zero joined_at", mutate: func(p *VoiceParticipant) { p.JoinedAt = Timestamp{} }, wantErr: "voice participant joined_at is required"},

		// The screen share (issue #443).
		{name: "valid, sharing", mutate: func(p *VoiceParticipant) { p.Sharing = true }},
		{name: "valid, sharing with sound", mutate: func(p *VoiceParticipant) { p.Sharing, p.SharingAudio = true, true }},
		{name: "valid, sharing and silent", mutate: func(p *VoiceParticipant) { p.Transmitting, p.Sharing = false, true }},
		{
			name:    "listen-only but sharing",
			mutate:  func(p *VoiceParticipant) { p.CanPublish, p.Transmitting, p.Sharing = false, false, true },
			wantErr: "voice participant 3 cannot be sharing without can_publish",
		},
		{
			name:    "sound of a share without the share",
			mutate:  func(p *VoiceParticipant) { p.SharingAudio = true },
			wantErr: "voice participant 3 cannot have sharing_audio without sharing",
		},

		// The camera (ADR-015, design §5): camera needs can_publish.
		{name: "valid, camera", mutate: func(p *VoiceParticipant) { p.Camera = true }},
		{name: "valid, camera and silent", mutate: func(p *VoiceParticipant) { p.Transmitting, p.Camera = false, true }},
		{name: "valid, camera and sharing with sound", mutate: func(p *VoiceParticipant) { p.Sharing, p.SharingAudio, p.Camera = true, true, true }},
		{
			name:    "listen-only but camera",
			mutate:  func(p *VoiceParticipant) { p.CanPublish, p.Transmitting, p.Camera = false, false, true },
			wantErr: "voice participant 3 cannot have a camera without can_publish",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validVoiceParticipant()
			tt.mutate(&p)
			assertValidation(t, p.Validate(), tt.wantErr)
		})
	}
}

func validVoicePresenceRoom() VoicePresenceRoom {
	second := validVoiceParticipant()
	second.PrincipalID = 7
	second.Transmitting = false
	second.JoinedAt = NewTimestamp(time.Date(2026, 10, 9, 12, 0, 31, 0, time.UTC))
	return VoicePresenceRoom{Participants: []VoiceParticipant{validVoiceParticipant(), second}}
}

func TestVoicePresenceRoomValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoicePresenceRoom)
		wantErr string
	}{
		{name: "valid channel-wide room", mutate: func(*VoicePresenceRoom) {}},
		{name: "valid net room", mutate: func(r *VoicePresenceRoom) { r.Audience = &Audience{Kind: AudienceKindNet, NetID: 3} }},
		{name: "valid nil participants", mutate: func(r *VoicePresenceRoom) { r.Participants = nil }},
		{name: "valid empty participants", mutate: func(r *VoicePresenceRoom) { r.Participants = []VoiceParticipant{} }},

		{name: "audience unknown kind", mutate: func(r *VoicePresenceRoom) { r.Audience = &Audience{Kind: "room"} }, wantErr: `audience kind "room" is not one of net, principals`},
		{name: "audience net without net_id", mutate: func(r *VoicePresenceRoom) { r.Audience = &Audience{Kind: AudienceKindNet} }, wantErr: "audience net_id must be positive, got 0"},
		{name: "participant zero principal", mutate: func(r *VoicePresenceRoom) { r.Participants[0].PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "participant zero joined_at", mutate: func(r *VoicePresenceRoom) { r.Participants[1].JoinedAt = Timestamp{} }, wantErr: "voice participant joined_at is required"},
		{
			name:    "participant listen-only but transmitting",
			mutate:  func(r *VoicePresenceRoom) { r.Participants[0].CanPublish = false },
			wantErr: "voice participant 3 cannot be transmitting without can_publish",
		},
		{
			name:    "duplicate principal",
			mutate:  func(r *VoicePresenceRoom) { r.Participants[1].PrincipalID = 3 },
			wantErr: "voice room lists principal 3 more than once",
		},
		{name: "valid, one participant sharing", mutate: func(r *VoicePresenceRoom) { r.Participants[1].Sharing = true }},
		{
			name: "two participants sharing",
			mutate: func(r *VoicePresenceRoom) {
				r.Participants[0].Sharing, r.Participants[1].Sharing = true, true
			},
			wantErr: "voice room lists principals 3 and 7 as sharing; a room has one share at a time",
		},
		{
			name:    "a participant's share is checked in the room",
			mutate:  func(r *VoicePresenceRoom) { r.Participants[1].SharingAudio = true },
			wantErr: "voice participant 7 cannot have sharing_audio without sharing",
		},

		// The camera (ADR-015, design §5): camera needs can_publish, and
		// there is no one-per-room rule and no cap in the schema (N3).
		{name: "valid, one participant with a camera", mutate: func(r *VoicePresenceRoom) { r.Participants[1].Camera = true }},
		{
			name: "valid, both participants with cameras, one of them sharing",
			mutate: func(r *VoicePresenceRoom) {
				r.Participants[0].Camera, r.Participants[0].Sharing = true, true
				r.Participants[1].Camera = true
			},
		},
		{
			name:    "a participant's camera is checked in the room",
			mutate:  func(r *VoicePresenceRoom) { r.Participants[1].CanPublish, r.Participants[1].Camera = false, true },
			wantErr: "voice participant 7 cannot have a camera without can_publish",
		},
		{
			// The cap (9) is the server's constant, so a room over it is
			// still a valid document: a later cap must not fail every
			// frame of a server, or an older client, that validates.
			name: "valid, ten participants with cameras: the schema has no cap",
			mutate: func(r *VoicePresenceRoom) {
				r.Participants = nil
				for id := int64(1); id <= 10; id++ {
					p := validVoiceParticipant()
					p.PrincipalID, p.Transmitting, p.Camera = id, false, true
					r.Participants = append(r.Participants, p)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validVoicePresenceRoom()
			tt.mutate(&r)
			assertValidation(t, r.Validate(), tt.wantErr)
		})
	}
}

func validVoicePresenceV1() VoicePresenceV1 {
	return VoicePresenceV1{
		Schema:     VoicePresenceSchemaV1,
		ChannelID:  7,
		Configured: true,
		Available:  true,
		Rooms:      []VoicePresenceRoom{validVoicePresenceRoom()},
	}
}

func TestVoicePresenceV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoicePresenceV1)
		wantErr string
	}{
		{name: "valid, two participants, one transmitting", mutate: func(*VoicePresenceV1) {}},
		{name: "valid, available with no rooms", mutate: func(p *VoicePresenceV1) { p.Rooms = []VoicePresenceRoom{} }},
		{name: "valid, available with nil rooms", mutate: func(p *VoicePresenceV1) { p.Rooms = nil }},
		{name: "valid, not configured", mutate: func(p *VoicePresenceV1) { p.Configured, p.Available, p.Rooms = false, false, nil }},
		{name: "valid, configured but unavailable", mutate: func(p *VoicePresenceV1) { p.Available, p.Rooms = false, nil }},
		{
			// The same principal may be in several rooms (one connection per
			// room); uniqueness is per room.
			name: "valid, same principal in two rooms",
			mutate: func(p *VoicePresenceV1) {
				net := validVoicePresenceRoom()
				net.Audience = &Audience{Kind: AudienceKindNet, NetID: 3}
				p.Rooms = append(p.Rooms, net)
			},
		},

		{name: "empty schema", mutate: func(p *VoicePresenceV1) { p.Schema = "" }, wantErr: `voice presence schema must be "conch.voice_presence.v1", got ""`},
		{name: "message schema", mutate: func(p *VoicePresenceV1) { p.Schema = MessageSchemaV2 }, wantErr: `voice presence schema must be "conch.voice_presence.v1", got "conch.message.v2"`},
		{name: "future schema version", mutate: func(p *VoicePresenceV1) { p.Schema = "conch.voice_presence.v2" }, wantErr: `got "conch.voice_presence.v2"`},
		{name: "zero channel", mutate: func(p *VoicePresenceV1) { p.ChannelID = 0 }, wantErr: "voice presence channel_id must be positive, got 0"},
		{name: "negative channel", mutate: func(p *VoicePresenceV1) { p.ChannelID = -7 }, wantErr: "voice presence channel_id must be positive, got -7"},
		{
			name:    "available but not configured",
			mutate:  func(p *VoicePresenceV1) { p.Configured, p.Rooms = false, nil },
			wantErr: "voice presence cannot be available when not configured",
		},
		{
			name:    "not configured with rooms",
			mutate:  func(p *VoicePresenceV1) { p.Configured, p.Available = false, false },
			wantErr: "voice presence must list no rooms when not available",
		},
		{
			name:    "unavailable with rooms",
			mutate:  func(p *VoicePresenceV1) { p.Available = false },
			wantErr: "voice presence must list no rooms when not available",
		},
		{
			name:    "unavailable with an empty room",
			mutate:  func(p *VoicePresenceV1) { p.Available, p.Rooms = false, []VoicePresenceRoom{{}} },
			wantErr: "voice presence must list no rooms when not available",
		},
		{name: "room participant zero principal", mutate: func(p *VoicePresenceV1) { p.Rooms[0].Participants[0].PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "room participant zero joined_at", mutate: func(p *VoicePresenceV1) { p.Rooms[0].Participants[0].JoinedAt = Timestamp{} }, wantErr: "voice participant joined_at is required"},
		{name: "room duplicate principal", mutate: func(p *VoicePresenceV1) { p.Rooms[0].Participants[1].PrincipalID = 3 }, wantErr: "voice room lists principal 3 more than once"},
		{
			name:    "room participant listen-only but transmitting",
			mutate:  func(p *VoicePresenceV1) { p.Rooms[0].Participants[0].CanPublish = false },
			wantErr: "voice participant 3 cannot be transmitting without can_publish",
		},
		{name: "room audience malformed", mutate: func(p *VoicePresenceV1) { p.Rooms[0].Audience = &Audience{Kind: AudienceKindNet} }, wantErr: "audience net_id must be positive, got 0"},

		{name: "valid, the sharer's own share ended", mutate: func(p *VoicePresenceV1) { p.ShareEnded = validVoiceShareEnded() }},
		{
			// A share stopped during an outage has ended all the same.
			name:   "valid, share ended while unavailable",
			mutate: func(p *VoicePresenceV1) { p.Available, p.Rooms, p.ShareEnded = false, nil, validVoiceShareEnded() },
		},
		{
			name: "share ended when not configured",
			mutate: func(p *VoicePresenceV1) {
				p.Configured, p.Available, p.Rooms, p.ShareEnded = false, false, nil, validVoiceShareEnded()
			},
			wantErr: "voice presence cannot carry share_ended when not configured",
		},
		{
			name:    "share ended with an unknown reason",
			mutate:  func(p *VoicePresenceV1) { p.ShareEnded = validVoiceShareEnded(); p.ShareEnded.Reason = "kicked" },
			wantErr: `voice share end reason "kicked" is not one of`,
		},

		// The camera (ADR-015, design §5): camera_ended has a known reason,
		// both times, an end no earlier than its start, and voice configured.
		{name: "valid, the person's own camera ended", mutate: func(p *VoicePresenceV1) { p.CameraEnded = validVoiceCameraEnded() }},
		{
			name:   "valid, camera ended while unavailable",
			mutate: func(p *VoicePresenceV1) { p.Available, p.Rooms, p.CameraEnded = false, nil, validVoiceCameraEnded() },
		},
		{
			name: "valid, both a share and a camera ended",
			mutate: func(p *VoicePresenceV1) {
				p.ShareEnded, p.CameraEnded = validVoiceShareEnded(), validVoiceCameraEnded()
			},
		},
		{
			name: "camera ended when not configured",
			mutate: func(p *VoicePresenceV1) {
				p.Configured, p.Available, p.Rooms, p.CameraEnded = false, false, nil, validVoiceCameraEnded()
			},
			wantErr: "voice presence cannot carry camera_ended when not configured",
		},
		{
			name:    "camera ended with an unknown reason",
			mutate:  func(p *VoicePresenceV1) { p.CameraEnded = validVoiceCameraEnded(); p.CameraEnded.Reason = "kicked" },
			wantErr: `voice camera end reason "kicked" is not one of`,
		},
		{
			name: "camera ended without started_at",
			mutate: func(p *VoicePresenceV1) {
				p.CameraEnded = validVoiceCameraEnded()
				p.CameraEnded.StartedAt = Timestamp{}
			},
			wantErr: "voice camera end started_at is required",
		},
		{
			name:    "camera ended without ended_at",
			mutate:  func(p *VoicePresenceV1) { p.CameraEnded = validVoiceCameraEnded(); p.CameraEnded.EndedAt = Timestamp{} },
			wantErr: "voice camera end ended_at is required",
		},
		{
			name: "camera ended before it started",
			mutate: func(p *VoicePresenceV1) {
				p.CameraEnded = validVoiceCameraEnded()
				p.CameraEnded.EndedAt = NewTimestamp(p.CameraEnded.StartedAt.Time().Add(-time.Millisecond))
			},
			wantErr: "voice camera end ended_at is before started_at",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validVoicePresenceV1()
			tt.mutate(&p)
			assertValidation(t, p.Validate(), tt.wantErr)
		})
	}
}

// forbiddenPresenceKeys are the JSON keys that must never appear in a
// presence document: a reader of presence must learn nothing that helps join
// a room (ADR-004; design §6).
var forbiddenPresenceKeys = map[string]bool{"token": true, "room": true}

// forbiddenPresenceFields are the Go field names the presence types must not
// declare, so that no future edit can smuggle one in under another JSON tag.
var forbiddenPresenceFields = map[string]bool{"Token": true, "Room": true, "RoomName": true}

// TestVoicePresenceCarriesNoTokenOrRoom checks the presence document two
// ways: the JSON a fully populated snapshot (channel-wide and net rooms, every
// field set) marshals to has no key named token or room at any depth, and the
// Go types reachable from VoicePresenceV1 declare no field that could carry
// one.
func TestVoicePresenceCarriesNoTokenOrRoom(t *testing.T) {
	p := validVoicePresenceV1()
	net := validVoicePresenceRoom()
	net.Audience = &Audience{Kind: AudienceKindNet, NetID: 3}
	whisper := validVoicePresenceRoom()
	whisper.Audience = &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 7}}
	p.Rooms = append(p.Rooms, net, whisper)
	if err := p.Validate(); err != nil {
		t.Fatalf("fully populated presence does not validate: %v", err)
	}

	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	walkJSONKeys(doc, "$", func(path, key string) {
		if forbiddenPresenceKeys[key] {
			t.Errorf("presence JSON has forbidden key %q at %s", key, path)
		}
	})

	walkStructFields(reflect.TypeOf(VoicePresenceV1{}), map[reflect.Type]bool{}, func(owner reflect.Type, f reflect.StructField) {
		if forbiddenPresenceFields[f.Name] {
			t.Errorf("%s declares forbidden field %s", owner, f.Name)
		}
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if forbiddenPresenceKeys[tag] {
			t.Errorf("%s.%s has forbidden json tag %q", owner, f.Name, tag)
		}
	})
}

// walkJSONKeys calls visit for every object key in a decoded JSON document,
// at any depth, with a JSONPath-like location for the error message.
func walkJSONKeys(v any, path string, visit func(path, key string)) {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			visit(path, k)
			walkJSONKeys(child, path+"."+k, visit)
		}
	case []any:
		for i, child := range node {
			walkJSONKeys(child, path+"["+strconv.Itoa(i)+"]", visit)
		}
	}
}

// walkStructFields calls visit for every field of t and of every struct type
// reachable from it through fields, pointers, slices, arrays and maps, each
// struct type once.
func walkStructFields(t reflect.Type, seen map[reflect.Type]bool, visit func(owner reflect.Type, f reflect.StructField)) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		visit(t, f)
		walkStructFields(f.Type, seen, visit)
	}
}

func TestVoicePresenceTypesAreReached(t *testing.T) {
	// Guard the reflection walk itself: if it ever stopped descending, the
	// no-token test above would pass vacuously.
	shared := []reflect.Type{
		reflect.TypeOf(VoiceShareEnded{}),
		reflect.TypeOf(VoiceCameraEnded{}),
		reflect.TypeOf(Audience{}),
		reflect.TypeOf(Timestamp{}),
	}
	for _, tt := range []struct {
		root reflect.Type
		own  []reflect.Type
	}{
		{
			root: reflect.TypeOf(VoicePresenceV1{}),
			own:  []reflect.Type{reflect.TypeOf(VoicePresenceV1{}), reflect.TypeOf(VoicePresenceRoom{}), reflect.TypeOf(VoiceParticipant{})},
		},
		{
			root: reflect.TypeOf(VoicePresenceV2{}),
			own: []reflect.Type{
				reflect.TypeOf(VoicePresenceV2{}), reflect.TypeOf(VoicePresenceRoomV2{}),
				reflect.TypeOf(VoiceParticipantV2{}), reflect.TypeOf(VoiceShareQuality{}),
			},
		},
	} {
		seen := map[reflect.Type]bool{}
		walkStructFields(tt.root, seen, func(reflect.Type, reflect.StructField) {})
		for _, want := range append(tt.own, shared...) {
			if !seen[want] {
				t.Errorf("walk from %s did not reach %s", tt.root, want)
			}
		}
	}
}

func TestVoiceEmptyListsEncodeAsArrays(t *testing.T) {
	p := validVoicePresenceV1()
	p.Rooms = []VoicePresenceRoom{}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"rooms":[]`) {
		t.Errorf("presence with no rooms = %s, want rooms:[]", raw)
	}

	room := VoicePresenceRoom{Participants: []VoiceParticipant{}}
	raw, err = json.Marshal(room)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"participants":[]}` {
		t.Errorf("room with nobody in it = %s, want participants:[]", raw)
	}

	// A grant and a participant always spell out their booleans: a reader
	// must not have to know that an omitted can_publish means false.
	raw, err = json.Marshal(VoiceRoomGrant{Room: "r", Token: "t", ExpiresAt: voiceExpiresAt})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"can_publish":false`) {
		t.Errorf("listen-only grant = %s, want can_publish:false", raw)
	}
	raw, err = json.Marshal(VoiceParticipant{PrincipalID: 3, JoinedAt: voiceJoinedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"can_publish":false`) || !strings.Contains(string(raw), `"transmitting":false`) {
		t.Errorf("silent listen-only participant = %s, want can_publish:false and transmitting:false", raw)
	}
}

func TestVoicePresenceUnknownFieldsTolerated(t *testing.T) {
	// Forward compatibility: a v1 reader must accept a document from a newer
	// server that added an optional field, and still validate it.
	raw := `{"schema":"conch.voice_presence.v1","channel_id":7,"configured":true,"available":true,` +
		`"rooms":[{"participants":[{"principal_id":3,"can_publish":true,"transmitting":false,"joined_at":"2026-10-09T12:00:00.000Z","muted_by":0}],"topic":"ops"}],"poll_interval_ms":500}`
	var p VoicePresenceV1
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	if len(p.Rooms) != 1 || len(p.Rooms[0].Participants) != 1 || p.Rooms[0].Participants[0].PrincipalID != 3 {
		t.Errorf("decoded presence lost known fields: %+v", p)
	}
}

// One room per audience: a session with two grants for the same audience, or
// a presence document with two rooms for it, would leave a reader unable to
// say which is the channel's room. Audiences are compared by meaning, so the
// same principals in another order are the same audience.
func TestVoiceOneRoomPerAudience(t *testing.T) {
	net3 := &Audience{Kind: AudienceKindNet, NetID: 3}
	net4 := &Audience{Kind: AudienceKindNet, NetID: 4}
	whisperA := &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 7}}
	whisperB := &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{7, 3}}
	whisperC := &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 9}}
	tests := []struct {
		name      string
		audiences []*Audience
		wantErr   bool
	}{
		{"channel only", []*Audience{nil}, false},
		{"channel and two nets", []*Audience{nil, net3, net4}, false},
		{"channel, net and whisper", []*Audience{nil, net3, whisperA}, false},
		{"two different whispers", []*Audience{whisperA, whisperC}, false},
		{"channel twice", []*Audience{nil, nil}, true},
		{"same net twice", []*Audience{nil, net3, net3}, true},
		{"same principals in another order", []*Audience{whisperA, whisperB}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session := validVoiceSessionResponseV1()
			session.Rooms = nil
			presence := validVoicePresenceV1()
			presence.Rooms = nil
			for _, a := range tt.audiences {
				g := validVoiceRoomGrant()
				g.Audience = a
				session.Rooms = append(session.Rooms, g)
				r := validVoicePresenceRoom()
				r.Audience = a
				presence.Rooms = append(presence.Rooms, r)
			}
			for what, err := range map[string]error{"session": session.Validate(), "presence": presence.Validate()} {
				if tt.wantErr && (err == nil || !strings.Contains(err.Error(), "the same audience")) {
					t.Errorf("%s: err = %v, want a same-audience error", what, err)
				}
				if !tt.wantErr && err != nil {
					t.Errorf("%s: err = %v, want nil", what, err)
				}
			}
		})
	}
}

// The fields a presence document can carry are an exact list. Checking only
// for fields named "token" or "room" would miss a credential added under
// another name, so any new field has to be added here on purpose, by someone
// who has asked whether a presence reader should see it.
func TestVoicePresenceFieldsAreAnExactList(t *testing.T) {
	v1 := []string{
		"schema", "channel_id", "configured", "available", "rooms", // the document
		"audience", "participants", // a room
		"kind", "net_id", "principal_ids", // an audience
		"principal_id", "can_publish", "transmitting", "joined_at", // a participant
		"sharing", "sharing_audio", // a participant's screen share (issue #443)
		// Why the reader's own share ended (issue #487): in the sharer's
		// document alone, and naming nobody.
		"share_ended", "reason", "started_at", "ended_at",
		// The camera (ADR-015, issue #1238): whether a participant holds a
		// camera claim, and why the reader's own ended, in their document
		// alone, with the same three fields as share_ended.
		"camera", "camera_ended",
	}
	// v1 is published and closed: it gains no field, ever (issue #1507; the
	// browser's validators refuse an unknown key). v2 (issue #1483, design
	// §2.2, §3.2) is v1 and, on a sharer, when their share started and the
	// resolution and frame rate they declared. V2 and v3 also carry a
	// participant's reported mute and deafen controls (#2614). V3 alone says
	// that a moderator muted them, and not who (#3606).
	v2 := append(slices.Clone(v1), "share_started_at", "share_quality", "resolution", "frame_rate", "muted", "deafened")
	v3 := append(slices.Clone(v2), "server_muted")
	for _, tt := range []struct {
		name string
		root reflect.Type
		want []string
	}{
		{name: "v1", root: reflect.TypeOf(VoicePresenceV1{}), want: v1},
		{name: "v2", root: reflect.TypeOf(VoicePresenceV2{}), want: v2},
		{name: "v3", root: reflect.TypeOf(VoicePresenceV3{}), want: v3},
	} {
		got := map[string]bool{}
		walkStructFields(tt.root, map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
			if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
				got[tag] = true
			}
		})
		for _, k := range tt.want {
			if !got[k] {
				t.Errorf("presence %s no longer carries %q; update this list if that is intended", tt.name, k)
			}
			delete(got, k)
		}
		for k := range got {
			t.Errorf("presence %s can now carry %q, which is not on the reviewed list", tt.name, k)
		}
	}
}

func TestVoiceTransmitStateValues(t *testing.T) {
	tests := []struct {
		state VoiceTransmitState
		want  string
	}{
		{VoiceTransmitStateStarted, "started"},
		{VoiceTransmitStateStopped, "stopped"},
	}
	for _, tt := range tests {
		if string(tt.state) != tt.want {
			t.Errorf("state = %q, want %q", tt.state, tt.want)
		}
		if !tt.state.Valid() {
			t.Errorf("%q.Valid() = false, want true", tt.state)
		}
	}
}

func TestVoiceTransmitReportV1Validate(t *testing.T) {
	net3 := &Audience{Kind: AudienceKindNet, NetID: 3}
	tests := []struct {
		name    string
		report  VoiceTransmitReportV1
		wantErr string
	}{
		{name: "valid started, channel-wide", report: VoiceTransmitReportV1{State: VoiceTransmitStateStarted}},
		{name: "valid stopped, channel-wide", report: VoiceTransmitReportV1{State: VoiceTransmitStateStopped}},
		{name: "valid started, net audience", report: VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: net3}},
		{name: "valid stopped, net audience", report: VoiceTransmitReportV1{State: VoiceTransmitStateStopped, Audience: net3}},
		{
			// As on VoiceRoomGrant: whisper mapping is undecided (ADR-004), so
			// the schema does not pre-empt it by refusing a principals audience.
			name: "valid principals audience",
			report: VoiceTransmitReportV1{
				State:    VoiceTransmitStateStarted,
				Audience: &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 7}},
			},
		},

		{name: "empty state", report: VoiceTransmitReportV1{}, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "empty state with a valid audience", report: VoiceTransmitReportV1{Audience: net3}, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "unknown state", report: VoiceTransmitReportV1{State: "paused"}, wantErr: `voice transmit report state "paused" is not one of started, stopped`},
		{name: "presence's word is not a state", report: VoiceTransmitReportV1{State: "transmitting"}, wantErr: `voice transmit report state "transmitting" is not one of started, stopped`},
		{name: "wrong-case state", report: VoiceTransmitReportV1{State: "Started"}, wantErr: `voice transmit report state "Started" is not one of started, stopped`},
		{name: "upper-case state", report: VoiceTransmitReportV1{State: "STOPPED"}, wantErr: `voice transmit report state "STOPPED" is not one of started, stopped`},
		{name: "state with surrounding space", report: VoiceTransmitReportV1{State: " started"}, wantErr: `voice transmit report state " started" is not one of started, stopped`},

		{
			name:    "audience unknown kind",
			report:  VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{Kind: "channel"}},
			wantErr: `audience kind "channel" is not one of net, principals`,
		},
		{
			name:    "audience empty kind",
			report:  VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{}},
			wantErr: `audience kind "" is not one of net, principals`,
		},
		{
			name:    "audience net without net_id",
			report:  VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{Kind: AudienceKindNet}},
			wantErr: "audience net_id must be positive, got 0",
		},
		{
			name:    "audience net with negative net_id",
			report:  VoiceTransmitReportV1{State: VoiceTransmitStateStopped, Audience: &Audience{Kind: AudienceKindNet, NetID: -3}},
			wantErr: "audience net_id must be positive, got -3",
		},
		{
			name: "audience net with principal_ids",
			report: VoiceTransmitReportV1{
				State:    VoiceTransmitStateStarted,
				Audience: &Audience{Kind: AudienceKindNet, NetID: 3, PrincipalIDs: []int64{3}},
			},
			wantErr: "audience of kind net must not list principal_ids",
		},
		{
			name:    "audience principals without ids",
			report:  VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{Kind: AudienceKindPrincipals}},
			wantErr: "audience of kind principals must list at least one principal_id",
		},
		{
			name: "audience principals with net_id",
			report: VoiceTransmitReportV1{
				State:    VoiceTransmitStateStarted,
				Audience: &Audience{Kind: AudienceKindPrincipals, NetID: 3, PrincipalIDs: []int64{3, 7}},
			},
			wantErr: "audience of kind principals must not carry net_id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.report.Validate(), tt.wantErr)
		})
	}
}

func TestDecodeVoiceTransmitReportV1Accepts(t *testing.T) {
	net3 := &Audience{Kind: AudienceKindNet, NetID: 3}
	tests := []struct {
		name string
		body string
		want VoiceTransmitReportV1
	}{
		{name: "only state, started", body: `{"state":"started"}`, want: VoiceTransmitReportV1{State: VoiceTransmitStateStarted}},
		{name: "only state, stopped", body: `{"state":"stopped"}`, want: VoiceTransmitReportV1{State: VoiceTransmitStateStopped}},
		{
			name: "net audience",
			body: `{"state":"started","audience":{"kind":"net","net_id":3}}`,
			want: VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: net3},
		},
		{
			name: "audience before state",
			body: `{"audience":{"kind":"net","net_id":3},"state":"stopped"}`,
			want: VoiceTransmitReportV1{State: VoiceTransmitStateStopped, Audience: net3},
		},
		{name: "null audience is the whole channel", body: `{"state":"started","audience":null}`, want: VoiceTransmitReportV1{State: VoiceTransmitStateStarted}},
		{name: "surrounding whitespace", body: "\n  {\n  \"state\": \"stopped\"\n}\n", want: VoiceTransmitReportV1{State: VoiceTransmitStateStopped}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceTransmitReportV1(strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("DecodeVoiceTransmitReportV1(%s) = %v, want nil", tt.body, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DecodeVoiceTransmitReportV1(%s) = %+v, want %+v", tt.body, got, tt.want)
			}
		})
	}
}

// A report is the one voice shape decoded strictly. Each rejected body here
// is one a lenient decoder would have accepted while dropping the extra field,
// leaving a captured request that appears to say when a transmission
// happened, who made it, or where.
func TestDecodeVoiceTransmitReportV1RejectsUnknownFields(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		field string
	}{
		{name: "at", body: `{"state":"started","at":"2026-10-09T12:00:00.000Z"}`, field: "at"},
		{name: "time", body: `{"state":"started","time":"2026-10-09T12:00:00.000Z"}`, field: "time"},
		{name: "principal_id", body: `{"state":"started","principal_id":3}`, field: "principal_id"},
		{name: "room", body: `{"state":"started","room":"conch-k3m7q2x9v4t1b8n6w5z0r2c4e6"}`, field: "room"},
		{name: "token", body: `{"state":"started","token":"fixture-token-not-a-real-credential"}`, field: "token"},
		{name: "seq", body: `{"state":"started","seq":7}`, field: "seq"},

		{name: "started_at", body: `{"state":"started","started_at":"2026-10-09T12:00:00.000Z"}`, field: "started_at"},
		{name: "identity", body: `{"state":"started","identity":"p7"}`, field: "identity"},
		{name: "channel_id", body: `{"state":"started","channel_id":7}`, field: "channel_id"},
		{name: "schema", body: `{"schema":"conch.voice_transmit_report.v1","state":"started"}`, field: "schema"},

		{name: "extra field on a stopped report", body: `{"state":"stopped","at":"2026-10-09T12:00:00.000Z"}`, field: "at"},
		{name: "extra field before state", body: `{"token":"x","state":"started"}`, field: "token"},
		{name: "extra field with a null value", body: `{"state":"started","at":null}`, field: "at"},
		{name: "extra field beside a valid audience", body: `{"state":"started","audience":{"kind":"net","net_id":3},"seq":1}`, field: "seq"},
		{name: "extra field inside audience", body: `{"state":"started","audience":{"kind":"net","net_id":3,"room":"x"}}`, field: "room"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceTransmitReportV1(strings.NewReader(tt.body))
			assertVoiceTransmitReportRejected(t, got, err, `unknown field "`+tt.field+`"`)
		})
	}
}

func TestDecodeVoiceTransmitReportV1RejectsMalformedBodies(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "empty body", body: ``, wantErr: "decode voice transmit report: EOF"},
		{name: "truncated object", body: `{"state":"started"`, wantErr: "decode voice transmit report: unexpected EOF"},
		{name: "not JSON", body: `started`, wantErr: "decode voice transmit report: invalid character"},
		{name: "an array", body: `[{"state":"started"}]`, wantErr: "decode voice transmit report: json: cannot unmarshal array"},
		{name: "a string", body: `"started"`, wantErr: "decode voice transmit report: json: cannot unmarshal string"},
		{name: "state of the wrong type", body: `{"state":1}`, wantErr: "decode voice transmit report: json: cannot unmarshal number"},
		{name: "audience of the wrong type", body: `{"state":"started","audience":"net"}`, wantErr: "decode voice transmit report: json: cannot unmarshal string"},

		{name: "two reports", body: `{"state":"started"}{"state":"stopped"}`, wantErr: "voice transmit report body must contain one JSON object"},
		{name: "a report then a value", body: `{"state":"started"} null`, wantErr: "voice transmit report body must contain one JSON object"},
		{name: "a report then garbage", body: `{"state":"started"} x`, wantErr: "decode voice transmit report: invalid character"},

		{name: "null", body: `null`, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "empty object", body: `{}`, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "null state", body: `{"state":null}`, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "empty state", body: `{"state":""}`, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "unknown state", body: `{"state":"paused"}`, wantErr: `voice transmit report state "paused" is not one of started, stopped`},
		{name: "wrong-case state", body: `{"state":"Started"}`, wantErr: `voice transmit report state "Started" is not one of started, stopped`},
		{name: "audience only", body: `{"audience":{"kind":"net","net_id":3}}`, wantErr: `voice transmit report state "" is not one of started, stopped`},
		{name: "audience unknown kind", body: `{"state":"started","audience":{"kind":"channel"}}`, wantErr: `audience kind "channel" is not one of net, principals`},
		{name: "audience empty object", body: `{"state":"started","audience":{}}`, wantErr: `audience kind "" is not one of net, principals`},
		{name: "audience net without net_id", body: `{"state":"started","audience":{"kind":"net"}}`, wantErr: "audience net_id must be positive, got 0"},
		{name: "audience net with principal_ids", body: `{"state":"started","audience":{"kind":"net","net_id":3,"principal_ids":[3]}}`, wantErr: "audience of kind net must not list principal_ids"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceTransmitReportV1(strings.NewReader(tt.body))
			assertVoiceTransmitReportRejected(t, got, err, tt.wantErr)
		})
	}
}

// assertVoiceTransmitReportRejected checks a failed decode: an error with the
// package prefix that contains wantErr, and the zero report, so a caller that
// ignored the error is not left holding a half-decoded one.
func assertVoiceTransmitReportRejected(t *testing.T, got VoiceTransmitReportV1, err error, wantErr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("DecodeVoiceTransmitReportV1 = %+v, nil; want error containing %q", got, wantErr)
	}
	if !strings.HasPrefix(err.Error(), "schema: ") {
		t.Errorf("error %q lacks the schema: prefix", err)
	}
	if !strings.Contains(err.Error(), wantErr) {
		t.Errorf("error = %q, want it to contain %q", err, wantErr)
	}
	if !reflect.DeepEqual(got, VoiceTransmitReportV1{}) {
		t.Errorf("rejected decode returned %+v, want the zero report", got)
	}
}

// The decoder does not bound its input; the handler does, and has to be able
// to tell "too large" from "malformed". So an error from the reader must
// survive wrapping, whether it arrives inside the report or after it.
func TestDecodeVoiceTransmitReportV1WrapsReaderErrors(t *testing.T) {
	errRead := errors.New("read failed")
	tests := []struct {
		name   string
		reader io.Reader
	}{
		{name: "before the report", reader: iotest.ErrReader(errRead)},
		{name: "inside the report", reader: io.MultiReader(strings.NewReader(`{"state":`), iotest.ErrReader(errRead))},
		{name: "after the report", reader: io.MultiReader(strings.NewReader(`{"state":"started"}`), iotest.ErrReader(errRead))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceTransmitReportV1(tt.reader)
			if !errors.Is(err, errRead) {
				t.Fatalf("err = %v, want it to wrap the reader's error", err)
			}
			assertVoiceTransmitReportRejected(t, got, err, "decode voice transmit report: read failed")
		})
	}

	for _, body := range []string{
		`{"state":"started","audience":{"kind":"principals","principal_ids":[` + strings.Repeat("3,", 64) + `3]}}`,
		`{"state":"started"}` + strings.Repeat(" ", 128),
	} {
		limited := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(body)), 64)
		_, err := DecodeVoiceTransmitReportV1(limited)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			t.Errorf("body of %d bytes behind a 64-byte limit: err = %v, want an *http.MaxBytesError", len(body), err)
		}
	}
}

// Every published report fixture must pass the decoder a handler will use,
// not only the round trip of the golden test.
func TestVoiceTransmitReportFixturesDecodeStrictly(t *testing.T) {
	tests := []struct {
		file string
		want VoiceTransmitReportV1
	}{
		{file: "voice-transmit-report-v1-started.json", want: VoiceTransmitReportV1{State: VoiceTransmitStateStarted}},
		{file: "voice-transmit-report-v1-stopped.json", want: VoiceTransmitReportV1{State: VoiceTransmitStateStopped}},
		{
			file: "voice-transmit-report-v1-net.json",
			want: VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{Kind: AudienceKindNet, NetID: 3}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", tt.file)) // #nosec G304 -- fixture name comes from this package's own test table
			if err != nil {
				t.Fatalf("open fixture: %v", err)
			}
			defer func() { _ = f.Close() }()
			got, err := DecodeVoiceTransmitReportV1(f)
			if err != nil {
				t.Fatalf("DecodeVoiceTransmitReportV1 = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DecodeVoiceTransmitReportV1 = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestVoiceTransmitReportEncoding(t *testing.T) {
	tests := []struct {
		name   string
		report VoiceTransmitReportV1
		want   string
	}{
		// A channel-wide report has no audience key at all, as on a grant and
		// a message: there is no "channel" kind and no null.
		{name: "channel-wide started", report: VoiceTransmitReportV1{State: VoiceTransmitStateStarted}, want: `{"state":"started"}`},
		{name: "channel-wide stopped", report: VoiceTransmitReportV1{State: VoiceTransmitStateStopped}, want: `{"state":"stopped"}`},
		{
			name:   "net audience",
			report: VoiceTransmitReportV1{State: VoiceTransmitStateStarted, Audience: &Audience{Kind: AudienceKindNet, NetID: 3}},
			want:   `{"state":"started","audience":{"kind":"net","net_id":3}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.report)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tt.want {
				t.Errorf("report encodes as %s, want %s", raw, tt.want)
			}
			// What the client's encoder writes, the server's decoder accepts.
			back, err := DecodeVoiceTransmitReportV1(strings.NewReader(string(raw)))
			if err != nil {
				t.Fatalf("decode of %s = %v, want nil", raw, err)
			}
			if !reflect.DeepEqual(back, tt.report) {
				t.Errorf("round trip = %+v, want %+v", back, tt.report)
			}
		})
	}
}

// The fields a report can carry are an exact list, as for presence. A report
// has no time and no sequence number on purpose (design note conch-voice.md
// §6 and §11 decision 7), and names no principal, room or token. A field
// added to VoiceTransmitReportV1 or to Audience shows up here, so it has to
// be added on purpose by someone who has asked whether a client should be
// able to assert it.
func TestVoiceTransmitReportFieldsAreAnExactList(t *testing.T) {
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceTransmitReportV1{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	want := []string{
		"state", "audience", // the report
		"kind", "net_id", "principal_ids", // an audience
	}
	for _, k := range want {
		if !got[k] {
			t.Errorf("a transmit report no longer carries %q; update this list if that is intended", k)
		}
		delete(got, k)
	}
	for k := range got {
		t.Errorf("a transmit report can now carry %q, which is not on the reviewed list", k)
	}
}

func TestVoiceShareV1Validate(t *testing.T) {
	valid := func() VoiceShareV1 {
		return VoiceShareV1{PrincipalID: 3, StartedAt: NewTimestamp(time.Date(2026, 10, 16, 12, 0, 4, 125e6, time.UTC)), Audio: true}
	}
	tests := []struct {
		name    string
		mutate  func(*VoiceShareV1)
		wantErr string
	}{
		{name: "valid, with sound", mutate: func(*VoiceShareV1) {}},
		{name: "valid, without sound", mutate: func(s *VoiceShareV1) { s.Audio = false }},
		{name: "zero principal", mutate: func(s *VoiceShareV1) { s.PrincipalID = 0 }, wantErr: "voice share principal_id must be positive, got 0"},
		{name: "negative principal", mutate: func(s *VoiceShareV1) { s.PrincipalID = -1 }, wantErr: "voice share principal_id must be positive, got -1"},
		{name: "zero started_at", mutate: func(s *VoiceShareV1) { s.StartedAt = Timestamp{} }, wantErr: "voice share started_at is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()
			tt.mutate(&s)
			assertValidation(t, s.Validate(), tt.wantErr)
		})
	}
}

// TestVoiceShareEncoding: the claim always spells out audio, and its fields
// are an exact list with no room and no token at any depth: it grants the
// connection the caller already has, and nothing in it helps anyone join a
// room.
func TestVoiceShareEncoding(t *testing.T) {
	raw, err := json.Marshal(VoiceShareV1{PrincipalID: 3, StartedAt: voiceJoinedAt})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"audio":false`) {
		t.Errorf("share without sound = %s, want audio:false", raw)
	}
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceShareV1{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	// The v1 claim is published and closed (issue #1507): the declared
	// quality is echoed by VoiceShareV2, never added here.
	want := map[string]bool{"principal_id": true, "started_at": true, "audio": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a share carries %v, want exactly %v", got, want)
	}
}

// TestVoiceParticipantSharingIsOptional: a participant who is not sharing is
// encoded exactly as before issue #443, so a document with nobody sharing is
// byte for byte what an older server sent, and an older document reads as
// nobody sharing.
func TestVoiceParticipantSharingIsOptional(t *testing.T) {
	raw, err := json.Marshal(validVoiceParticipant())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "shar") {
		t.Errorf("a participant who is not sharing encodes as %s, want no sharing fields", raw)
	}
	var back VoiceParticipant
	if err := json.Unmarshal([]byte(`{"principal_id":3,"can_publish":true,"transmitting":false,"joined_at":"2026-10-09T12:00:00.000Z"}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Sharing || back.SharingAudio {
		t.Errorf("an older participant decodes as sharing: %+v", back)
	}
}

func validVoiceShareEnded() *VoiceShareEnded {
	return &VoiceShareEnded{
		Reason:    VoiceShareEndOperator,
		StartedAt: NewTimestamp(time.Date(2026, 10, 16, 12, 0, 4, 125e6, time.UTC)),
		EndedAt:   NewTimestamp(time.Date(2026, 10, 16, 12, 3, 40, 500e6, time.UTC)),
	}
}

func TestVoiceShareEndReasonValues(t *testing.T) {
	tests := []struct {
		reason VoiceShareEndReason
		want   string
		valid  bool
	}{
		{VoiceShareEndSelf, "self", true},
		{VoiceShareEndOperator, "operator", true},
		{VoiceShareEndLeft, "left", true},
		{VoiceShareEndAccessLost, "access_lost", true},
		{VoiceShareEndRotated, "rotated", true},
		{VoiceShareEndIdle, "idle", true},
		{"", "", false},
		{"Operator", "Operator", false},
		{"kicked", "kicked", false},
	}
	for _, tt := range tests {
		if string(tt.reason) != tt.want {
			t.Errorf("reason = %q, want %q", tt.reason, tt.want)
		}
		if got := tt.reason.Valid(); got != tt.valid {
			t.Errorf("%q.Valid() = %v, want %v", tt.reason, got, tt.valid)
		}
	}
}

func TestVoiceShareEndedValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceShareEnded)
		wantErr string
	}{
		{name: "valid", mutate: func(*VoiceShareEnded) {}},
		{name: "valid, ended the moment it started", mutate: func(e *VoiceShareEnded) { e.EndedAt = e.StartedAt }},
		{name: "empty reason", mutate: func(e *VoiceShareEnded) { e.Reason = "" }, wantErr: `voice share end reason "" is not one of`},
		{name: "zero started_at", mutate: func(e *VoiceShareEnded) { e.StartedAt = Timestamp{} }, wantErr: "voice share end started_at is required"},
		{name: "zero ended_at", mutate: func(e *VoiceShareEnded) { e.EndedAt = Timestamp{} }, wantErr: "voice share end ended_at is required"},
		{
			name:    "ended before it started",
			mutate:  func(e *VoiceShareEnded) { e.EndedAt = NewTimestamp(e.StartedAt.Time().Add(-time.Millisecond)) },
			wantErr: "voice share end ended_at is before started_at",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validVoiceShareEnded()
			tt.mutate(e)
			assertValidation(t, e.Validate(), tt.wantErr)
		})
	}
}

// TestVoicePresenceShareEndedIsOptional: a document without share_ended, which
// is every reader's but the sharer's, is encoded exactly as before issue #487,
// and an older document reads as no share ended.
func TestVoicePresenceShareEndedIsOptional(t *testing.T) {
	raw, err := json.Marshal(validVoicePresenceV1())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "share_ended") {
		t.Errorf("presence with no share ended encodes as %s, want no share_ended", raw)
	}
	var back VoicePresenceV1
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.ShareEnded != nil {
		t.Errorf("an older document decodes with share_ended %+v", back.ShareEnded)
	}
}

// TestParseVoiceShareClaim: the release parameter reads the started_at a claim
// gave, in any RFC 3339 form, as the same instant at millisecond precision,
// and refuses anything else.
func TestParseVoiceShareClaim(t *testing.T) {
	want := NewTimestamp(time.Date(2026, 10, 16, 12, 0, 4, 125e6, time.UTC))
	tests := []struct {
		name    string
		in      string
		wantErr string
	}{
		{name: "as the claim wrote it", in: "2026-10-16T12:00:04.125Z"},
		{name: "another offset", in: "2026-10-16T14:00:04.125+02:00"},
		{name: "finer precision", in: "2026-10-16T12:00:04.125999Z"},
		{name: "empty", in: "", wantErr: "invalid timestamp"},
		{name: "not a time", in: "yesterday", wantErr: "invalid timestamp"},
		{name: "a number", in: "1792152004125", wantErr: "invalid timestamp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseVoiceShareClaim(tt.in)
			assertValidation(t, err, tt.wantErr)
			if tt.wantErr == "" && got != want {
				t.Errorf("ParseVoiceShareClaim(%q) = %v, want %v", tt.in, got.Time(), want.Time())
			}
		})
	}
	if VoiceShareClaimParam != "started_at" {
		t.Errorf("VoiceShareClaimParam = %q", VoiceShareClaimParam)
	}
}

// The camera (ADR-015, issue #1238): the claim, the end reasons, why the
// person's own camera ended, and the route parameters. Each follows the
// share's test of the same name.

func TestVoiceCameraV1Validate(t *testing.T) {
	valid := func() VoiceCameraV1 {
		return VoiceCameraV1{PrincipalID: 3, StartedAt: NewTimestamp(time.Date(2026, 11, 3, 12, 0, 4, 125e6, time.UTC))}
	}
	tests := []struct {
		name    string
		mutate  func(*VoiceCameraV1)
		wantErr string
	}{
		{name: "valid", mutate: func(*VoiceCameraV1) {}},
		{name: "zero principal", mutate: func(c *VoiceCameraV1) { c.PrincipalID = 0 }, wantErr: "voice camera principal_id must be positive, got 0"},
		{name: "negative principal", mutate: func(c *VoiceCameraV1) { c.PrincipalID = -1 }, wantErr: "voice camera principal_id must be positive, got -1"},
		{name: "zero started_at", mutate: func(c *VoiceCameraV1) { c.StartedAt = Timestamp{} }, wantErr: "voice camera started_at is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			assertValidation(t, c.Validate(), tt.wantErr)
		})
	}
}

// TestVoiceCameraEncoding: the claim's fields are an exact list, with no
// room and no token at any depth: it grants the connection the caller
// already has, and nothing in it helps anyone join a room. Unlike the share
// it has no audio: a camera is one video track.
func TestVoiceCameraEncoding(t *testing.T) {
	raw, err := json.Marshal(VoiceCameraV1{PrincipalID: 3, StartedAt: voiceJoinedAt})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"principal_id":3,"started_at":"2026-10-09T11:58:02.250Z"}`; string(raw) != want {
		t.Errorf("claim = %s, want %s", raw, want)
	}
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceCameraV1{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	want := map[string]bool{"principal_id": true, "started_at": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a camera claim carries %v, want exactly %v", got, want)
	}
	// Forward compatibility: a later field is tolerated.
	var back VoiceCameraV1
	if err := json.Unmarshal([]byte(`{"principal_id":3,"started_at":"2026-10-09T11:58:02.250Z","a_later_field":true}`), &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

// TestVoiceParticipantCameraIsOptional: a participant with no camera is
// encoded exactly as before ADR-015, so a document with no camera is byte for
// byte what an older server sent, and an older document reads as no camera.
func TestVoiceParticipantCameraIsOptional(t *testing.T) {
	raw, err := json.Marshal(validVoiceParticipant())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "camera") {
		t.Errorf("a participant with no camera encodes as %s, want no camera field", raw)
	}
	var back VoiceParticipant
	if err := json.Unmarshal([]byte(`{"principal_id":3,"can_publish":true,"transmitting":false,"joined_at":"2026-10-09T12:00:00.000Z"}`), &back); err != nil {
		t.Fatal(err)
	}
	if back.Camera {
		t.Errorf("an older participant decodes with a camera: %+v", back)
	}
	with := validVoiceParticipant()
	with.Camera = true
	raw, err = json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"camera":true`) {
		t.Errorf("a participant with a camera encodes as %s, want camera:true", raw)
	}
}

func validVoiceCameraEnded() *VoiceCameraEnded {
	return &VoiceCameraEnded{
		Reason:    VoiceCameraEndOperator,
		StartedAt: NewTimestamp(time.Date(2026, 11, 3, 12, 0, 4, 125e6, time.UTC)),
		EndedAt:   NewTimestamp(time.Date(2026, 11, 3, 12, 3, 40, 500e6, time.UTC)),
	}
}

func TestVoiceCameraEndReasonValues(t *testing.T) {
	tests := []struct {
		reason VoiceCameraEndReason
		want   string
		valid  bool
	}{
		{VoiceCameraEndSelf, "self", true},
		{VoiceCameraEndOperator, "operator", true},
		{VoiceCameraEndLeft, "left", true},
		{VoiceCameraEndAccessLost, "access_lost", true},
		{VoiceCameraEndRotated, "rotated", true},
		{VoiceCameraEndIdle, "idle", true},
		{"", "", false},
		{"Operator", "Operator", false},
		{"kicked", "kicked", false},
		{"full", "full", false},
	}
	for _, tt := range tests {
		if string(tt.reason) != tt.want {
			t.Errorf("reason = %q, want %q", tt.reason, tt.want)
		}
		if got := tt.reason.Valid(); got != tt.valid {
			t.Errorf("%q.Valid() = %v, want %v", tt.reason, got, tt.valid)
		}
	}
	// The vocabulary is the share's, value for value, but its own type: a
	// reason added to one is not added to the other by accident.
	if got, want := Vocabularies["VoiceCameraEndReason"], Vocabularies["VoiceShareEndReason"]; !slices.Equal(got, want) {
		t.Errorf("camera end reasons %v, share end reasons %v: the design lists the same six", got, want)
	}
}

func TestVoiceCameraEndedValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceCameraEnded)
		wantErr string
	}{
		{name: "valid", mutate: func(*VoiceCameraEnded) {}},
		{name: "valid, ended the moment it started", mutate: func(e *VoiceCameraEnded) { e.EndedAt = e.StartedAt }},
		{name: "empty reason", mutate: func(e *VoiceCameraEnded) { e.Reason = "" }, wantErr: `voice camera end reason "" is not one of`},
		{name: "a reason in the wrong case", mutate: func(e *VoiceCameraEnded) { e.Reason = "Self" }, wantErr: `voice camera end reason "Self" is not one of`},
		{name: "zero started_at", mutate: func(e *VoiceCameraEnded) { e.StartedAt = Timestamp{} }, wantErr: "voice camera end started_at is required"},
		{name: "zero ended_at", mutate: func(e *VoiceCameraEnded) { e.EndedAt = Timestamp{} }, wantErr: "voice camera end ended_at is required"},
		{
			name:    "ended before it started",
			mutate:  func(e *VoiceCameraEnded) { e.EndedAt = NewTimestamp(e.StartedAt.Time().Add(-time.Millisecond)) },
			wantErr: "voice camera end ended_at is before started_at",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validVoiceCameraEnded()
			tt.mutate(e)
			assertValidation(t, e.Validate(), tt.wantErr)
		})
	}
}

// TestVoicePresenceCameraEndedIsOptional: a document without camera_ended,
// which is every reader's but the person's whose camera ended, is encoded
// exactly as before ADR-015, and an older document reads as no camera ended.
func TestVoicePresenceCameraEndedIsOptional(t *testing.T) {
	raw, err := json.Marshal(validVoicePresenceV1())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "camera") {
		t.Errorf("presence with no camera encodes as %s, want no camera fields", raw)
	}
	var back VoicePresenceV1
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.CameraEnded != nil {
		t.Errorf("an older document decodes with camera_ended %+v", back.CameraEnded)
	}
	// The older fixtures, as published, decode with no camera anywhere.
	for _, file := range []string{"voice-presence-v1.json", "voice-presence-v1-sharing.json", "voice-presence-v1-share-ended.json"} {
		var p VoicePresenceV1
		readFixture(t, file, &p)
		if p.CameraEnded != nil {
			t.Errorf("%s decodes with camera_ended", file)
		}
		for _, r := range p.Rooms {
			for _, q := range r.Participants {
				if q.Camera {
					t.Errorf("%s decodes principal %d with a camera", file, q.PrincipalID)
				}
			}
		}
	}
}

// TestParseVoiceCameraClaim: the camera's claim parameter reads the started_at
// a claim gave, in any RFC 3339 form, as the same instant at millisecond
// precision, and refuses anything else, as the share's does. Both camera
// routes share the one name, and the DELETE's principal parameter is its own.
func TestParseVoiceCameraClaim(t *testing.T) {
	want := NewTimestamp(time.Date(2026, 11, 3, 12, 0, 4, 125e6, time.UTC))
	tests := []struct {
		name    string
		in      string
		wantErr string
	}{
		{name: "as the claim wrote it", in: "2026-11-03T12:00:04.125Z"},
		{name: "another offset", in: "2026-11-03T14:00:04.125+02:00"},
		{name: "finer precision", in: "2026-11-03T12:00:04.125999Z"},
		{name: "empty", in: "", wantErr: "invalid timestamp"},
		{name: "not a time", in: "yesterday", wantErr: "invalid timestamp"},
		{name: "a number", in: "1793707204125", wantErr: "invalid timestamp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseVoiceCameraClaim(tt.in)
			assertValidation(t, err, tt.wantErr)
			if tt.wantErr == "" && got != want {
				t.Errorf("ParseVoiceCameraClaim(%q) = %v, want %v", tt.in, got.Time(), want.Time())
			}
		})
	}
	if VoiceCameraClaimParam != "started_at" {
		t.Errorf("VoiceCameraClaimParam = %q", VoiceCameraClaimParam)
	}
	if VoiceCameraClaimParam != VoiceShareClaimParam {
		t.Errorf("the camera names its claim by %q, the share by %q; the design gives both the one parameter", VoiceCameraClaimParam, VoiceShareClaimParam)
	}
	if VoiceCameraPrincipalParam != "principal" {
		t.Errorf("VoiceCameraPrincipalParam = %q", VoiceCameraPrincipalParam)
	}
}

// Several screen shares at once (issue #1483, docs/design/voice-multi-share.md
// §2, §3.2, §4, §5.2; the schema half is issue #1507). v2 is v1 without the
// one-share rule, with a participant of its own that says when a share
// started and what quality was declared; the published v1 shapes gain nothing
// (voice_v1_frozen_test.go); the cap is the server's, never a Validate check
// (ADR-015 N3).

var voiceShareStartedAt = NewTimestamp(time.Date(2026, 11, 7, 12, 0, 4, 125e6, time.UTC))

// voiceShareSince is a fresh pointer each time, so a test that mutates one
// participant's share_started_at touches no other's.
func voiceShareSince() *Timestamp {
	ts := voiceShareStartedAt
	return &ts
}

func validVoiceShareQuality() *VoiceShareQuality {
	return &VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 60}
}

func TestVoiceShareResolutionValues(t *testing.T) {
	tests := []struct {
		resolution VoiceShareResolution
		want       string
		valid      bool
	}{
		{VoiceShareResolution720p, "720p", true},
		{VoiceShareResolution1080p, "1080p", true},
		{VoiceShareResolutionSource, "source", true},
		{"", "", false},
		{"4k", "4k", false},
		{"1440p", "1440p", false},
		{"Source", "Source", false},
		{"1080P", "1080P", false},
	}
	for _, tt := range tests {
		if string(tt.resolution) != tt.want {
			t.Errorf("resolution %q, want %q", tt.resolution, tt.want)
		}
		if tt.resolution.Valid() != tt.valid {
			t.Errorf("%q.Valid() = %v, want %v", tt.resolution, !tt.valid, tt.valid)
		}
	}
	// The picker's vocabulary, exactly (#1488: web/src/voice/share.ts).
	if got := Vocabularies["VoiceShareResolution"]; !reflect.DeepEqual(got, []string{"720p", "1080p", "source"}) {
		t.Errorf("Vocabularies[VoiceShareResolution] = %v", got)
	}
}

func TestVoiceShareQualityValidate(t *testing.T) {
	tests := []struct {
		name    string
		quality VoiceShareQuality
		wantErr string
	}{
		{name: "720p at 15", quality: VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 15}},
		{name: "720p at 30", quality: VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 30}},
		{name: "1080p at 60", quality: VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 60}},
		{name: "source at 30", quality: VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 30}},
		{name: "source at 60", quality: VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 60}},

		{name: "zero", quality: VoiceShareQuality{}, wantErr: `voice share resolution "" is not one of 720p, 1080p, source`},
		{name: "unknown resolution", quality: VoiceShareQuality{Resolution: "4k", FrameRate: 30}, wantErr: `voice share resolution "4k" is not one of 720p, 1080p, source`},
		{name: "wrong-case resolution", quality: VoiceShareQuality{Resolution: "Source", FrameRate: 30}, wantErr: `voice share resolution "Source" is not one of 720p, 1080p, source`},
		{name: "zero frame rate", quality: VoiceShareQuality{Resolution: VoiceShareResolution720p}, wantErr: "voice share frame_rate 0 is not one of 15, 30, 60"},
		{name: "negative frame rate", quality: VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: -30}, wantErr: "voice share frame_rate -30 is not one of 15, 30, 60"},
		{name: "24 fps", quality: VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 24}, wantErr: "voice share frame_rate 24 is not one of 15, 30, 60"},
		{name: "120 fps", quality: VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 120}, wantErr: "voice share frame_rate 120 is not one of 15, 30, 60"},
		{name: "resolution is checked first", quality: VoiceShareQuality{Resolution: "4k", FrameRate: 24}, wantErr: `voice share resolution "4k"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.quality.Validate(), tt.wantErr)
		})
	}
}

func validVoiceShareV2() VoiceShareV2 {
	return VoiceShareV2{PrincipalID: 3, StartedAt: voiceShareStartedAt, Audio: true, Quality: *validVoiceShareQuality()}
}

func TestVoiceShareV2Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceShareV2)
		wantErr string
	}{
		{name: "valid, with sound", mutate: func(*VoiceShareV2) {}},
		{name: "valid, without sound", mutate: func(s *VoiceShareV2) { s.Audio = false }},
		{name: "valid, source at 15", mutate: func(s *VoiceShareV2) {
			s.Quality = VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 15}
		}},
		{name: "zero principal", mutate: func(s *VoiceShareV2) { s.PrincipalID = 0 }, wantErr: "voice share principal_id must be positive, got 0"},
		{name: "zero started_at", mutate: func(s *VoiceShareV2) { s.StartedAt = Timestamp{} }, wantErr: "voice share started_at is required"},
		{name: "zero quality", mutate: func(s *VoiceShareV2) { s.Quality = VoiceShareQuality{} }, wantErr: `voice share resolution "" is not one of 720p, 1080p, source`},
		{name: "frame rate outside the picker", mutate: func(s *VoiceShareV2) { s.Quality.FrameRate = 50 }, wantErr: "voice share frame_rate 50 is not one of 15, 30, 60"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validVoiceShareV2()
			tt.mutate(&s)
			assertValidation(t, s.Validate(), tt.wantErr)
		})
	}
}

// TestVoiceShareV2Encoding: the v2 claim always writes its quality and its
// audio, and its fields are an exact list, v1's and the quality's, with no
// room and no token at any depth.
func TestVoiceShareV2Encoding(t *testing.T) {
	raw, err := json.Marshal(VoiceShareV2{PrincipalID: 3, StartedAt: voiceShareStartedAt, Quality: VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 30}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"audio":false`) || !strings.Contains(string(raw), `"quality":{"resolution":"720p","frame_rate":30}`) {
		t.Errorf("v2 share without sound = %s, want audio:false and the quality", raw)
	}
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceShareV2{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	want := map[string]bool{"principal_id": true, "started_at": true, "audio": true, "quality": true, "resolution": true, "frame_rate": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a v2 share carries %v, want exactly %v", got, want)
	}
}

func TestVoiceShareRequestV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		req     VoiceShareRequestV1
		wantErr string
	}{
		{name: "nothing declared", req: VoiceShareRequestV1{}},
		{name: "a quality", req: VoiceShareRequestV1{Quality: validVoiceShareQuality()}},
		{name: "a quality outside the picker", req: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: "4k", FrameRate: 60}}, wantErr: `voice share resolution "4k" is not one of 720p, 1080p, source`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.req.Validate(), tt.wantErr)
		})
	}
}

// The share request is decoded strictly, as the companion's is: what it says
// is recorded with the claim and repeated to every viewer. Unlike every other
// strict body, its empty form is valid: a claim from a client that predates
// the quality sends no body at all, and is unchanged.
func TestDecodeVoiceSessionRequestV1(t *testing.T) {
	const join = "fixture-join-0001"
	long := strings.Repeat("a", 64)
	tests := []struct {
		name    string
		body    string
		want    VoiceSessionRequestV1
		wantErr string
	}{
		{name: "no body at all", body: ``},
		{name: "whitespace only", body: " \n\t "},
		{name: "empty object", body: `{}`},
		{name: "a press", body: `{"join_id":"` + join + `"}`, want: VoiceSessionRequestV1{JoinID: join}},
		{name: "a rejoin", body: `{"join_id":"` + join + `","rejoin":true}`, want: VoiceSessionRequestV1{JoinID: join, Rejoin: true}},
		{name: "every kind of character", body: `{"join_id":"abyzABYZ0189-_xx"}`, want: VoiceSessionRequestV1{JoinID: "abyzABYZ0189-_xx"}},
		{name: "the longest", body: `{"join_id":"` + long + `"}`, want: VoiceSessionRequestV1{JoinID: long}},

		{name: "a rejoin of nothing", body: `{"rejoin":true}`, wantErr: "rejoin needs a join_id"},
		{name: "too short", body: `{"join_id":"fixture-join-01"}`, wantErr: "16 to 64 characters"},
		{name: "too long", body: `{"join_id":"` + long + `a"}`, wantErr: "16 to 64 characters"},
		{name: "a space", body: `{"join_id":"fixture join 0001"}`, wantErr: "letters, digits"},
		{name: "a line break", body: `{"join_id":"fixture-join\n0001"}`, wantErr: "letters, digits"},
		{name: "not ASCII", body: `{"join_id":"fixture-joïn-0001"}`, wantErr: "letters, digits"},
		{name: "a number", body: `{"join_id":1234567890123456}`, wantErr: "decode voice session request"},
		{name: "rejoin as a string", body: `{"join_id":"` + join + `","rejoin":"true"}`, wantErr: "decode voice session request"},
		{name: "unknown field", body: `{"join_id":"` + join + `","device":"x"}`, wantErr: `unknown field "device"`},
		{name: "null", body: `null`, wantErr: "voice session request body must be a JSON object, not null"},
		{name: "two objects", body: `{}{}`, wantErr: "voice session request body must contain one JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceSessionRequestV1(strings.NewReader(tt.body))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("DecodeVoiceSessionRequestV1 = %v, want an error with %q", err, tt.wantErr)
				}
				// The join is never repeated, in an error least of all.
				if strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), long) {
					t.Errorf("the error repeats the join_id: %v", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("DecodeVoiceSessionRequestV1 = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestDecodeVoiceShareRequestV1Accepts(t *testing.T) {
	tests := []struct {
		name string
		body string
		want VoiceShareRequestV1
	}{
		{name: "no body at all", body: ``, want: VoiceShareRequestV1{}},
		{name: "whitespace only", body: " \n\t ", want: VoiceShareRequestV1{}},
		{name: "empty object", body: `{}`, want: VoiceShareRequestV1{}},
		{name: "null quality is nothing declared", body: `{"quality":null}`, want: VoiceShareRequestV1{}},
		{name: "1080p at 60", body: `{"quality":{"resolution":"1080p","frame_rate":60}}`, want: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 60}}},
		{name: "720p at 15", body: `{"quality":{"resolution":"720p","frame_rate":15}}`, want: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 15}}},
		{name: "source at 30, fields in another order", body: `{"quality":{"frame_rate":30,"resolution":"source"}}`, want: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 30}}},
		{name: "surrounding whitespace", body: "\n {\n \"quality\": {\"resolution\": \"720p\", \"frame_rate\": 30}\n}\n", want: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 30}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceShareRequestV1(strings.NewReader(tt.body))
			if err != nil {
				t.Fatalf("DecodeVoiceShareRequestV1(%q) = %v, want nil", tt.body, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DecodeVoiceShareRequestV1(%q) = %+v, want %+v", tt.body, got, tt.want)
			}
		})
	}
}

func TestDecodeVoiceShareRequestV1Rejects(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		// Unknown fields, at any depth: a body that named the sharer, the
		// room, a token or a time would otherwise be dropped in silence.
		{name: "principal_id", body: `{"principal_id":3}`, wantErr: `unknown field "principal_id"`},
		{name: "ended_at", body: `{"ended_at":"2026-11-07T12:00:04.125Z"}`, wantErr: `unknown field "ended_at"`},
		{name: "audio", body: `{"audio":true}`, wantErr: `unknown field "audio"`},
		{name: "token", body: `{"token":"x"}`, wantErr: `unknown field "token"`},
		{name: "room", body: `{"room":"x"}`, wantErr: `unknown field "room"`},
		{name: "extra beside a valid quality", body: `{"quality":{"resolution":"720p","frame_rate":30},"seq":1}`, wantErr: `unknown field "seq"`},
		{name: "extra inside quality", body: `{"quality":{"resolution":"720p","frame_rate":30,"bitrate":6000000}}`, wantErr: `unknown field "bitrate"`},
		{name: "camelCase from the picker", body: `{"quality":{"resolution":"720p","frameRate":30}}`, wantErr: `unknown field "frameRate"`},

		// Not one object.
		{name: "null", body: `null`, wantErr: "voice share request body must be a JSON object, not null"},
		{name: "an array", body: `[{}]`, wantErr: "decode voice share request: json: cannot unmarshal array"},
		{name: "a string", body: `"1080p"`, wantErr: "decode voice share request: json: cannot unmarshal string"},
		{name: "not JSON", body: `source`, wantErr: "decode voice share request: invalid character"},
		{name: "truncated object", body: `{"quality":{"resolution":"720p"`, wantErr: "decode voice share request: unexpected EOF"},
		{name: "two objects", body: `{}{}`, wantErr: "voice share request body must contain one JSON object"},
		{name: "an object then a value", body: `{} null`, wantErr: "voice share request body must contain one JSON object"},
		{name: "an object then garbage", body: `{} x`, wantErr: "decode voice share request: invalid character"},
		{name: "quality of the wrong type", body: `{"quality":"1080p"}`, wantErr: "decode voice share request: json: cannot unmarshal string"},
		{name: "frame rate as a string", body: `{"quality":{"resolution":"720p","frame_rate":"30"}}`, wantErr: "decode voice share request: json: cannot unmarshal string"},
		{name: "frame rate as a fraction", body: `{"quality":{"resolution":"720p","frame_rate":29.97}}`, wantErr: "decode voice share request: json: cannot unmarshal number 29.97"},

		// Outside the vocabulary.
		{name: "empty quality", body: `{"quality":{}}`, wantErr: `voice share resolution "" is not one of 720p, 1080p, source`},
		{name: "resolution only", body: `{"quality":{"resolution":"720p"}}`, wantErr: "voice share frame_rate 0 is not one of 15, 30, 60"},
		{name: "frame rate only", body: `{"quality":{"frame_rate":30}}`, wantErr: `voice share resolution "" is not one of 720p, 1080p, source`},
		{name: "unknown resolution", body: `{"quality":{"resolution":"1440p","frame_rate":30}}`, wantErr: `voice share resolution "1440p" is not one of 720p, 1080p, source`},
		{name: "unknown frame rate", body: `{"quality":{"resolution":"1080p","frame_rate":24}}`, wantErr: "voice share frame_rate 24 is not one of 15, 30, 60"},

		// A name that is no time: refused, never taken for no name.
		{name: "an empty name", body: `{"started_at":""}`, wantErr: "timestamp"},
		{name: "a name that is no time", body: `{"started_at":"soon"}`, wantErr: "timestamp"},
		{name: "a name that is a number", body: `{"started_at":1}`, wantErr: "timestamp"},
		{name: "the zero time", body: `{"started_at":"0001-01-01T00:00:00Z"}`, wantErr: "started_at must not be zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceShareRequestV1(strings.NewReader(tt.body))
			if err == nil {
				t.Fatalf("DecodeVoiceShareRequestV1(%q) = %+v, nil; want error containing %q", tt.body, got, tt.wantErr)
			}
			if !strings.HasPrefix(err.Error(), "schema: ") {
				t.Errorf("error %q lacks the schema: prefix", err)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, VoiceShareRequestV1{}) {
				t.Errorf("rejected decode returned %+v, want the zero request", got)
			}
		})
	}
}

// As for the transmit report: the handler bounds the body and must be able to
// tell "too large" from "malformed", so a reader's error survives wrapping. An
// error before any byte is a reader error, never an empty body.
func TestDecodeVoiceShareRequestV1WrapsReaderErrors(t *testing.T) {
	errRead := errors.New("read failed")
	tests := []struct {
		name   string
		reader io.Reader
	}{
		{name: "before the request", reader: iotest.ErrReader(errRead)},
		{name: "inside the request", reader: io.MultiReader(strings.NewReader(`{"quality":`), iotest.ErrReader(errRead))},
		{name: "after the request", reader: io.MultiReader(strings.NewReader(`{}`), iotest.ErrReader(errRead))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeVoiceShareRequestV1(tt.reader)
			if !errors.Is(err, errRead) {
				t.Fatalf("err = %v, want it to wrap the reader's error", err)
			}
			if !strings.Contains(err.Error(), "decode voice share request: read failed") {
				t.Errorf("err = %q", err)
			}
			if !reflect.DeepEqual(got, VoiceShareRequestV1{}) {
				t.Errorf("rejected decode returned %+v, want the zero request", got)
			}
		})
	}
	for _, body := range []string{
		`{"quality":{"resolution":"1080p","frame_rate":60},"` + strings.Repeat("x", 64) + `":1}`,
		`{}` + strings.Repeat(" ", 128),
	} {
		limited := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(body)), 32)
		_, err := DecodeVoiceShareRequestV1(limited)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			t.Errorf("body of %d bytes behind a 32-byte limit: err = %v, want an *http.MaxBytesError", len(body), err)
		}
	}
}

// Every published request fixture must pass the decoder a handler will use,
// not only the round trip of the golden test.
func TestVoiceShareRequestFixturesDecodeStrictly(t *testing.T) {
	tests := []struct {
		file string
		want VoiceShareRequestV1
	}{
		{file: "voice-share-request-v1.json", want: VoiceShareRequestV1{Quality: &VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 60}}},
		{file: "voice-share-request-v1-empty.json", want: VoiceShareRequestV1{}},
		{file: "voice-share-request-v1-named.json", want: VoiceShareRequestV1{
			Quality:   &VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 30},
			StartedAt: voiceShareName(t, "2026-11-07T12:00:04.125Z"),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", tt.file)) // #nosec G304 -- fixture name comes from this package's own test table
			if err != nil {
				t.Fatalf("open fixture: %v", err)
			}
			defer func() { _ = f.Close() }()
			got, err := DecodeVoiceShareRequestV1(f)
			if err != nil {
				t.Fatalf("DecodeVoiceShareRequestV1 = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DecodeVoiceShareRequestV1 = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// voiceShareName is a claim's name as a request carries it.
func voiceShareName(t *testing.T, s string) *Timestamp {
	t.Helper()
	at, err := ParseVoiceShareClaim(s)
	if err != nil {
		t.Fatal(err)
	}
	return &at
}

// The request's fields are an exact list: a quality and its two fields, the
// name of the caller's own claim (issue #3876), and nothing that names the
// sharer or the room.
func TestVoiceShareRequestEncoding(t *testing.T) {
	raw, err := json.Marshal(VoiceShareRequestV1{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{}` {
		t.Errorf("request with nothing declared = %s, want {}", raw)
	}
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceShareRequestV1{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	want := map[string]bool{"quality": true, "resolution": true, "frame_rate": true, "started_at": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a share request carries %v, want exactly %v", got, want)
	}
}

// participantV2 lifts a v1 participant into v2 with no share fields.
func participantV2(p VoiceParticipant) VoiceParticipantV2 {
	return VoiceParticipantV2{
		PrincipalID: p.PrincipalID, CanPublish: p.CanPublish, Transmitting: p.Transmitting, JoinedAt: p.JoinedAt,
		Sharing: p.Sharing, SharingAudio: p.SharingAudio, Camera: p.Camera,
	}
}

func validVoiceParticipantV2() VoiceParticipantV2 {
	return participantV2(validVoiceParticipant())
}

func TestVoiceParticipantV2Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoiceParticipantV2)
		wantErr string
	}{
		{name: "valid, publishing and transmitting", mutate: func(*VoiceParticipantV2) {}},
		{name: "valid, listen-only and silent", mutate: func(p *VoiceParticipantV2) { p.CanPublish, p.Transmitting = false, false }},
		{name: "valid, sharing since a time", mutate: func(p *VoiceParticipantV2) { p.Sharing, p.ShareStartedAt = true, voiceShareSince() }},
		{
			name: "valid, sharing since a time at a declared quality",
			mutate: func(p *VoiceParticipantV2) {
				p.Sharing, p.ShareStartedAt, p.ShareQuality = true, voiceShareSince(), validVoiceShareQuality()
			},
		},
		{
			name: "valid, sharing with sound and a camera, since a time at a declared quality",
			mutate: func(p *VoiceParticipantV2) {
				p.Sharing, p.SharingAudio, p.Camera = true, true, true
				p.ShareStartedAt, p.ShareQuality = voiceShareSince(), validVoiceShareQuality()
			},
		},
		{name: "valid, camera and silent", mutate: func(p *VoiceParticipantV2) { p.Transmitting, p.Camera = false, true }},

		// Everything v1 refuses, v2 refuses.
		{name: "zero principal", mutate: func(p *VoiceParticipantV2) { p.PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "listen-only but transmitting", mutate: func(p *VoiceParticipantV2) { p.CanPublish = false }, wantErr: "voice participant 3 cannot be transmitting without can_publish"},
		{name: "zero joined_at", mutate: func(p *VoiceParticipantV2) { p.JoinedAt = Timestamp{} }, wantErr: "voice participant joined_at is required"},
		{
			name: "listen-only but sharing",
			mutate: func(p *VoiceParticipantV2) {
				p.CanPublish, p.Transmitting, p.Sharing, p.ShareStartedAt = false, false, true, voiceShareSince()
			},
			wantErr: "voice participant 3 cannot be sharing without can_publish",
		},
		{name: "sound of a share without the share", mutate: func(p *VoiceParticipantV2) { p.SharingAudio = true }, wantErr: "voice participant 3 cannot have sharing_audio without sharing"},
		{
			name:    "listen-only but camera",
			mutate:  func(p *VoiceParticipantV2) { p.CanPublish, p.Transmitting, p.Camera = false, false, true },
			wantErr: "voice participant 3 cannot have a camera without can_publish",
		},

		// The share's two fields (design §2.2, §3.2).
		{name: "sharing without share_started_at", mutate: func(p *VoiceParticipantV2) { p.Sharing = true }, wantErr: "voice participant 3 is sharing without share_started_at"},
		{
			name:    "share_started_at without sharing",
			mutate:  func(p *VoiceParticipantV2) { p.ShareStartedAt = voiceShareSince() },
			wantErr: "voice participant 3 cannot have share_started_at without sharing",
		},
		{
			name:    "share_quality without sharing",
			mutate:  func(p *VoiceParticipantV2) { p.ShareQuality = validVoiceShareQuality() },
			wantErr: "voice participant 3 cannot have share_quality without sharing",
		},
		{
			name:    "share_started_at present but zero",
			mutate:  func(p *VoiceParticipantV2) { p.Sharing, p.ShareStartedAt = true, &Timestamp{} },
			wantErr: "voice participant 3 share_started_at is zero",
		},
		{
			name: "share_quality with a resolution outside the picker's",
			mutate: func(p *VoiceParticipantV2) {
				p.Sharing, p.ShareStartedAt = true, voiceShareSince()
				p.ShareQuality = &VoiceShareQuality{Resolution: "4k", FrameRate: 30}
			},
			wantErr: `voice share resolution "4k" is not one of 720p, 1080p, source`,
		},
		{
			name: "share_quality with a frame rate outside the picker's",
			mutate: func(p *VoiceParticipantV2) {
				p.Sharing, p.ShareStartedAt = true, voiceShareSince()
				p.ShareQuality = &VoiceShareQuality{Resolution: VoiceShareResolution1080p, FrameRate: 24}
			},
			wantErr: "voice share frame_rate 24 is not one of 15, 30, 60",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validVoiceParticipantV2()
			tt.mutate(&p)
			assertValidation(t, p.Validate(), tt.wantErr)
		})
	}
}

// TestVoiceParticipantV2Encoding checks that an ordinary v2 participant
// encodes to the same bytes as v1, sharing carries the share's details, and
// the v2 field list includes the optional mute and deafen controls.
func TestVoiceParticipantV2Encoding(t *testing.T) {
	for _, v1 := range []VoiceParticipant{
		validVoiceParticipant(),
		{PrincipalID: 7, CanPublish: true, JoinedAt: voiceJoinedAt, Camera: true},
		{PrincipalID: 9, JoinedAt: voiceJoinedAt},
	} {
		want, err := json.Marshal(v1)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(participantV2(v1))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("v2 participant not sharing = %s, want v1's %s", got, want)
		}
	}
	p := validVoiceParticipantV2()
	p.Sharing, p.ShareStartedAt, p.ShareQuality = true, voiceShareSince(), validVoiceShareQuality()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"share_started_at":"2026-11-07T12:00:04.125Z"`, `"share_quality":{"resolution":"1080p","frame_rate":60}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("a sharer since a time at a quality encodes as %s, want %s", raw, want)
		}
	}
	got := map[string]bool{}
	walkStructFields(reflect.TypeOf(VoiceParticipantV2{}), map[reflect.Type]bool{}, func(_ reflect.Type, f reflect.StructField) {
		if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			got[tag] = true
		}
	})
	want := map[string]bool{
		"principal_id": true, "can_publish": true, "transmitting": true, "joined_at": true,
		"sharing": true, "sharing_audio": true, "camera": true,
		"share_started_at": true, "share_quality": true, "resolution": true, "frame_rate": true,
		"muted": true, "deafened": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a v2 participant carries %v, want exactly %v", got, want)
	}
}

func validVoicePresenceRoomV2() VoicePresenceRoomV2 {
	r := validVoicePresenceRoom()
	ps := make([]VoiceParticipantV2, len(r.Participants))
	for i, p := range r.Participants {
		ps[i] = participantV2(p)
	}
	return VoicePresenceRoomV2{Audience: r.Audience, Participants: ps}
}

// twoSharers makes both participants of a room share, each since its own
// time, the first with sound and a declared quality.
func twoSharers(ps []VoiceParticipantV2) {
	ps[0].Sharing, ps[0].SharingAudio = true, true
	ps[0].ShareStartedAt, ps[0].ShareQuality = voiceShareSince(), validVoiceShareQuality()
	ps[1].Sharing = true
	later := NewTimestamp(voiceShareStartedAt.Time().Add(2 * time.Minute))
	ps[1].ShareStartedAt = &later
}

func TestVoicePresenceRoomV2Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoicePresenceRoomV2)
		wantErr string
	}{
		{name: "valid channel-wide room, nobody sharing", mutate: func(*VoicePresenceRoomV2) {}},
		{name: "valid net room", mutate: func(r *VoicePresenceRoomV2) { r.Audience = &Audience{Kind: AudienceKindNet, NetID: 3} }},
		{name: "valid nil participants", mutate: func(r *VoicePresenceRoomV2) { r.Participants = nil }},
		{name: "valid empty participants", mutate: func(r *VoicePresenceRoomV2) { r.Participants = []VoiceParticipantV2{} }},
		{
			name: "valid, one participant sharing since a time",
			mutate: func(r *VoicePresenceRoomV2) {
				r.Participants[1].Sharing, r.Participants[1].ShareStartedAt = true, voiceShareSince()
			},
		},
		// The one rule v2 drops: any number may share.
		{name: "valid, two participants sharing", mutate: func(r *VoicePresenceRoomV2) { twoSharers(r.Participants) }},
		{
			name: "valid, two sharing, both with sound and cameras",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].SharingAudio, r.Participants[1].ShareQuality = true, &VoiceShareQuality{Resolution: VoiceShareResolutionSource, FrameRate: 30}
				r.Participants[0].Camera, r.Participants[1].Camera = true, true
			},
		},
		{
			// The cap (6) is the server's constant (design §4, ADR-015 N3):
			// a room over it is still a valid document, so a later cap fails
			// no frame of a server, or an older client, that validates.
			name: "valid, ten participants sharing: the schema has no cap",
			mutate: func(r *VoicePresenceRoomV2) {
				r.Participants = nil
				for id := int64(1); id <= 10; id++ {
					p := validVoiceParticipantV2()
					p.PrincipalID, p.Transmitting, p.Sharing, p.ShareStartedAt = id, false, true, voiceShareSince()
					r.Participants = append(r.Participants, p)
				}
			},
		},
		{
			// Two shares may start in the same millisecond: a reader orders
			// them by started_at and then by principal_id, and the schema
			// does not ask for distinct times.
			name: "valid, two sharing since the same time",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].ShareStartedAt = voiceShareSince()
			},
		},

		// A participant's share fields are checked in the room.
		{
			name:    "sharing without share_started_at",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[1].Sharing = true },
			wantErr: "voice participant 7 is sharing without share_started_at",
		},
		{
			name: "two sharing, one without share_started_at",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[0].ShareStartedAt = nil
			},
			wantErr: "voice participant 3 is sharing without share_started_at",
		},
		{
			name:    "share_started_at without sharing",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[1].ShareStartedAt = voiceShareSince() },
			wantErr: "voice participant 7 cannot have share_started_at without sharing",
		},
		{
			name:    "share_quality without sharing",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[1].ShareQuality = validVoiceShareQuality() },
			wantErr: "voice participant 7 cannot have share_quality without sharing",
		},
		{
			name: "sharing_audio without sharing",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].Sharing, r.Participants[1].ShareStartedAt, r.Participants[1].SharingAudio = false, nil, true
			},
			wantErr: "voice participant 7 cannot have sharing_audio without sharing",
		},
		{
			name: "a sharer's quality outside the picker",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].ShareQuality = &VoiceShareQuality{Resolution: VoiceShareResolution720p, FrameRate: 25}
			},
			wantErr: "voice share frame_rate 25 is not one of 15, 30, 60",
		},
		{
			name: "listen-only but sharing",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].CanPublish = false
			},
			wantErr: "voice participant 7 cannot be sharing without can_publish",
		},

		// Everything v1 checks besides the share count, v2 checks too.
		{name: "audience unknown kind", mutate: func(r *VoicePresenceRoomV2) { r.Audience = &Audience{Kind: "room"} }, wantErr: `audience kind "room" is not one of net, principals`},
		{name: "audience net without net_id", mutate: func(r *VoicePresenceRoomV2) { r.Audience = &Audience{Kind: AudienceKindNet} }, wantErr: "audience net_id must be positive, got 0"},
		{name: "participant zero principal", mutate: func(r *VoicePresenceRoomV2) { r.Participants[0].PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "participant zero joined_at", mutate: func(r *VoicePresenceRoomV2) { r.Participants[1].JoinedAt = Timestamp{} }, wantErr: "voice participant joined_at is required"},
		{
			name:    "participant listen-only but transmitting",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[0].CanPublish = false },
			wantErr: "voice participant 3 cannot be transmitting without can_publish",
		},
		{
			name:    "duplicate principal",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[1].PrincipalID = 3 },
			wantErr: "voice room lists principal 3 more than once",
		},
		{
			name: "duplicate principal, both sharing",
			mutate: func(r *VoicePresenceRoomV2) {
				twoSharers(r.Participants)
				r.Participants[1].PrincipalID = 3
			},
			wantErr: "voice room lists principal 3 more than once",
		},
		{
			name:    "a participant's camera is checked in the room",
			mutate:  func(r *VoicePresenceRoomV2) { r.Participants[1].CanPublish, r.Participants[1].Camera = false, true },
			wantErr: "voice participant 7 cannot have a camera without can_publish",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validVoicePresenceRoomV2()
			tt.mutate(&r)
			assertValidation(t, r.Validate(), tt.wantErr)
		})
	}
}

// degradedV1 is the v1 room a server builds from a v2 room with several
// sharers (design §2.3): every participant with v1's fields and no more, and
// exactly one of them, keep, still sharing.
func degradedV1(r VoicePresenceRoomV2, keep int64) VoicePresenceRoom {
	out := VoicePresenceRoom{Audience: r.Audience, Participants: make([]VoiceParticipant, len(r.Participants))}
	for i, p := range r.Participants {
		v1 := VoiceParticipant{PrincipalID: p.PrincipalID, CanPublish: p.CanPublish, Transmitting: p.Transmitting, JoinedAt: p.JoinedAt, Camera: p.Camera}
		if p.PrincipalID == keep {
			v1.Sharing, v1.SharingAudio = p.Sharing, p.SharingAudio
		}
		out.Participants[i] = v1
	}
	return out
}

// The same two-sharer state, in each version: v2 lists both; v1 refuses both
// and accepts the degraded document the server builds for it, which lists
// exactly one as sharing, with v1's fields and no more, so that a reader from
// before this change (whose validators refuse an unknown key) reads it whole.
func TestVoicePresenceVersionsOnTwoSharers(t *testing.T) {
	v2 := validVoicePresenceRoomV2()
	twoSharers(v2.Participants)
	if err := v2.Validate(); err != nil {
		t.Fatalf("v2 with two sharers: Validate() = %v, want nil", err)
	}

	both := degradedV1(v2, 3)
	both.Participants[1].Sharing = true
	assertValidation(t, both.Validate(), "voice room lists principals 3 and 7 as sharing; a room has one share at a time")

	for _, keep := range []int64{3, 7} {
		degraded := degradedV1(v2, keep)
		if err := degraded.Validate(); err != nil {
			t.Fatalf("v1 degraded to sharer %d: Validate() = %v, want nil", keep, err)
		}
		raw, err := json.Marshal(degraded)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "share_") {
			t.Errorf("the degraded v1 room carries a v2 field: %s", raw)
		}
		var sharing int
		for _, p := range degraded.Participants {
			if p.Sharing {
				sharing++
				if p.PrincipalID != keep {
					t.Errorf("degraded to %d but %d is sharing", keep, p.PrincipalID)
				}
			}
		}
		if sharing != 1 {
			t.Errorf("the degraded v1 room lists %d sharers, want exactly one", sharing)
		}
	}
}

func validVoicePresenceV2() VoicePresenceV2 {
	room := validVoicePresenceRoomV2()
	twoSharers(room.Participants)
	return VoicePresenceV2{
		Schema:     VoicePresenceSchemaV2,
		ChannelID:  7,
		Configured: true,
		Available:  true,
		Rooms:      []VoicePresenceRoomV2{room},
	}
}

func TestVoicePresenceV2Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*VoicePresenceV2)
		wantErr string
	}{
		{name: "valid, two sharers", mutate: func(*VoicePresenceV2) {}},
		{name: "valid, available with no rooms", mutate: func(p *VoicePresenceV2) { p.Rooms = []VoicePresenceRoomV2{} }},
		{name: "valid, available with nil rooms", mutate: func(p *VoicePresenceV2) { p.Rooms = nil }},
		{name: "valid, not configured", mutate: func(p *VoicePresenceV2) { p.Configured, p.Available, p.Rooms = false, false, nil }},
		{name: "valid, configured but unavailable", mutate: func(p *VoicePresenceV2) { p.Available, p.Rooms = false, nil }},
		{
			name: "valid, same principal in two rooms, sharing in both",
			mutate: func(p *VoicePresenceV2) {
				net := validVoicePresenceRoomV2()
				twoSharers(net.Participants)
				net.Audience = &Audience{Kind: AudienceKindNet, NetID: 3}
				p.Rooms = append(p.Rooms, net)
			},
		},
		{name: "valid, the sharer's own share ended while another shares on", mutate: func(p *VoicePresenceV2) { p.ShareEnded = validVoiceShareEnded() }},
		{name: "valid, share ended while unavailable", mutate: func(p *VoicePresenceV2) { p.Available, p.Rooms, p.ShareEnded = false, nil, validVoiceShareEnded() }},
		{name: "valid, the person's own camera ended", mutate: func(p *VoicePresenceV2) { p.CameraEnded = validVoiceCameraEnded() }},
		{
			name: "valid, both a share and a camera ended",
			mutate: func(p *VoicePresenceV2) {
				p.ShareEnded, p.CameraEnded = validVoiceShareEnded(), validVoiceCameraEnded()
			},
		},

		// The discriminator: a v2 reader refuses v1, as a v1 reader refuses v2.
		{name: "empty schema", mutate: func(p *VoicePresenceV2) { p.Schema = "" }, wantErr: `voice presence schema must be "conch.voice_presence.v2", got ""`},
		{name: "v1 schema", mutate: func(p *VoicePresenceV2) { p.Schema = VoicePresenceSchemaV1 }, wantErr: `voice presence schema must be "conch.voice_presence.v2", got "conch.voice_presence.v1"`},
		{name: "message schema", mutate: func(p *VoicePresenceV2) { p.Schema = MessageSchemaV2 }, wantErr: `voice presence schema must be "conch.voice_presence.v2", got "conch.message.v2"`},
		{name: "future schema version", mutate: func(p *VoicePresenceV2) { p.Schema = "conch.voice_presence.v3" }, wantErr: `got "conch.voice_presence.v3"`},
		{name: "zero channel", mutate: func(p *VoicePresenceV2) { p.ChannelID = 0 }, wantErr: "voice presence channel_id must be positive, got 0"},
		{name: "negative channel", mutate: func(p *VoicePresenceV2) { p.ChannelID = -7 }, wantErr: "voice presence channel_id must be positive, got -7"},
		{name: "available but not configured", mutate: func(p *VoicePresenceV2) { p.Configured, p.Rooms = false, nil }, wantErr: "voice presence cannot be available when not configured"},
		{name: "not configured with rooms", mutate: func(p *VoicePresenceV2) { p.Configured, p.Available = false, false }, wantErr: "voice presence must list no rooms when not available"},
		{name: "unavailable with rooms", mutate: func(p *VoicePresenceV2) { p.Available = false }, wantErr: "voice presence must list no rooms when not available"},
		{name: "unavailable with an empty room", mutate: func(p *VoicePresenceV2) { p.Available, p.Rooms = false, []VoicePresenceRoomV2{{}} }, wantErr: "voice presence must list no rooms when not available"},
		{name: "room participant zero principal", mutate: func(p *VoicePresenceV2) { p.Rooms[0].Participants[0].PrincipalID = 0 }, wantErr: "voice participant principal_id must be positive, got 0"},
		{name: "room duplicate principal", mutate: func(p *VoicePresenceV2) { p.Rooms[0].Participants[1].PrincipalID = 3 }, wantErr: "voice room lists principal 3 more than once"},
		{name: "room sharer without share_started_at", mutate: func(p *VoicePresenceV2) { p.Rooms[0].Participants[0].ShareStartedAt = nil }, wantErr: "voice participant 3 is sharing without share_started_at"},
		{name: "room audience malformed", mutate: func(p *VoicePresenceV2) { p.Rooms[0].Audience = &Audience{Kind: AudienceKindNet} }, wantErr: "audience net_id must be positive, got 0"},
		{
			name: "two rooms for the same audience",
			mutate: func(p *VoicePresenceV2) {
				p.Rooms = append(p.Rooms, validVoicePresenceRoomV2())
			},
			wantErr: "voice presence lists more than one room for the same audience",
		},
		{
			name: "share ended when not configured",
			mutate: func(p *VoicePresenceV2) {
				p.Configured, p.Available, p.Rooms, p.ShareEnded = false, false, nil, validVoiceShareEnded()
			},
			wantErr: "voice presence cannot carry share_ended when not configured",
		},
		{
			name:    "share ended with an unknown reason",
			mutate:  func(p *VoicePresenceV2) { p.ShareEnded = validVoiceShareEnded(); p.ShareEnded.Reason = "kicked" },
			wantErr: `voice share end reason "kicked" is not one of`,
		},
		{
			name: "camera ended when not configured",
			mutate: func(p *VoicePresenceV2) {
				p.Configured, p.Available, p.Rooms, p.CameraEnded = false, false, nil, validVoiceCameraEnded()
			},
			wantErr: "voice presence cannot carry camera_ended when not configured",
		},
		{
			name:    "camera ended with an unknown reason",
			mutate:  func(p *VoicePresenceV2) { p.CameraEnded = validVoiceCameraEnded(); p.CameraEnded.Reason = "kicked" },
			wantErr: `voice camera end reason "kicked" is not one of`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validVoicePresenceV2()
			tt.mutate(&p)
			assertValidation(t, p.Validate(), tt.wantErr)
		})
	}
}

// A v1 reader refuses a v2 document by its schema field before anything else,
// and a v2 reader a v1 document: the version is never mistaken.
func TestVoicePresenceVersionsRefuseEachOther(t *testing.T) {
	v2 := validVoicePresenceV2()
	raw, err := json.Marshal(v2)
	if err != nil {
		t.Fatal(err)
	}
	var asV1 VoicePresenceV1
	if err := json.Unmarshal(raw, &asV1); err != nil {
		t.Fatalf("a v2 document does not even decode as v1: %v", err)
	}
	assertValidation(t, asV1.Validate(), `voice presence schema must be "conch.voice_presence.v1", got "conch.voice_presence.v2"`)

	v1 := validVoicePresenceV1()
	raw, err = json.Marshal(v1)
	if err != nil {
		t.Fatal(err)
	}
	var asV2 VoicePresenceV2
	if err := json.Unmarshal(raw, &asV2); err != nil {
		t.Fatalf("a v1 document does not even decode as v2: %v", err)
	}
	assertValidation(t, asV2.Validate(), `voice presence schema must be "conch.voice_presence.v2", got "conch.voice_presence.v1"`)
}

// TestVoicePresenceV2CarriesNoTokenOrRoom: as for v1, the JSON of a fully
// populated v2 snapshot has no key named token or room at any depth, and no
// type reachable from VoicePresenceV2, the v2 claim or the claim's body, the
// quality included, declares a field that could carry one.
func TestVoicePresenceV2CarriesNoTokenOrRoom(t *testing.T) {
	p := validVoicePresenceV2()
	net := validVoicePresenceRoomV2()
	twoSharers(net.Participants)
	net.Audience = &Audience{Kind: AudienceKindNet, NetID: 3}
	whisper := validVoicePresenceRoomV2()
	whisper.Audience = &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{3, 7}}
	p.Rooms = append(p.Rooms, net, whisper)
	p.ShareEnded, p.CameraEnded = validVoiceShareEnded(), validVoiceCameraEnded()
	if err := p.Validate(); err != nil {
		t.Fatalf("fully populated v2 presence does not validate: %v", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	walkJSONKeys(doc, "$", func(path, key string) {
		if forbiddenPresenceKeys[key] {
			t.Errorf("v2 presence JSON has forbidden key %q at %s", key, path)
		}
	})
	for _, root := range []reflect.Type{reflect.TypeOf(VoicePresenceV2{}), reflect.TypeOf(VoiceShareRequestV1{}), reflect.TypeOf(VoiceShareV2{})} {
		walkStructFields(root, map[reflect.Type]bool{}, func(owner reflect.Type, f reflect.StructField) {
			if forbiddenPresenceFields[f.Name] {
				t.Errorf("%s declares forbidden field %s", owner, f.Name)
			}
			tag := strings.Split(f.Tag.Get("json"), ",")[0]
			if forbiddenPresenceKeys[tag] {
				t.Errorf("%s.%s has forbidden json tag %q", owner, f.Name, tag)
			}
		})
	}
}

func TestVoicePresenceV2UnknownFieldsTolerated(t *testing.T) {
	raw := `{"schema":"conch.voice_presence.v2","channel_id":7,"configured":true,"available":true,` +
		`"rooms":[{"participants":[{"principal_id":3,"can_publish":true,"transmitting":false,"joined_at":"2026-10-09T12:00:00.000Z",` +
		`"sharing":true,"share_started_at":"2026-11-07T12:00:04.125Z","share_quality":{"resolution":"720p","frame_rate":30,"bitrate":2500000},"muted_by":0}],"topic":"ops"}],"poll_interval_ms":500}`
	var p VoicePresenceV2
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	if len(p.Rooms) != 1 || len(p.Rooms[0].Participants) != 1 || p.Rooms[0].Participants[0].ShareQuality == nil || p.Rooms[0].Participants[0].ShareQuality.FrameRate != 30 {
		t.Errorf("decoded presence lost known fields: %+v", p)
	}
}

func TestVoicePresenceV2EmptyListsEncodeAsArrays(t *testing.T) {
	p := validVoicePresenceV2()
	p.Rooms = []VoicePresenceRoomV2{}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"rooms":[]`) {
		t.Errorf("v2 presence with no rooms = %s, want rooms:[]", raw)
	}
	raw, err = json.Marshal(VoicePresenceRoomV2{Participants: []VoiceParticipantV2{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"participants":[]}` {
		t.Errorf("v2 room with nobody in it = %s, want participants:[]", raw)
	}
}

// The parameters of the share routes and of presence (design §2.2, §5.2).
func TestVoiceShareAndPresenceParams(t *testing.T) {
	if VoicePresenceSchemaParam != "schema" {
		t.Errorf("VoicePresenceSchemaParam = %q", VoicePresenceSchemaParam)
	}
	if VoiceSharePrincipalParam != "principal" {
		t.Errorf("VoiceSharePrincipalParam = %q", VoiceSharePrincipalParam)
	}
	if VoiceSharePrincipalParam != VoiceCameraPrincipalParam {
		t.Errorf("the share names whose stream to stop by %q, the camera by %q; the design gives both the one parameter", VoiceSharePrincipalParam, VoiceCameraPrincipalParam)
	}
}
