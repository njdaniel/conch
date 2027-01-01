package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Channel membership (issue #90, ADR-003). A channel's member list is the
// visibility boundary the server enforces when there is an authenticated
// caller. Audit events are written in the same transaction as the change.

// Audit actions written by membership changes.
const (
	// AuditChannelCreated records a new channel (issue #445): actor the
	// creator, subject the channel, detail name=<name> quoted.
	AuditChannelCreated = "channel_created"
	AuditMemberAdded    = "member_added"
	AuditMemberRemoved  = "member_removed"
	// AuditMemberDecideGranted and AuditMemberDecideRevoked record a change
	// to a member's right to decide the channel's approvals (issue #450).
	AuditMemberDecideGranted = "member_decide_granted"
	AuditMemberDecideRevoked = "member_decide_revoked"
	// AuditMemberManageGranted and AuditMemberManageRevoked record a change
	// to a member's right to manage the channel (issue #789, ADR-010 §3.2).
	AuditMemberManageGranted = "member_manage_granted"
	AuditMemberManageRevoked = "member_manage_revoked"
	// AuditMemberAddRefused records a refused membership add by name or by a
	// channel manager (issue #790, ADR-010 §3.3): actor the caller, subject
	// the channel, detail empty so no tried name or id is stored.
	AuditMemberAddRefused = "member_add_refused"
)

// ErrNotMember is returned by SetChannelMemberCanDecide and
// SetChannelMemberManages when the principal is not a member of the channel.
// Nothing is written.
var ErrNotMember = errors.New("store: not a member of the channel")

// ErrNotAddable is returned when a membership add names a target that cannot
// be added by that path or actor (issue #789, ADR-010 §3.2, §3.3): for a
// manager, any principal that is unknown, hidden, disabled, an agent, a guest,
// or an operator or owner (issue #983: sharing a channel with the manager is
// no longer required); for AddChannelMemberByName, any name that is not an
// enabled, non-hidden, non-guest human (and not an operator or owner when the
// actor is a manager). Every case returns this one error so a caller cannot tell them
// apart; it matches ErrPrincipalNotFound so handlers map it to 404
// principal_not_found.
var ErrNotAddable error = notAddableError{}

type notAddableError struct{}

func (notAddableError) Error() string        { return "store: principal cannot be added" }
func (notAddableError) Is(target error) bool { return target == ErrPrincipalNotFound }

// ErrManagerRefused is returned when a non-operator actor attempts an
// operator-only membership write (setting can_decide or manages, or acting on
// a channel it does not manage), or when a channel manager attempts to remove
// an operator, owner, agent, or member holding can_decide (issue #789, ADR-010
// §3.2). Mapped to 403 forbidden by the server.
var ErrManagerRefused = errors.New("store: channel manager action not permitted")

// ErrOperatorJoinNeedsConfirmation is returned when, on a server whose
// stored member profile is Private, a write would add its own actor to a
// private channel on operator standing and the caller did not confirm it
// (Permissions V2 B6e, issue #3160; operatorJoinConfirmationTx). Nothing is
// written. Mapped to 409 operator_join_needs_confirmation by the server.
var ErrOperatorJoinNeedsConfirmation = errors.New("store: joining a private channel by operator standing needs confirmation on this server")

// ErrOwnerProtected is returned when a non-owner operator attempts to remove
// an owner from a channel or change an owner's can_decide (issue #789, ADR-010
// §3.1, §4.1 rows 4 and 5). It also matches ErrManagerRefused so a caller
// checking for 403 membership refusals handles both uniformly.
var ErrOwnerProtected error = ownerProtectedError{}

type ownerProtectedError struct{}

func (ownerProtectedError) Error() string {
	return "store: only an owner may remove an owner from a channel or change an owner's approval right"
}

func (ownerProtectedError) Is(target error) bool { return target == ErrManagerRefused }

// ErrManageNotAllowed is returned when manages is set on a principal that
// cannot hold the channel manager grant: an agent ("only a person may manage a
// channel"), or a disabled or hidden principal (issue #789, ADR-010 §3.2). A
// guest target returns ErrGuestNotAllowed (or ErrGuestEnded).
var ErrManageNotAllowed = errors.New("store: principal cannot manage a channel")

// ChannelMember is one row of a channel's member list. AddedBy is 0 when
// unknown (rows backfilled by the upgrade migration, or added with
// authentication off). Name, Kind and Role come from the principal row.
// CanDecide is whether the member may decide the channel's approvals (issue
// #450); Manages is whether the member holds the channel manager grant on this
// channel (issue #789). Both matter for human members only, since agents never
// decide or manage.
type ChannelMember struct {
	PrincipalID int64
	AddedBy     int64
	CreatedAt   time.Time
	Name        string
	Kind        PrincipalKind
	Role        Role
	CanDecide   bool
	Manages     bool
	// HistoryAfter is the membership's history bound (issue #705): the
	// channel's last message id when a guest was admitted, 0 for none.
	HistoryAfter int64
	// Guest is how the member is rendered while it is a guest; nil for
	// everyone else.
	Guest *schema.GuestAttributionV1
	// AvatarSHA256 is the member's avatar hash (avatarHashSQL): "" for none,
	// and for an agent, a guest, a disabled or a hidden principal.
	AvatarSHA256 string
	// Badges are the member's profile badges (profileBadgesSQL), newest
	// first, the first of them beside the name: none for a guest, a disabled
	// or a hidden principal. ListChannelMembers alone fills it; a caller that
	// answers one row it got another way asks Store.WornBadges.
	Badges []schema.ProfileBadgeV1
	// Via is how the membership was made (issue #3147, membershipViaTx),
	// written at the add and never rewritten.
	Via schema.ChannelMembershipVia
	// Creator is whether the member made the channel, as the channel's first
	// channel_created audit record names it (issue #3257, D-B7-7). Only
	// ListChannelMembers fills it; false when the audit does not say.
	Creator bool
}

func channelSubject(id int64) string { return fmt.Sprintf("channel:%d", id) }

func memberDetail(principalID int64) string { return fmt.Sprintf("principal=%d", principalID) }

// nullableID maps the "unknown" zero id to SQL NULL.
func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// CreateChannelAs creates a channel and writes channel_created (issue #445).
// When creatorID is non-zero the creator becomes the channel's only member
// (added_by is the creator) and a member_added event is written. Both rows
// are attributed to actor and written in the creating transaction. With
// creatorID 0 (no authenticated caller) the channel has no members. Names are
// unique by their keys (ErrDuplicate: one that reads the same as another
// channel's is taken, issue #727), and a name with empty keys is
// ErrNameInvalid.
func (s *Store) CreateChannelAs(ctx context.Context, actor, name string, creatorID int64) (Channel, error) {
	return s.createChannel(ctx, actor, name, creatorID, schema.ChannelPrivate)
}

// CreateUnownedChannel is CreateChannelAs with no creator and the visibility
// asked for, in the one creating transaction (POST /v1/channels with
// authentication off, issue #981): the channel, its visibility and its
// channel_created row are written together or not at all.
func (s *Store) CreateUnownedChannel(ctx context.Context, actor, name string, v schema.ChannelVisibility) (Channel, error) {
	if !v.Valid() {
		return Channel{}, fmt.Errorf("store: create channel %q: unknown visibility %q", name, v)
	}
	return s.createChannel(ctx, actor, name, 0, v)
}

func (s *Store) createChannel(ctx context.Context, actor, name string, creatorID int64, v schema.ChannelVisibility) (Channel, error) {
	// SQLite stores timestamps at millisecond precision. Normalize the
	// returned value to the same precision so a create response exactly
	// describes what a subsequent read returns.
	now := time.Now().Truncate(time.Millisecond)
	var ch Channel
	err := s.withImmediateTx(ctx, func(tx execer) error {
		// The legacy route guard asked manage_channels; ask again under the
		// write lock (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageChannels); err != nil {
			return err
		}
		id, err := insertChannelTx(ctx, tx, name, now)
		if err != nil {
			return err
		}
		// Quoted, as a rename's names are, so a name with spaces in it reads
		// as one field.
		detail := fmt.Sprintf("name=%q", name)
		if v != schema.ChannelPrivate {
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET visibility = ? WHERE id = ?", string(v), id); err != nil {
				return fmt.Errorf("store: create channel %d: set visibility: %w", id, err)
			}
			detail += " visibility=" + string(v)
		}
		ch = Channel{ID: id, Name: name, CreatedAt: now, Visibility: v, Posting: schema.ChannelPostingEveryone}
		if err := appendAuditEventTx(ctx, tx, actor, AuditChannelCreated, channelSubject(id), detail, now); err != nil {
			return err
		}
		if creatorID == 0 {
			return nil
		}
		return addChannelCreatorTx(ctx, tx, actor, id, creatorID, false, now)
	})
	if err != nil {
		return Channel{}, err
	}
	return ch, nil
}

// addChannelCreatorTx makes creatorID the first member of the channel it
// just created, deciding approvals (can_decide = 1), and its manager when
// manages is set (ADR-013 O9), audited member_added and, for a manager,
// member_manage_granted. It is the one membership write of channel
// creation, the place a directory-signal hook joins it (issue #988). The
// row is added (issue #3147), and its manager grant is ordinary, unless the
// creator acted with a credential someone else issued: then both are
// standing (membershipViaTx).
func addChannelCreatorTx(ctx context.Context, tx execer, actor string, channelID, creatorID int64, manages bool, now time.Time) error {
	via, err := membershipViaTx(ctx, tx, pathCreator, channelID, creatorID)
	if err != nil {
		return err
	}
	ordinary := manages && via.Ordinary()
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, manages_ordinary, via) VALUES (?, ?, ?, ?, 1, ?, ?, ?)",
		channelID, creatorID, creatorID, now.UnixMilli(), boolInt(manages), boolInt(ordinary), string(via)); err != nil {
		return fmt.Errorf("store: add creator %d to channel %d: %w", creatorID, channelID, err)
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), memberDetail(creatorID), now); err != nil {
		return err
	}
	if !manages {
		return nil
	}
	return appendAuditEventTx(ctx, tx, actor, AuditMemberManageGranted, channelSubject(channelID), memberDetail(creatorID), now)
}

// AuditChannelCreateRefused counts a capped creator's refused channel
// creation, a name collision (issue #981). Its detail carries no name, so
// the audit trail is no copy of the existence oracle it bounds.
const AuditChannelCreateRefused = "channel_create_refused"

// ErrNotCommunityMember is a write only a member of the community may make
// (design §1.1, isMemberTx), asked by anyone else: an agent, a guest, an
// ended guest's identity.
var ErrNotCommunityMember = errors.New("store: not a member of the community")

// ChannelCreatePermissionError is a channel creation by a member who does
// not hold Perm now (ADR-014: create_public_channels or
// create_private_channels, by the visibility asked for).
type ChannelCreatePermissionError struct{ Perm schema.Permission }

func (e *ChannelCreatePermissionError) Error() string {
	return "store: creating this channel needs " + string(e.Perm)
}

// ChannelCapError is a channel creation by a member who holds no
// manage_channels and has created as many channels as channels_per_member
// allows (issue #3157): Count channels created, archived and deleted ones
// included, against Cap. HTTP 409 channel_cap_reached. Nothing was written.
type ChannelCapError struct{ Cap, Count int64 }

func (e *ChannelCapError) Error() string {
	return fmt.Sprintf("store: %d channels created, the lifetime cap is %d", e.Count, e.Cap)
}

// channelsCreatedTx is how many channels actor has created on this server
// over its lifetime: its channel_created rows. The audit trail is
// append-only, so archiving or deleting a channel refunds nothing, and the
// count includes channels made while the actor held manage_channels.
func channelsCreatedTx(ctx context.Context, tx execer, actor string) (int64, error) {
	var n int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events WHERE actor = ? AND action = ?`, actor, AuditChannelCreated).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count channels created by %s: %w", actor, err)
	}
	return n, nil
}

// sharedChannelBudgetTx is the creators whose channels count against
// callerID's lifetime cap besides its own (issue #3152): a sponsor and the
// agents it sponsors share one budget, so an agent never creates more than
// its sponsor could. For an agent, that is its sponsor and the sponsor's
// agents, when the sponsor is itself capped (it does not hold
// manage_channels; an uncapped sponsor leaves its agent its own cap only).
// For a person, that is the person and the agents they sponsor. Nil when
// there is no one to share with.
func sharedChannelBudgetTx(ctx context.Context, tx execer, callerID int64) ([]string, error) {
	sponsorID := callerID
	agent, err := principalIsAgentTx(ctx, tx, callerID)
	if err != nil {
		return nil, err
	}
	if agent {
		sp, err := agentCeilingSponsorTx(ctx, tx, callerID)
		if err != nil || !sp.found {
			return nil, err
		}
		p, err := principalByIDTx(ctx, tx, sp.id)
		if err != nil {
			return nil, err
		}
		manager, err := principalPermittedTx(ctx, tx, p, schema.PermManageChannels)
		if err != nil || manager {
			return nil, err
		}
		sponsorID = sp.id
	}
	rows, err := tx.QueryContext(ctx, "SELECT agent_id FROM agent_sponsors WHERE sponsor_id = ? ORDER BY agent_id", sponsorID)
	if err != nil {
		return nil, fmt.Errorf("store: list the agents of %d: %w", sponsorID, err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{principalActor(sponsorID)}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: list the agents of %d: %w", sponsorID, err)
		}
		out = append(out, principalActor(id))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list the agents of %d: %w", sponsorID, err)
	}
	if len(out) == 1 && !agent {
		return nil, nil
	}
	return out, nil
}

// channelsCreatedByTx is channelsCreatedTx for several creators together.
func channelsCreatedByTx(ctx context.Context, tx execer, actors []string) (int64, error) {
	args := make([]any, 0, len(actors)+1)
	args = append(args, AuditChannelCreated)
	for _, a := range actors {
		args = append(args, a)
	}
	var n int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events WHERE action = ? AND actor IN (?`+strings.Repeat(",?", len(actors)-1)+`)`, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count channels created by %d creators: %w", len(actors), err)
	}
	return n, nil
}

// channelCapTx is the lifetime cap on a capped creator (issue #3157): nil
// under it, *ChannelCapError at it. No cap (channelsPerMemberTx unset)
// lets every creation through; an unreadable one refuses it. The cap holds
// for callerID's own creations and, since issue #3152, for those of the
// sponsor and agents it shares a budget with (sharedChannelBudgetTx).
func (s *Store) channelCapTx(ctx context.Context, tx execer, callerID int64) error {
	limit, err := s.channelsPerMemberTx(ctx, tx)
	if err != nil || !limit.Set {
		return err
	}
	n, err := channelsCreatedTx(ctx, tx, principalActor(callerID))
	if err != nil {
		return err
	}
	if n >= limit.N {
		return &ChannelCapError{Cap: limit.N, Count: n}
	}
	shared, err := sharedChannelBudgetTx(ctx, tx, callerID)
	if err != nil || len(shared) == 0 {
		return err
	}
	if n, err = channelsCreatedByTx(ctx, tx, shared); err != nil {
		return err
	}
	if n >= limit.N {
		return &ChannelCapError{Cap: limit.N, Count: n}
	}
	return nil
}

// ChannelCreate is a member's channel creation (POST /v1/channels).
type ChannelCreate struct {
	// CallerID is the creator, re-read under the write lock.
	CallerID   int64
	Name       string
	Visibility schema.ChannelVisibility
	// Attempts is how many creations a day a creator who does not hold
	// manage_channels may try, collisions included; 0 refuses every try.
	// Its creations are bounded by channels_per_day of the limits block
	// (channelsPerDayTx), read under the write lock. A holder of
	// manage_channels is bounded by neither.
	Attempts int
}

// channelCreateCapsTx is a capped creator's daily bounds: channels_per_day
// for creations, req.Attempts for tries. An unreadable limit refuses the
// creation.
func (s *Store) channelCreateCapsTx(ctx context.Context, tx execer, req ChannelCreate) (channelWriteCaps, error) {
	perDay, err := s.channelsPerDayTx(ctx, tx)
	if err != nil {
		return channelWriteCaps{}, err
	}
	return channelWriteCaps{writes: perDay, writesBounded: true, attempts: req.Attempts, attemptsBounded: true}, nil
}

// channelCreatePermission is the permission creating a channel of
// visibility v needs.
func channelCreatePermission(v schema.ChannelVisibility) schema.Permission {
	if v == schema.ChannelPublic {
		return schema.PermCreatePublicChannels
	}
	return schema.PermCreatePrivateChannels
}

// CreateChannelV1 makes a channel for a member (issue #981, ADR-013
// decision 2): in one IMMEDIATE transaction it re-reads the caller and
// refuses one who is not a community member (ErrNotCommunityMember) or no
// longer holds the create permission for the visibility
// (ChannelCreatePermissionError); applies the lifetime cap
// (ChannelCapError, recorded by RecordChannelCapRefused after this rolls
// back) and then the daily bound (RenameLimitedError) to a caller not
// holding manage_channels; claims the name (ErrDuplicate
// on any collision, ErrNameInvalid); writes the channel with its visibility,
// audited channel_created with the creator as actor, the bounded ones marked
// limited=1, the detail's last field; and makes the creator its only member
// and its manager. A collision is recorded by RecordChannelCreateRefused,
// after this rolls back.
//
// An agent creator (channels.create_owned, issue #3152) is held to the same
// steps with its own standing (agentCreateStandingTx: the capability within
// its sponsor's ceiling, the member cell, the sponsor's permission) and is
// always capped, so its creations count against channels_per_member and
// channels_per_day as a member's do. It is the channel's only member but not
// its manager: its row has can_decide and manages off, the channel is
// recorded as its own (agent_owned_channels), and channel_created carries
// agent_owned=1 before limited=1.
func (s *Store) CreateChannelV1(ctx context.Context, req ChannelCreate, now time.Time) (Channel, error) {
	now = now.Truncate(time.Millisecond)
	actor := principalActor(req.CallerID)
	var ch Channel
	err := s.withImmediateTx(ctx, func(tx execer) error {
		capped, err := channelCreatorStandingTx(ctx, tx, req.CallerID, req.Visibility)
		if err != nil {
			return err
		}
		detail := ""
		if capped {
			// The lifetime cap first: waiting does not cure it, so it is
			// answered before a daily bound that would only say "later".
			if err := s.channelCapTx(ctx, tx, req.CallerID); err != nil {
				return err
			}
			caps, err := s.channelCreateCapsTx(ctx, tx, req)
			if err != nil {
				return err
			}
			if err := channelWriteLimitTx(ctx, tx, actor, AuditChannelCreated, AuditChannelCreateRefused, caps, now); err != nil {
				return err
			}
			detail = channelRenameLimitedDetail
		}
		id, err := insertChannelTx(ctx, tx, req.Name, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE channels SET visibility = ? WHERE id = ?", string(req.Visibility), id); err != nil {
			return fmt.Errorf("store: create channel %d: set visibility: %w", id, err)
		}
		agent, err := principalIsAgentTx(ctx, tx, req.CallerID)
		if err != nil {
			return err
		}
		if agent {
			// Before the limit's marker, which ends the detail: the daily
			// counters match it there (channelRenameLimitedDetail).
			detail = " agent_owned=1" + detail
		}
		ch = Channel{ID: id, Name: req.Name, CreatedAt: now, Visibility: req.Visibility, Manages: !agent, Posting: schema.ChannelPostingEveryone}
		if err := appendAuditEventTx(ctx, tx, actor, AuditChannelCreated, channelSubject(id),
			fmt.Sprintf("name=%q visibility=%s", req.Name, req.Visibility)+detail, now); err != nil {
			return err
		}
		if agent {
			return addAgentChannelCreatorTx(ctx, tx, actor, id, req.CallerID, now)
		}
		return addChannelCreatorTx(ctx, tx, actor, id, req.CallerID, true, now)
	})
	if err != nil {
		return Channel{}, err
	}
	return ch, nil
}

// RecordChannelCreateRefused atomically re-checks a capped creator's bound
// and records a refused creation without the name. A caller that is no
// longer a member, or no longer holds the permission, is refused as
// CreateChannelV1 refuses it; a holder of manage_channels records nothing.
func (s *Store) RecordChannelCreateRefused(ctx context.Context, req ChannelCreate, now time.Time) error {
	return s.recordChannelCreateRefused(ctx, req, "", now)
}

// RecordChannelCapRefused records a creation CreateChannelV1 refused at the
// lifetime cap (issue #3157), as RecordChannelCreateRefused records a
// collision: under the same re-check, as a channel_create_refused row that
// counts against the caller's daily tries, so a member at the cap cannot
// grow the audit trail past them (RenameLimitedError once they are spent,
// nothing written). Its detail is reason=channel_cap_reached cap=<n>
// count=<n>.
func (s *Store) RecordChannelCapRefused(ctx context.Context, req ChannelCreate, refused *ChannelCapError, now time.Time) error {
	return s.recordChannelCreateRefused(ctx, req,
		fmt.Sprintf("reason=channel_cap_reached cap=%d count=%d", refused.Cap, refused.Count), now)
}

func (s *Store) recordChannelCreateRefused(ctx context.Context, req ChannelCreate, detail string, now time.Time) error {
	now = now.Truncate(time.Millisecond)
	actor := principalActor(req.CallerID)
	return s.withImmediateTx(ctx, func(tx execer) error {
		capped, err := channelCreatorStandingTx(ctx, tx, req.CallerID, req.Visibility)
		if err != nil || !capped {
			return err
		}
		caps, err := s.channelCreateCapsTx(ctx, tx, req)
		if err != nil {
			return err
		}
		if err := channelWriteLimitTx(ctx, tx, actor, AuditChannelCreated, AuditChannelCreateRefused, caps, now); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, actor, AuditChannelCreateRefused, "server", detail, now)
	})
}

// channelCreatorStandingTx decides, under the write lock, whether callerID
// may create a channel of visibility v, and whether the daily bound applies
// to it (it does not hold manage_channels). An agent is decided by
// agentCreateStandingTx (issue #3152) and is always capped.
func channelCreatorStandingTx(ctx context.Context, tx execer, callerID int64, v schema.ChannelVisibility) (capped bool, err error) {
	switch agent, err := principalIsAgentTx(ctx, tx, callerID); {
	case err != nil:
		return false, err
	case agent:
		return true, agentCreateStandingTx(ctx, tx, callerID, v)
	}
	member, err := isMemberTx(ctx, tx, callerID)
	if err != nil {
		return false, err
	}
	if !member {
		return false, ErrNotCommunityMember
	}
	p, err := principalByIDTx(ctx, tx, callerID)
	if err != nil {
		return false, err
	}
	perm := channelCreatePermission(v)
	ok, err := principalPermittedTx(ctx, tx, p, perm)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, &ChannelCreatePermissionError{Perm: perm}
	}
	manager, err := principalPermittedTx(ctx, tx, p, schema.PermManageChannels)
	if err != nil {
		return false, err
	}
	return !manager, nil
}

// checkChannelExistsTx reports ErrNotFound when channelID does not exist.
func checkChannelExistsTx(ctx context.Context, tx execer, channelID int64) error {
	var one int
	switch err := tx.QueryRowContext(ctx, "SELECT 1 FROM channels WHERE id = ?", channelID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
	case err != nil:
		return fmt.Errorf("store: check channel %d: %w", channelID, err)
	}
	return nil
}

type memberActorStanding int

const (
	standingOwner memberActorStanding = iota + 1
	standingOperator
	standingManager
)

// memberActorStandingTx re-reads the acting principal under the write lock
// (issue #789, ADR-010 §5.1) and decides its standing by permission, never
// by role alone (ADR-014, design §7.2.1):
//
//  1. actor 0 (an unconstrained system or unauthenticated caller): owner
//     standing;
//  2. a disabled, hidden, guest or non-human actor: refused;
//  3. an owner: owner standing;
//  4. an operator holding manage_channels: operator standing;
//  5. otherwise an operator or member: manager standing if its membership of
//     channelID holds manages = 1, else refused. In a temporary room only
//     the room's owner's counts (managesSQL).
//
// So an operator the owner has restricted gets exactly a member-manager's
// standing in a channel it manages: no can_decide, no manages, no agents.
func memberActorStandingTx(ctx context.Context, tx execer, channelID, actorID int64) (memberActorStanding, error) {
	if actorID == 0 {
		return standingOwner, nil
	}
	actorP, found, err := queryPrincipal(ctx, tx, actorID)
	if err != nil {
		return 0, err
	}
	if !found || actorP.DisabledAt != nil || actorP.HiddenAt != nil || actorP.guestTarget() {
		return 0, ErrManagerRefused
	}
	// A granted agent (issue #1326, ai-administrators §3.2) has operator
	// standing where it holds manage_channels, and none anywhere else: it is
	// never a manager, and it has none in its own approval channel
	// (agentStandingTx). An ungranted agent holds nothing and is refused
	// here, as before.
	if actorP.Kind != PrincipalHuman {
		switch ok, err := agentStandingTx(ctx, tx, actorP, channelID); {
		case err != nil:
			return 0, err
		case ok:
			return standingOperator, nil
		}
		return 0, ErrManagerRefused
	}
	if actorP.IsOwner() {
		return standingOwner, nil
	}
	switch ok, err := principalPermittedTx(ctx, tx, actorP, schema.PermManageChannels); {
	case err != nil:
		return 0, err
	case ok:
		return standingOperator, nil
	}
	if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
		return 0, err
	}
	var manages int
	switch err := tx.QueryRowContext(ctx,
		"SELECT "+managesSQL("m")+" FROM "+liveMembers+" m WHERE m.channel_id = ? AND m.principal_id = ?",
		channelID, actorID).Scan(&manages); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrManagerRefused
	case err != nil:
		return 0, fmt.Errorf("store: check manager standing of %d in channel %d: %w", actorID, channelID, err)
	}
	if manages != 1 {
		return 0, ErrManagerRefused
	}
	return standingManager, nil
}

// checkManagerAddTargetTx checks whether managerID may add targetID to a
// channel (issue #789, ADR-010 §3.2; issue #983, ADR-013 O10): targetID must
// be a member of the community (isMemberTx's test) who is not an operator or
// owner and whom the manager may know. The ADR-010 bound, that the target
// already shares a channel with the manager, is gone. Every refused case
// returns ErrNotAddable, so a caller cannot tell an unknown id from a hidden
// person.
//
// Every refused class runs the same statements: the principal read, the
// permission read and the may-know read happen whatever the first answer is,
// and only then are the two verdicts combined. An early return after the
// principal read would make a ghost id, a hidden person or an operator
// measurably faster than a member the manager may not know, which is an
// existence oracle by timing (security review S1 of #988).
//
// One refusal is said out loud: an agent the manager may know, in a temporary
// room, is ErrTemporaryRoomNotAllowed (03 §6.9, issue #3235), since a room's
// owner never adds one and only a holder of manage_channels may. An agent they
// may not know is ErrNotAddable like the rest. The room read runs for every
// target too.
func checkManagerAddTargetTx(ctx context.Context, tx execer, channelID, managerID, targetID int64) error {
	target, found, err := queryPrincipal(ctx, tx, targetID)
	if err != nil {
		return err
	}
	addable := found && target.HiddenAt == nil && target.DisabledAt == nil && target.Kind == PrincipalHuman &&
		!target.guestTarget() && target.Role == RoleMember && !target.Owner
	// Who the manager may know bounds who they may add (design §13.11): with
	// see_member_directory, any member; without it, their channel-mates only.
	// mayKnowTx asks the principals table by id, so a missing row is a plain
	// "not known" and the statement still runs.
	seeAll, err := permittedTx(ctx, tx, managerID, schema.PermSeeMemberDirectory)
	if err != nil {
		return err
	}
	known, err := mayKnowTx(ctx, tx, managerID, targetID, seeAll)
	if err != nil {
		return err
	}
	room, err := isTemporaryRoomTx(ctx, tx, channelID)
	if err != nil {
		return err
	}
	if room && known && found && target.Kind == PrincipalAgent && target.HiddenAt == nil && target.DisabledAt == nil {
		return roomRefusal(channelID, "a temporary room's owner cannot add an agent to it")
	}
	if !addable || !known {
		return ErrNotAddable
	}
	return nil
}

// checkManageTarget verifies that target may hold the channel manager grant
// (issue #789, ADR-010 §3.2). Guest targets are checked first by guestMemberTx.
func checkManageTarget(target Principal) error {
	if target.Kind != PrincipalHuman {
		return fmt.Errorf("%w: only a person may manage a channel", ErrManageNotAllowed)
	}
	if target.DisabledAt != nil || target.HiddenAt != nil {
		return fmt.Errorf("%w: a disabled or hidden principal cannot manage a channel", ErrManageNotAllowed)
	}
	return nil
}

// AddChannelMember makes principalID a member of channelID, with the right
// to decide the channel's approvals. addedBy is recorded in added_by (0 when
// unknown). It is idempotent: adding an existing member returns added=false
// and writes nothing, including no audit event, except that an agent which
// joined a temporary room itself, invite-only since, is added by it
// (addSelfJoinedAgentTx). It returns ErrNotFound for an unknown channel and
// ErrPrincipalNotFound for an unknown principal.
func (s *Store) AddChannelMember(ctx context.Context, actor string, channelID, principalID, addedBy int64) (added bool, err error) {
	return s.putChannelMember(ctx, actor, 0, channelID, principalID, addedBy, nil, nil, false)
}

// PutChannelMember adds principalID to channelID or updates its membership
// flags (issues #450, #789). addedBy is the acting principal (0 when
// unconstrained/unauthenticated) and is re-checked under the write lock.
// For an operator actor: canDecide nil means the default for a new member
// (true) and no change for an existing one; manages (optional) nil means the
// default for a new member (false) and no change for an existing one. A
// non-owner operator cannot change an owner's can_decide (ErrOwnerProtected).
// For a channel manager actor: both canDecide and manages must be nil
// (ErrManagerRefused otherwise), the target must satisfy the manager-add bound
// (ErrNotAddable otherwise), and a new member is added with can_decide = 0 and
// manages = 0.
//
// It never confirms an operator's own join (issue #3160): on a Private-profile
// server, adding addedBy itself to a private channel on standing returns
// ErrOperatorJoinNeedsConfirmation. PutChannelMemberConfirmed is the call
// that carries the request's confirmation.
func (s *Store) PutChannelMember(ctx context.Context, actor string, channelID, principalID, addedBy int64, canDecide *bool, manages ...*bool) (added bool, err error) {
	var m *bool
	if len(manages) > 0 {
		m = manages[0]
	}
	return s.putChannelMember(ctx, actor, addedBy, channelID, principalID, addedBy, canDecide, m, false)
}

// PutChannelMemberConfirmed is PutChannelMember with the request's
// confirm_operator_standing (issue #3160): confirmStanding true admits the
// actor's own join of a private channel on standing on a Private-profile
// server, which is then announced and audited like any membership written on
// standing (issue #3158). Everywhere else it changes nothing.
func (s *Store) PutChannelMemberConfirmed(ctx context.Context, actor string, channelID, principalID, addedBy int64, canDecide, manages *bool, confirmStanding bool) (added bool, err error) {
	return s.putChannelMember(ctx, actor, addedBy, channelID, principalID, addedBy, canDecide, manages, confirmStanding)
}

func (s *Store) putChannelMember(ctx context.Context, actor string, actorID, channelID, principalID, addedBy int64, canDecide, manages *bool, confirmStanding bool) (added bool, err error) {
	now := time.Now().Truncate(time.Millisecond)
	put := func(tx execer) error {
		standing, err := memberActorStandingTx(ctx, tx, channelID, actorID)
		if err != nil {
			return err
		}
		if standing == standingManager {
			if canDecide != nil || manages != nil {
				return ErrManagerRefused
			}
			if err := checkManagerAddTargetTx(ctx, tx, channelID, actorID, principalID); err != nil {
				return err
			}
			// A banned principal is not added (issue #851).
			if err := refuseBannedTx(ctx, tx, channelID, principalID); err != nil {
				return err
			}
			// The archived guard of adding a member (issue #844), after the
			// actor's standing is decided.
			if err := channelNotArchivedTx(ctx, tx, channelID); err != nil {
				return err
			}
			// A temporary room's own checks (issue #3235).
			if err := admitToRoomTx(ctx, tx, standing, channelID, principalID); err != nil {
				return err
			}
			// added only for a manager the channel's own rules made one
			// (issue #3147): one appointed on standing adds on standing.
			via, err := membershipViaTx(ctx, tx, pathAdd, channelID, actorID)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, via) VALUES (?, ?, ?, ?, 0, 0, ?)
				 ON CONFLICT (channel_id, principal_id) DO NOTHING`,
				channelID, principalID, nullableID(addedBy), now.UnixMilli(), string(via))
			if err != nil {
				return fmt.Errorf("store: add member %d to channel %d: %w", principalID, channelID, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: add member %d to channel %d: %w", principalID, channelID, err)
			}
			if n == 0 {
				return nil
			}
			added = true
			if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), memberDetail(principalID)+" can_decide=0", now); err != nil {
				return err
			}
			// A manager appointed on standing, or one acting with another's
			// credential, adds on standing, and is announced (issue #3158).
			return noticeMembershipByStandingTx(ctx, tx, actor, via, channelID, principalID, actorID, now)
		}
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		// The archived guard of adding a member (issue #844).
		if err := channelNotArchivedTx(ctx, tx, channelID); err != nil {
			return err
		}
		target, found, err := queryPrincipal(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPrincipalNotFound
		}
		if standing == standingOperator && target.IsOwner() && canDecide != nil {
			return ErrOwnerProtected
		}
		// The AI-admin door adds nobody to a temporary room (issue #3235).
		if err := refuseAgentRoomAddTx(ctx, tx, channelID, actorID); err != nil {
			return err
		}
		// Nobody is given either right in a temporary room (issue #3234).
		inRoom, err := refuseRoomRightsTx(ctx, tx, channelID, canDecide, manages)
		if err != nil {
			return err
		}
		// A banned principal is not added, nor its row touched (issue #851).
		if err := refuseBannedTx(ctx, tx, channelID, principalID); err != nil {
			return err
		}
		// A temporary room's own checks (issue #3235).
		if err := admitToRoomTx(ctx, tx, standing, channelID, principalID); err != nil {
			return err
		}
		// A guest never decides approvals or manages channels, and every
		// membership it gets has a fresh history bound (issue #705, #789).
		guest, err := guestMemberTx(ctx, tx, principalID, canDecide, manages)
		if err != nil {
			return err
		}
		// How the add is admitted (issue #3147), decided before the write:
		// added only when the actor is an ordinary manager of the channel,
		// operator_standing for an owner or operator on standing, the
		// AI-admin door and no principal. A manager grant this write makes
		// has the same provenance.
		via, err := membershipViaTx(ctx, tx, pathAdd, channelID, actorID)
		if err != nil {
			return err
		}
		// An operator's own join on standing on a Private-profile server
		// waits for its confirmation (issue #3160), before anything is
		// written. The manager branch above needs no such check: a manager
		// is in the channel already, so never joins it.
		if err := operatorJoinConfirmationTx(ctx, tx, via, channelID, principalID, actorID, confirmStanding); err != nil {
			return err
		}
		ordinary := via.Ordinary()
		if guest {
			if added, err = addGuestMemberTx(ctx, tx, actor, channelID, principalID, addedBy, via, now); err != nil || !added {
				return err
			}
			return noticeAddByStandingTx(ctx, tx, actor, via, channelID, principalID, actorID, now)
		}
		if manages != nil && *manages {
			if err := checkManageTarget(target); err != nil {
				return err
			}
		}
		decide := canDecide == nil || *canDecide
		// An agent's add gives the right to decide only when it says so
		// (ai-administrators §3.5.4 wall 3): saying so is
		// set_channel_member_rights, which a person approves.
		if canDecide == nil && actorID != 0 {
			agent, err := principalIsAgentTx(ctx, tx, actorID)
			if err != nil {
				return err
			}
			decide = !agent
		}
		if inRoom {
			// The default of an operator's add decides approvals; in a
			// temporary room nobody does.
			decide = false
		}
		mgr := manages != nil && *manages
		res, err := tx.ExecContext(ctx,
			`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, manages_ordinary, via) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (channel_id, principal_id) DO NOTHING`,
			channelID, principalID, nullableID(addedBy), now.UnixMilli(), boolInt(decide), boolInt(mgr), boolInt(mgr && ordinary), string(via))
		if err != nil {
			return fmt.Errorf("store: add member %d to channel %d: %w", principalID, channelID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: add member %d to channel %d: %w", principalID, channelID, err)
		}
		// An agent that joined the room itself is added now all the same.
		taken := false
		if n == 0 && inRoom {
			if taken, err = addSelfJoinedAgentTx(ctx, tx, channelID, principalID, addedBy, via); err != nil {
				return err
			}
		}
		if n == 0 && !taken {
			if canDecide != nil {
				if _, err := setCanDecideTx(ctx, tx, actor, channelID, principalID, *canDecide, now); err != nil {
					return err
				}
			}
			if manages != nil {
				changed, err := setManagesTx(ctx, tx, actor, channelID, target, *manages, ordinary, now)
				if err != nil {
					return err
				}
				// A grant on an existing member made on standing is
				// announced and audited (issue #3208).
				if changed && *manages {
					return noticeManagesGrantByStandingTx(ctx, tx, actor, ordinary, channelID, principalID, actorID, now)
				}
			}
			return nil
		}
		added = true
		detail := memberDetail(principalID)
		if !decide {
			// Recorded, so the audit trail says who held the right when.
			detail += " can_decide=0"
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), detail, now); err != nil {
			return err
		}
		// A membership of a private channel written on standing, an
		// owner's included, is announced to its managers and audited
		// (issue #3158), in this transaction.
		if err := noticeAddByStandingTx(ctx, tx, actor, via, channelID, principalID, actorID, now); err != nil {
			return err
		}
		if !mgr {
			return nil
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditMemberManageGranted, channelSubject(channelID), memberDetail(principalID), now); err != nil {
			return err
		}
		// The manager grant made with the add is announced and audited as
		// one on an existing member is (issue #3421): after the add's rows,
		// so one request leaves what an add and then a grant would.
		return noticeManagesGrantByStandingTx(ctx, tx, actor, ordinary, channelID, principalID, actorID, now)
	}
	err = s.withImmediateTx(ctx, func(tx execer) error {
		added = false
		if err := put(tx); err != nil || !added {
			return err
		}
		// A sponsor's new membership may restore its agents' grants there
		// (issue #3150).
		return reconcileSponsorCeilingTx(ctx, tx, actor, principalID, now)
	})
	if err != nil {
		return false, err
	}
	return added, nil
}

// principalIsAgentTx reports whether id is an agent's.
func principalIsAgentTx(ctx context.Context, tx execer, id int64) (bool, error) {
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	return p.Kind == PrincipalAgent, nil
}

// AddChannelMemberByName adds the principal with exact name to channelID with
// can_decide = 0 and manages = 0, whoever calls it (issue #789, ADR-010 §3.3).
// It is AddChannelMemberIfAbsent by name, with no decide right.
func (s *Store) AddChannelMemberByName(ctx context.Context, actor string, channelID, addedBy int64, name string) (ChannelMember, bool, error) {
	return s.AddChannelMemberIfAbsent(ctx, actor, channelID, addedBy, MemberTarget{Name: name}, nil, false)
}

// MemberTarget names the person an add is for: by Name or by ID, exactly one.
type MemberTarget struct {
	Name string
	ID   int64
}

// AddChannelMemberIfAbsent adds target to channelID only if they are not in it
// (issues #789, #1206). addedBy is the acting principal (0 when
// unconstrained) and is re-checked under the write lock.
//
// A new member does not manage, and decides approvals only when canDecide is
// true; only an operator (or an unconstrained call) may pass canDecide, a
// manager doing so gets ErrManagerRefused, and a non-owner operator passing it
// for an owner gets ErrOwnerProtected, as PUT does. When target is already a member it
// returns the existing ChannelMember with added=false and writes nothing:
// their can_decide and manages stay exactly as they were, so an add can never
// take a decide right away. Any target that is unknown, hidden, disabled, an
// agent, a guest, or (for a manager actor) one the manager may not add
// returns ErrNotAddable, the same for a name and an id.
//
// confirmStanding is the request's confirm_operator_standing (issue #3160):
// on a Private-profile server, adding addedBy itself to a private channel on
// standing without it returns ErrOperatorJoinNeedsConfirmation and writes
// nothing. It changes nothing anywhere else.
func (s *Store) AddChannelMemberIfAbsent(ctx context.Context, actor string, channelID, addedBy int64, target MemberTarget, canDecide *bool, confirmStanding bool) (ChannelMember, bool, error) {
	now := time.Now().Truncate(time.Millisecond)
	var member ChannelMember
	var added bool
	err := s.withImmediateTx(ctx, func(tx execer) error {
		standing, err := memberActorStandingTx(ctx, tx, channelID, addedBy)
		if err != nil {
			return err
		}
		if standing == standingManager && canDecide != nil {
			return ErrManagerRefused
		}
		// An agent adds a member without the right to decide, on every
		// channel (ai-administrators §3.5.4 wall 3): it cannot seat a decider
		// by adding one. Rights change only by set_channel_member_rights,
		// which a person approves.
		if canDecide != nil && *canDecide {
			if agent, err := principalIsAgentTx(ctx, tx, addedBy); err != nil {
				return err
			} else if agent {
				return ErrManagerRefused
			}
		}
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		// The archived guard of adding a member (issue #844).
		if err := channelNotArchivedTx(ctx, tx, channelID); err != nil {
			return err
		}
		// The AI-admin door's add_channel_member adds nobody to a temporary
		// room (issue #3235).
		if err := refuseAgentRoomAddTx(ctx, tx, channelID, addedBy); err != nil {
			return err
		}
		// Nobody decides approvals in a temporary room (issue #3234).
		if _, err := refuseRoomRightsTx(ctx, tx, channelID, canDecide, nil); err != nil {
			return err
		}
		if (target.Name == "") == (target.ID == 0) {
			return fmt.Errorf("store: add channel member: give exactly one of a name and an id")
		}
		targetID := target.ID
		if target.Name != "" {
			switch err := tx.QueryRowContext(ctx, "SELECT id FROM principals WHERE name = ?", target.Name).Scan(&targetID); {
			case errors.Is(err, sql.ErrNoRows):
				return ErrNotAddable
			case err != nil:
				return fmt.Errorf("store: find principal by name: %w", err)
			}
		}
		if standing == standingManager {
			if err := checkManagerAddTargetTx(ctx, tx, channelID, addedBy, targetID); err != nil {
				return err
			}
		} else {
			p, found, err := queryPrincipal(ctx, tx, targetID)
			if err != nil {
				return err
			}
			if !found || p.HiddenAt != nil || p.DisabledAt != nil || p.Kind != PrincipalHuman || p.guestTarget() {
				return ErrNotAddable
			}
			if standing == standingOperator && canDecide != nil && p.IsOwner() {
				return ErrOwnerProtected
			}
		}
		// A banned principal is not added (issue #851), for a name and an id.
		if err := refuseBannedTx(ctx, tx, channelID, targetID); err != nil {
			return err
		}
		// A temporary room's own checks (issue #3235).
		if err := admitToRoomTx(ctx, tx, standing, channelID, targetID); err != nil {
			return err
		}
		decide := canDecide != nil && *canDecide
		// added only by an ordinary manager of the channel (issue #3147).
		via, err := membershipViaTx(ctx, tx, pathAdd, channelID, addedBy)
		if err != nil {
			return err
		}
		// An operator's own join on standing on a Private-profile server
		// waits for its confirmation (issue #3160).
		if err := operatorJoinConfirmationTx(ctx, tx, via, channelID, targetID, addedBy, confirmStanding); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, via) VALUES (?, ?, ?, ?, ?, 0, ?)
			 ON CONFLICT (channel_id, principal_id) DO NOTHING`,
			channelID, targetID, nullableID(addedBy), now.UnixMilli(), boolInt(decide), string(via))
		if err != nil {
			return fmt.Errorf("store: add member %d to channel %d: %w", targetID, channelID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: add member %d to channel %d: %w", targetID, channelID, err)
		}
		if n > 0 {
			added = true
			detail := memberDetail(targetID)
			if !decide {
				// Recorded, so the audit trail says who held the right when.
				detail += " can_decide=0"
			}
			if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), detail, now); err != nil {
				return err
			}
			// Announced and audited when written on standing (issue #3158):
			// this is the AI-admin door's add_channel_member too.
			if err := noticeAddByStandingTx(ctx, tx, actor, via, channelID, targetID, addedBy, now); err != nil {
				return err
			}
			// A sponsor's new membership may restore its agents' grants
			// there (issue #3150).
			if err := reconcileSponsorCeilingTx(ctx, tx, actor, targetID, now); err != nil {
				return err
			}
		}
		member, err = channelMemberTx(ctx, tx, channelID, targetID)
		return err
	})
	if err != nil {
		return ChannelMember{}, false, err
	}
	return member, added, nil
}

// SetChannelMemberCanDecide grants or revokes principalID's right to decide
// channelID's approvals (issue #450, #789). Only an operator may call it;
// passing a non-zero actorID re-checks the actor's operator standing and
// refuses a non-owner operator acting on an owner (ErrOwnerProtected). It
// returns changed=false and writes nothing when the member already has that
// setting, ErrNotMember when the principal is not a member, and the errors of
// AddChannelMember for an unknown channel or principal. A change is audited.
func (s *Store) SetChannelMemberCanDecide(ctx context.Context, actor string, channelID, principalID int64, canDecide bool, actorID ...int64) (changed bool, err error) {
	var callerID int64
	if len(actorID) > 0 {
		callerID = actorID[0]
	}
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		standing, err := memberActorStandingTx(ctx, tx, channelID, callerID)
		if err != nil {
			return err
		}
		if standing == standingManager {
			return ErrManagerRefused
		}
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		target, found, err := queryPrincipal(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPrincipalNotFound
		}
		if standing == standingOperator && target.IsOwner() {
			return ErrOwnerProtected
		}
		if _, err := refuseRoomRightsTx(ctx, tx, channelID, &canDecide, nil); err != nil {
			return err
		}
		changed, err = setCanDecideTx(ctx, tx, actor, channelID, principalID, canDecide, now)
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// SetChannelMemberManages grants or revokes principalID's channel manager
// grant on channelID (issue #789, ADR-010 §3.2). Only an operator (owner or
// non-owner) may call it; a manager or member actor returns ErrManagerRefused.
// Setting manages on an agent or a disabled/hidden principal returns
// ErrManageNotAllowed; on a guest returns ErrGuestNotAllowed (or
// ErrGuestEnded). It returns changed=false and writes nothing when the member
// already has that setting, ErrNotMember when the principal is not a member,
// and the errors of AddChannelMember for an unknown channel or principal. A
// change writes AuditMemberManageGranted or AuditMemberManageRevoked. A grant
// made on standing in a private channel also notifies the channel's other
// managers (or, with none, the owners) and writes
// channel_manages_granted_by_operator_standing (issue #3208,
// noticeManagesGrantByStandingTx).
func (s *Store) SetChannelMemberManages(ctx context.Context, actor string, channelID, principalID int64, manages bool, actorID ...int64) (changed bool, err error) {
	var callerID int64
	if len(actorID) > 0 {
		callerID = actorID[0]
	}
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		standing, err := memberActorStandingTx(ctx, tx, channelID, callerID)
		if err != nil {
			return err
		}
		if standing == standingManager {
			return ErrManagerRefused
		}
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		target, found, err := queryPrincipal(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPrincipalNotFound
		}
		if _, err := refuseRoomRightsTx(ctx, tx, channelID, nil, &manages); err != nil {
			return err
		}
		// A grant is ordinary only from an ordinary manager of the channel
		// (issue #3147); one made on standing stays standing.
		ordinary, err := callerOrdinaryManagerTx(ctx, tx, channelID, callerID)
		if err != nil {
			return err
		}
		if changed, err = setManagesTx(ctx, tx, actor, channelID, target, manages, ordinary, now); err != nil || !changed || !manages {
			return err
		}
		// A grant made on standing is announced to the channel's other
		// managers and audited, in this transaction (issue #3208).
		return noticeManagesGrantByStandingTx(ctx, tx, actor, ordinary, channelID, principalID, callerID, now)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// setCanDecideTx sets an existing member's decide right and audits a change,
// inside the caller's transaction. A guest is never given it.
func setCanDecideTx(ctx context.Context, tx execer, actor string, channelID, principalID int64, canDecide bool, now time.Time) (bool, error) {
	if canDecide {
		if _, err := guestMemberTx(ctx, tx, principalID, &canDecide, nil); err != nil {
			return false, err
		}
	}
	var current int
	switch err := tx.QueryRowContext(ctx,
		"SELECT can_decide FROM "+liveMembers+" WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&current); {
	case errors.Is(err, sql.ErrNoRows):
		return false, ErrNotMember
	case err != nil:
		return false, fmt.Errorf("store: read decide right of %d in channel %d: %w", principalID, channelID, err)
	}
	if (current == 1) == canDecide {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE channel_members SET can_decide = ? WHERE channel_id = ? AND principal_id = ?",
		boolInt(canDecide), channelID, principalID); err != nil {
		return false, fmt.Errorf("store: set decide right of %d in channel %d: %w", principalID, channelID, err)
	}
	action := AuditMemberDecideRevoked
	if canDecide {
		action = AuditMemberDecideGranted
	}
	return true, appendAuditEventTx(ctx, tx, actor, action, channelSubject(channelID), memberDetail(principalID), now)
}

// setManagesTx sets an existing member's channel manager grant and audits a
// change, inside the caller's transaction. An agent, guest, disabled or hidden
// principal is never given it. ordinary is whether the actor grants it by the
// channel's own rules (callerOrdinaryManagerTx); a revoke clears it, so a
// grant's provenance is always the latest grant's (issue #3147).
func setManagesTx(ctx context.Context, tx execer, actor string, channelID int64, target Principal, manages, ordinary bool, now time.Time) (bool, error) {
	if manages {
		if _, err := guestMemberTx(ctx, tx, target.ID, nil, &manages); err != nil {
			return false, err
		}
		if err := checkManageTarget(target); err != nil {
			return false, err
		}
	}
	var current int
	switch err := tx.QueryRowContext(ctx,
		"SELECT manages FROM "+liveMembers+" WHERE channel_id = ? AND principal_id = ?", channelID, target.ID).Scan(&current); {
	case errors.Is(err, sql.ErrNoRows):
		return false, ErrNotMember
	case err != nil:
		return false, fmt.Errorf("store: read manage grant of %d in channel %d: %w", target.ID, channelID, err)
	}
	if (current == 1) == manages {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE channel_members SET manages = ?, manages_ordinary = ? WHERE channel_id = ? AND principal_id = ?",
		boolInt(manages), boolInt(manages && ordinary), channelID, target.ID); err != nil {
		return false, fmt.Errorf("store: set manage grant of %d in channel %d: %w", target.ID, channelID, err)
	}
	action := AuditMemberManageRevoked
	if manages {
		action = AuditMemberManageGranted
	}
	return true, appendAuditEventTx(ctx, tx, actor, action, channelSubject(channelID), memberDetail(target.ID), now)
}

// ManagesChannel reports whether principalID is an enabled, non-hidden,
// non-guest human member of channelID holding manages = 1 (issue #789,
// ADR-010 §3.2), who in a temporary room is its owner (managesSQL).
func (s *Store) ManagesChannel(ctx context.Context, channelID, principalID int64) (bool, error) {
	var manages int
	err := s.db.QueryRowContext(ctx,
		`SELECT `+managesSQL("m")+` AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL AND NOT `+activeGuestSQL+`
		 FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id
		 WHERE m.channel_id = ? AND m.principal_id = ?`, channelID, principalID).Scan(&manages)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check manage grant of %d in channel %d: %w", principalID, channelID, err)
	}
	return manages == 1, nil
}

// CanDecideApprovals reports whether principalID is a member of channelID
// holding the right to decide its approvals (issue #450). A non-member
// cannot.
func (s *Store) CanDecideApprovals(ctx context.Context, channelID, principalID int64) (bool, error) {
	var can int
	// A guest never holds the right, whatever its row says (issue #706): the
	// same condition the deciding transaction applies.
	err := s.db.QueryRowContext(ctx,
		`SELECT m.can_decide AND NOT `+activeGuestSQL+` FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id
		 WHERE m.channel_id = ? AND m.principal_id = ?`, channelID, principalID).Scan(&can)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check decide right of %d in channel %d: %w", principalID, channelID, err)
	}
	return can == 1, nil
}

// DecidingChannels returns the ids of the channels where principalID is a
// member holding the right to decide approvals, as a set.
func (s *Store) DecidingChannels(ctx context.Context, principalID int64) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT channel_id FROM "+liveMembers+" WHERE principal_id = ? AND can_decide = 1", principalID)
	if err != nil {
		return nil, fmt.Errorf("store: list deciding channels of %d: %w", principalID, err)
	}
	defer func() { _ = rows.Close() }()
	set := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: list deciding channels of %d: %w", principalID, err)
		}
		set[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list deciding channels of %d: %w", principalID, err)
	}
	return set, nil
}

// RemoveChannelMember removes principalID from channelID. It is idempotent:
// removing a non-member returns removed=false and writes nothing, including
// no audit event. Removing a member also takes them off every net of the
// channel, each removal audited. When actorID is provided and non-zero, the
// actor's standing is re-read under the write lock (issue #789, ADR-010 §3.2):
// a non-owner operator cannot remove an owner (ErrOwnerProtected); a channel
// manager checks target membership in channelID FIRST (returning removed=false,
// nil for any non-member regardless of role or whether the principal exists),
// and is refused (ErrManagerRefused) if the current member is an operator, an
// owner, an agent, or holds can_decide = 1. The one agent a manager may
// remove is one that made its own membership by joining (issue #3152,
// ADR-010 amendment item 7): its row's added_by is the agent itself and the
// channel is not one the agent created. An agent a person added, or another
// agent added, stays unremovable by a manager. The caller must close the
// principal's live subscriptions after this returns.
func (s *Store) RemoveChannelMember(ctx context.Context, actor string, channelID, principalID int64, actorID ...int64) (removed bool, err error) {
	var callerID int64
	if len(actorID) > 0 {
		callerID = actorID[0]
	}
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		standing, err := memberActorStandingTx(ctx, tx, channelID, callerID)
		if err != nil {
			return err
		}
		if standing == standingManager {
			var kind, role string
			var owner, canDecide int
			switch err := tx.QueryRowContext(ctx,
				`SELECT p.kind, p.role, p.owner, m.can_decide
				 FROM channel_members m
				 JOIN principals p ON p.id = m.principal_id
				 WHERE m.channel_id = ? AND m.principal_id = ?`,
				channelID, principalID).Scan(&kind, &role, &owner, &canDecide); {
			case errors.Is(err, sql.ErrNoRows):
				removed = false
				return nil
			case err != nil:
				return fmt.Errorf("store: check member %d of channel %d: %w", principalID, channelID, err)
			}
			selfJoinedAgent := false
			if PrincipalKind(kind) == PrincipalAgent && canDecide == 0 {
				made, owned, err := agentMadeMembershipTx(ctx, tx, channelID, principalID)
				if err != nil {
					return err
				}
				selfJoinedAgent = made && !owned
			}
			if !selfJoinedAgent && (PrincipalKind(kind) != PrincipalHuman || Role(role) == RoleOperator || owner == 1 || canDecide == 1) {
				return ErrManagerRefused
			}
			if err := roomProtectedTargetTx(ctx, tx, channelID, principalID); err != nil {
				return err
			}
			removed, err = removeChannelMemberTx(ctx, tx, actor, channelID, principalID, now)
			return err
		}
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		target, found, err := queryPrincipal(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPrincipalNotFound
		}
		if standing == standingOperator && target.IsOwner() {
			return ErrOwnerProtected
		}
		removed, err = removeChannelMemberTx(ctx, tx, actor, channelID, principalID, now)
		return err
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// removeChannelMemberTx is RemoveChannelMember inside the caller's
// transaction, for a channel and principal known to exist. Hiding a principal
// (issue #445) calls it once per channel, so every removal is audited the
// same way.
func removeChannelMemberTx(ctx context.Context, tx execer, actor string, channelID, principalID int64, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"DELETE FROM channel_members WHERE channel_id = ? AND principal_id = ?", channelID, principalID)
	if err != nil {
		return false, fmt.Errorf("store: remove member %d from channel %d: %w", principalID, channelID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: remove member %d from channel %d: %w", principalID, channelID, err)
	}
	if n == 0 {
		return false, nil
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditMemberRemoved, channelSubject(channelID), memberDetail(principalID), now); err != nil {
		return false, err
	}
	// A bot's checkpoint goes with its membership (issue #2926,
	// server-chatbots.md §2.4): a re-add bootstraps fresh at the tail.
	if err := deleteBotCursorTx(ctx, tx, channelID, principalID); err != nil {
		return false, err
	}
	// A net member must be a channel member (ADR-005), so the net seats go
	// in the same transaction.
	if err := removeNetMembershipsTx(ctx, tx, actor, channelID, principalID, now); err != nil {
		return false, err
	}
	// A sponsor's lost membership suspends its agents' grants there, in
	// this transaction (issue #3150).
	return true, reconcileSponsorCeilingTx(ctx, tx, actor, principalID, now)
}

// IsChannelMember reports whether principalID is a member of channelID.
func (s *Store) IsChannelMember(ctx context.Context, channelID, principalID int64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		"SELECT 1 FROM "+liveMembers+" WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check member %d of channel %d: %w", principalID, channelID, err)
	}
	return true, nil
}

// HistoryBounded reports whether principalID reads channelID under a history
// bound (issue #719): it is a guest now, or its membership there carries one
// (history_after, kept through conversion). The bound itself is applied by
// the visibility condition in audience.go; this says only whether a reader
// is held to it, so that a socket can ask that condition about each live
// frame for those readers and spare everyone else the reads. It reads no
// message.
func (s *Store) HistoryBounded(ctx context.Context, channelID, principalID int64) (bool, error) {
	var bounded bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM guest_visits WHERE principal_id = ? AND state = 'active')
		     OR EXISTS (SELECT 1 FROM `+liveMembers+`
		                WHERE channel_id = ? AND principal_id = ? AND history_after IS NOT NULL)`,
		principalID, channelID, principalID).Scan(&bounded)
	if err != nil {
		return false, fmt.Errorf("store: history bound of %d in channel %d: %w", principalID, channelID, err)
	}
	return bounded, nil
}

// guestMemberTx reports whether principalID is a guest, for a membership
// write asking for canDecide or manages (nil: the default). A guest asked to
// be given either right is ErrGuestNotAllowed, and one whose visit has ended
// is ErrGuestEnded: it gets no membership at all.
func guestMemberTx(ctx context.Context, tx execer, principalID int64, canDecide, manages *bool) (bool, error) {
	var state string
	switch err := tx.QueryRowContext(ctx, "SELECT state FROM guest_visits WHERE principal_id = ?", principalID).Scan(&state); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: read guest state of %d: %w", principalID, err)
	}
	switch schema.GuestState(state) {
	case schema.GuestStateActive:
		if (canDecide != nil && *canDecide) || (manages != nil && *manages) {
			return true, ErrGuestNotAllowed
		}
		return true, nil
	case schema.GuestStateEnded:
		return true, ErrGuestEnded
	}
	return false, nil
}

// addGuestMemberTx admits guest principalID to channelID unless it is already
// a member, reporting whether it was added. via is the add's provenance.
func addGuestMemberTx(ctx context.Context, tx execer, actor string, channelID, principalID, addedBy int64, via schema.ChannelMembershipVia, now time.Time) (bool, error) {
	var one int
	switch err := tx.QueryRowContext(ctx,
		"SELECT 1 FROM channel_members WHERE channel_id = ? AND principal_id = ?", channelID, principalID).Scan(&one); {
	case err == nil:
		return false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("store: check member %d of channel %d: %w", principalID, channelID, err)
	}
	return true, admitGuestTx(ctx, tx, actor, channelID, principalID, addedBy, via, now)
}

func scanChannelMember(scan func(dest ...any) error) (ChannelMember, error) {
	var m ChannelMember
	var addedBy, historyAfter sql.NullInt64
	var handle, label, avatar sql.NullString
	var createdAt int64
	var canDecide, manages int
	var via string
	if err := scan(&m.PrincipalID, &addedBy, &createdAt, &m.Name, &m.Kind, &m.Role, &canDecide, &manages, &historyAfter, &handle, &label, &avatar, &via); err != nil {
		return ChannelMember{}, err
	}
	m.Via = schema.ChannelMembershipVia(via)
	m.AvatarSHA256 = avatar.String
	m.AddedBy = addedBy.Int64
	m.HistoryAfter = historyAfter.Int64
	if handle.Valid {
		a := guestAttribution(handle.String, label.String)
		m.Guest = &a
	}
	m.CreatedAt = time.UnixMilli(createdAt)
	m.CanDecide = canDecide == 1
	m.Manages = manages == 1
	return m, nil
}

// channelMemberTx reads one member's row without its badges: writes and checks
// read it, and a badge must not be able to make one fail (issue #3790).
func channelMemberTx(ctx context.Context, tx execer, channelID, principalID int64) (ChannelMember, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT m.principal_id, m.added_by, m.created_at, p.name, p.kind, p.role, m.can_decide, (`+managesSQL("m")+` AND `+listedManagerSQL+`), m.history_after, v.handle, v.label, `+avatarHashSQL+`, m.via
		 FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id
		 LEFT JOIN guest_visits v ON v.principal_id = m.principal_id AND v.state = 'active'
		 WHERE m.channel_id = ? AND m.principal_id = ?`, channelID, principalID)
	m, err := scanChannelMember(row.Scan)
	if err != nil {
		return ChannelMember{}, fmt.Errorf("store: read member %d of channel %d: %w", principalID, channelID, err)
	}
	return m, nil
}

// ListChannelMembers returns channelID's members, with each principal's name,
// kind and role, ordered by principal id. It returns an empty, non-nil slice
// when there are none. The join cannot drop a member: principal_id is a
// foreign key, and principals are never deleted.
func (s *Store) ListChannelMembers(ctx context.Context, channelID int64) ([]ChannelMember, error) {
	members, err := s.listChannelMembers(ctx, channelID, profileBadgesSQL)
	if err != nil {
		return nil, err
	}
	creator, err := s.ChannelCreator(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if creator > 0 {
		for i := range members {
			members[i].Creator = members[i].PrincipalID == creator
		}
	}
	return members, nil
}

// ListChannelMembersBare is ListChannelMembers without Creator and Badges, for
// a caller that does not show the list: one that decides by it or tells its
// members something.
func (s *Store) ListChannelMembersBare(ctx context.Context, channelID int64) ([]ChannelMember, error) {
	return s.listChannelMembers(ctx, channelID, "NULL")
}

// listChannelMembers reads channelID's members with the SQL expression badges,
// profileBadgesSQL or NULL, for what each wears.
func (s *Store) listChannelMembers(ctx context.Context, channelID int64, badges string) ([]ChannelMember, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.principal_id, m.added_by, m.created_at, p.name, p.kind, p.role, m.can_decide, (`+managesSQL("m")+` AND `+listedManagerSQL+`), m.history_after, v.handle, v.label, `+avatarHashSQL+`, m.via, `+badges+`
		 FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id
		 LEFT JOIN guest_visits v ON v.principal_id = m.principal_id AND v.state = 'active'
		 WHERE m.channel_id = ? ORDER BY m.principal_id ASC`, channelID) // #nosec G202 -- fixed fragments only; every value is an argument
	if err != nil {
		return nil, fmt.Errorf("store: list members of channel %d: %w", channelID, err)
	}
	defer func() { _ = rows.Close() }()
	members := []ChannelMember{}
	for rows.Next() {
		var worn sql.NullString
		m, err := scanChannelMember(func(dest ...any) error { return rows.Scan(append(dest, &worn)...) })
		if err != nil {
			return nil, fmt.Errorf("store: list members of channel %d: %w", channelID, err)
		}
		if m.Badges, err = profileBadgesOf(worn); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list members of channel %d: %w", channelID, err)
	}
	return members, nil
}

// ChannelCreator is the principal the channel's first channel_created audit
// record names as its actor (issue #3257, D-B7-7), or 0 when there is none
// or it names no principal (a channel made with authentication off, or one
// from before the audit). The channel row carries no creator column; the
// audit is the record, as the membership-provenance backfill reads it.
//
// The answer is cached per channel: audit_events has no index to find it by,
// and the creation record is written in the channel's own transaction and
// never changes, so "none" is final too.
func (s *Store) ChannelCreator(ctx context.Context, channelID int64) (int64, error) {
	s.creatorMu.Lock()
	id, ok := s.creators[channelID]
	s.creatorMu.Unlock()
	if ok {
		return id, nil
	}
	id, err := s.scanChannelCreator(ctx, channelID)
	if err != nil {
		return 0, err
	}
	s.creatorMu.Lock()
	if s.creators == nil {
		s.creators = map[int64]int64{}
	}
	s.creators[channelID] = id
	s.creatorMu.Unlock()
	return id, nil
}

func (s *Store) scanChannelCreator(ctx context.Context, channelID int64) (int64, error) {
	var actor string
	err := s.db.QueryRowContext(ctx,
		`SELECT actor FROM audit_events WHERE action = ? AND subject = ? ORDER BY id ASC LIMIT 1`,
		AuditChannelCreated, channelSubject(channelID)).Scan(&actor)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("store: read creator of channel %d: %w", channelID, err)
	}
	return parsePrincipalActor(actor), nil
}

// ListChannelsForPrincipal returns the channels principalID is a member of,
// ordered by id ascending, with Manages reporting whether principalID holds
// the channel manager grant on each channel. It returns an empty, non-nil
// slice when there are none.
func (s *Store) ListChannelsForPrincipal(ctx context.Context, principalID int64) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+channelColumnsOfC+`, `+managesSQL("m")+` FROM channels c
		 JOIN `+liveMembers+` m ON m.channel_id = c.id
		 WHERE m.principal_id = ? ORDER BY c.id ASC`, principalID) // #nosec G202 -- fixed fragments only; every value is an argument
	if err != nil {
		return nil, fmt.Errorf("store: list channels of principal %d: %w", principalID, err)
	}
	defer func() { _ = rows.Close() }()
	channels := []Channel{}
	for rows.Next() {
		var manages int
		ch, err := scanChannel(func(dest ...any) error { return rows.Scan(append(dest, &manages)...) })
		if err != nil {
			return nil, fmt.Errorf("store: list channels of principal %d: %w", principalID, err)
		}
		ch.Manages = manages == 1
		channels = append(channels, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list channels of principal %d: %w", principalID, err)
	}
	return channels, nil
}

// CheckVoiceModerator re-reads the acting principal's moderation standing in
// channelID under the write lock and returns ErrManagerRefused (or
// ErrNotFound for an unknown channel) when it has none: an owner, an operator
// holding manage_channels, or a member holding manages passes, and in a
// temporary room a manager of its lobby too (roomVoiceStandingTx). A zero
// actor (authentication off) passes. In a room, a caller with no more than a
// manager's standing is refused a member who holds manage_channels or is an
// owner (roomProtectedTargetTx, issue #3234); a targetID that is not in the
// room is not asked about, so the answer tells nobody who holds what. It
// changes nothing; it is for a moderation that does its work outside the
// store, so that a grant revoked after the route guard is met before the work
// starts (docs/design/moderation.md §3.1).
func (s *Store) CheckVoiceModerator(ctx context.Context, channelID, actorID, targetID int64) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := checkChannelExistsTx(ctx, tx, channelID); err != nil {
			return err
		}
		standing, err := roomVoiceStandingTx(ctx, tx, channelID, actorID)
		if err != nil || standing != standingManager {
			return err
		}
		member, err := isChannelMemberTx(ctx, tx, channelID, targetID)
		if err != nil || !member {
			return err
		}
		return roomProtectedTargetTx(ctx, tx, channelID, targetID)
	})
}

// CheckManagerAddTarget applies the manager-add bound without changing the
// membership. PutChannelMember checks it again under its write lock.
func (s *Store) CheckManagerAddTarget(ctx context.Context, channelID, managerID, targetID int64) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		if _, err := memberActorStandingTx(ctx, tx, channelID, managerID); err != nil {
			return err
		}
		return checkManagerAddTargetTx(ctx, tx, channelID, managerID, targetID)
	})
}

// CheckMemberAddLimit refuses a membership add when callerID has already had
// limit or more refused member-add attempts in the RenameWindow ending at now
// (issue #790, ADR-010 §3.3). When full, it returns a *RenameLimitedError
// naming when the next attempt fits.
func (s *Store) CheckMemberAddLimit(ctx context.Context, callerID int64, limit int, now time.Time) error {
	return checkMemberAddLimit(ctx, s.db, callerID, limit, now)
}

func checkMemberAddLimit(ctx context.Context, q execer, callerID int64, limit int, now time.Time) error {
	if callerID <= 0 || limit <= 0 {
		return nil
	}
	now = now.Truncate(time.Millisecond)
	since := now.Add(-RenameWindow).UnixMilli()
	actor := principalActor(callerID)
	const where = `FROM audit_events WHERE actor = ? AND action = ? AND created_at > ?`
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) `+where, actor, AuditMemberAddRefused, since).Scan(&count); err != nil {
		return fmt.Errorf("store: count refused member adds of principal %d: %w", callerID, err)
	}
	if count < limit {
		return nil
	}
	var freeing int64
	if err := q.QueryRowContext(ctx, `SELECT created_at `+where+` ORDER BY created_at, id LIMIT 1 OFFSET ?`,
		actor, AuditMemberAddRefused, since, count-limit).Scan(&freeing); err != nil {
		return fmt.Errorf("store: count refused member adds of principal %d: %w", callerID, err)
	}
	return &RenameLimitedError{Until: time.UnixMilli(freeing).Add(RenameWindow)}
}

// RecordMemberAddRefused atomically re-checks the daily limit and appends a
// member_add_refused audit row for callerID on channelID, with an empty detail
// so no tried name or principal id is recorded (issue #790, ADR-010 §3.3).
func (s *Store) RecordMemberAddRefused(ctx context.Context, callerID, channelID int64, limit int, now time.Time) error {
	return s.RecordMemberAddRefusedFor(ctx, callerID, channelID, "", limit, now)
}

// RecordMemberAddRefusedFor is RecordMemberAddRefused for a refusal that a
// permission decided (ADR-014, design §8.5): a non-empty perm is recorded
// as the detail "permission=<name>", so the trail says a restricted
// operator was refused operator standing. It still names no tried target.
func (s *Store) RecordMemberAddRefusedFor(ctx context.Context, callerID, channelID int64, perm schema.Permission, limit int, now time.Time) error {
	now = now.Truncate(time.Millisecond)
	detail := ""
	if perm != "" {
		detail = "permission=" + string(perm)
	}
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := checkMemberAddLimit(ctx, tx, callerID, limit, now); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, principalActor(callerID), AuditMemberAddRefused, channelSubject(channelID), detail, now)
	})
}
