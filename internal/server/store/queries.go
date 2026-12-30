package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrNotFound is returned when a requested store entity does not exist.
var ErrNotFound = errors.New("store: not found")

// ErrDuplicate is returned when a create operation violates a uniqueness
// constraint (e.g. a channel or principal name that already exists).
var ErrDuplicate = errors.New("store: duplicate")

// isUniqueConstraintErr reports whether err is a SQLite UNIQUE constraint
// failure. Error.Code carries the extended result code.
func isUniqueConstraintErr(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// PrincipalKind distinguishes humans from agents (ADR-000 D1).
type PrincipalKind string

const (
	PrincipalHuman PrincipalKind = "human"
	PrincipalAgent PrincipalKind = "agent"
)

// Role is a principal's administrative role (issue #89). Operators administer
// the instance; members do not. It is not a wire field of PrincipalV0.
type Role string

const (
	RoleOperator Role = "operator"
	RoleMember   Role = "member"
)

// Principal is a human or agent identity.
type Principal struct {
	ID        int64
	Kind      PrincipalKind
	Name      string
	Role      Role
	Owner     bool
	CreatedAt time.Time
	// DisabledAt is when the principal was disabled (issue #101); nil means
	// enabled. A disabled principal cannot authenticate.
	DisabledAt *time.Time
	// HiddenAt is when the principal was hidden (issue #445); nil means not
	// hidden. A hidden principal is always disabled.
	HiddenAt *time.Time
	// InvitedBy and InviteID are the principal and the invite this account
	// came through (issue #436); zero for an account no invite made.
	InvitedBy int64
	InviteID  int64
	// MayInvite is the right to make personal invites. Operators may always
	// invite whatever this says; nobody else holds it until granted.
	MayInvite bool
	// agentGrant is the agent-grantable permissions an agent holds by its
	// manifest (issue #1326, ai-administrators §3.2 rule 1a), one bit per
	// catalog position, filled only by withAgentGrantTx. Zero, the value of
	// every principal read any other way, holds nothing: a reader that never
	// loads the grant fails closed. A bitmask keeps Principal comparable.
	agentGrant uint64
	// VoiceAllowed is whether the principal may use voice. True for every
	// account unless an invite made without it. Every voice route refuses a
	// person without it (voicePresenceChannel, internal/server/voice.go).
	VoiceAllowed bool
	// GuestState is the state of the principal's guest visit (issue #705):
	// active while it is a guest, ended or converted after, and empty for a
	// principal that never was one. It is read from guest_visits, never
	// from the name.
	GuestState schema.GuestState
}

// IsOwner reports whether p is an operator holding the owner mark (issue #788,
// docs/design/delegated-administration.md §1).
func (p Principal) IsOwner() bool { return p.Role == RoleOperator && p.Owner }

// ownerProtectedTx rechecks the target inside a write transaction. A missing
// principal is left to the caller's usual not-found or idempotent path.
func ownerProtectedTx(ctx context.Context, tx execer, principalID int64, forbidOwner bool) error {
	if !forbidOwner {
		return nil
	}
	var role string
	var owner bool
	switch err := tx.QueryRowContext(ctx, "SELECT role, owner FROM principals WHERE id = ?", principalID).Scan(&role, &owner); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("store: recheck owner %d: %w", principalID, err)
	}
	if Role(role) == RoleOperator && owner {
		return ErrOwnerProtected
	}
	return nil
}

// IsGuest reports whether p is a guest now: its visit is active. A converted
// guest is a member; an ended one can no longer authenticate.
func (p Principal) IsGuest() bool { return p.GuestState == schema.GuestStateActive }

// guestTarget reports whether p is, or was and never stopped being, a guest:
// its visit is active or ended. Such a principal may be given no credential,
// link, name or hide; a converted one is a member like any other.
func (p Principal) guestTarget() bool {
	return p.GuestState == schema.GuestStateActive || p.GuestState == schema.GuestStateEnded
}

// Channel is a named message stream.
type Channel struct {
	ID        int64
	Name      string
	CreatedAt time.Time
	// Manages is whether the listing principal holds the channel manager
	// grant on this channel (ListChannelsForPrincipal, issue #789, ADR-010
	// §3.2); false on reads that are not bound to a principal.
	Manages bool
	// Visibility is public or private, and IsDefault whether new members
	// start in the channel (migration 40, ADR-013 decisions 2 and 5). A
	// default channel is always public. Nothing reads them for
	// authorization until channel settings and the directory ship (I3a,
	// I3b).
	Visibility schema.ChannelVisibility
	IsDefault  bool
	// ArchivedAt is when the channel was archived (migration 41, issue
	// #844), at one-second precision; the zero time while it is live. An
	// archived channel refuses every write the guards of this package name
	// (ErrChannelArchived) and keeps its history, members and read state.
	ArchivedAt time.Time
	// Topic is the channel's one-line topic (migration 47, issue #1503); ""
	// when it has none.
	Topic   string
	Posting schema.ChannelPosting
	// The temporary-room fields (migration 94, issue #3233). Temporary is
	// true on a temporary room, LobbyID the lobby it was made from,
	// RoomOwnerID its owner (0 for none) and Capacity the most people it
	// admits (CreateTemporaryRoom). TemporaryRoomLobby marks a lobby, and
	// TemporaryRoomTemplate is its room template, nil for none.
	Temporary             bool
	LobbyID               int64
	RoomOwnerID           int64
	Capacity              int64
	TemporaryRoomLobby    bool
	TemporaryRoomTemplate *schema.TemporaryRoomTemplateV1
}

// Archived reports whether the channel is archived.
func (c Channel) Archived() bool { return !c.ArchivedAt.IsZero() }

// ErrChannelArchived is a write to an archived channel (HTTP 409
// channel_archived, issue #844). Every guard answers it from inside the
// transaction that would have written, so no route can miss it.
var ErrChannelArchived = errors.New("store: channel is archived")

// ErrChannelArchiveDefault is an archive of a channel that is, or in the same
// request becomes, a default channel (HTTP 409 channel_archive_default).
var ErrChannelArchiveDefault = errors.New("store: a default channel cannot be archived")

// channelNotArchivedTx is the archived guard (issue #844): it answers
// ErrChannelArchived when the channel is archived, from inside the
// transaction that would write, and nil for a live channel. A channel that
// does not exist is nil too: the caller's own existence check answers it, so
// this guard adds no second answer for the callers that have none. Callers
// run it only after they have established that the caller may see the
// channel, so the answer leaks nothing to a non-member.
func channelNotArchivedTx(ctx context.Context, tx execer, channelID int64) error {
	var archived sql.NullInt64
	switch err := tx.QueryRowContext(ctx, "SELECT archived_at FROM channels WHERE id = ?", channelID).Scan(&archived); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("store: read archive state of channel %d: %w", channelID, err)
	}
	if archived.Valid {
		return ErrChannelArchived
	}
	return nil
}

// channelColumns are the channel columns every Channel reader selects, in
// scanChannel's order.
const channelColumns = "id, name, created_at, visibility, is_default, archived_at, topic, posting, " +
	"temporary, lobby_id, room_owner_id, capacity, temporary_room_lobby, room_name_pattern, room_default_capacity, room_default_access"

// channelColumnsOfC are channelColumns for a query that joins channels as c.
const channelColumnsOfC = "c.id, c.name, c.created_at, c.visibility, c.is_default, c.archived_at, c.topic, c.posting, " +
	"c.temporary, c.lobby_id, c.room_owner_id, c.capacity, c.temporary_room_lobby, c.room_name_pattern, c.room_default_capacity, c.room_default_access"

// scanChannel reads one row of channelColumns.
func scanChannel(scan func(dest ...any) error) (Channel, error) {
	var c Channel
	var created int64
	var vis string
	var archived sql.NullInt64
	var rooms lobbyColumns
	if err := scan(append([]any{&c.ID, &c.Name, &created, &vis, &c.IsDefault, &archived, &c.Topic, &c.Posting}, rooms.dest()...)...); err != nil {
		return Channel{}, err
	}
	rooms.fill(&c)
	c.CreatedAt = time.UnixMilli(created)
	if archived.Valid {
		c.ArchivedAt = time.Unix(archived.Int64, 0)
	}
	c.Visibility = schema.ChannelVisibility(vis)
	return c, nil
}

// Message is a single rendered message in a channel, with an optional typed
// machine payload.
type Message struct {
	ID        int64
	ChannelID int64
	AuthorID  int64
	Body      string
	Payload   *schema.Payload
	CreatedAt time.Time
	// Audience is nil for a channel-wide message. For a scoped message it is
	// the wire form: a net audience carries only the net id, a principals
	// audience the full normalized list including the author. The resolved
	// recipients of a net message are deliberately not part of a Message; they
	// are stored and returned only by InsertScopedMessage for fan-out.
	Audience *schema.Audience
	// ThreadRootID is the message this one replies to; zero when it is not a reply.
	ThreadRootID int64
	// GuestAuthor is the attribution stored with a message its author posted
	// as a guest (issue #705), nil for every other message. It never
	// changes, whatever the author does or is called later.
	GuestAuthor *schema.GuestAttributionV1
	// EditedAt is when the author last changed Body (issue #845); zero for
	// a message never edited. It is always after CreatedAt and only grows.
	EditedAt time.Time
	// Removed is true for a message its author or a moderator removed
	// (docs/design/moderation.md section 7). Body is the fixed tombstone, Payload is
	// nil and EditedAt zero: the store never hands out the original.
	Removed bool
	// RemovedByAuthor records use of the author route, rather than moderation.
	RemovedByAuthor bool
}

// AuditEvent is one append-only entry in the audit log. Actor is free text
// (e.g. "principal:3" or "system") rather than a foreign key so the log
// outlives whatever it refers to.
type AuditEvent struct {
	ID        int64
	Actor     string
	Action    string
	Subject   string
	Detail    string
	CreatedAt time.Time
	// Sponsor is the agent actor's sponsor when the row was written,
	// "principal:<id>", or "" (issue #3149, audit.go).
	Sponsor string
}

// CreatePrincipal is CreatePrincipalAs without the audit row. It is for
// seeding a store in tests; no route creates a principal through it
// (TestCreatesAreAudited in the server package checks). An agent it makes is
// sponsored by the lowest-id eligible owner, as the host's are; with none it
// has no sponsor, and is refused at use until an owner gives it one (issue
// #3148, setCreatedAgentSponsorTx).
func (s *Store) CreatePrincipal(ctx context.Context, kind PrincipalKind, name string) (Principal, error) {
	principal, _, err := s.createPrincipal(ctx, "", kind, name, nil, 0)
	return principal, err
}

// CreatePrincipalAs registers a human or agent identity and writes
// principal_created (detail kind=<kind>), attributed to actor, in the
// creating transaction (issue #445). Names are unique by their key (issue
// #441): a name that clashes with an existing one, by case or by look-alike
// characters, or that is reserved for hidden principals, is ErrDuplicate; a
// name with nothing a reader can see is ErrNameInvalid.
//
// An agent is given its sponsor in the same transaction (issue #3148,
// setCreatedAgentSponsorTx): the principal actor that creates it, or for the
// host ("system") the lowest-id eligible owner. No agent is made without
// one: a creator that may not sponsor, an agent among them, is
// ErrSponsorNotEligible and nothing is written.
func (s *Store) CreatePrincipalAs(ctx context.Context, actor string, kind PrincipalKind, name string) (Principal, error) {
	if actor == "" {
		return Principal{}, errors.New("store: create principal: an actor is required")
	}
	principal, _, err := s.createPrincipal(ctx, actor, kind, name, nil, 0)
	return principal, err
}

// CreateAgentSponsoredAs is CreatePrincipalAs for an agent the host makes
// with a named sponsor (conchd ai-admin create --sponsor, issue #3148):
// sponsorID must be eligible now, or the agent is not made
// (ErrSponsorNotEligible). Only the host ("system") names a sponsor this
// way; a principal actor sponsors what it creates.
func (s *Store) CreateAgentSponsoredAs(ctx context.Context, actor, name string, sponsorID int64) (Principal, error) {
	if actor == "" {
		return Principal{}, errors.New("store: create principal: an actor is required")
	}
	principal, _, err := s.createPrincipal(ctx, actor, PrincipalAgent, name, nil, sponsorID)
	return principal, err
}

// ErrExternalRefConflict is a create replay whose reference belongs to the other kind.
var ErrExternalRefConflict = errors.New("store: external reference belongs to a principal of a different kind")

// CreatePrincipalWithRefAs creates a principal with an external reference, or
// returns its current row with created false when the reference and kind match.
func (s *Store) CreatePrincipalWithRefAs(ctx context.Context, actor string, kind PrincipalKind, name string, externalRef *string) (Principal, bool, error) {
	if actor == "" {
		return Principal{}, false, errors.New("store: create principal: an actor is required")
	}
	return s.createPrincipal(ctx, actor, kind, name, externalRef, 0)
}

// createPrincipal is CreatePrincipalAs, with no audit row when actor is
// empty. sponsorID is the sponsor the host names for an agent, or 0 for the
// creation rule's own (setCreatedAgentSponsorTx).
func (s *Store) createPrincipal(ctx context.Context, actor string, kind PrincipalKind, name string, externalRef *string, sponsorID int64) (Principal, bool, error) {
	if kind != PrincipalHuman && kind != PrincipalAgent {
		return Principal{}, false, fmt.Errorf("store: invalid principal kind %q", kind)
	}
	if externalRef != nil {
		if err := schema.ValidateExternalRef(*externalRef); err != nil {
			return Principal{}, false, err
		}
	}
	// SQLite stores timestamps at millisecond precision. Normalize the
	// returned value to the same precision so a create response exactly
	// describes what a subsequent read returns.
	now := time.Now().Truncate(time.Millisecond)
	principal := Principal{Kind: kind, Name: name, Role: RoleMember, CreatedAt: now, VoiceAllowed: true}
	created := false
	// IMMEDIATE, so the clash check and the insert are one step: a second
	// create of the same key waits for this one and then sees its row.
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if actor != "" {
			// The route guard asked manage_members; ask again under the write
			// lock (G04). An empty actor is the unaudited seeding path.
			if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
				return err
			}
		}
		if externalRef != nil {
			existing, found, err := principalByExternalRefTx(ctx, tx, *externalRef)
			if err != nil {
				return err
			}
			if found {
				if existing.Kind != kind {
					return ErrExternalRefConflict
				}
				principal = existing
				return nil
			}
		}
		keys, err := s.claimNameTx(ctx, tx, name, 0)
		if err != nil {
			return err
		}
		var ref any
		if externalRef != nil {
			ref = *externalRef
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO principals (kind, name, name_key, name_skel, created_at, external_ref) VALUES (?, ?, ?, ?, ?, ?)",
			string(kind), name, keys.Folded, keys.Skeletal, now.UnixMilli(), ref)
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("store: create principal %q: %w", name, ErrDuplicate)
		}
		if err != nil {
			return fmt.Errorf("store: create principal %q: %w", name, err)
		}
		if principal.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("store: create principal %q: %w", name, err)
		}
		created = true
		if actor != "" {
			detail := "kind=" + string(kind)
			if externalRef != nil {
				detail += " external_ref_set=true"
			}
			if err := appendAuditEventTx(ctx, tx, actor, AuditPrincipalCreated, principalActor(principal.ID), detail, now); err != nil {
				return err
			}
		}
		if kind != PrincipalAgent {
			return nil
		}
		// No agent without a sponsor (issue #3148): set here, in the
		// creating transaction, or the agent is not made.
		return setCreatedAgentSponsorTx(ctx, tx, actor, principal.ID, sponsorID, now)
	})
	if err != nil {
		return Principal{}, false, err
	}
	return principal, created, nil
}

// principalByExternalRefTx finds the current row for an exact reference,
// including disabled and hidden principals.
func principalByExternalRefTx(ctx context.Context, tx execer, externalRef string) (Principal, bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM principals WHERE external_ref = ?", externalRef).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, false, nil
	}
	if err != nil {
		return Principal{}, false, fmt.Errorf("store: find principal by external reference: %w", err)
	}
	principal, err := principalByIDTx(ctx, tx, id)
	return principal, err == nil, err
}

// CreateChannel creates a named channel with no members and no audit row. It
// is for seeding a store in tests; the route creates channels through
// CreateChannelAs (TestCreatesAreAudited in the server package checks).
// Names are unique by their keys (ErrDuplicate; claimChannelNameTx), and a
// name with empty keys is ErrNameInvalid.
func (s *Store) CreateChannel(ctx context.Context, name string) (Channel, error) {
	// SQLite stores timestamps at millisecond precision. Normalize the
	// returned value to the same precision so a create response exactly
	// describes what a subsequent read returns.
	now := time.Now().Truncate(time.Millisecond)
	var id int64
	err := s.withImmediateTx(ctx, func(tx execer) error {
		var err error
		id, err = insertChannelTx(ctx, tx, name, now)
		return err
	})
	if err != nil {
		return Channel{}, err
	}
	return Channel{ID: id, Name: name, CreatedAt: now, Visibility: schema.ChannelPrivate, Posting: schema.ChannelPostingEveryone}, nil
}

// ChannelByName returns the channel with name. It returns ErrNotFound when no
// such channel exists.
func (s *Store) ChannelByName(ctx context.Context, name string) (Channel, error) {
	ch, err := scanChannel(s.db.QueryRowContext(ctx,
		"SELECT "+channelColumns+" FROM channels WHERE name = ?", name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, fmt.Errorf("store: find channel %q: %w", name, ErrNotFound)
	}
	if err != nil {
		return Channel{}, fmt.Errorf("store: find channel %q: %w", name, err)
	}
	return ch, nil
}

// ListChannels returns every channel ordered by id ascending. It returns an
// empty, non-nil slice when there are none.
func (s *Store) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+channelColumns+" FROM channels ORDER BY id ASC")
	if err != nil {
		return nil, fmt.Errorf("store: list channels: %w", err)
	}
	defer func() { _ = rows.Close() }()
	channels := []Channel{}
	for rows.Next() {
		ch, err := scanChannel(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: scan channel: %w", err)
		}
		channels = append(channels, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list channels: %w", err)
	}
	return channels, nil
}

// ChannelByID returns the channel with id. It returns ErrNotFound when no
// such channel exists.
func (s *Store) ChannelByID(ctx context.Context, id int64) (Channel, error) {
	ch, err := scanChannel(s.db.QueryRowContext(ctx,
		"SELECT "+channelColumns+" FROM channels WHERE id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, fmt.Errorf("store: find channel %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return Channel{}, fmt.Errorf("store: find channel %d: %w", id, err)
	}
	return ch, nil
}

// PrincipalByID returns the principal with id. It returns ErrNotFound when no
// such principal exists.
func (s *Store) PrincipalByID(ctx context.Context, id int64) (Principal, error) {
	p, found, err := queryPrincipal(ctx, s.db, id)
	if err == nil && !found {
		err = fmt.Errorf("store: find principal %d: %w", id, ErrNotFound)
	}
	return p, err
}

// queryPrincipal reads principal id through q, a database or a transaction.
// found is false, with no error, when there is none.
func queryPrincipal(ctx context.Context, q execer, id int64) (p Principal, found bool, err error) {
	var kind, role string
	var createdAt int64
	var disabledAt, hiddenAt, invitedBy, inviteID sql.NullInt64
	var guest sql.NullString
	err = q.QueryRowContext(ctx,
		`SELECT id, kind, name, role, owner, created_at, disabled_at, hidden_at, invited_by, invite_id, may_invite, voice_allowed,
		        (SELECT state FROM guest_visits WHERE principal_id = principals.id)
		 FROM principals WHERE id = ?`, id,
	).Scan(&p.ID, &kind, &p.Name, &role, &p.Owner, &createdAt, &disabledAt, &hiddenAt, &invitedBy, &inviteID, &p.MayInvite, &p.VoiceAllowed, &guest)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, false, nil
	}
	if err != nil {
		return Principal{}, false, fmt.Errorf("store: find principal %d: %w", id, err)
	}
	p.Kind = PrincipalKind(kind)
	p.Role = Role(role)
	p.CreatedAt = time.UnixMilli(createdAt)
	p.InvitedBy = invitedBy.Int64
	p.InviteID = inviteID.Int64
	p.GuestState = schema.GuestState(guest.String)
	if disabledAt.Valid {
		t := time.UnixMilli(disabledAt.Int64)
		p.DisabledAt = &t
	}
	if hiddenAt.Valid {
		t := time.UnixMilli(hiddenAt.Int64)
		p.HiddenAt = &t
	}
	return p, true, nil
}

// InsertMessage appends a message to a channel. The channel and author must
// exist (enforced by foreign keys).
func (s *Store) InsertMessage(ctx context.Context, channelID, authorID int64, body string) (Message, error) {
	return s.InsertMessageV1(ctx, channelID, authorID, body, nil)
}

// InsertMessageV1 appends a message and its author-attributed audit event in
// one transaction. The payload is stored opaquely for forward compatibility.
func (s *Store) InsertMessageV1(
	ctx context.Context, channelID, authorID int64, body string, payload *schema.Payload, origin ...PostingOrigin,
) (Message, error) {
	// SQLite stores message timestamps at millisecond precision. Normalize the
	// returned value to the same precision so a POST response exactly describes
	// what a subsequent read returns.
	now := time.Now().Truncate(time.Millisecond)
	var id int64
	var guest *schema.GuestAttributionV1
	// BEGIN IMMEDIATE, like the scoped insert: the message insert fires the
	// full-text index trigger (migration 15), and with a deferred transaction
	// concurrent posts failed with SQLITE_BUSY that the busy timeout does not
	// retry. Taking the write lock first makes them queue instead.
	err := s.withImmediateTx(ctx, func(tx execer) error {
		var err error
		if id, err = insertChannelWideTx(ctx, tx, channelID, authorID, body, payload, 0, now, origin...); err != nil {
			return err
		}
		guest, err = guestAuthorTx(ctx, tx, id)
		return err
	})
	if err != nil {
		return Message{}, err
	}
	return Message{ID: id, ChannelID: channelID, AuthorID: authorID, Body: body, Payload: payload, CreatedAt: now, GuestAuthor: guest}, nil
}

// insertChannelWideTx stores a channel-wide message (a reply to a channel-wide
// root when rootID is not zero), its author-attributed audit event and any file
// it attaches, in the caller's transaction, and returns its id.
func insertChannelWideTx(
	ctx context.Context, tx execer, channelID, authorID int64, body string, payload *schema.Payload, rootID int64, now time.Time, origin ...PostingOrigin,
) (int64, error) {
	// A payload only the server may author is refused here, in the insert
	// every channel-wide post, reply and webhook post ends in (issue #1345).
	if payload != nil && schema.ReservedMessagePayload(payload.Schema) {
		return 0, ErrReservedPayload
	}
	// The archived guard of every channel-wide post, reply and webhook post
	// (issue #844): this is one of the two INSERT INTO messages.
	if err := channelPostingTx(ctx, tx, channelID, authorID, postingOrigin(origin)); err != nil {
		return 0, err
	}
	// A hook never posts as a profiled bot (issue #2925, server-chatbots.md
	// §2.2(1)). The route refuses one before it reads the body; this is the
	// second check, under the write lock, so an ingest already in flight
	// cannot outlive a profile attached meanwhile.
	if postingOrigin(origin) == PostingWebhook {
		switch bot, err := botStatusTx(ctx, tx, authorID); {
		case err != nil:
			return 0, err
		case bot.Profiled:
			return 0, ErrHookBotProfiled
		}
	}
	var payloadSchema, payloadJSON, thread any
	if payload != nil {
		payloadSchema = payload.Schema
		payloadJSON = []byte(payload.Data)
	}
	if rootID > 0 {
		thread = rootID
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO messages (channel_id, author_id, body, created_at, payload_schema, payload_json, thread_root_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		channelID, authorID, body, now.UnixMilli(), payloadSchema, payloadJSON, thread)
	if err != nil {
		return 0, fmt.Errorf("store: insert message in channel %d: %w", channelID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: insert message in channel %d: %w", channelID, err)
	}
	if _, _, err := insertAuditEvent(ctx, tx, auditRow{
		actor: fmt.Sprintf("principal:%d", authorID), action: "message.post", subject: fmt.Sprintf("message:%d", id), at: now,
	}); err != nil {
		return 0, fmt.Errorf("store: audit inserted message %d: %w", id, err)
	}
	return id, attachFilesTx(ctx, tx, channelID, authorID, id, payload, now)
}

// AppendAuditEvent appends an entry to the audit log. There is deliberately
// no corresponding update or delete: the log is append-only.
func (s *Store) AppendAuditEvent(ctx context.Context, actor, action, subject, detail string) (AuditEvent, error) {
	return s.AppendAuditEventAt(ctx, actor, action, subject, detail, time.Now())
}

// AppendAuditEventAt appends an entry whose time is at rather than the moment
// of the write. It is for events whose time the server fixes before it can
// write them: a transmit report is stamped at the instant it is applied, and
// an unreported transmission is timed at the first pass that saw it, which is
// known to be one only at a later pass (issue #135,
// docs/design/conch-voice.md §6). at is always the server's own clock; a
// caller must never pass a time a client supplied.
//
// Rows are still appended in the order they are written, so created_at is not
// guaranteed to rise with id: id order is the order of writing, created_at is
// when the thing happened.
func (s *Store) AppendAuditEventAt(ctx context.Context, actor, action, subject, detail string, at time.Time) (AuditEvent, error) {
	var ev AuditEvent
	err := s.writeInTurn(ctx, func(db execer) (err error) {
		ev, _, err = insertAuditEvent(ctx, db, auditRow{actor: actor, action: action, subject: subject, detail: detail, at: at})
		return err
	})
	return ev, err
}

// AppendAuditEventLate is AppendAuditEventAt for a row that could not be
// written at at: sponsorID is who was the sponsor of the agent that is its
// actor then, which may have changed since. 0 is unknown, and the sponsor is
// read now. The caller must have read it from this store (AgentSponsor).
func (s *Store) AppendAuditEventLate(ctx context.Context, actor, action, subject, detail string, at time.Time, sponsorID int64) (AuditEvent, error) {
	var ev AuditEvent
	err := s.writeInTurn(ctx, func(db execer) (err error) {
		ev, _, err = insertAuditEvent(ctx, db, auditRow{actor: actor, action: action, subject: subject, detail: detail, at: at, lateSponsor: sponsorID})
		return err
	})
	return ev, err
}

// RecordAuditExport appends the audit row of an export (AuditExported) after
// asking, in the write's own transaction, that the actor still holds
// read_audit_log (G04): the route guard asked it before the export began, and
// a permission removed since refuses the export before its first byte. A
// system actor (a server run with --auth off) names no principal and is not
// asked, as before. The refusal is a *PermissionError wrapping
// ErrPermissionDenied.
func (s *Store) RecordAuditExport(ctx context.Context, actor, detail string) (AuditEvent, error) {
	at := time.Now()
	var out AuditEvent
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermReadAuditLog); err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditExported, "", detail, at); err != nil {
			return err
		}
		out = AuditEvent{Actor: actor, Action: AuditExported, Detail: detail, CreatedAt: at}
		return nil
	})
	return out, err
}

// LastAuditEvent returns the most recent audit event with the given action,
// or ErrNotFound when there is none.
func (s *Store) LastAuditEvent(ctx context.Context, action string) (AuditEvent, error) {
	var e AuditEvent
	var createdAt int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, actor, action, subject, detail, created_at, COALESCE(sponsor, '')
		 FROM audit_events WHERE action = ?
		 ORDER BY id DESC LIMIT 1`, action).
		Scan(&e.ID, &e.Actor, &e.Action, &e.Subject, &e.Detail, &createdAt, &e.Sponsor)
	if errors.Is(err, sql.ErrNoRows) {
		return AuditEvent{}, fmt.Errorf("store: last audit event %q: %w", action, ErrNotFound)
	}
	if err != nil {
		return AuditEvent{}, fmt.Errorf("store: last audit event %q: %w", action, err)
	}
	e.CreatedAt = time.UnixMilli(createdAt)
	return e, nil
}

// LastAuditID returns the id of the newest audit event, or 0 for an empty log.
func (s *Store) LastAuditID(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM audit_events").Scan(&id); err != nil {
		return 0, fmt.Errorf("store: last audit id: %w", err)
	}
	return id, nil
}

// ListAuditEvents returns up to limit audit events with ID greater than
// afterID, in ascending ID order.
func (s *Store) ListAuditEvents(ctx context.Context, afterID int64, limit int) ([]AuditEvent, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list audit events: limit must be positive, got %d", limit)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, actor, action, subject, detail, created_at, COALESCE(sponsor, '')
		 FROM audit_events WHERE id > ?
		 ORDER BY id ASC LIMIT ?`,
		afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit events: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var events []AuditEvent
	for rows.Next() {
		var e AuditEvent
		var createdAt int64
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Subject, &e.Detail, &createdAt, &e.Sponsor); err != nil {
			return nil, fmt.Errorf("store: list audit events: %w", err)
		}
		e.CreatedAt = time.UnixMilli(createdAt)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list audit events: %w", err)
	}
	return events, nil
}

// AuditChannelSettingsChanged records a channel-settings change (issue
// #981): actor the operator, subject the channel, detail each setting that
// changed as field=old->new (visibility=public->private default=true->false).
const AuditChannelSettingsChanged = "channel_settings_changed"

// ErrChannelSettingsConflict is a channel-settings change that would leave a
// default channel private (HTTP 409 channel_settings_conflict).
var ErrChannelSettingsConflict = errors.New("store: a default channel must be public")

// ErrManageChannelsRequired is a channel-settings change by an actor that
// does not hold manage_channels now (ADR-014).
var ErrManageChannelsRequired = errors.New("store: changing a channel's settings needs manage_channels")

// ChannelSettingsChange is what ChannelSettings is asked to change; a nil
// field keeps its value.
type ChannelSettingsChange struct {
	Visibility *schema.ChannelVisibility
	Default    *bool
	// Archived archives (true) or restores (false) the channel (issue #844).
	Archived *bool
	Posting  *schema.ChannelPosting
	// TemporaryRoomLobby marks the channel as a lobby or unmarks it, and
	// TemporaryRoomTemplate sets the lobby's room template, an empty one
	// clearing it (issue #3233, lobbyChangeTx).
	TemporaryRoomLobby    *bool
	TemporaryRoomTemplate *schema.TemporaryRoomTemplateV1
}

// ChannelSettingsResult is what a channel-settings change did.
type ChannelSettingsResult struct {
	Channel Channel
	// Changed is false when the request asked for what the channel was.
	Changed bool
	// OpenSignupTurnedOff is set when the change unmarked the last default
	// channel while open sign-up was on, and so turned it off.
	OpenSignupTurnedOff bool
}

// ChannelSettings changes a channel's visibility and default mark (issue
// #981, ADR-013 O5) in one IMMEDIATE transaction. actorID is re-checked for
// manage_channels under the write lock (0 is the system, or --auth off). A
// result that would be a private default channel is
// ErrChannelSettingsConflict; an unknown channel is ErrNotFound. Marking adds
// no member and unmarking removes none; turning private keeps every member.
// The change is audited channel_settings_changed. Unmarking the last default
// channel while open sign-up is on turns it off in the same transaction,
// audited join_settings_changed with reason=last_default_unmarked. The lobby
// mark and its template are lobbyChangeTx's, refused with a
// TemporaryRoomError; making the channel private or archiving it clears
// them. A lobby with a live temporary room keeps its mark, so all three are
// ErrTemporaryRoomsLive until its rooms are closed (issue #3236). A request
// asking for what the channel is writes nothing.
//
// A temporary room's visibility is its access, which changes through
// UpdateTemporaryRoom only: that re-checks its bans and audits the switch. So
// a request that names a visibility for one, or marks one default, is
// ErrTemporaryRoomNotAllowed (issue #3235). So is one that archives or
// restores one: closeTemporaryRoomTx archives it, for good (issue #3236).
func (s *Store) ChannelSettings(ctx context.Context, actor string, actorID, channelID int64, req ChannelSettingsChange, now time.Time) (ChannelSettingsResult, error) {
	now = now.Truncate(time.Millisecond)
	var res ChannelSettingsResult
	err := s.withImmediateTx(ctx, func(tx execer) error {
		res = ChannelSettingsResult{}
		if actorID != 0 {
			ok, err := permittedTx(ctx, tx, actorID, schema.PermManageChannels)
			if err != nil {
				return err
			}
			// An agent never changes its own approval channel's settings
			// (issue #1326, ai-administrators §3.5.6).
			if ok {
				actorP, _, err := queryPrincipal(ctx, tx, actorID)
				if err != nil {
					return err
				}
				if actorP.Kind != PrincipalHuman {
					if ok, err = agentStandingTx(ctx, tx, actorP, channelID); err != nil {
						return err
					}
				}
			}
			if !ok {
				return ErrManageChannelsRequired
			}
		}
		cur, err := channelByIDTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if cur.Temporary && req.Visibility != nil {
			return roomRefusal(channelID, "a temporary room's access is changed on the room, not in the channel settings")
		}
		if cur.Temporary && req.Default != nil && *req.Default {
			return roomRefusal(channelID, roomNotDefault)
		}
		if cur.Temporary && req.Archived != nil {
			return &TemporaryRoomError{Err: ErrTemporaryRoomNotAllowed, Reason: "a temporary room is ended, not archived, and a room that has ended stays closed"}
		}
		vis, def := cur.Visibility, cur.IsDefault
		if req.Visibility != nil {
			vis = *req.Visibility
		}
		if req.Default != nil {
			def = *req.Default
		}
		if def && vis != schema.ChannelPublic {
			return ErrChannelSettingsConflict
		}
		archived := cur.Archived()
		if req.Archived != nil {
			archived = *req.Archived
		}
		// A default channel is never archived, and an archived one is never
		// marked default (decision 4): the same refusal whether the two come
		// in one request or one is already the channel's state, and even when
		// the request unmarks it in the same breath, so archiving can never
		// turn open sign-up off as a side effect.
		if archived && (def || cur.IsDefault) {
			return ErrChannelArchiveDefault
		}
		lobby, tmpl, err := s.lobbyChangeTx(ctx, tx, cur, req, vis, archived)
		if err != nil {
			return err
		}
		if cur.TemporaryRoomLobby && !lobby {
			// Unmarked, or made private or archived, each of which unmarks it.
			if err := refuseLobbyWithRoomsTx(ctx, tx, channelID); err != nil {
				return err
			}
		}
		var changes []string
		// Unmark before turning private, and turn public before marking: a
		// trigger keeps every default channel public at each step.
		if cur.IsDefault && !def {
			if _, err := setDefaultChannelTx(ctx, tx, channelID, false, 0); err != nil {
				return err
			}
		}
		if vis != cur.Visibility {
			// The new visibility is the channel's own only when an ordinary
			// manager of it set it (issue #3147): one set on standing makes
			// the self-joins it admits standing too.
			ordinary, err := callerOrdinaryManagerTx(ctx, tx, channelID, actorID)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET visibility = ?, visibility_ordinary = ? WHERE id = ?", string(vis), boolInt(ordinary), channelID); err != nil {
				return fmt.Errorf("store: channel settings %d: set visibility: %w", channelID, err)
			}
			changes = append(changes, fmt.Sprintf("visibility=%s->%s", cur.Visibility, vis))
		}
		if !cur.IsDefault && def {
			if _, err := setDefaultChannelTx(ctx, tx, channelID, true, actorID); err != nil {
				return err
			}
		}
		if def != cur.IsDefault {
			changes = append(changes, fmt.Sprintf("default=%t->%t", cur.IsDefault, def))
		}
		if archived != cur.Archived() {
			var at any // NULL restores
			if archived {
				at = now.Unix()
			}
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET archived_at = ? WHERE id = ?", at, channelID); err != nil {
				return fmt.Errorf("store: channel settings %d: set archived_at: %w", channelID, err)
			}
			changes = append(changes, fmt.Sprintf("archived=%t->%t", cur.Archived(), archived))
		}
		if req.Posting != nil && *req.Posting != cur.Posting {
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET posting = ? WHERE id = ?", *req.Posting, channelID); err != nil {
				return fmt.Errorf("store: channel settings %d: set posting: %w", channelID, err)
			}
			changes = append(changes, fmt.Sprintf("posting=%s->%s", cur.Posting, *req.Posting))
		}
		lobbyChanges, err := writeLobbyTx(ctx, tx, cur, lobby, tmpl)
		if err != nil {
			return err
		}
		changes = append(changes, lobbyChanges...)
		if len(changes) == 0 {
			res.Channel = cur
			return nil
		}
		res.Changed = true
		if err := appendAuditEventTx(ctx, tx, actor, AuditChannelSettingsChanged, channelSubject(channelID), strings.Join(changes, " "), now); err != nil {
			return err
		}
		if cur.IsDefault && !def {
			if res.OpenSignupTurnedOff, err = lastDefaultUnmarkedTx(ctx, tx, actor, now); err != nil {
				return err
			}
		}
		res.Channel, err = channelByIDTx(ctx, tx, channelID)
		return err
	})
	if err != nil {
		return ChannelSettingsResult{}, err
	}
	return res, nil
}

// lastDefaultUnmarkedTx turns open sign-up off when no default channel is
// left and it was on (community-model §2.1): a new account would start in no
// channel. It reports whether it did.
func lastDefaultUnmarkedTx(ctx context.Context, tx execer, actor string, now time.Time) (bool, error) {
	var left int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM channels WHERE is_default = 1").Scan(&left); err != nil {
		return false, fmt.Errorf("store: count default channels: %w", err)
	}
	if left > 0 {
		return false, nil
	}
	cur, err := joinSettingsTx(ctx, tx)
	if err != nil {
		return false, err
	}
	if cur.OpenSignup == nil || !*cur.OpenSignup {
		return false, nil
	}
	next := cur
	off := false
	next.OpenSignup = &off
	next.OpenJoining = schema.OpenJoiningOff
	changes, err := writeJoinSettingsTx(ctx, tx, cur, next, now)
	if err != nil || len(changes) == 0 {
		return false, err
	}
	return true, appendAuditEventTx(ctx, tx, actor, AuditJoinSettingsChanged, "server",
		strings.Join(changes, " ")+" reason=last_default_unmarked", now)
}
