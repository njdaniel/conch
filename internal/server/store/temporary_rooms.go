package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Temporary voice rooms: the stored settings and the lobby marks
// (Permissions V2 B3d, issue #3233; docs/design/permissions-v2/03-design.md
// §6.2), then the creation of a room and its owner's standing (B3e, issue
// #3234; §6.3, §6.5). Who else gets into a room is temporary_room_access.go's
// (issue #3235), closing one temporary_room_lifecycle.go's (issue #3236), and
// who owns it afterwards temporary_room_owner.go's (issue #3237).
// The four quotas are limits (limits.go, temporaryRoomCeilingTx).

// temporaryRoomStorageMigration is migration 94. It adds columns and tables
// only: it rewrites no row and reads no table but channels (whose new CHECKs
// SQLite tests), so a large server upgrades as fast as a small one:
//
//   - channels: what makes a channel a temporary room (temporary, lobby_id,
//     room_owner_id, capacity), all NULL on every existing channel, and what
//     makes one a lobby (temporary_room_lobby, and the template's three
//     columns), off and NULL;
//   - temporary_room_settings: the one row of the settings, written disabled;
//   - temporary_room_creations: one row per room made, which the quota of
//     creations per person per hour counts inside the creating transaction.
//     Empty: no room was made before it.
//
// The bounds repeat pkg/schema's as literals, since a released migration
// never changes. The template's name pattern has no CHECK: its rule is
// ValidateDisplayName's, which SQL cannot say.
var temporaryRoomStorageMigration = []string{
	`ALTER TABLE channels ADD COLUMN temporary INTEGER CHECK (temporary IN (0, 1))`,
	`ALTER TABLE channels ADD COLUMN lobby_id INTEGER REFERENCES channels (id)`,
	`ALTER TABLE channels ADD COLUMN room_owner_id INTEGER REFERENCES principals (id)`,
	`ALTER TABLE channels ADD COLUMN capacity INTEGER CHECK (capacity >= 1)`,
	`ALTER TABLE channels ADD COLUMN temporary_room_lobby INTEGER NOT NULL DEFAULT 0 CHECK (temporary_room_lobby IN (0, 1))`,
	`ALTER TABLE channels ADD COLUMN room_name_pattern TEXT`,
	`ALTER TABLE channels ADD COLUMN room_default_capacity INTEGER CHECK (room_default_capacity >= 1)`,
	`ALTER TABLE channels ADD COLUMN room_default_access TEXT CHECK (room_default_access IN ('member_visible', 'invite_only'))`,
	`CREATE TABLE temporary_room_settings (
		id            INTEGER PRIMARY KEY CHECK (id = 1),
		enabled       INTEGER NOT NULL CHECK (enabled IN (0, 1)),
		grace_seconds INTEGER NOT NULL CHECK (grace_seconds BETWEEN 1 AND 600)
	)`,
	`INSERT INTO temporary_room_settings (id, enabled, grace_seconds) VALUES (1, 0, 60)`,
	`CREATE TABLE temporary_room_creations (
		id           INTEGER PRIMARY KEY,
		principal_id INTEGER NOT NULL REFERENCES principals (id),
		created_at   INTEGER NOT NULL
	)`,
	`CREATE INDEX temporary_room_creations_by_principal ON temporary_room_creations (principal_id, created_at)`,
}

// ErrTemporaryRoomsOff is a room asked for while the feature is off (HTTP 409
// temporary_rooms_off). Nothing was written.
var ErrTemporaryRoomsOff = errors.New("store: temporary rooms are off")

// ErrRoomWithoutVoice is a room asked for on a server without LiveKit (HTTP 503
// voice_not_configured). Nothing was written.
var ErrRoomWithoutVoice = errors.New("store: a temporary room needs voice")

// ErrTemporaryRoomNotAllowed and ErrTemporaryRoomQuota are the two kinds of
// TemporaryRoomError: an act the channel does not allow (HTTP 409
// temporary_room_not_allowed) and a value over one of the four limits (HTTP
// 409 temporary_room_quota). Nothing was written.
var (
	ErrTemporaryRoomNotAllowed = errors.New("store: not allowed for a temporary room or its lobby")
	ErrTemporaryRoomQuota      = errors.New("store: over a temporary-room limit")
)

// TemporaryRoomError is a refused lobby, template or room write. Reason is a
// sentence for the caller. RoomID is the room an act was refused on, which the
// server audits (issue #3235); 0 when the refusal is about no one room.
type TemporaryRoomError struct {
	Err    error
	Reason string
	RoomID int64
}

func (e *TemporaryRoomError) Error() string { return e.Err.Error() + ": " + e.Reason }
func (e *TemporaryRoomError) Unwrap() error { return e.Err }

// TemporaryRoomSettings reads the feature switch and the grace period.
func (s *Store) TemporaryRoomSettings(ctx context.Context) (schema.TemporaryRoomSettingsV1, error) {
	return temporaryRoomSettingsTx(ctx, s.db)
}

// temporaryRoomSettingsTx reads the settings row. A missing row, or one that
// cannot be read, is an error and never "enabled": the feature stays closed.
func temporaryRoomSettingsTx(ctx context.Context, q execer) (schema.TemporaryRoomSettingsV1, error) {
	var out schema.TemporaryRoomSettingsV1
	if err := q.QueryRowContext(ctx, `SELECT enabled, grace_seconds FROM temporary_room_settings WHERE id = 1`).
		Scan(&out.Enabled, &out.GraceSeconds); err != nil {
		return schema.TemporaryRoomSettingsV1{}, fmt.Errorf("store: read temporary-room settings: %w", err)
	}
	if err := out.Validate(); err != nil {
		return schema.TemporaryRoomSettingsV1{}, fmt.Errorf("store: read temporary-room settings: %w", err)
	}
	return out, nil
}

// PutTemporaryRoomSettings applies a valid req in one IMMEDIATE transaction
// and returns the settings after it. The route guard asked
// change_server_settings; it is asked again under the write lock, so a
// permission removed since is seen (ErrPermissionDenied). An actorID of 0
// holds nothing and is refused. A change is audited
// temporary_room_settings_changed with both settings as they now are; a
// request that changes nothing writes nothing.
//
// Settings that leave the feature off close every live room in the same
// transaction, reason feature_off (03 §6.2). A room is never a reason to
// refuse the switch: it is the server-wide stop. The caller ends what is live
// of each room in Closed after the commit.
//
// The host's ceiling on grace_seconds is schema.MaxTemporaryRoomGraceSeconds,
// which has no flag: req.Validate refuses a value above it, and so does the
// column.
func (s *Store) PutTemporaryRoomSettings(ctx context.Context, actor string, actorID int64, req schema.PutTemporaryRoomSettingsRequestV1, now time.Time) (TemporaryRoomSettingsChange, error) {
	if err := req.Validate(); err != nil {
		return TemporaryRoomSettingsChange{}, err
	}
	var out schema.TemporaryRoomSettingsV1
	var closed []ClosedTemporaryRoom
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if err := requirePermissionTx(ctx, tx, actorID, schema.PermChangeServerSettings); err != nil {
			return err
		}
		cur, err := temporaryRoomSettingsTx(ctx, tx)
		if err != nil {
			return err
		}
		out = cur
		if req.Enabled != nil {
			out.Enabled = *req.Enabled
		}
		if req.GraceSeconds != nil {
			out.GraceSeconds = *req.GraceSeconds
		}
		if !out.Enabled {
			if closed, err = closeLiveTemporaryRoomsTx(ctx, tx, actor, schema.TemporaryRoomCloseFeatureOff, now.Truncate(time.Millisecond)); err != nil {
				return err
			}
		}
		if out == cur {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE temporary_room_settings SET enabled = ?, grace_seconds = ? WHERE id = 1`,
			boolInt(out.Enabled), out.GraceSeconds); err != nil {
			return fmt.Errorf("store: write temporary-room settings: %w", err)
		}
		return appendAuditEventTx(ctx, tx, actor, schema.AuditActionTemporaryRoomSettingsChanged, "server",
			fmt.Sprintf("enabled=%t grace_seconds=%d", out.Enabled, out.GraceSeconds), now)
	})
	if err != nil {
		return TemporaryRoomSettingsChange{}, err
	}
	return TemporaryRoomSettingsChange{Settings: out, Closed: closed}, nil
}

// TemporaryRoomSettingsChange is what PutTemporaryRoomSettings left: the
// settings, and the rooms it closed.
type TemporaryRoomSettingsChange struct {
	Settings schema.TemporaryRoomSettingsV1
	Closed   []ClosedTemporaryRoom
}

// lobbyColumns are a channel's temporary-room columns as scanChannel reads
// them.
type lobbyColumns struct {
	temporary                  sql.NullBool
	lobbyID, ownerID, capacity sql.NullInt64
	lobby                      bool
	namePattern, defaultAccess sql.NullString
	defaultCapacity            sql.NullInt64
}

// dest is where the columns are scanned, in channelColumns' order.
func (l *lobbyColumns) dest() []any {
	return []any{&l.temporary, &l.lobbyID, &l.ownerID, &l.capacity, &l.lobby, &l.namePattern, &l.defaultCapacity, &l.defaultAccess}
}

// fill sets c's temporary-room fields.
func (l *lobbyColumns) fill(c *Channel) {
	c.Temporary = l.temporary.Bool
	c.LobbyID, c.RoomOwnerID, c.Capacity = l.lobbyID.Int64, l.ownerID.Int64, l.capacity.Int64
	c.TemporaryRoomLobby = l.lobby
	t := schema.TemporaryRoomTemplateV1{NamePattern: l.namePattern.String, DefaultAccess: schema.TemporaryRoomAccess(l.defaultAccess.String)}
	if l.defaultCapacity.Valid {
		n := l.defaultCapacity.Int64
		t.DefaultCapacity = &n
	}
	if t != (schema.TemporaryRoomTemplateV1{}) {
		c.TemporaryRoomTemplate = &t
	}
}

// lobbyChangeTx is the lobby mark and template cur would have after req,
// where vis and archived are what the same request leaves the channel.
//
// Marking a channel, or giving it a template, needs it to be a public, live,
// ordinary channel (Q6): anything else is ErrTemporaryRoomNotAllowed. A
// template needs the mark, and unmarking drops it, so no channel keeps a
// template nobody sees. The template's default_capacity is held to
// temporary_room_max_capacity as it is now (ErrTemporaryRoomQuota); a limit
// that cannot be read refuses the write.
//
// A lobby that req makes private or archives stops being one: the mark and
// the template are cleared with the change, in the same audit row, and making
// it public again or restoring it brings neither back. A person marks it
// again. The AI admin restores a channel without an approval and may not mark
// a lobby, so a mark that returned by itself would let it make one. None of
// this happens to a lobby with a live room (refuseLobbyWithRoomsTx).
// ChannelSettings is the only write that archives a channel or makes one
// private (TestChannelStateWriters). Any other change that names neither
// leaves both alone.
//
// What the creation of a room (CreateTemporaryRoom) checks for itself, all of
// it inside the creating transaction, because each may have changed since the
// lobby was marked:
//
//   - the feature is enabled (temporaryRoomSettingsTx; an error refuses);
//   - the lobby is marked, public, unarchived and not itself temporary;
//   - the capacity the room would really get, wherever it came from (the
//     request, the template or a default), against temporary_room_max_capacity
//     now: the limit may have been lowered since the template was stored;
//   - the room's name as it is after {owner} is replaced, by the rules of any
//     channel name: a valid pattern does not make a valid name;
//   - the caller's own right to make a room and its quotas. A template is a
//     set of starting values. Reading one is never authority for anything.
func (s *Store) lobbyChangeTx(ctx context.Context, tx execer, cur Channel, req ChannelSettingsChange, vis schema.ChannelVisibility, archived bool) (bool, *schema.TemporaryRoomTemplateV1, error) {
	lobby, tmpl := cur.TemporaryRoomLobby, cur.TemporaryRoomTemplate
	if req.TemporaryRoomLobby != nil {
		lobby = *req.TemporaryRoomLobby
		if !lobby {
			tmpl = nil
		}
	}
	gives := req.TemporaryRoomTemplate != nil && *req.TemporaryRoomTemplate != (schema.TemporaryRoomTemplateV1{})
	switch {
	case gives:
		tmpl = req.TemporaryRoomTemplate
	case req.TemporaryRoomTemplate != nil:
		tmpl = nil
	}
	if !gives && (req.TemporaryRoomLobby == nil || !lobby) {
		if vis != schema.ChannelPublic || archived {
			return false, nil, nil
		}
		return lobby, tmpl, nil
	}
	refuse := func(reason string) (bool, *schema.TemporaryRoomTemplateV1, error) {
		return false, nil, &TemporaryRoomError{Err: ErrTemporaryRoomNotAllowed, Reason: reason}
	}
	switch {
	case !lobby:
		return refuse("only a lobby has a room template: mark the channel as a lobby too")
	case cur.Temporary:
		return refuse("a temporary room cannot be a lobby")
	case vis != schema.ChannelPublic:
		return refuse("a lobby must be a public channel: make it public first")
	case archived:
		return refuse("an archived channel cannot be a lobby: restore it first")
	}
	if gives && tmpl.DefaultCapacity != nil {
		most, err := s.temporaryRoomMaxCapacityTx(ctx, tx)
		if err != nil {
			return false, nil, err
		}
		if *tmpl.DefaultCapacity > int64(most) {
			return false, nil, &TemporaryRoomError{Err: ErrTemporaryRoomQuota,
				Reason: fmt.Sprintf("%s is %d in this community: default_capacity cannot be %d", schema.LimitTemporaryRoomMaxCapacity, most, *tmpl.DefaultCapacity)}
		}
	}
	return lobby, tmpl, nil
}

// writeLobbyTx stores the mark and the template where they differ from
// cur's, and returns each change as the channel_settings_changed detail says
// it. The name pattern is quoted with its spaces escaped, so that it is one
// field to a reader that splits the detail on spaces
// (settingsChangedVisibility), whatever is in it. strconv.Unquote gives the
// pattern back.
func writeLobbyTx(ctx context.Context, tx execer, cur Channel, lobby bool, tmpl *schema.TemporaryRoomTemplateV1) ([]string, error) {
	var was, is schema.TemporaryRoomTemplateV1
	if cur.TemporaryRoomTemplate != nil {
		was = *cur.TemporaryRoomTemplate
	}
	if tmpl != nil {
		is = *tmpl
	}
	capacity := func(t schema.TemporaryRoomTemplateV1) string {
		if t.DefaultCapacity == nil {
			return "none"
		}
		return fmt.Sprint(*t.DefaultCapacity)
	}
	access := func(t schema.TemporaryRoomTemplateV1) string {
		if t.DefaultAccess == "" {
			return "none"
		}
		return string(t.DefaultAccess)
	}
	// Quote already escapes every other character that separates fields.
	pattern := func(t schema.TemporaryRoomTemplateV1) string {
		return strings.ReplaceAll(strconv.Quote(t.NamePattern), " ", `\x20`)
	}
	var changes []string
	if lobby != cur.TemporaryRoomLobby {
		changes = append(changes, fmt.Sprintf("temporary_room_lobby=%t->%t", cur.TemporaryRoomLobby, lobby))
	}
	if is.NamePattern != was.NamePattern {
		changes = append(changes, fmt.Sprintf("temporary_room_template.name_pattern=%s->%s", pattern(was), pattern(is)))
	}
	if capacity(is) != capacity(was) {
		changes = append(changes, fmt.Sprintf("temporary_room_template.default_capacity=%s->%s", capacity(was), capacity(is)))
	}
	if access(is) != access(was) {
		changes = append(changes, fmt.Sprintf("temporary_room_template.default_access=%s->%s", access(was), access(is)))
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE channels SET temporary_room_lobby = ?, room_name_pattern = ?, room_default_capacity = ?, room_default_access = ? WHERE id = ?`,
		boolInt(lobby), sql.NullString{String: is.NamePattern, Valid: is.NamePattern != ""}, is.DefaultCapacity,
		sql.NullString{String: string(is.DefaultAccess), Valid: is.DefaultAccess != ""}, cur.ID); err != nil {
		return nil, fmt.Errorf("store: channel settings %d: set lobby: %w", cur.ID, err)
	}
	return changes, nil
}

// defaultRoomNamePattern names a room whose creator and lobby name none.
const defaultRoomNamePattern = roomOwnerPlaceholder + "'s room"

// roomOwnerPlaceholder is what a name pattern writes for the name of the
// person starting the room.
const roomOwnerPlaceholder = "{owner}"

// roomNameTries is how many names a pattern gives before the creation is
// refused: "Ada's room", then "Ada's room 2" and on.
const roomNameTries = 50

// roomCreationWindow is the window of temporary_room_creations_per_hour.
const roomCreationWindow = time.Hour

// CreateTemporaryRoom makes a temporary room from the lobby named lobby for
// callerID, its owner (03 §6.3, "Create"; issue #3234). Everything is read
// and written in one IMMEDIATE transaction, decided in this order:
//
//  1. the feature is on (ErrTemporaryRoomsOff);
//  2. the caller is a member of the community (ErrNotCommunityMember; an
//     agent or a guest never owns a room);
//  3. lobby is a lobby the caller is in (ErrNotFound, roomLobbyTx);
//  4. the caller holds create_temporary_rooms, which needs use_voice and no
//     voice brake (*PermissionError);
//  5. the server has voice, which it says with voice (ErrRoomWithoutVoice). A
//     room without it would never be seen empty or without its owner, so it
//     would never close by itself or pass on. As for every voice route, only
//     somebody who may otherwise do this is told;
//  6. the four quotas (temporaryRoomQuotaTx);
//  7. the name (*TemporaryRoomNameError, or ErrDuplicate for a name asked for
//     that is taken).
//
// A field req leaves out takes the lobby's template's, as it is now, and then
// the server's own: every person may join, and as many as the limit admits.
// The template gives starting values only, so a request may ask for more than
// its default_capacity, up to the limit, as the owner may the moment after.
//
// The room is written with its owner as its only member and manager, who does
// not decide approvals in it (addRoomOwnerTx), and is audited
// temporary_room_created. It writes no channel_created, so it counts against
// neither channels_per_day nor channels_per_member.
//
// A name asked for that is taken makes no room but counts as one of the
// caller's creations of the hour: the refusal says that a channel the caller
// may not know of has the name, so it is bounded, and no audit row repeats
// it.
func (s *Store) CreateTemporaryRoom(ctx context.Context, callerID int64, lobby string, voice bool, req schema.CreateTemporaryRoomRequestV1, now time.Time) (Channel, error) {
	if err := req.Validate(); err != nil {
		return Channel{}, err
	}
	now = now.Truncate(time.Millisecond)
	var room Channel
	var taken error
	err := s.withImmediateTx(ctx, func(tx execer) error {
		room, taken = Channel{}, nil
		settings, err := temporaryRoomSettingsTx(ctx, tx)
		if err != nil {
			return err
		}
		if !settings.Enabled {
			return ErrTemporaryRoomsOff
		}
		member, err := isMemberTx(ctx, tx, callerID)
		if err != nil {
			return err
		}
		if !member {
			return ErrNotCommunityMember
		}
		from, err := roomLobbyTx(ctx, tx, lobby, callerID)
		if err != nil {
			return err
		}
		if err := requirePermissionTx(ctx, tx, callerID, schema.PermCreateTemporaryRooms); err != nil {
			return err
		}
		if !voice {
			return ErrRoomWithoutVoice
		}
		var tmpl schema.TemporaryRoomTemplateV1
		if from.TemporaryRoomTemplate != nil {
			tmpl = *from.TemporaryRoomTemplate
		}
		asked := req.Capacity
		if asked == nil {
			asked = tmpl.DefaultCapacity
		}
		capacity, err := s.temporaryRoomQuotaTx(ctx, tx, callerID, asked, now)
		if err != nil {
			return err
		}
		owner, err := principalByIDTx(ctx, tx, callerID)
		if err != nil {
			return err
		}
		name, id := req.Name, int64(0)
		if name != "" {
			id, err = insertChannelTx(ctx, tx, name, now)
		} else {
			name, id, err = insertPatternRoomTx(ctx, tx, tmpl.NamePattern, owner.Name, now)
		}
		if errors.Is(err, ErrDuplicate) {
			// The failed insert wrote nothing; the count is kept.
			taken = err
			return recordRoomCreationTx(ctx, tx, callerID, now)
		}
		if err != nil {
			return err
		}
		access := req.Access
		if access == "" {
			access = tmpl.DefaultAccess
		}
		if access == "" {
			access = schema.TemporaryRoomMemberVisible
		}
		visibility := schema.ChannelPrivate
		if access == schema.TemporaryRoomMemberVisible {
			visibility = schema.ChannelPublic
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = ?, visibility = ? WHERE id = ?",
			from.ID, callerID, capacity, string(visibility), id); err != nil {
			return fmt.Errorf("store: create temporary room %d: %w", id, err)
		}
		if err := recordRoomCreationTx(ctx, tx, callerID, now); err != nil {
			return err
		}
		// The name last: it is quoted, and the only field a person writes.
		actor := principalActor(callerID)
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionTemporaryRoomCreated, channelSubject(id),
			fmt.Sprintf("lobby=%d owner=%s access=%s capacity=%d name=%q", from.ID, actor, access, capacity, name), now); err != nil {
			return err
		}
		if err := addRoomOwnerTx(ctx, tx, actor, id, callerID, now); err != nil {
			return err
		}
		if room, err = channelByIDTx(ctx, tx, id); err != nil {
			return err
		}
		room.Manages = true
		return nil
	})
	if err == nil {
		err = taken
	}
	if err != nil {
		return Channel{}, err
	}
	return room, nil
}

// ownedRoomsCountSQL counts the live temporary rooms one person owns, for
// temporary_rooms_owned_per_person: at a creation and at every change of owner
// (roomsOwnedTx).
const ownedRoomsCountSQL = "SELECT COUNT(*) FROM channels WHERE temporary = 1 AND archived_at IS NULL AND room_owner_id = ?"

// roomLobbyTx is the channel named name if callerID may start a room from it:
// it is marked as a lobby, public, not archived and not itself a temporary
// room, all as they are now, and the caller is in it. Anything else is
// ErrNotFound, as a private channel answers. A person banned from the lobby
// is not in it, whatever row a ban left behind (liveMembers).
func roomLobbyTx(ctx context.Context, tx execer, name string, callerID int64) (Channel, error) {
	ch, err := scanChannel(tx.QueryRowContext(ctx, "SELECT "+channelColumns+" FROM channels WHERE name = ?", name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, fmt.Errorf("store: find lobby: %w", ErrNotFound)
	}
	if err != nil {
		return Channel{}, fmt.Errorf("store: find lobby: %w", err)
	}
	in, err := isChannelMemberTx(ctx, tx, ch.ID, callerID)
	if err != nil {
		return Channel{}, err
	}
	if !in || !ch.TemporaryRoomLobby || ch.Visibility != schema.ChannelPublic || ch.Archived() || ch.Temporary {
		return Channel{}, fmt.Errorf("store: channel %d is no lobby of principal %d: %w", ch.ID, callerID, ErrNotFound)
	}
	return ch, nil
}

// temporaryRoomQuotaTx holds one more room of callerID's to the four limits
// as they are now, and returns the capacity it gets: asked, or the limit's
// when asked is nil. Over any of them it is ErrTemporaryRoomQuota, whose
// reason names the limit; a limit that cannot be read refuses the room.
// Closed (archived) rooms count against neither limit of live rooms.
func (s *Store) temporaryRoomQuotaTx(ctx context.Context, tx execer, callerID int64, asked *int64, now time.Time) (int64, error) {
	if _, err := tx.ExecContext(ctx, "DELETE FROM temporary_room_creations WHERE principal_id = ? AND created_at <= ?",
		callerID, now.Add(-roomCreationWindow).UnixMilli()); err != nil {
		return 0, fmt.Errorf("store: prune temporary-room creations of %d: %w", callerID, err)
	}
	for _, q := range []struct {
		limit schema.PermissionLimit
		read  func(context.Context, execer) (int, error)
		query string
		args  []any
		// says is the refusal's words for the count.
		says string
	}{
		{schema.LimitTemporaryRoomsOwnedPerPerson, s.temporaryRoomsOwnedPerPersonTx,
			ownedRoomsCountSQL, []any{callerID},
			"you own %d now"},
		{schema.LimitTemporaryRoomCreationsPerHour, s.temporaryRoomCreationsPerHourTx,
			"SELECT COUNT(*) FROM temporary_room_creations WHERE principal_id = ?", []any{callerID},
			"you asked for %d in the last hour"},
		{schema.LimitTemporaryRoomsAtOnce, s.temporaryRoomsAtOnceTx,
			"SELECT COUNT(*) FROM channels WHERE temporary = 1 AND archived_at IS NULL", nil,
			"%d are open now"},
	} {
		most, err := q.read(ctx, tx)
		if err != nil {
			return 0, err
		}
		var n int
		if err := tx.QueryRowContext(ctx, q.query, q.args...).Scan(&n); err != nil {
			return 0, fmt.Errorf("store: count for %s: %w", q.limit, err)
		}
		if n >= most {
			return 0, &TemporaryRoomError{Err: ErrTemporaryRoomQuota,
				Reason: fmt.Sprintf("%s is %d in this community: "+q.says, q.limit, most, n)}
		}
	}
	return s.roomCapacityTx(ctx, tx, asked)
}

// roomCapacityTx is the capacity a room gets when asked is asked for, held to
// temporary_room_max_capacity as it is now; nil is the limit itself.
func (s *Store) roomCapacityTx(ctx context.Context, tx execer, asked *int64) (int64, error) {
	most, err := s.temporaryRoomMaxCapacityTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	capacity := int64(most)
	if asked != nil {
		capacity = *asked
	}
	if capacity > int64(most) || capacity < schema.TemporaryRoomMinCapacity {
		return 0, &TemporaryRoomError{Err: ErrTemporaryRoomQuota,
			Reason: fmt.Sprintf("%s is %d in this community: a room cannot have a capacity of %d", schema.LimitTemporaryRoomMaxCapacity, most, capacity)}
	}
	return capacity, nil
}

// recordRoomCreationTx counts one creation of callerID's against
// temporary_room_creations_per_hour.
func recordRoomCreationTx(ctx context.Context, tx execer, callerID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO temporary_room_creations (principal_id, created_at) VALUES (?, ?)", callerID, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: count a temporary-room creation of %d: %w", callerID, err)
	}
	return nil
}

// TemporaryRoomNameError is a lobby's name pattern that, filled in, is no
// channel name: too long, say. Name is what it gave.
type TemporaryRoomNameError struct {
	Name string
	Err  error
}

func (e *TemporaryRoomNameError) Error() string {
	return fmt.Sprintf("store: the lobby's room name %q is not a channel name: %v", e.Name, e.Err)
}
func (e *TemporaryRoomNameError) Unwrap() error { return e.Err }

// insertPatternRoomTx inserts a channel named by pattern ("" for the server's
// own) with ownerName in it, held to the rule of any channel name as filled
// in: a valid pattern does not make a valid name. A name that is taken gets a
// number, so that a closed room, which keeps its name, stops nobody.
func insertPatternRoomTx(ctx context.Context, tx execer, pattern, ownerName string, now time.Time) (string, int64, error) {
	if pattern == "" {
		pattern = defaultRoomNamePattern
	}
	base := strings.TrimSpace(strings.ReplaceAll(pattern, roomOwnerPlaceholder, ownerName))
	var err error
	for n := 1; n <= roomNameTries; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s %d", base, n)
		}
		if err := (schema.CreateChannelRequest{Name: name}).Validate(); err != nil {
			return "", 0, &TemporaryRoomNameError{Name: name, Err: err}
		}
		var id int64
		id, err = insertChannelTx(ctx, tx, name, now)
		if err == nil {
			return name, id, nil
		}
		if errors.Is(err, ErrNameInvalid) {
			return "", 0, &TemporaryRoomNameError{Name: name, Err: err}
		}
		if !errors.Is(err, ErrDuplicate) {
			return "", 0, err
		}
	}
	return "", 0, err
}

// addRoomOwnerTx makes ownerID the only member of the room it just created,
// and its manager. It is the creator path of a temporary room, and not
// addChannelCreatorTx, whose creator decides the channel's approvals: a room's
// owner never does (03 §6.5), nor does anyone else in it
// (refuseRoomRightsTx). The provenance is that of any creator
// (membershipViaTx). Audited member_added and member_manage_granted, as a
// channel's creator is.
func addRoomOwnerTx(ctx context.Context, tx execer, actor string, roomID, ownerID int64, now time.Time) error {
	via, err := membershipViaTx(ctx, tx, pathCreator, roomID, ownerID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, manages_ordinary, via) VALUES (?, ?, ?, ?, 0, 1, ?, ?)",
		roomID, ownerID, ownerID, now.UnixMilli(), boolInt(via.Ordinary()), string(via)); err != nil {
		return fmt.Errorf("store: add owner %d to temporary room %d: %w", ownerID, roomID, err)
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(roomID), memberDetail(ownerID)+" can_decide=0", now); err != nil {
		return err
	}
	return appendAuditEventTx(ctx, tx, actor, AuditMemberManageGranted, channelSubject(roomID), memberDetail(ownerID), now)
}

// managesSQL is whether the membership row aliased m manages its channel, as
// an SQL condition: the one read of the manages column. In a temporary room it
// needs more than the column: the member must be the room's owner
// (channels.room_owner_id), so a manager grant that outlived an ownership, or
// was never one, is no standing in a room (issue #3234). Ownership alone is
// none either. m is an alias written in the statement, never text of a
// caller's.
func managesSQL(m string) string {
	return "(" + m + ".manages = 1 AND NOT EXISTS (SELECT 1 FROM channels AS rc WHERE rc.id = " + m + ".channel_id AND rc.temporary = 1 AND rc.room_owner_id IS NOT " + m + ".principal_id))"
}

// refuseRoomRightsTx refuses a write that would give somebody the right to
// decide approvals in a temporary room, or would grant or take a manager grant
// there (ErrTemporaryRoomNotAllowed), whoever asks: nobody decides in a room,
// and its one manager is its owner, who changes by a transfer (issue #3237).
// canDecide and manages are the write's, nil when it names neither. It
// reports whether channelID is a temporary room.
func refuseRoomRightsTx(ctx context.Context, tx execer, channelID int64, canDecide, manages *bool) (bool, error) {
	room, err := isTemporaryRoomTx(ctx, tx, channelID)
	if err != nil || !room {
		return false, err
	}
	switch {
	case canDecide != nil && *canDecide:
		return true, roomRefusal(channelID, "nobody decides approvals in a temporary room")
	case manages != nil:
		return true, roomRefusal(channelID, "a temporary room is managed by its owner only")
	}
	return true, nil
}

// refuseRoomApprovalChannelTx refuses channelID as a channel approvals are
// raised in (ErrTemporaryRoomNotAllowed) when it is a temporary room: nobody
// decides in one, and it ends when it is empty (03 §6.5, §6.8).
func refuseRoomApprovalChannelTx(ctx context.Context, tx execer, channelID int64) error {
	return refuseRoomTx(ctx, tx, channelID, "a temporary room cannot be an approval channel")
}

// isTemporaryRoomTx reports whether channelID is a temporary room. No channel
// is none.
func isTemporaryRoomTx(ctx context.Context, tx execer, channelID int64) (bool, error) {
	var room bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM channels WHERE id = ? AND temporary = 1)", channelID).Scan(&room); err != nil {
		return false, fmt.Errorf("store: check whether channel %d is a temporary room: %w", channelID, err)
	}
	return room, nil
}

// roomProtectedTargetTx refuses, with ErrManagerRefused, an act of a manager's
// standing on targetID in a temporary room when the target is an owner or
// holds manage_channels (03 §6.5): a room's owner can neither remove nor ban
// one, nor stop their voice. Elsewhere it refuses nothing.
func roomProtectedTargetTx(ctx context.Context, tx execer, channelID, targetID int64) error {
	room, err := isTemporaryRoomTx(ctx, tx, channelID)
	if err != nil || !room {
		return err
	}
	// An owner holds every permission (principalHolds).
	protected, err := permittedTx(ctx, tx, targetID, schema.PermManageChannels)
	if err != nil {
		return err
	}
	if protected {
		return ErrManagerRefused
	}
	return nil
}

// roomVoiceStandingTx is actorID's standing to stop voice in channelID or to
// mute somebody there (MuteInVoice), and to end it when it is a temporary room
// (EndTemporaryRoom):
// memberActorStandingTx's and, in a temporary room, a manager's for a manager
// of the room's lobby (03 §6.7). A lobby manager need not be in the room and
// is no manager of it while it has an owner: this answer is for those acts and
// nothing else. An ownerless room's is roomManagerStandingTx's.
func roomVoiceStandingTx(ctx context.Context, tx execer, channelID, actorID int64) (memberActorStanding, error) {
	standing, err := memberActorStandingTx(ctx, tx, channelID, actorID)
	if !errors.Is(err, ErrManagerRefused) {
		return standing, err
	}
	ch, chErr := channelByIDTx(ctx, tx, channelID)
	if chErr != nil {
		return 0, chErr
	}
	if !ch.Temporary || ch.LobbyID == 0 {
		return 0, err
	}
	return memberActorStandingTx(ctx, tx, ch.LobbyID, actorID)
}

// TemporaryRoomUpdate is what UpdateTemporaryRoom did. Changed is false when
// the room already was as asked: nothing was written. Removed is who a switch
// to member-visible took out because a ban bars them; the caller ends their
// live subscriptions and media.
type TemporaryRoomUpdate struct {
	Room    Channel
	Changed bool
	Removed []int64
}

// UpdateTemporaryRoom changes a live room's name, access and capacity (03
// §6.4, §6.5) in one IMMEDIATE transaction. An id that is no temporary room is
// ErrNotFound. The caller of opt (0 with authentication off) must stand there as its owner or
// as a holder of manage_channels or, while it has no owner, as a manager of its
// lobby (roomManagerStandingTx, ErrManagerRefused), read under the write lock; a
// closed room is ErrChannelArchived. A manager of the lobby may close an
// ownerless room to all but the invited, and may not open an invite-only one
// (ErrManagerRefused), since that would let them read it (§6.7). The name
// goes through the one rename of any channel (renameChannelTx), so the owner's
// renames are bounded and audited as a channel manager's are, and ErrDuplicate
// is the caller's to record (RecordChannelRenameRefused). The capacity is held
// to temporary_room_max_capacity as it is now, for everyone, and audited
// channel_settings_changed; a room keeps a capacity from before the limit was
// lowered until it is changed. The access is switchRoomAccessTx's (issue
// #3235). Any refusal writes nothing.
func (s *Store) UpdateTemporaryRoom(ctx context.Context, actor string, id int64, req schema.PutTemporaryRoomRequestV1, now time.Time, opt ChannelRenameOptions) (TemporaryRoomUpdate, error) {
	if err := req.Validate(); err != nil {
		return TemporaryRoomUpdate{}, err
	}
	now = now.Truncate(time.Millisecond)
	var out TemporaryRoomUpdate
	var moved []RoomOwnerChange
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, moved = TemporaryRoomUpdate{}, nil
		room, err := channelByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if !room.Temporary {
			return fmt.Errorf("store: channel %d is no temporary room: %w", id, ErrNotFound)
		}
		_, byLobby, err := roomManagerStandingTx(ctx, tx, id, opt.CallerID)
		if err != nil {
			return err
		}
		if room.Archived() {
			return ErrChannelArchived
		}
		// A lobby manager who opened an invite-only room could walk in and
		// read it.
		if byLobby && req.Access != nil && *req.Access != schema.TemporaryRoomInviteOnly && roomAccess(room) == schema.TemporaryRoomInviteOnly {
			return ErrManagerRefused
		}
		if req.Access != nil {
			out.Removed, out.Changed, err = s.switchRoomAccessTx(ctx, tx, &moved, actor, opt.CallerID, room, *req.Access, now)
			if err != nil {
				return err
			}
			if room, err = channelByIDTx(ctx, tx, id); err != nil {
				return err
			}
		}
		if req.Capacity != nil && *req.Capacity != room.Capacity {
			capacity, err := s.roomCapacityTx(ctx, tx, req.Capacity)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET capacity = ? WHERE id = ?", capacity, id); err != nil {
				return fmt.Errorf("store: set capacity of temporary room %d: %w", id, err)
			}
			if err := appendAuditEventTx(ctx, tx, actor, AuditChannelSettingsChanged, channelSubject(id),
				fmt.Sprintf("capacity=%d->%d", room.Capacity, capacity), now); err != nil {
				return err
			}
			room.Capacity, out.Changed = capacity, true
		}
		if req.Name != nil {
			renamed, err := renameChannelTx(ctx, tx, actor, id, room.Name, *req.Name, now, opt)
			if err != nil {
				return err
			}
			room.Name = renamed.Channel.Name
			out.Changed = out.Changed || renamed.Changed
		}
		out.Room = room
		return nil
	})
	if err != nil {
		return TemporaryRoomUpdate{}, err
	}
	s.announceRoomOwners(moved)
	return out, nil
}
