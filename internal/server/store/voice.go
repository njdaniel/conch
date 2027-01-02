package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Voice rooms (issue #126, docs/design/voice-control-plane.md §3). conchd, not
// LiveKit, names the room for an audience, and the name is stored here. This
// file knows nothing about LiveKit: it hands out stable names.

// AuditVoiceSessionIssued is written by the server for every voice session it
// issues, never for a refusal. Its subject is "channel:<id>". The detail names
// the channel, the identity and what was granted; it never contains a token or
// a room name.
const AuditVoiceSessionIssued = "voice_session_issued"

// Audit actions written by the voice presence poller (issue #127, design note
// §7). Their times are accurate to one gap between passes. The detail of each
// carries source=observed; none carries a token or a room name.
//
// From issue #135 the two transmit actions are written by the transmit-report
// endpoint, with source=reported, for each press and release a client reports.
// The poller no longer writes voice_transmit_started at all; it writes
// voice_transmit_stopped, with source=observed and a reason, to close a
// transmission where what it sees and what was reported disagree
// (docs/design/conch-voice.md §6).
const (
	AuditVoiceJoined                 = "voice_joined"
	AuditVoiceLeft                   = "voice_left"
	AuditVoiceTransmitStarted        = "voice_transmit_started"
	AuditVoiceTransmitStopped        = "voice_transmit_stopped"
	AuditVoiceParticipantRemoved     = "voice_participant_removed"
	AuditVoiceEnforcementUnavailable = "voice_enforcement_unavailable"
	// AuditVoiceParticipantKicked is written once per authorized
	// voice-removal request (docs/design/moderation.md §4), by the moderator.
	// Subject channel:<id>; detail principal=<target> result=completed|failed.
	AuditVoiceParticipantKicked = "voice_participant_kicked"
)

// VoiceJoinedAtKey begins, in the detail of an agent's voice_joined row, the
// time LiveKit gives for the connection (issue #3246). A person's row has no
// such part, so it is also how the row of an agent is told from a person's:
// by the row alone, also when the agent is no longer there to be asked about.
const VoiceJoinedAtKey = " joined_at="

// Audit actions added with transmit reports (issue #135,
// docs/design/conch-voice.md §6). Neither carries a token or a room name.
const (
	// AuditVoiceTransmitUnreported is written by the poller when it sees a
	// transmission the client did not report. Its time is that of the first
	// pass that saw it, which is earlier than the moment the row is written.
	AuditVoiceTransmitUnreported = "voice_transmit_unreported"
	// AuditVoiceReportRateLimited is written by the transmit-report endpoint
	// when a principal goes past the bound on reports: once per window of
	// refusals, never once per refused request.
	AuditVoiceReportRateLimited = "voice_report_rate_limited"
)

// AuditVoicePresenceStateRateLimited is written once per refusal window when
// a principal exceeds the separate limit for mute and deafen updates.
const AuditVoicePresenceStateRateLimited = "voice_presence_state_rate_limited"

// Audit actions of the screen share (issue #443,
// docs/design/voice-control-plane.md §12). Their subject is "channel:<id>";
// none carries a token or a room name.
const (
	// AuditVoiceShareStarted is written by the share endpoint when a claim is
	// granted, before it is answered. Its actor is the sharer and its detail
	// "channel=<id> audio=<bool>".
	AuditVoiceShareStarted = "voice_share_started"
	// AuditVoiceShareStopped is written once for every share that started,
	// when it ends. Its actor is the operator for reason=operator and the
	// sharer otherwise, and its detail "channel=<id> principal=<sharer>
	// reason=<self, operator, left, access_lost, rotated or idle>". An
	// operator's stop of a share that a rotation ended, before it is taken on
	// in the next room, is a second row: "... reason=operator after=rotated"
	// (issue #3876).
	AuditVoiceShareStopped = "voice_share_stopped"
	// AuditVoiceShareUnclaimed is written by the poller when it sees a
	// screen-share track published by a participant who does not hold the
	// room's share. Its actor is that participant's principal; the sources
	// are withdrawn.
	AuditVoiceShareUnclaimed = "voice_share_unclaimed"
	// AuditVoiceShareAudioStarted is written by the companion audio endpoint
	// (issue #898) when the share's holder consents to their companion
	// publishing the share's sound, before it is answered, and again when
	// they ask with another scope (the consent recorded changes; the
	// permission does not). Its actor is the holder and its detail
	// "channel=<id> scope=<application or system_excluding_call>". Asking
	// again with the scope already recorded writes nothing.
	AuditVoiceShareAudioStarted = "voice_share_audio_started"
	// AuditVoiceShareAudioStopped is written once for every consent that
	// started, when it ends: by the holder's DELETE (reason=self) or with the
	// share, for the share's own reason. Its actor is the operator for
	// reason=operator and the holder otherwise, and its detail
	// "channel=<id> principal=<holder> reason=<self, operator, left,
	// access_lost, rotated or idle>", as voice_share_stopped's.
	AuditVoiceShareAudioStopped = "voice_share_audio_stopped"
)

// Audit actions of the camera (ADR-015, issue #1241;
// docs/design/webcam-video.md §4.7). Their subject is "channel:<id>"; none
// carries a token, a room name, a device name or a device id. A refused claim
// writes none of them.
const (
	// AuditVoiceCameraStarted is written by the camera endpoint when a claim
	// is granted, before it is answered. Its actor is the person and its
	// detail "channel=<id>".
	AuditVoiceCameraStarted = "voice_camera_started"
	// AuditVoiceCameraStopped is written once for every camera claim that
	// started, when it ends. Its actor is the person for reason=self, the
	// operator for reason=operator, and "system" for every end conchd decided
	// (left, access_lost, rotated, idle); its detail "channel=<id>
	// principal=<person> reason=<self, operator, left, access_lost, rotated
	// or idle>". An operator's stop after a rotation is a second row, as for
	// the share.
	AuditVoiceCameraStopped = "voice_camera_stopped"
	// AuditVoiceCameraUnclaimed is written by the poller, once per track, when
	// it sees a camera track published by a participant who holds no camera
	// claim, or a track whose kind and declared source disagree. Its actor is
	// that participant's principal and its detail "channel=<id>
	// source=observed track_source=<declared> track_type=<declared>", with
	// " participant=screen|view" for a companion or a viewer. The source is
	// withdrawn, or the publisher removed.
	AuditVoiceCameraUnclaimed = "voice_camera_unclaimed"
)

// AuditVoiceCompanionRemoved is written by the poller (issue #932) when
// LiveKit actually removed a companion participant (p<id>.screen) because the
// person's own connection had been gone for longer than the grace. Its actor
// is "system", its subject "channel:<id>" and its detail "channel=<id>
// principal=<id> participant=screen reason=orphaned". It never carries a
// token or a room name.
const AuditVoiceCompanionRemoved = "voice_companion_removed"

// AuditVoiceRoomRotated is written, by the store and in the transaction that
// rotates the room, once per rotation (issue #161). Its actor is "system",
// its subject "channel:<id>" and its detail "reason=<reason>"; it never
// contains a room name, old or new.
const AuditVoiceRoomRotated = "voice_room_rotated"

// Why a room was rotated: the first way one of its holders stopped being
// valid, in this order. They are the reasons InvalidVoiceRooms reports and the
// detail of voice_room_rotated.
const (
	VoiceRotatePrincipalDisabled = "principal_disabled"
	VoiceRotateMemberRemoved     = "member_removed"
	VoiceRotateRevoked           = "credential_revoked"
	VoiceRotateExpired           = "credential_expired"
	VoiceRotateNotHuman          = "not_human"
	// The three ways an agent stops being valid that a person has not (issue
	// #3243), after all of the above.
	//
	// VoiceRotateAgentManifest: its manifest, within its sponsor's ceiling,
	// no longer holds voice.join with voice_listen or voice_talk here, or it
	// lost one of the two and held a token with it.
	VoiceRotateAgentManifest = "agent_manifest"
	// VoiceRotateAgentBrake: members do not hold use_voice, or the agent's
	// own voice is switched off; or members do not hold share_screen or
	// use_camera, and the agent was given that source in this room (issue
	// #3573).
	VoiceRotateAgentBrake = "agent_brake"
	// VoiceRotateAgentIssuer: somebody behind its credential may no longer
	// stand behind an agent in this voice, or nobody knows who does.
	VoiceRotateAgentIssuer = "agent_issuer"
	// VoiceRotateChannelArchived is the reason of a rotation the server asks
	// for when a channel is archived (issue #844); no holder is invalid.
	VoiceRotateChannelArchived = "channel_archived"
)

// DefaultVoiceRoomPrefix starts every room name when --livekit-room-prefix is not
// given.
const DefaultVoiceRoomPrefix = "conch-"

// maxVoiceRoomPrefix is the longest room-name prefix, in bytes.
const maxVoiceRoomPrefix = 32

// ValidateVoiceRoomPrefix checks a room-name prefix: lower-case letters, digits and
// "-", at most 32 characters, ending in "-". The trailing "-" keeps one
// server's prefix from running into the random part of its names. The error
// states the rule in one line.
func ValidateVoiceRoomPrefix(p string) error {
	const rule = "invalid room prefix: must be lower-case letters, digits and '-', at most 32 characters, and end with '-'"
	if p == "" || len(p) > maxVoiceRoomPrefix || p[len(p)-1] != '-' {
		return errors.New(rule)
	}
	for _, c := range []byte(p) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return errors.New(rule)
		}
	}
	return nil
}

// A room name is a prefix (DefaultVoiceRoomPrefix unless
// SetVoiceRoomPrefix chose another) and 128 random bits, never derived from a
// channel or net name. Stored names are never rewritten: a room's prefix is
// whatever the server used when it created the room.

// SetVoiceRoomPrefix sets the prefix of every room name this store creates
// from now on; rooms already stored keep their names. An invalid prefix is
// refused and the earlier one stays. Call it before the store is used from
// more than one goroutine.
func (s *Store) SetVoiceRoomPrefix(prefix string) error {
	if err := ValidateVoiceRoomPrefix(prefix); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	s.voiceRoomPrefix = prefix
	return nil
}

// VoiceRoomPrefix is the prefix every room this instance names starts with.
func (s *Store) VoiceRoomPrefix() string { return s.roomPrefix() }

// roomPrefix is the prefix for a new room name.
func (s *Store) roomPrefix() string {
	if s.voiceRoomPrefix == "" {
		return DefaultVoiceRoomPrefix
	}
	return s.voiceRoomPrefix
}

// VoiceRoom is a stored voice room. NetID is 0 for the channel-wide room.
// RetiredAt is zero for a live room. A retired room is one the channel no
// longer uses; its row is kept so that the sweep can find the room in LiveKit
// and delete it, until a day after LiveKit last listed it (RetiredAt is moved
// forward each time a sweep still finds the room there).
type VoiceRoom struct {
	ID        int64
	ChannelID int64
	NetID     int64
	RoomName  string
	CreatedAt time.Time
	RetiredAt time.Time
}

// ErrVoiceRoomRetired is returned when a holder is recorded against a room
// that was rotated away. The caller asks for the channel's current room again.
var ErrVoiceRoomRetired = errors.New("store: voice room is retired")

// voiceRoomSuffixLen is how long the random part of a room name is: 128
// bits in base32 without padding.
const voiceRoomSuffixLen = 26

// newVoiceRoomName returns prefix plus 128 random bits in lower-case base32
// without padding (voiceRoomSuffixLen characters). IsVoiceRoomName is the
// shape it makes; change both together.
func newVoiceRoomName(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("store: generate voice room name: %w", err)
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])
	return prefix + strings.ToLower(enc), nil
}

// IsVoiceRoomName reports whether name is one newVoiceRoomName could have
// made with prefix: prefix, then exactly voiceRoomSuffixLen characters of
// lower-case base32 ([a-z2-7]). A room of an instance whose prefix begins
// with this one ("alpha-2-" beside "alpha-") never matches, since '-' is not
// base32, so a restore that deletes this instance's rooms (issue #716)
// leaves that instance's calls alone.
func IsVoiceRoomName(prefix, name string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || len(suffix) != voiceRoomSuffixLen {
		return false
	}
	for _, c := range []byte(suffix) {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

// CellVoiceRoomPrefix is the room prefix of the cell of community, under a
// cell host (issue #3288; design multi-community 05 §5.1, D11):
// DefaultVoiceRoomPrefix, the community's opaque id, then "-". It is built
// from the random id and never from the slug, so a rename never orphans a
// room. An id that would not make a valid prefix (ValidateVoiceRoomPrefix:
// lower-case letters, digits and '-', 32 bytes in all) is refused.
func CellVoiceRoomPrefix(community string) (string, error) {
	if community == "" {
		return "", errors.New("store: a cell room prefix needs a community id")
	}
	p := DefaultVoiceRoomPrefix + community + "-"
	if err := ValidateVoiceRoomPrefix(p); err != nil {
		return "", fmt.Errorf("store: community %q: %w", community, err)
	}
	return p, nil
}

// IsOwnVoiceRoomName reports whether name is a room name this instance makes
// (IsVoiceRoomName with its prefix).
func (s *Store) IsOwnVoiceRoomName(name string) bool { return IsVoiceRoomName(s.roomPrefix(), name) }

// ChannelVoiceRoom returns the channel's live channel-wide voice room,
// creating its row on first use. Every call after the first is one read, so a
// member asking for sessions in a loop takes no write lock. Creation is
// idempotent and safe under concurrency: the insert and the read run in one
// immediate transaction, the partial unique index admits one live
// channel-wide row per channel, and every caller gets that row. After a
// rotation the answer is the new room; a retired room is never returned. A
// closed temporary room gets no new one (ErrChannelArchived): the request may
// have looked before the close. The channel must exist (a foreign key enforces
// it).
func (s *Store) ChannelVoiceRoom(ctx context.Context, channelID int64) (VoiceRoom, error) {
	existing := VoiceRoom{ChannelID: channelID}
	var existingAt int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, room_name, created_at FROM voice_rooms WHERE channel_id = ? AND net_id IS NULL AND retired_at IS NULL`,
		channelID).Scan(&existing.ID, &existing.RoomName, &existingAt)
	if err == nil {
		existing.CreatedAt = time.UnixMilli(existingAt)
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return VoiceRoom{}, fmt.Errorf("store: read voice room for channel %d: %w", channelID, err)
	}
	name, err := newVoiceRoomName(s.roomPrefix())
	if err != nil {
		return VoiceRoom{}, err
	}
	now := time.Now().Truncate(time.Millisecond)
	var room VoiceRoom
	err = s.withImmediateTx(ctx, func(tx execer) error {
		// A conflict on the live channel-wide index is the normal "already
		// exists" case. A clash on room_name (2^-128) is not covered by this
		// target and surfaces as an error rather than being swallowed.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO voice_rooms (channel_id, net_id, room_name, created_at) SELECT ?, NULL, ?, ?
			  WHERE NOT EXISTS (SELECT 1 FROM channels WHERE id = ? AND temporary = 1 AND archived_at IS NOT NULL)
			 ON CONFLICT (channel_id) WHERE net_id IS NULL AND retired_at IS NULL DO NOTHING`,
			channelID, name, now.UnixMilli(), channelID); err != nil {
			return fmt.Errorf("store: create voice room for channel %d: %w", channelID, err)
		}
		var createdAt int64
		err := tx.QueryRowContext(ctx,
			`SELECT id, room_name, created_at FROM voice_rooms WHERE channel_id = ? AND net_id IS NULL AND retired_at IS NULL`,
			channelID).Scan(&room.ID, &room.RoomName, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: voice room for channel %d: %w", channelID, ErrChannelArchived)
		}
		if err != nil {
			return fmt.Errorf("store: read voice room for channel %d: %w", channelID, err)
		}
		room.ChannelID = channelID
		room.CreatedAt = time.UnixMilli(createdAt)
		return nil
	})
	if err != nil {
		return VoiceRoom{}, err
	}
	return room, nil
}

// CountVoiceRooms returns the number of stored voice rooms (all audiences,
// live and retired).
func (s *Store) CountVoiceRooms(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM voice_rooms").Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count voice rooms: %w", err)
	}
	return n, nil
}

// voiceRoomColumns is the select list queryVoiceRooms scans.
const voiceRoomColumns = `r.id, r.channel_id, r.net_id, r.room_name, r.created_at, r.retired_at`

// ListVoiceRooms returns every live voice room, oldest first. The presence
// poller's sweep uses it to learn which of LiveKit's rooms are Conch's.
func (s *Store) ListVoiceRooms(ctx context.Context) ([]VoiceRoom, error) {
	return s.queryVoiceRooms(ctx, "list voice rooms",
		`SELECT `+voiceRoomColumns+` FROM voice_rooms r WHERE r.retired_at IS NULL ORDER BY r.id ASC`)
}

// ListRetiredVoiceRooms returns every retired voice room, oldest first: the
// rooms the sweep must see gone from LiveKit.
func (s *Store) ListRetiredVoiceRooms(ctx context.Context) ([]VoiceRoom, error) {
	return s.queryVoiceRooms(ctx, "list retired voice rooms",
		`SELECT `+voiceRoomColumns+` FROM voice_rooms r WHERE r.retired_at IS NOT NULL ORDER BY r.id ASC`)
}

// SeenRetiredVoiceRooms records that LiveKit still listed these retired rooms
// at the given time, by moving their retired_at forward to it. The time a
// retired row is kept (PruneRetiredVoiceRooms) is therefore counted from when
// LiveKit last had the room, not from the rotation: a room that could only be
// deleted late (conchd stopped, LiveKit unreachable) had people in it and
// LiveKit renewing their tokens until then. It never moves a time backward
// and never touches a live row.
func (s *Store) SeenRetiredVoiceRooms(ctx context.Context, ids []int64, at time.Time) error {
	for _, id := range ids {
		if _, err := s.execWrite(ctx,
			`UPDATE voice_rooms SET retired_at = ? WHERE id = ? AND retired_at IS NOT NULL AND retired_at < ?`,
			at.UnixMilli(), id, at.UnixMilli()); err != nil {
			return fmt.Errorf("store: mark retired voice room seen: %w", err)
		}
	}
	return nil
}

// PruneRetiredVoiceRooms deletes the retired rooms whose retired_at (the
// rotation, or the last time LiveKit still listed the room, whichever is
// later) is before cutoff, except those whose ids are in keep (the ones
// LiveKit lists now, which the sweep is deleting there), and returns how many
// it deleted. A retired row exists so that the sweep can find a room LiveKit
// still has; once LiveKit has not had it for long enough that no token for it
// can be valid, there is nothing left for the row to do. Room names are 128 random bits, so
// a pruned name being generated again is not a case. Live rows are never
// touched, nor a row that still has a holder recorded against it.
func (s *Store) PruneRetiredVoiceRooms(ctx context.Context, cutoff time.Time, keep []int64) (int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM voice_rooms WHERE retired_at IS NOT NULL AND retired_at < ? ORDER BY id ASC`, cutoff.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: prune retired voice rooms: %w", err)
	}
	var old []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("store: prune retired voice rooms: %w", err)
		}
		if !slices.Contains(keep, id) {
			old = append(old, id)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("store: prune retired voice rooms: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: prune retired voice rooms: %w", err)
	}
	// Each delete repeats the conditions, so a row is judged as it is at the
	// moment it goes, not as it was when listed.
	var pruned int64
	for _, id := range old {
		res, err := s.execWrite(ctx,
			`DELETE FROM voice_rooms
			 WHERE id = ? AND retired_at IS NOT NULL AND retired_at < ?
			   AND NOT EXISTS (SELECT 1 FROM voice_room_holders h WHERE h.room_id = voice_rooms.id)`,
			id, cutoff.UnixMilli())
		if err != nil {
			return pruned, fmt.Errorf("store: prune retired voice rooms: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return pruned, fmt.Errorf("store: prune retired voice rooms: %w", err)
		}
		pruned += n
	}
	return pruned, nil
}

// VoiceRoomsForChannel returns the live voice rooms of channelID.
func (s *Store) VoiceRoomsForChannel(ctx context.Context, channelID int64) ([]VoiceRoom, error) {
	return s.queryVoiceRooms(ctx, fmt.Sprintf("list voice rooms of channel %d", channelID),
		`SELECT `+voiceRoomColumns+` FROM voice_rooms r WHERE r.channel_id = ? AND r.retired_at IS NULL ORDER BY r.id ASC`, channelID)
}

// VoiceRoomsForMember returns the live voice rooms of every channel
// principalID is currently a member of: the rooms an immediate removal has to
// cover when a principal is disabled.
func (s *Store) VoiceRoomsForMember(ctx context.Context, principalID int64) ([]VoiceRoom, error) {
	return s.queryVoiceRooms(ctx, fmt.Sprintf("list voice rooms of principal %d", principalID),
		`SELECT `+voiceRoomColumns+`
		 FROM voice_rooms r JOIN `+liveMembers+` m ON m.channel_id = r.channel_id
		 WHERE m.principal_id = ? AND r.retired_at IS NULL ORDER BY r.id ASC`, principalID)
}

// queryVoiceRooms runs query and scans voice rooms; what names the operation
// in errors (never a room name).
func (s *Store) queryVoiceRooms(ctx context.Context, what, query string, args ...any) ([]VoiceRoom, error) {
	rooms, err := queryVoiceRoomsTx(ctx, s.db, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return rooms, nil
}

// queryVoiceRoomsTx runs a statement that selects voiceRoomColumns.
func queryVoiceRoomsTx(ctx context.Context, q execer, query string, args ...any) ([]VoiceRoom, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	rooms := []VoiceRoom{}
	for rows.Next() {
		var r VoiceRoom
		var net, retired sql.NullInt64
		var createdAt int64
		if err := rows.Scan(&r.ID, &r.ChannelID, &net, &r.RoomName, &createdAt, &retired); err != nil {
			return nil, err
		}
		r.NetID = net.Int64
		r.CreatedAt = time.UnixMilli(createdAt)
		if retired.Valid {
			r.RetiredAt = time.UnixMilli(retired.Int64)
		}
		rooms = append(rooms, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rooms, nil
}

// ---------------------------------------------------------------------------
// Holders and rotation (issue #161)

// VoiceHolder is one credential a session was issued under for a room: a
// person who may hold a token LiveKit will keep renewing.
type VoiceHolder struct {
	RoomID       int64
	PrincipalID  int64
	CredentialID int64
}

// RecordVoiceHolder records that a session for roomID was issued to
// principalID under credentialID. It is called before the token is signed, so
// a token never exists for a holder the store does not know. It is idempotent:
// the row exists once per (room, principal, credential), and recording it
// again is a read, not a write. It returns ErrVoiceRoomRetired when the room
// was rotated away (the caller asks for the channel's current room again), and
// ErrNotFound for a room that does not exist.
func (s *Store) RecordVoiceHolder(ctx context.Context, roomID, principalID, credentialID int64) error {
	var retired sql.NullInt64
	var have bool
	err := s.db.QueryRowContext(ctx,
		`SELECT r.retired_at, EXISTS (SELECT 1 FROM voice_room_holders h
		   WHERE h.room_id = r.id AND h.principal_id = ? AND h.credential_id = ?)
		 FROM voice_rooms r WHERE r.id = ?`, principalID, credentialID, roomID).Scan(&retired, &have)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("store: read voice holder: %w", err)
	case retired.Valid:
		return ErrVoiceRoomRetired
	case have:
		return nil
	}
	now := time.Now().Truncate(time.Millisecond)
	return s.withImmediateTx(ctx, func(tx execer) error {
		// Re-checked under the write lock: a rotation may have committed since
		// the read above, and a holder must never be added to a retired room.
		var retired sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT retired_at FROM voice_rooms WHERE id = ?`, roomID).Scan(&retired)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: read voice room: %w", err)
		case retired.Valid:
			return ErrVoiceRoomRetired
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO voice_room_holders (room_id, principal_id, credential_id, created_at) VALUES (?, ?, ?, ?)`,
			roomID, principalID, credentialID, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: record voice holder: %w", err)
		}
		return nil
	})
}

// VoiceRoomLive reports whether roomID exists and has not been retired.
func (s *Store) VoiceRoomLive(ctx context.Context, roomID int64) (bool, error) {
	var retired sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT retired_at FROM voice_rooms WHERE id = ?`, roomID).Scan(&retired)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read voice room: %w", err)
	}
	return !retired.Valid, nil
}

// VoiceRoomHolders returns the holders recorded against roomID.
func (s *Store) VoiceRoomHolders(ctx context.Context, roomID int64) ([]VoiceHolder, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT room_id, principal_id, credential_id FROM voice_room_holders WHERE room_id = ?
		 ORDER BY principal_id, credential_id`, roomID)
	if err != nil {
		return nil, fmt.Errorf("store: list voice holders: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []VoiceHolder
	for rows.Next() {
		var h VoiceHolder
		if err := rows.Scan(&h.RoomID, &h.PrincipalID, &h.CredentialID); err != nil {
			return nil, fmt.Errorf("store: list voice holders: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list voice holders: %w", err)
	}
	return out, nil
}

// VoiceViolation is a live room one of whose holders is no longer valid.
type VoiceViolation struct {
	Room VoiceRoom
	// Reason is one of the VoiceRotate* constants: the first way, in the
	// order those constants are listed, a holder of the room stopped being
	// valid.
	Reason string
}

// InvalidVoiceRooms returns every live room with a holder that is not a live
// credential of a current, enabled member of the room's channel, a person or
// an agent let into its voice (issue #3243). People are judged in one
// statement for the whole table, and agents after it (invalidAgentHoldersTx).
// "Live credential" is the definition CredentialLive uses (not revoked, not
// expired at now, principal not disabled, of the principal's present
// authentication generation and full scope) and now is passed in so the
// caller's clock decides expiry. A
// credential ended only by a generation bump (a password reset, a restore:
// issue #716) counts as revoked here, so its holder's room rotates too. A
// room with no holders, and every retired room, is never returned. A net's
// room (V5) is held to the same conditions, which a seat on a net also needs;
// V5 adds net membership to them. Leaving net rooms out until then would let
// their holders go unchecked the day a session is first issued for one.
// Rooms returned with an error are as InvalidVoiceRoomsGiven says.
func (s *Store) InvalidVoiceRooms(ctx context.Context, now time.Time) ([]VoiceViolation, error) {
	return s.InvalidVoiceRoomsGiven(ctx, now, nil)
}

// VoiceRoomHasInvalidHolder checks the rotation invariant for one live room.
// Callers that need the room to be live must also check VoiceRoomLive. With an
// error the answer is neither yes nor no, and a caller refuses.
func (s *Store) VoiceRoomHasInvalidHolder(ctx context.Context, roomID int64, now time.Time) (bool, error) {
	// 0 means every room to invalidVoiceRooms; an unset id here must not
	// silently ask about all of them (#2066's security review).
	if roomID <= 0 {
		return false, fmt.Errorf("store: voice room has invalid holder: room id %d", roomID)
	}
	var violations []VoiceViolation
	err := s.withReadTx(ctx, func(tx execer) (err error) {
		violations, err = s.invalidVoiceRooms(ctx, tx, now, roomID, nil)
		return err
	})
	if err != nil {
		return false, err
	}
	return len(violations) != 0, nil
}

// invalidVoiceRooms is InvalidVoiceRoomsGiven for one room, or for every one
// when roomID is 0, on db.
func (s *Store) invalidVoiceRooms(ctx context.Context, db execer, now time.Time, roomID int64, given map[VoiceHold]VoiceGiven) ([]VoiceViolation, error) {
	const query = `SELECT ` + voiceRoomColumns + `, MIN(CASE
		     WHEN p.id IS NULL OR p.disabled_at IS NOT NULL THEN 1
		     WHEN NOT EXISTS (SELECT 1 FROM ` + liveMembers + ` m
		                      WHERE m.channel_id = r.channel_id AND m.principal_id = h.principal_id) THEN 2
		     WHEN c.id IS NULL OR c.principal_id <> h.principal_id OR c.revoked_at IS NOT NULL OR NOT ` + currentAuthSQL + ` THEN 3
		     WHEN c.expires_at IS NOT NULL AND c.expires_at <= ? THEN 4
		     WHEN p.kind NOT IN ('human', 'agent') THEN 5
		   END) AS why
		 FROM voice_rooms r
		 JOIN voice_room_holders h ON h.room_id = r.id
		 LEFT JOIN credentials c ON c.id = h.credential_id
		 LEFT JOIN principals p ON p.id = h.principal_id
		 WHERE r.retired_at IS NULL`
	const group = `
		 GROUP BY r.id
		 HAVING why IS NOT NULL
		 ORDER BY r.id ASC`
	var rows *sql.Rows
	var err error
	if roomID == 0 {
		rows, err = db.QueryContext(ctx, query+group, now.UnixMilli())
	} else {
		rows, err = db.QueryContext(ctx, query+" AND r.id = ?"+group, now.UnixMilli(), roomID)
	}
	if err != nil {
		return nil, fmt.Errorf("store: find invalid voice rooms: %w", err)
	}
	defer func() { _ = rows.Close() }()
	reasons := map[int64]string{
		1: VoiceRotatePrincipalDisabled,
		2: VoiceRotateMemberRemoved,
		3: VoiceRotateRevoked,
		4: VoiceRotateExpired,
		5: VoiceRotateNotHuman,
	}
	var out []VoiceViolation
	for rows.Next() {
		var r VoiceRoom
		var net, retired sql.NullInt64
		var createdAt, why int64
		if err := rows.Scan(&r.ID, &r.ChannelID, &net, &r.RoomName, &createdAt, &retired, &why); err != nil {
			return out, fmt.Errorf("store: find invalid voice rooms: %w", err)
		}
		r.NetID = net.Int64
		r.CreatedAt = time.UnixMilli(createdAt)
		out = append(out, VoiceViolation{Room: r, Reason: reasons[why]})
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("store: find invalid voice rooms: %w", err)
	}
	if err := rows.Close(); err != nil {
		return out, fmt.Errorf("store: find invalid voice rooms: %w", err)
	}
	return invalidAgentHoldersTx(ctx, db, roomID, given, out)
}

// RotateVoiceRoom gives the audience of roomID a new room: in one transaction
// it retires the row, drops the holders recorded against it, inserts the next
// live row under a fresh name and appends one voice_room_rotated event. It
// reports rotated == false, having changed nothing, when roomID was already
// retired, so concurrent callers rotate a room exactly once between them. The
// retired name is never handed out again: names are 128 random bits, and
// room_name is unique over live and retired rows while the retired row lasts.
// Deleting the room in LiveKit is the caller's job and is retried by the sweep
// from the retired row.
func (s *Store) RotateVoiceRoom(ctx context.Context, roomID int64, reason string) (next VoiceRoom, rotated bool, err error) {
	next, _, rotated, err = s.rotateVoiceRoom(ctx, roomID, reason, nil)
	return next, rotated, err
}

// RotateExpiredVoiceRoom rechecks every holder at sampledAt on the transaction
// connection before retiring an expiry candidate. A renewal committed after the
// sweep's first read therefore keeps a now-valid room and its holders. When a
// holder is still invalid, reason is the rechecked reason under the existing
// precedence, not necessarily the stale candidate's credential_expired.
func (s *Store) RotateExpiredVoiceRoom(ctx context.Context, roomID int64, sampledAt time.Time) (next VoiceRoom, reason string, rotated bool, err error) {
	return s.rotateVoiceRoom(ctx, roomID, "", &sampledAt)
}

func (s *Store) rotateVoiceRoom(ctx context.Context, roomID int64, reason string, sampledAt *time.Time) (next VoiceRoom, actualReason string, rotated bool, err error) {
	actualReason = reason
	name, err := newVoiceRoomName(s.roomPrefix())
	if err != nil {
		return VoiceRoom{}, "", false, err
	}
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		var channelID int64
		var net, retired sql.NullInt64
		err := tx.QueryRowContext(ctx,
			`SELECT channel_id, net_id, retired_at FROM voice_rooms WHERE id = ?`, roomID).Scan(&channelID, &net, &retired)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: read voice room: %w", err)
		case retired.Valid:
			return nil
		}
		if sampledAt != nil {
			// One holder known to be invalid is enough, whether or not the
			// others could be read; with none, an error is not "all valid".
			violations, err := s.invalidVoiceRooms(ctx, tx, *sampledAt, roomID, nil)
			if len(violations) == 0 {
				return err
			}
			actualReason = violations[0].Reason
		}
		if _, err := tx.ExecContext(ctx, `UPDATE voice_rooms SET retired_at = ? WHERE id = ?`, now.UnixMilli(), roomID); err != nil {
			return fmt.Errorf("store: retire voice room: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM voice_room_holders WHERE room_id = ?`, roomID); err != nil {
			return fmt.Errorf("store: drop voice holders: %w", err)
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO voice_rooms (channel_id, net_id, room_name, created_at) VALUES (?, ?, ?, ?)`,
			channelID, net, name, now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: create next voice room: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: create next voice room: %w", err)
		}
		if err := appendAuditEventTx(ctx, tx, "system", AuditVoiceRoomRotated,
			fmt.Sprintf("channel:%d", channelID), "reason="+actualReason, now); err != nil {
			return err
		}
		next = VoiceRoom{ID: id, ChannelID: channelID, NetID: net.Int64, RoomName: name, CreatedAt: now}
		rotated = true
		return nil
	})
	if err != nil {
		return VoiceRoom{}, "", false, err
	}
	return next, actualReason, rotated, nil
}
