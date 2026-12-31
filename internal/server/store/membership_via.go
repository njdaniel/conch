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

// Membership provenance (Permissions V2 B5c, issue #3147; ADR-010 amendment
// of 2026-12-19, item 3; docs/design/permissions-v2/03-design.md §5.3 item 5
// and §13 finding 14; 04-multi-community.md §2.3).
//
// Every channel_members row records how it was made, in via
// (schema.ChannelMembershipVia), written once at the add and never
// rewritten: a removal deletes the row, and a later add records its own. A
// membership is ordinary (invite, self_join or added) only when the
// channel's own rules admitted it. Anything admitted only on
// manage_channels standing, or made by no principal at all, is
// operator_standing, which never counts toward an agent's grant ceiling. A
// single-community server never writes break_glass.
//
// Two facts beside via close the paths by which standing could otherwise
// come back as an ordinary value (the security review of #3146):
//
//   - channel_members.manages_ordinary says the row's manager grant was made
//     by the channel's own rules: at the channel's creation, for its creator,
//     or by someone who was then an ordinary manager of the channel. A
//     manager appointed on standing is a manager like any other, but the
//     adds they make are judged as standing (the manager hop).
//   - channels.visibility_ordinary says the channel's current visibility was
//     set by its own rules: at creation, or by an ordinary manager. A
//     self-join into a channel made public on standing is judged as standing
//     (the visibility flip).
//
// Both default to 0 and the via column to operator_standing, so a write
// path that forgets them fails closed; TestMembershipViaEveryInsert pins
// that every insert names via.

// membershipPath is the kind of membership write a via is decided for.
type membershipPath int

const (
	// pathCreator is the creator's own row at channel creation.
	pathCreator membershipPath = iota + 1
	// pathSelfJoin is a member joining a public channel themselves.
	pathSelfJoin
	// A landing channel at an invite's redemption or a guest's admission is
	// decided by landingViaTx, from the invite.

	// pathAdd is an add through the membership routes, by an operator, a
	// manager, the AI-admin door or no principal.
	pathAdd
)

// actingCredentialKey carries the id of the credential a request
// authenticated with into the store, so a membership write can judge an add
// made with a credential someone else issued as the issuer's as well
// (ADR-010 amendment, item 4). It holds an id only, never a token.
type actingCredentialKey struct{}

// WithActingCredential returns ctx carrying the id of the credential the
// request authenticated with. The server sets it once, where it records the
// credential; a context without it is judged on the actor alone.
func WithActingCredential(ctx context.Context, credentialID int64) context.Context {
	return context.WithValue(ctx, actingCredentialKey{}, credentialID)
}

// actingCredential is the credential id WithActingCredential stored.
func actingCredential(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(actingCredentialKey{}).(int64)
	return id, ok
}

// ordinaryManagerTx reports whether principalID is now an ordinary manager
// of channelID: an enabled, listed, non-guest person whose membership there
// is unbanned, holds manages, was made by an ordinary path, and whose
// manager grant was made by the channel's own rules. Only such a manager's
// adds are ordinary.
func ordinaryManagerTx(ctx context.Context, tx execer, channelID, principalID int64) (bool, error) {
	if principalID == 0 {
		return false, nil
	}
	var ok bool
	err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id
		 WHERE m.channel_id = ? AND m.principal_id = ?
		   AND `+managesSQL("m")+` AND m.manages_ordinary = 1
		   AND m.via IN ('invite', 'self_join', 'added')
		   AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL AND NOT `+activeGuestSQL+`)`,
		channelID, principalID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("store: check ordinary manager %d of channel %d: %w", principalID, channelID, err)
	}
	return ok, nil
}

// foreignIssuerTx reports whether anyone other than actorID stands behind the
// credential the request in ctx authenticated with (actingMakersTx, issue
// #3415), and names the nearest of them, for a notice or an audit row. A
// credential whose makers cannot be told, one that is not actorID's
// included, is foreign with no issuer (0), which never passes. A rule about
// what may be done asks every maker, not this one.
func foreignIssuerTx(ctx context.Context, tx execer, actorID int64) (issuer int64, foreign bool, err error) {
	makers, err := actingMakersTx(ctx, tx, actorID)
	if err != nil {
		return 0, false, err
	}
	return makers.nearest(), makers.foreign(), nil
}

// issuerPassesTx reports whether the act of actorID in ctx is not judged
// against it by its credential: the credential is the actor's own, or
// everyone else who stands behind it is an ordinary manager of channelID.
func issuerPassesTx(ctx context.Context, tx execer, channelID, actorID int64) (bool, error) {
	makers, err := actingMakersTx(ctx, tx, actorID)
	if err != nil {
		return false, err
	}
	return makers.every(func(id int64) (bool, error) { return ordinaryManagerTx(ctx, tx, channelID, id) })
}

// callerOrdinaryManagerTx reports whether actorID, acting with the
// credential in ctx, acts on channelID by the channel's own rules: it is an
// ordinary manager of the channel, and so is everyone else who stands behind
// its credential. An actor of 0 (no principal) never does. It
// decides an add's via, a manager grant's provenance and a visibility
// change's.
func callerOrdinaryManagerTx(ctx context.Context, tx execer, channelID, actorID int64) (bool, error) {
	ok, err := ordinaryManagerTx(ctx, tx, channelID, actorID)
	if err != nil || !ok {
		return false, err
	}
	return issuerPassesTx(ctx, tx, channelID, actorID)
}

// publicByOwnRulesTx reports whether channelID is public and was made so by
// its own rules (channels.visibility_ordinary).
func publicByOwnRulesTx(ctx context.Context, tx execer, channelID int64) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM channels WHERE id = ? AND visibility = 'public' AND visibility_ordinary = 1)",
		channelID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("store: check how channel %d became public: %w", channelID, err)
	}
	return ok, nil
}

// membershipViaTx decides the via of a membership about to be written on
// channelID by path, for actorID (the acting principal; 0 for none). It
// reads the state before the write, so a
// manager adding themselves is judged without the row being made. Every
// case it cannot show is ordinary is operator_standing; it never answers
// break_glass.
//
//   - pathCreator: added, unless no principal made it or the creator acted
//     with someone else's credential.
//   - pathSelfJoin: self_join when the channel is public by its own rules
//     and the joiner's credential passes; else operator_standing.
//   - pathAdd: added when the actor is an ordinary manager of the channel
//     (callerOrdinaryManagerTx); else operator_standing, which is every add
//     by an operator or owner on standing, every add through the AI-admin
//     door (an agent never manages a channel) and every add by no
//     principal.
func membershipViaTx(ctx context.Context, tx execer, path membershipPath, channelID, actorID int64) (schema.ChannelMembershipVia, error) {
	standing := schema.ChannelMembershipViaOperatorStanding
	if actorID == 0 {
		return standing, nil
	}
	var ok bool
	var err error
	var ordinary schema.ChannelMembershipVia
	switch path {
	case pathCreator:
		ordinary = schema.ChannelMembershipViaAdded
		var foreign bool
		_, foreign, err = foreignIssuerTx(ctx, tx, actorID)
		ok = !foreign
	case pathSelfJoin:
		ordinary = schema.ChannelMembershipViaSelfJoin
		if ok, err = publicByOwnRulesTx(ctx, tx, channelID); err == nil && ok {
			ok, err = issuerPassesTx(ctx, tx, channelID, actorID)
		}
	case pathAdd:
		ordinary = schema.ChannelMembershipViaAdded
		ok, err = callerOrdinaryManagerTx(ctx, tx, channelID, actorID)
	default:
		return "", fmt.Errorf("store: membership provenance: unknown path %d", path)
	}
	if err != nil {
		return "", err
	}
	if !ok {
		return standing, nil
	}
	return ordinary, nil
}

// inviteCredentialIssuerTx is what an invite records about the credential
// creatorID made it with (invites.credential_issuer): creatorID for its own,
// or a request with no credential (the host, authentication off); the maker
// of one a single other person stands behind; 0 for one whose makers cannot
// be told. The column holds one id, so a credential several people stand
// behind (issue #3415) is recorded as 0 too: its landings are judged as
// standing, never as ordinary on the word of one of them. What they are is
// then found from invite_credentials (invite_credentials.go).
// landingViaTx judges the invite's landings by it as well as by its maker.
//
// A credential that has ended since the request was authenticated makes no
// invite: ErrCredentialInvalid (issue #3556). A disable or an owner's sweep may
// have come in between, and it has closed the invites it could see. The three
// writers ask here under the write lock, before they write anything, so an
// invite is either there for the sweep to close or never made.
func inviteCredentialIssuerTx(ctx context.Context, tx execer, creatorID int64) (int64, error) {
	if credID, ok := actingCredential(ctx); ok {
		if live, err := credentialLiveTx(ctx, tx, credID, currentAuthSQL); err != nil {
			return 0, err
		} else if !live {
			return 0, ErrCredentialInvalid
		}
	}
	makers, err := actingMakersTx(ctx, tx, creatorID)
	switch {
	case err != nil:
		return 0, err
	case !makers.foreign():
		return creatorID, nil
	case len(makers.ids) > 1:
		return 0, nil
	}
	return makers.nearest(), nil
}

// landingViaTx decides the via of a landing in channelID at the redemption
// of invite inviteID, or at a guest's admission through it (0: no invite,
// which is open sign-up's default channels and the open guest address). It
// is invite when the channel is public by its own rules (the joiner could
// have joined it themselves), or when the invite's maker and the principal
// whose credential made it (invites.credential_issuer) are both ordinary
// managers of the channel now. It is operator_standing for no invite, an
// invite whose credential is unrecorded (NULL: made before migration 80) or
// whose credential's makers are not one known person (0), and every other
// landing.
func landingViaTx(ctx context.Context, tx execer, channelID, inviteID int64) (schema.ChannelMembershipVia, error) {
	standing := schema.ChannelMembershipViaOperatorStanding
	if inviteID == 0 {
		return standing, nil
	}
	switch ok, err := publicByOwnRulesTx(ctx, tx, channelID); {
	case err != nil:
		return "", err
	case ok:
		return schema.ChannelMembershipViaInvite, nil
	}
	var maker int64
	var issuer sql.NullInt64
	switch err := tx.QueryRowContext(ctx, "SELECT created_by, credential_issuer FROM invites WHERE id = ?", inviteID).Scan(&maker, &issuer); {
	case errors.Is(err, sql.ErrNoRows):
		return standing, nil
	case err != nil:
		return "", fmt.Errorf("store: read invite %d's maker: %w", inviteID, err)
	}
	if !issuer.Valid || issuer.Int64 == 0 {
		return standing, nil
	}
	for _, id := range []int64{maker, issuer.Int64} {
		switch ok, err := ordinaryManagerTx(ctx, tx, channelID, id); {
		case err != nil:
			return "", err
		case !ok:
			return standing, nil
		}
	}
	return schema.ChannelMembershipViaInvite, nil
}

// membershipViaMigration is the schema version that adds the provenance
// columns and backfills them (issue #3147).
const membershipViaMigration = 80

// auditMembershipViaBackfilled records the backfill's counts: actor system,
// subject server, detail <via>=<count> for each value, space-separated.
const auditMembershipViaBackfilled = "membership_via_backfilled"

// membershipViaStatements add the provenance columns. Each defaults to its
// fail-closed value: a row the backfill cannot show, and a write that
// forgets the column, read as not ordinary.
var membershipViaStatements = []string{
	`ALTER TABLE channel_members ADD COLUMN via TEXT NOT NULL DEFAULT 'operator_standing'
	CHECK (via IN ('invite', 'self_join', 'added', 'operator_standing', 'break_glass'))`,
	`ALTER TABLE channel_members ADD COLUMN manages_ordinary INTEGER NOT NULL DEFAULT 0 CHECK (manages_ordinary IN (0, 1))`,
	`ALTER TABLE channels ADD COLUMN visibility_ordinary INTEGER NOT NULL DEFAULT 0 CHECK (visibility_ordinary IN (0, 1))`,
	// The principal whose credential made the invite (inviteCredentialIssuerTx):
	// NULL for every invite made before, which landingViaTx never counts. No
	// foreign key: 0 records a credential that was not the maker's.
	`ALTER TABLE invites ADD COLUMN credential_issuer INTEGER`,
}

type memberKey struct{ channel, principal int64 }

// backfillMembershipVia is migration 80's Go step. It decides each existing
// row from what the database can show, and anything it cannot show stays at
// the fail-closed default (operator_standing, manages_ordinary 0,
// visibility_ordinary 0):
//
//  1. a channel is public by its own rules when its channel_created row says
//     it was made public and no channel_settings_changed row has changed its
//     visibility since;
//  2. the creator's row (channel_created's actor, added by themselves, made
//     at the channel's creation instant) is added, and its manager grant is
//     ordinary when it was granted at creation and never revoked;
//  3. a row added by no one (added_by NULL: the first membership migration,
//     authentication off, open sign-up, a guest admission) is
//     operator_standing;
//  4. a row the member added themselves is self_join in a channel public by
//     its own rules, else operator_standing (it may have been standing);
//  5. a row made at the member's redemption of an invite (added by the
//     invite's maker at the instant the member was created) is invite when
//     the maker is an ordinary manager of the channel or the channel is
//     public by its own rules, else operator_standing;
//  6. a row added by someone who is an ordinary manager of the channel by
//     rule 2, from before the row was made, is added;
//  7. everything else is operator_standing.
//
// A principal who has ever held a credential someone else issued is not
// provable: their creator rows (2), self-adds (4) and adds (6) stay at the
// default, and they are no manager for rules 5 and 6. An invite keeps
// credential_issuer NULL, so a redemption after the migration lands as
// standing unless the channel is public by its own rules (landingViaTx).
//
// It writes one membership_via_backfilled audit row with the counts when the
// database has any membership, bumps no revision and sends no event.
func backfillMembershipVia(ctx context.Context, tx *sql.Tx) error {
	type channelFacts struct {
		public    bool
		createdAt int64
		creator   int64
		// seen is set by the channel's first channel_created row.
		seen       bool
		bornPublic bool
		visChanged bool
		ownRules   bool
	}
	channels := map[int64]*channelFacts{}
	if err := eachRow(ctx, tx, "SELECT id, visibility, created_at FROM channels", func(scan func(...any) error) error {
		var id, createdAt int64
		var vis string
		if err := scan(&id, &vis, &createdAt); err != nil {
			return err
		}
		channels[id] = &channelFacts{public: vis == string(schema.ChannelPublic), createdAt: createdAt}
		return nil
	}); err != nil {
		return fmt.Errorf("read channels: %w", err)
	}
	grantedAtCreation := map[memberKey]bool{}
	revoked := map[memberKey]bool{}
	if err := eachRow(ctx, tx,
		`SELECT actor, action, subject, detail, created_at FROM audit_events
		 WHERE action IN ('channel_created', 'channel_settings_changed', 'member_manage_granted', 'member_manage_revoked')
		 ORDER BY id`, func(scan func(...any) error) error {
			var actor, action, subject, detail string
			var at int64
			if err := scan(&actor, &action, &subject, &detail, &at); err != nil {
				return err
			}
			id, ok := parseChannelSubject(subject)
			c := channels[id]
			if !ok || c == nil {
				return nil
			}
			switch action {
			case AuditChannelCreated:
				// The first creation row of a channel id is its creation.
				if !c.seen {
					c.seen = true
					c.creator = parsePrincipalActor(actor)
					c.bornPublic = createdPublic(detail)
				}
			case AuditChannelSettingsChanged:
				if settingsChangedVisibility(detail) {
					c.visChanged = true
				}
			case AuditMemberManageGranted, AuditMemberManageRevoked:
				p, ok := parsePrincipalDetail(detail)
				if !ok {
					return nil
				}
				k := memberKey{id, p}
				if action == AuditMemberManageRevoked {
					revoked[k] = true
				} else if at == c.createdAt {
					grantedAtCreation[k] = true
				}
			}
			return nil
		}); err != nil {
		return fmt.Errorf("read the audit trail: %w", err)
	}
	for _, c := range channels {
		c.ownRules = c.public && c.bornPublic && !c.visChanged
	}
	type principalFacts struct {
		createdAt int64
		inviteID  sql.NullInt64
	}
	principals := map[int64]principalFacts{}
	if err := eachRow(ctx, tx, "SELECT id, created_at, invite_id FROM principals", func(scan func(...any) error) error {
		var id int64
		var f principalFacts
		if err := scan(&id, &f.createdAt, &f.inviteID); err != nil {
			return err
		}
		principals[id] = f
		return nil
	}); err != nil {
		return fmt.Errorf("read principals: %w", err)
	}
	inviteMakers := map[int64]int64{}
	if err := eachRow(ctx, tx, "SELECT id, created_by FROM invites", func(scan func(...any) error) error {
		var id, by int64
		if err := scan(&id, &by); err != nil {
			return err
		}
		inviteMakers[id] = by
		return nil
	}); err != nil {
		return fmt.Errorf("read invites: %w", err)
	}
	// The audit trail does not say which credential an act was made with,
	// so an act by anyone who has ever held a credential someone else issued
	// (issued_by another principal, or a redeemed sign-in link another
	// principal made) cannot be shown to be their own: rules 2, 4 and 6 do
	// not count them, as the runtime would not have for an act made with
	// such a credential (foreignIssuerTx).
	unprovable := map[int64]bool{}
	if err := eachRow(ctx, tx,
		`SELECT principal_id FROM credentials WHERE issued_by IS NOT NULL AND issued_by <> principal_id
		 UNION SELECT principal_id FROM sign_in_links WHERE credential_id IS NOT NULL AND created_by <> principal_id`,
		func(scan func(...any) error) error {
			var id int64
			if err := scan(&id); err != nil {
				return err
			}
			unprovable[id] = true
			return nil
		}); err != nil {
		return fmt.Errorf("read credentials issued by others: %w", err)
	}
	type row struct {
		key       memberKey
		addedBy   sql.NullInt64
		createdAt int64
		manages   bool
		via       schema.ChannelMembershipVia
		ordinary  bool // manages_ordinary
	}
	var rows []*row
	if err := eachRow(ctx, tx, "SELECT channel_id, principal_id, added_by, created_at, manages FROM channel_members ORDER BY channel_id, principal_id",
		func(scan func(...any) error) error {
			r := &row{via: schema.ChannelMembershipViaOperatorStanding}
			var manages int
			if err := scan(&r.key.channel, &r.key.principal, &r.addedBy, &r.createdAt, &manages); err != nil {
				return err
			}
			r.manages = manages == 1
			rows = append(rows, r)
			return nil
		}); err != nil {
		return fmt.Errorf("read memberships: %w", err)
	}
	// Rule 2 first: the ordinary managers the later rules ask about.
	managerSince := map[memberKey]int64{}
	for _, r := range rows {
		c := channels[r.key.channel]
		if c == nil || c.creator == 0 || c.creator != r.key.principal || unprovable[r.key.principal] ||
			!r.addedBy.Valid || r.addedBy.Int64 != r.key.principal || r.createdAt != c.createdAt {
			continue
		}
		r.via = schema.ChannelMembershipViaAdded
		r.ordinary = r.manages && grantedAtCreation[r.key] && !revoked[r.key]
		if r.ordinary {
			managerSince[r.key] = r.createdAt
		}
	}
	ordinaryManagerBefore := func(channel, principal, at int64) bool {
		since, ok := managerSince[memberKey{channel, principal}]
		return ok && since <= at
	}
	for _, r := range rows {
		if r.via != schema.ChannelMembershipViaOperatorStanding {
			continue
		}
		c := channels[r.key.channel]
		ownRules := c != nil && c.ownRules
		switch p, by := principals[r.key.principal], r.addedBy.Int64; {
		case !r.addedBy.Valid: // rule 3
		case by == r.key.principal: // rule 4
			if ownRules && !unprovable[by] {
				r.via = schema.ChannelMembershipViaSelfJoin
			}
		case p.inviteID.Valid && inviteMakers[p.inviteID.Int64] == by && r.createdAt == p.createdAt: // rule 5
			if ordinaryManagerBefore(r.key.channel, by, r.createdAt) || ownRules {
				r.via = schema.ChannelMembershipViaInvite
			}
		case ordinaryManagerBefore(r.key.channel, by, r.createdAt): // rule 6
			r.via = schema.ChannelMembershipViaAdded
		}
	}
	counts := map[schema.ChannelMembershipVia]int{}
	for _, r := range rows {
		counts[r.via]++
		if r.via == schema.ChannelMembershipViaOperatorStanding && !r.ordinary {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE channel_members SET via = ?, manages_ordinary = ? WHERE channel_id = ? AND principal_id = ?",
			string(r.via), boolInt(r.ordinary), r.key.channel, r.key.principal); err != nil {
			return fmt.Errorf("record the provenance of %d in channel %d: %w", r.key.principal, r.key.channel, err)
		}
	}
	for id, c := range channels {
		if !c.ownRules {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE channels SET visibility_ordinary = 1 WHERE id = ?", id); err != nil {
			return fmt.Errorf("record how channel %d became public: %w", id, err)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	detail := fmt.Sprintf("added=%d invite=%d self_join=%d operator_standing=%d",
		counts[schema.ChannelMembershipViaAdded], counts[schema.ChannelMembershipViaInvite],
		counts[schema.ChannelMembershipViaSelfJoin], counts[schema.ChannelMembershipViaOperatorStanding])
	return appendAuditEventTx(ctx, tx, systemActor, auditMembershipViaBackfilled, "server", detail, time.Now())
}

// eachRow runs query and calls fn with each row's Scan.
func eachRow(ctx context.Context, tx *sql.Tx, query string, fn func(scan func(...any) error) error) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fn(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// parseChannelSubject reads channelSubject's "channel:<id>".
func parseChannelSubject(subject string) (int64, bool) {
	rest, ok := strings.CutPrefix(subject, "channel:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// parsePrincipalActor reads principalActor's "principal:<id>", 0 for any
// other actor.
func parsePrincipalActor(actor string) int64 {
	rest, ok := strings.CutPrefix(actor, "principal:")
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// parsePrincipalDetail reads memberDetail's "principal=<id>", alone.
func parsePrincipalDetail(detail string) (int64, bool) {
	rest, ok := strings.CutPrefix(detail, "principal=")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, err == nil && id > 0
}

// createdPublic reports whether a channel_created detail (name=<quoted>
// then space-separated fields) says the channel was made public. The name is
// skipped as a quoted string, so no name can read as a field.
func createdPublic(detail string) bool {
	rest, ok := strings.CutPrefix(detail, "name=")
	if !ok {
		return false
	}
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return false
	}
	for _, f := range strings.Fields(rest[len(quoted):]) {
		if f == "visibility="+string(schema.ChannelPublic) {
			return true
		}
	}
	return false
}

// settingsChangedVisibility reports whether a channel_settings_changed
// detail (space-separated field=old->new) changed the visibility.
func settingsChangedVisibility(detail string) bool {
	for _, f := range strings.Fields(detail) {
		if strings.HasPrefix(f, "visibility=") {
			return true
		}
	}
	return false
}
