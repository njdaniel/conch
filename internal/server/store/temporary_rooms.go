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
// §6.2). Nothing here makes a room or lets anyone into one: creation is
// issue #3234, which reads what this file stores. The four quotas are limits
// (limits.go, temporaryRoomCeilingTx).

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

// ErrTemporaryRoomNotAllowed and ErrTemporaryRoomQuota are the two kinds of
// TemporaryRoomError: an act the channel does not allow (HTTP 409
// temporary_room_not_allowed) and a value over one of the four limits (HTTP
// 409 temporary_room_quota). Nothing was written.
var (
	ErrTemporaryRoomNotAllowed = errors.New("store: not allowed for a temporary room or its lobby")
	ErrTemporaryRoomQuota      = errors.New("store: over a temporary-room limit")
)

// TemporaryRoomError is a refused lobby or template change. Reason is a
// sentence for the caller.
type TemporaryRoomError struct {
	Err    error
	Reason string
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
// The host's ceiling on grace_seconds is schema.MaxTemporaryRoomGraceSeconds,
// which has no flag: req.Validate refuses a value above it, and so does the
// column.
func (s *Store) PutTemporaryRoomSettings(ctx context.Context, actor string, actorID int64, req schema.PutTemporaryRoomSettingsRequestV1, now time.Time) (schema.TemporaryRoomSettingsV1, error) {
	if err := req.Validate(); err != nil {
		return schema.TemporaryRoomSettingsV1{}, err
	}
	var out schema.TemporaryRoomSettingsV1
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
		return schema.TemporaryRoomSettingsV1{}, err
	}
	return out, nil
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
// a lobby, so a mark that returned by itself would let it make one.
// ChannelSettings is the only write that archives a channel or makes one
// private (TestChannelStateWriters). Any other change that names neither
// leaves both alone.
//
// What the creation of a room (issue #3234) must check for itself, all of it
// inside the creating transaction, because each may have changed since the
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
