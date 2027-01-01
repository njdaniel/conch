package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Self-join and leave (issue #982, community model I3b, design §2.6 rows 3
// and 4): a member joins a public channel themselves and leaves any channel
// they are in. Each is one transaction and one function, the place I14a's
// directory-signal hook (issue #988) joins it.

// ErrChannelNotJoinable is a self-join the store refuses whoever asks:
// a caller who is not a member of the community (an agent, a guest, an
// ended guest's identity) or one the ban predicate bars from the channel.
// A private channel the caller is not in is ErrNotFound instead, as for a
// channel that does not exist.
var ErrChannelNotJoinable = errors.New("store: channel not joinable")

// ErrChannelLastMember is a leave by the last member of a private channel:
// nobody could reach the channel again, so the leave is refused.
var ErrChannelLastMember = errors.New("store: last member of a private channel")

// SelfJoin is the result of JoinChannel: the channel, the caller's
// membership in it, and whether this call made it (false: the caller was
// already a member and the membership is returned unchanged).
type SelfJoin struct {
	Channel Channel
	Member  ChannelMember
	Added   bool
}

// selfJoinBarredTx is the moderation hook of self-join (issue #982,
// design §8 "Moderation"): whether principalID is barred from joining
// channelID. Self-join is a membership-creating path, so the shared ban
// predicate of moderation M3 (issue #851) runs here, inside the join's
// transaction. Until M3 lands there is no ban, and nobody is barred.
func selfJoinBarredTx(_ context.Context, _ execer, _, _ int64) (bool, error) {
	return false, nil
}

// JoinChannel joins principalID to channelID themselves (POST
// /v1/channels/{channel}/join): in one IMMEDIATE transaction it refuses a
// caller who is not a community member (ErrChannelNotJoinable), returns an
// existing membership unchanged (the route is idempotent, for a private
// channel the caller is in too), answers ErrNotFound for a channel that
// does not exist or is private, calls the ban predicate's hook
// (ErrChannelNotJoinable), and writes the membership with can_decide = 0,
// manages = 0 and no history bound (ADR-013 O12, decision 4), audited
// member_added with the member themselves as actor.
//
// An agent joins on channels.join_public (issue #3152) in place of being a
// community member: it must hold the capability within its sponsor's
// ceiling (agentMemberGrantTx: ErrAgentGrantMissing, ErrAgentOverCeiling,
// ErrAgentMayNotAct), and its sponsor must be able to join the channel now
// (agentJoinCeilingTx): a sponsor banned from it bars the agent with the
// same ErrChannelNotJoinable as the agent's own ban. Everything else is a
// member's join. Joining writes no channel grant, so it gives the agent no
// read or post there.
//
// JoinChannel never confirms a join on standing: it is
// JoinChannelConfirmed with confirmStanding false.
func (s *Store) JoinChannel(ctx context.Context, channelID, principalID int64, now time.Time) (SelfJoin, error) {
	return s.JoinChannelConfirmed(ctx, channelID, principalID, false, now)
}

// JoinChannelConfirmed is JoinChannel with the request's
// confirm_operator_standing (issue #3220). A join that rests on standing
// (via operator_standing, and selfJoinUsedStandingTx: the joiner holds
// manage_channels or acts with someone else's credential) into a channel
// public only on standing (visibility_ordinary 0, as after an operator made
// a private channel public) is the operator's own join of a channel not
// public by its own rules: on a Private-profile server it returns
// ErrOperatorJoinNeedsConfirmation and writes nothing unless confirmStanding
// (selfJoinConfirmationTx), and once written it is announced to the
// channel's managers and audited as an add on standing is
// (noticeSelfJoinByStandingTx). A join of a channel public by its own rules
// is unchanged, confirmed or not.
func (s *Store) JoinChannelConfirmed(ctx context.Context, channelID, principalID int64, confirmStanding bool, now time.Time) (SelfJoin, error) {
	now = now.Truncate(time.Millisecond)
	var res SelfJoin
	err := s.withImmediateTx(ctx, func(tx execer) error {
		agent, err := principalIsAgentTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		var sp ceilingSponsor
		if agent {
			if sp, err = agentMemberGrantTx(ctx, tx, principalID, schema.CapabilityChannelsJoinPublic); err != nil {
				return err
			}
		} else {
			member, err := isMemberTx(ctx, tx, principalID)
			if err != nil {
				return err
			}
			if !member {
				return ErrChannelNotJoinable
			}
		}
		ch, err := scanChannel(tx.QueryRowContext(ctx,
			"SELECT "+channelColumns+" FROM channels WHERE id = ?", channelID).Scan)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
		case err != nil:
			return fmt.Errorf("store: read channel %d: %w", channelID, err)
		}
		in, err := isChannelMemberTx(ctx, tx, channelID, principalID)
		if err != nil {
			return err
		}
		if in {
			m, err := channelMemberTx(ctx, tx, channelID, principalID)
			if err != nil {
				return err
			}
			ch.Manages = m.Manages
			res = SelfJoin{Channel: ch, Member: m}
			return nil
		}
		if ch.Visibility != schema.ChannelPublic {
			return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
		}
		// A temporary room is joined by its own route only, which applies the
		// lobby's bans, the capacity and use_voice (03 §6.9, issue #3235).
		// The route table refuses it by name; this holds when a room took
		// the name since. A closed room is no channel to who is not in it.
		if ch.Temporary && ch.Archived() {
			return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
		}
		if ch.Temporary {
			return roomRefusal(channelID, "a temporary room cannot be joined as an ordinary channel")
		}
		// The archived guard of self-join (issue #844): after the private
		// channel's uniform not-found above, so it is said only to a caller
		// that may see the channel by name, and before any write.
		if ch.Archived() {
			return ErrChannelArchived
		}
		barred, err := selfJoinBarredTx(ctx, tx, channelID, principalID)
		if err != nil {
			return err
		}
		// A ban bars a self-join as the other bars do (issue #851).
		if banned, err := channelBannedTx(ctx, tx, channelID, principalID); err != nil {
			return err
		} else if banned {
			barred = true
		}
		if agent && !barred {
			ok, err := agentJoinCeilingTx(ctx, tx, sp, channelID)
			if err != nil {
				return err
			}
			barred = !ok
		}
		if barred {
			return ErrChannelNotJoinable
		}
		res, err = selfJoinTx(ctx, tx, ch, principalID, confirmStanding, now)
		return err
	})
	if err != nil {
		return SelfJoin{}, err
	}
	return res, nil
}

// selfJoinTx writes the membership of principalID's own join of ch, a public
// channel they are not in and have been found free to join: the last step of
// JoinChannelConfirmed and of JoinTemporaryRoom, inside their transaction.
func selfJoinTx(ctx context.Context, tx execer, ch Channel, principalID int64, confirmStanding bool, now time.Time) (SelfJoin, error) {
	// self_join only into a channel public by its own rules (issue
	// #3147): one made public on standing admits joins on standing.
	via, err := membershipViaTx(ctx, tx, pathSelfJoin, ch.ID, principalID)
	if err != nil {
		return SelfJoin{}, err
	}
	// A join on someone's standing into a channel public only on
	// standing is confirmed before anything is written, and announced
	// after (issue #3220).
	usedStanding := false
	if !via.Ordinary() {
		if usedStanding, err = selfJoinUsedStandingTx(ctx, tx, ch.ID, principalID); err != nil {
			return SelfJoin{}, err
		}
	}
	if usedStanding {
		if err := selfJoinConfirmationTx(ctx, tx, via, ch.ID, principalID, confirmStanding); err != nil {
			return SelfJoin{}, err
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, via) VALUES (?, ?, ?, ?, 0, 0, ?)",
		ch.ID, principalID, principalID, now.UnixMilli(), string(via)); err != nil {
		return SelfJoin{}, fmt.Errorf("store: join %d to channel %d: %w", principalID, ch.ID, err)
	}
	if err := appendAuditEventTx(ctx, tx, principalActor(principalID), AuditMemberAdded, channelSubject(ch.ID), memberDetail(principalID), now); err != nil {
		return SelfJoin{}, err
	}
	if usedStanding {
		if err := noticeSelfJoinByStandingTx(ctx, tx, via, ch.ID, principalID, now); err != nil {
			return SelfJoin{}, err
		}
	}
	// A sponsor joining may restore its agents' grants here (issue
	// #3150).
	if err := reconcileSponsorCeilingTx(ctx, tx, principalActor(principalID), principalID, now); err != nil {
		return SelfJoin{}, err
	}
	m, err := channelMemberTx(ctx, tx, ch.ID, principalID)
	if err != nil {
		return SelfJoin{}, err
	}
	return SelfJoin{Channel: ch, Member: m, Added: true}, nil
}

// LeaveChannel removes principalID from channelID at its own asking (POST
// /v1/channels/{channel}/leave): in one IMMEDIATE transaction it answers
// ErrNotFound when the channel does not exist or the caller is not in it,
// refuses the last community member of a private channel, one with no other
// member by design §1.1's predicate (ErrChannelLastMember; a temporary room,
// which ends when it is empty, may be left by its last member), and
// otherwise removes the membership, its manager grant and its net seats as
// a removal does, audited member_removed with the member themselves as
// actor. The last member of a public channel may leave, and so may a
// member of a default channel. Pending approvals are untouched: a leaver's
// decisions stop counting toward quorum, which counts only the current
// deciders (store/approvals.go), and an approval that can no longer meet
// it expires at its final deadline. The caller must close the principal's
// live subscriptions after this returns.
//
// An agent leaves on channels.join_public (issue #3152), and only a
// membership it made itself: one it joined, or the channel it created
// (ErrAgentNotOwnMembership for any other, after the uniform not-found). A
// membership a person gave it is theirs to end. A temporary room it is in it
// always may leave (issue #3662), whatever its grants are and whoever put it
// there, since it holds a place there; only an agent that may not act at all is
// refused (agentMayLeaveTx). A room it is not in is answered as no channel is.
func (s *Store) LeaveChannel(ctx context.Context, channelID, principalID int64, now time.Time) error {
	now = now.Truncate(time.Millisecond)
	var moved []RoomOwnerChange
	err := s.withImmediateTx(ctx, func(tx execer) error {
		moved = nil
		agent, err := principalIsAgentTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		in, err := isChannelMemberTx(ctx, tx, channelID, principalID)
		if err != nil {
			return err
		}
		ch, err := channelByIDTx(ctx, tx, channelID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		inRoom := err == nil && in && ch.Temporary
		// Before a channel that is not there is told, so that an agent
		// without the grant gets one answer for it and for a room.
		if agent {
			if err := agentMayLeaveTx(ctx, tx, principalID, inRoom); err != nil {
				return err
			}
		}
		if err != nil {
			return err
		}
		if !in {
			return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
		}
		if agent && !inRoom {
			made, _, err := agentMadeMembershipTx(ctx, tx, channelID, principalID)
			if err != nil {
				return err
			}
			if !made {
				return ErrAgentNotOwnMembership
			}
		}
		if ch.Visibility != schema.ChannelPublic && !ch.Temporary {
			var others int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM `+liveMembers+` cm JOIN principals p ON p.id = cm.principal_id
				 WHERE cm.channel_id = ? AND cm.principal_id != ? AND `+memberPredicateSQL,
				channelID, principalID).Scan(&others); err != nil {
				return fmt.Errorf("store: count members of channel %d: %w", channelID, err)
			}
			if others == 0 {
				return ErrChannelLastMember
			}
		}
		if _, err = removeChannelMemberTx(ctx, tx, principalActor(principalID), channelID, principalID, now); err != nil {
			return err
		}
		return s.settleRoomOwnersTx(ctx, tx, &moved, now, principalID)
	})
	if err != nil {
		return err
	}
	s.announceRoomOwners(moved)
	return nil
}

// agentMayLeaveTx is whether agentID may leave a channel now. A temporary room
// it is in (inRoom) asks no grant, only that it may act: enabled, with an
// eligible sponsor and a manifest that can be read. Anything else asks
// channels.join_public (agentMemberGrantTx).
func agentMayLeaveTx(ctx context.Context, tx execer, agentID int64, inRoom bool) error {
	if !inRoom {
		_, err := agentMemberGrantTx(ctx, tx, agentID, schema.CapabilityChannelsJoinPublic)
		return err
	}
	if err := agentMayActTx(ctx, tx, agentID); err != nil {
		return err
	}
	_, err := agentManifestTx(ctx, tx, agentID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalidManifest) {
		return ErrAgentGrantMissing
	}
	return err
}

// ChannelListing is one row of the channel directory (GET
// /v1/directory/channels): a channel, whether the viewer is in it, and,
// on the scope=all listing only, its member count (Members is -1 on the
// member view, which carries no counts) and its managers (Managers is nil
// on the member view, and non-nil, empty when nobody manages the channel,
// on the scope=all listing; issue #1202).
type ChannelListing struct {
	Channel
	Joined   bool
	Members  int64
	Managers []ChannelManager
}

// ChannelManager is one manager of a channel as the scope=all directory
// names them: the member whose manages bit is set, with the principal's
// current name and kind, as the member list carries them.
type ChannelManager struct {
	ID   int64
	Name string
	Kind PrincipalKind
}

// ChannelDirectory lists the channel directory for viewerID, ordered by id
// ascending: with all unset, every public channel and the private channels
// the viewer is in, with no counts (design §5, "The channel list"); with all
// set (the ?scope=all listing of a holder of manage_channels, R4), every
// channel with its member count and its managers, in principal id order.
// Joined and Manages are the viewer's own membership either way; reading
// the listing reads no channel's content. It returns an empty, non-nil
// slice when there is nothing to list.
func (s *Store) ChannelDirectory(ctx context.Context, viewerID int64, all bool) ([]ChannelListing, error) {
	if all {
		return s.channelDirectoryAll(ctx, viewerID)
	}
	return channelDirectoryTx(ctx, s.db, viewerID)
}

// ChannelDirectoryForAgent is ChannelDirectory's member view for agentID
// (channels.join_public, issue #3152), read in one snapshot with the grant:
// the agent must hold the capability within its sponsor's ceiling
// (agentMemberGrantTx: ErrAgentGrantMissing, ErrAgentOverCeiling,
// ErrAgentMayNotAct). It lists what a member sees, every public channel and
// the private channels the agent is in, and never the scope=all listing.
//
// A temporary room the agent is not in is listed only when it could join it
// (issue #3664): by the join's own rule, asked for the credential the request
// came with (agentRoomEntryTx), since to any other agent the join says that
// there is no such room. A full room is listed, as to a person. voiceCredID is
// that credential, or 0 while agents are not let into voice: then no room can
// be joined and none is listed but those the agent is in. The caller has asked
// whether the credential is live. The rows left out are left out of the whole
// answer, which has no count and no pages.
func (s *Store) ChannelDirectoryForAgent(ctx context.Context, agentID, voiceCredID int64) ([]ChannelListing, error) {
	var listing []ChannelListing
	err := s.withReadTx(ctx, func(tx execer) error {
		if _, err := agentMemberGrantTx(ctx, tx, agentID, schema.CapabilityChannelsJoinPublic); err != nil {
			return err
		}
		var err error
		if listing, err = channelDirectoryTx(ctx, tx, agentID); err != nil {
			return err
		}
		listing, err = agentListedRoomsTx(ctx, tx, agentID, voiceCredID, listing)
		return err
	})
	if err != nil {
		return nil, err
	}
	return listing, nil
}

// agentListedRoomsTx is listing without the temporary rooms that agentID is
// neither in nor able to join with voiceCredID.
func agentListedRoomsTx(ctx context.Context, tx execer, agentID, voiceCredID int64, listing []ChannelListing) ([]ChannelListing, error) {
	outside := func(l ChannelListing) bool { return l.Temporary && !l.Joined }
	if voiceCredID <= 0 || !slices.ContainsFunc(listing, outside) {
		return slices.DeleteFunc(listing, outside), nil
	}
	enter, err := agentRoomEntryTx(ctx, tx, agentID, voiceCredID)
	if err != nil {
		return nil, err
	}
	kept := make([]ChannelListing, 0, len(listing))
	for _, l := range listing {
		if outside(l) {
			err := enter(l.Channel)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrChannelNotJoinable) || errors.Is(err, ErrPermissionDenied) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		kept = append(kept, l)
	}
	return kept, nil
}

// channelDirectoryTx is ChannelDirectory's member view read through q.
func channelDirectoryTx(ctx context.Context, q execer, viewerID int64) ([]ChannelListing, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+channelColumnsOfC+`,
		        m.principal_id IS NOT NULL, COALESCE(`+managesSQL("m")+`, 0)
		 FROM channels c
		 LEFT JOIN `+liveMembers+` m ON m.channel_id = c.id AND m.principal_id = ?
		 WHERE (c.visibility = 'public' AND c.archived_at IS NULL) OR m.principal_id IS NOT NULL
		 ORDER BY c.id ASC`, viewerID)
	if err != nil {
		return nil, fmt.Errorf("store: channel directory: %w", err)
	}
	defer func() { _ = rows.Close() }()
	listing := []ChannelListing{}
	for rows.Next() {
		var joined bool
		var manages int
		ch, err := scanChannel(func(dest ...any) error {
			return rows.Scan(append(dest, &joined, &manages)...)
		})
		if err != nil {
			return nil, fmt.Errorf("store: channel directory: %w", err)
		}
		ch.Manages = joined && manages == 1
		listing = append(listing, ChannelListing{Channel: ch, Joined: joined, Members: -1})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: channel directory: %w", err)
	}
	return listing, nil
}

// channelDirectoryAll is ChannelDirectory's scope=all listing: every
// channel with its member count and its managers, from one query, one row
// per channel and manager (a channel nobody manages is one row with a null
// manager), grouped here. One query, so the counts and the managers are
// one snapshot, and the listing costs the same however many channels there
// are.
func (s *Store) channelDirectoryAll(ctx context.Context, viewerID int64) ([]ChannelListing, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+channelColumnsOfC+`,
		        m.principal_id IS NOT NULL, COALESCE(`+managesSQL("m")+`, 0),
		        (SELECT COUNT(*) FROM `+liveMembers+` n WHERE n.channel_id = c.id),
		        g.principal_id, p.name, p.kind
		 FROM channels c
		 LEFT JOIN `+liveMembers+` m ON m.channel_id = c.id AND m.principal_id = ?
		 LEFT JOIN (`+liveMembers+` g JOIN principals p ON p.id = g.principal_id AND `+listedManagerSQL+`)
		        ON g.channel_id = c.id AND `+managesSQL("g")+`
		 ORDER BY c.id ASC, g.principal_id ASC`, viewerID) // #nosec G202 -- fixed fragments only; every value is an argument
	if err != nil {
		return nil, fmt.Errorf("store: channel directory: %w", err)
	}
	defer func() { _ = rows.Close() }()
	listing := []ChannelListing{}
	for rows.Next() {
		var l ChannelListing
		var joined bool
		var manages int
		var managerID sql.NullInt64
		var managerName, managerKind sql.NullString
		ch, err := scanChannel(func(dest ...any) error {
			return rows.Scan(append(dest, &joined, &manages, &l.Members, &managerID, &managerName, &managerKind)...)
		})
		if err != nil {
			return nil, fmt.Errorf("store: channel directory: %w", err)
		}
		if n := len(listing); n == 0 || listing[n-1].ID != ch.ID {
			ch.Manages = joined && manages == 1
			l.Channel, l.Joined, l.Managers = ch, joined, []ChannelManager{}
			listing = append(listing, l)
		}
		if managerID.Valid {
			last := &listing[len(listing)-1]
			last.Managers = append(last.Managers, ChannelManager{ID: managerID.Int64, Name: managerName.String, Kind: PrincipalKind(managerKind.String)})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: channel directory: %w", err)
	}
	return listing, nil
}
