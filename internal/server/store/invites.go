package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Invites (issue #436, ADR-008 §4, docs/design/private-alpha.md §3). An
// invite is a second way to get a credential: whoever holds its code joins as
// a new human principal, with the channels and grants the invite names and
// never more than its maker held. This file is the store half; the routes are
// A6b and operator administration A6c.
//
// The code is a secret like a credential token. Only its SHA-256 is stored; the
// plaintext is returned once, by CreateInvite. No code, hash or token appears
// in an audit row, a log line or an error string.

// Audit actions written by the invite store.
const (
	AuditInviteCreated           = "invite_created"
	AuditInviteRedeemed          = "invite_redeemed"
	AuditInviteClosed            = "invite_closed"
	AuditInvitesPaused           = "invites_paused"
	AuditInvitesResumed          = "invites_resumed"
	AuditInvitePermissionChanged = "invite_permission_changed"
	// AuditInviteSuspended and AuditInviteResumed are written, one row per
	// link, by a change to the permissions document that takes
	// make_member_links from a maker, or gives it back (ADR-014 design §7.5,
	// §8.5): actor system, subject the invite, detail reason=permission. The
	// link is suspended, not closed.
	AuditInviteSuspended = "invite_suspended"
	AuditInviteResumed   = "invite_resumed"
	// AuditJoinersDisabled and AuditInviteesDisabled summarise an operator's
	// bulk disable (issue #438); each principal it disabled has its own
	// principal_disabled row as well.
	AuditJoinersDisabled  = "joiners_disabled"
	AuditInviteesDisabled = "invitees_disabled"
	// AuditPrincipalCreated records that a principal was created. Invites
	// write it for a joiner; operator-created principals use it too (A12).
	AuditPrincipalCreated = "principal_created"
)

// Why an invite was closed, the reason= of its invite_closed row (issue
// #438): by an operator who did not make it, by its maker, because its maker
// was disabled, or because its maker lost the right to invite.
const (
	InviteCloseOperator          = "operator"
	InviteCloseCreator           = "creator"
	InviteCloseCreatorDisabled   = "creator_disabled"
	InviteClosePermissionRevoked = "permission_revoked"
)

// The values of invites.link (migration 40, community model §2.1): 'legacy'
// for an invite made before the community model, which keeps its old rules;
// 'member' for a member link (stored with the published kind 'open'). 'guest'
// is in the column's CHECK for the later guest issue (#1004); nothing writes
// it, and every rule that does not name it treats it as no member link.
const (
	linkLegacy = "legacy"
	linkMember = "member"
)

// settingInvitesPaused is the server_settings key of the pause switch.
const settingInvitesPaused = "invites_paused"

// Errors returned by the invite store, in addition to ErrNotFound,
// ErrDuplicate and ErrPrincipalNotFound.
var (
	// ErrInviteInvalid is the single error for a code that is unknown,
	// expired, used up or closed, or whose inviter is disabled or no longer
	// allowed to invite. The cases are deliberately indistinguishable.
	ErrInviteInvalid = errors.New("store: invite invalid")
	// ErrInvitesPaused is returned while an operator has paused invites.
	ErrInvitesPaused = errors.New("store: invites are paused")
	// ErrInviteAllowanceExceeded is returned when the inviter already has as
	// many outstanding personal invites as the allowance permits.
	ErrInviteAllowanceExceeded = errors.New("store: invite allowance exceeded")
	// ErrLinkNeedsProof is returned by CreateMemberLink under
	// InviteOptions.WithoutProof for a link that is not a limited link: the
	// caller needs a recent proof of password and code to make it.
	ErrLinkNeedsProof = errors.New("store: this link needs a recent proof")
	// ErrInviteGrantExceedsInviter is returned when an invite names a channel
	// or voice its maker does not hold, or asks for the right to invite from a
	// maker who is not an operator (only operators grant it, issue #457).
	ErrInviteGrantExceedsInviter = errors.New("store: invite grants more than its maker holds")
	// ErrInviteNotAllowed is returned when the caller may not make or close
	// this invite, or may not hold the right to invite.
	ErrInviteNotAllowed = errors.New("store: invite not allowed")
	// ErrInviteRequestInvalid wraps a request the schema refuses.
	ErrInviteRequestInvalid = errors.New("store: invalid invite request")
)

// inviteRefusal is an invite refusal that names the permission the maker
// lacks (ADR-014 design §7.4): errors.Is matches sentinel, and errors.As a
// *PermissionError gives perm. Its text is the sentinel's and the reason,
// as the plain wrapped refusals read.
func inviteRefusal(sentinel error, perm schema.Permission, reason string) error {
	return &PermissionError{Err: sentinel, Permission: perm, Reason: reason}
}

// InviteState is where an invite is in its life, for listing.
type InviteState string

// Invite states. Closed wins over used, and used over expired.
const (
	InviteStateOpen    InviteState = "open"
	InviteStateClosed  InviteState = "closed"
	InviteStateUsed    InviteState = "used"
	InviteStateExpired InviteState = "expired"
)

// InviteOptions tunes CreateInvite. The allowance is not an option: it is
// the member link allowance of the limits block (memberLinkAllowanceTx,
// limits.go), read under the write lock.
type InviteOptions struct {
	// WithoutProof is set by the server for an operator's browser session
	// that holds no recent proof of password and code (issue #2830): the
	// store makes the member link only if it is a limited link
	// (LimitedLinkMaxLifetime, LimitedLinkMaxUses, no landing channels, and
	// fewer open limited links than the allowance), else it refuses with
	// ErrLinkNeedsProof, and the audit row says the link was made without a
	// proof. Only CreateMemberLink reads it.
	WithoutProof bool
}

// InviteFilter selects invites for ListInvites. A zero field matches all.
type InviteFilter struct {
	CreatedBy int64
	Kind      schema.InviteKind
	State     InviteState
}

// RedeemedInvite is what redeeming an invite made.
type RedeemedInvite struct {
	Principal  Principal
	Credential schema.CredentialV1
	// Token is the credential's plaintext token, shown once.
	Token string
	// DroppedChannels are the ids of channels a personal invite named that its
	// maker had left by redemption, or no longer stands behind (a private
	// channel it does not manage, issue #3213; an archived one), so the
	// joiner was not added to them. The audit row says why (droppedDetail).
	DroppedChannels []int64
}

// NewInviteCode returns a fresh invite code: the "conch_inv_" prefix followed
// by 32 bytes from crypto/rand in unpadded base64url.
func NewInviteCode() (string, error) {
	b := make([]byte, schema.InviteCodeRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("store: generate invite code: %w", err)
	}
	return schema.InviteCodePrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// HashInviteCode returns the lowercase hex SHA-256 of code: the only form of
// it the store keeps, and what PreviewInvite and RedeemInvite take.
func HashInviteCode(code string) string { return hashCredentialToken(code) }

func inviteSubject(id int64) string { return fmt.Sprintf("invite:%d", id) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// inviteRow is one invites row.
type inviteRow struct {
	id         int64
	kind       schema.InviteKind
	codeHash   string
	createdBy  int64
	createdAt  int64
	expiresAt  int64
	maxUses    sql.NullInt64
	uses       int64
	closedAt   sql.NullInt64
	voice      bool
	mayInvite  bool
	lifetimeMs int64
	joinAs     schema.InviteJoinMode
	// link is the community model's link kind (migration 40): linkLegacy for
	// every invite made before it, which keeps working as it did; linkMember
	// for a member link. Every rule that used to switch on kind switches on
	// it for a member link (design §2.1).
	link         string
	creatorName  string
	creatorOff   bool
	creatorHuman bool
	creatorMay   bool
	creatorVoice bool
	// approvedBy and requestID are set on a link minted from an approved
	// member link request (migration 75, issue #2949): the approver, whose
	// authority the link stands on, and the request. NULL on every other
	// link.
	approvedBy sql.NullInt64
	requestID  sql.NullInt64
	// maker is what the maker holds now, read by loadMakerTx; zero (holding
	// nothing) until it is loaded. approver is what approvedBy holds now,
	// loaded with it for a requested link.
	maker    makerRights
	approver makerRights
}

// makerRights is what an invite's maker holds now, by permission (ADR-014
// design §7.2.1, §7.3): read in the transaction that judges the invite, so a
// change to the document or to the maker takes effect at the next
// redemption, not when the invite was made.
type makerRights struct {
	// members: manage_members, which an open link and a may_invite grant need.
	members bool
	// channels: manage_channels, which keeps the channels the maker is not in.
	channels bool
	// links: make_member_links, which a personal invite needs; for a member it
	// is withheld by the may_invite brake (design §5).
	links bool
}

// makerRightsTx reads what principalID holds now. A principal with no row
// holds nothing.
//
// standing says what is asked. Making an invite is an act of authority, so
// an agent's grant counts only where the admin door dispatched the request
// (standing false; WithAdminDispatch). Whether an invite already made still
// stands behind its maker is a fact about the maker, judged in whoever's
// request redeems or previews it (standing true): an agent's grant is read
// whatever the context, so a link an AI administrator made works while it
// holds the grant and is suspended when the grant goes (issue #1326).
func makerRightsTx(ctx context.Context, tx execer, principalID int64, standing bool) (makerRights, error) {
	p, found, err := queryPrincipal(ctx, tx, principalID)
	if err != nil || !found {
		return makerRights{}, err
	}
	load := withAgentAuthorityTx
	if standing {
		load = withAgentGrantTx
	}
	if p, err = load(ctx, tx, p); err != nil {
		return makerRights{}, err
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return makerRights{}, err
	}
	return makerRights{
		members:  principalHolds(p, d, schema.PermManageMembers),
		channels: principalHolds(p, d, schema.PermManageChannels),
		links:    principalHolds(p, d, schema.PermMakeMemberLinks),
	}, nil
}

// loadMakerTx fills r.maker from the maker as it is now, and r.approver from
// the approver of a requested link.
func (r *inviteRow) loadMakerTx(ctx context.Context, tx execer) error {
	m, err := makerRightsTx(ctx, tx, r.createdBy, true)
	if err != nil {
		return fmt.Errorf("store: invite maker rights: %w", err)
	}
	r.maker = m
	if r.approvedBy.Valid {
		a, err := makerRightsTx(ctx, tx, r.approvedBy.Int64, true)
		if err != nil {
			return fmt.Errorf("store: invite approver rights: %w", err)
		}
		r.approver = a
	}
	return nil
}

const inviteColumns = `i.id, i.kind, i.code_hash, i.created_by, i.created_at, i.expires_at, i.max_uses, i.uses,
	i.closed_at, i.voice, i.may_invite, i.credential_lifetime_ms, i.join_as, i.link,
	p.name, p.disabled_at IS NOT NULL, p.kind = 'human', p.may_invite, p.voice_allowed,
	i.approved_by, i.request_id`

func scanInvite(row interface{ Scan(...any) error }) (inviteRow, error) {
	var r inviteRow
	var kind, joinAs string
	err := row.Scan(&r.id, &kind, &r.codeHash, &r.createdBy, &r.createdAt, &r.expiresAt, &r.maxUses, &r.uses,
		&r.closedAt, &r.voice, &r.mayInvite, &r.lifetimeMs, &joinAs, &r.link,
		&r.creatorName, &r.creatorOff, &r.creatorHuman, &r.creatorMay, &r.creatorVoice,
		&r.approvedBy, &r.requestID)
	r.kind = schema.InviteKind(kind)
	r.joinAs = schema.InviteJoinMode(joinAs)
	return r, err
}

// state reports where the invite is at now.
func (r inviteRow) state(now time.Time) InviteState {
	switch {
	case r.closedAt.Valid:
		return InviteStateClosed
	case r.maxUses.Valid && r.uses >= r.maxUses.Int64:
		return InviteStateUsed
	case r.expiresAt <= now.UnixMilli():
		return InviteStateExpired
	default:
		return InviteStateOpen
	}
}

// makerStillAllowed reports whether the invite's maker may still stand behind
// it: enabled, human, and holding now the right the invite's kind needs (r.maker,
// loaded by loadMakerTx): manage_members for an open link, make_member_links
// for a personal one (ADR-014 design §7.3). Anything else fails closed, so
// taking an inviter's right away suspends the invites they left
// outstanding, and they work again if it comes back.
func (r inviteRow) makerStillAllowed() bool {
	// A disabled maker never stands behind a link. Whether the maker is a
	// human or a granted agent (issue #1326), what it holds now decides
	// (r.maker): an agent without the grant, a guest and a hidden principal
	// hold nothing (principalHolds), so their links stay suspended.
	if r.creatorOff {
		return false
	}
	// A link minted from an approved member link request (issue #2949,
	// permissions-v2 §3.2) stands on its approver's authority: the approver
	// holds manage_members now, or is an owner, and its maker, the
	// requester, is still a person. The requester's make_member_links,
	// which they asked because they lacked, is not asked; their brake,
	// disable or demotion closes the link as it closes any member link of
	// theirs. An older binary reads no approved_by and asks the requester's
	// make_member_links, which refuses the link (§9 B2: fail closed).
	if r.link == linkMember && r.approvedBy.Valid {
		return r.creatorHuman && r.approver.members
	}
	// A member link, like a personal invite, stands behind make_member_links:
	// held by a member only with the may_invite brake on, and never by an
	// agent, a disabled, a hidden or an ended guest (principalHolds). A role
	// cell turned off suspends it; the brake closes it for good (SetMayInvite).
	if r.link == linkMember || r.kind == schema.InviteKindPersonal {
		return r.maker.links
	}
	return r.maker.members
}

// wire is the invite as v1 tells it. A member link is projected for old
// clients (design §3.3, issue #986): kind open, the channels a joiner would
// land in now (the caller passes them), voice on, no right to invite passed
// on, joining as an account, and its expiry or the NoExpiryMillis sentinel.
// Lossy, and for old clients only.
func (r inviteRow) wire(channels []schema.InviteChannelV1) schema.InviteV1 {
	if r.link == linkMember {
		r.kind, r.voice, r.mayInvite, r.joinAs = schema.InviteKindOpen, true, false, schema.InviteJoinAccount
	}
	inv := schema.InviteV1{
		ID:                        r.id,
		Kind:                      r.kind,
		CreatedBy:                 r.createdBy,
		CreatedAt:                 schema.NewTimestamp(time.UnixMilli(r.createdAt)),
		ExpiresAt:                 schema.NewTimestamp(time.UnixMilli(r.expiresAt)),
		Uses:                      r.uses,
		ClosedAt:                  msToTimestampPtr(r.closedAt),
		Channels:                  channels,
		Voice:                     r.voice,
		MayInvite:                 r.mayInvite,
		CredentialLifetimeSeconds: r.lifetimeMs / 1000,
		JoinAs:                    r.joinAs,
	}
	if r.maxUses.Valid {
		n := r.maxUses.Int64
		inv.MaxUses = &n
	}
	return inv
}

// inviteChannelsTx returns the channels an invite names, by channel id.
func inviteChannelsTx(ctx context.Context, tx execer, inviteID int64) ([]schema.InviteChannelV1, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT c.id, c.name FROM invite_channels ic JOIN channels c ON c.id = ic.channel_id
		 WHERE ic.invite_id = ? ORDER BY c.id`, inviteID)
	if err != nil {
		return nil, fmt.Errorf("store: invite channels: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.InviteChannelV1{}
	for rows.Next() {
		var c schema.InviteChannelV1
		if err := rows.Scan(&c.ID, &c.Name); err != nil {
			return nil, fmt.Errorf("store: invite channels: scan: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: invite channels: %w", err)
	}
	return out, nil
}

// effectiveChannelsTx splits the channels an invite names into those a joiner
// is added to and those dropped, each dropped one with why. While its maker
// holds manage_channels (r.maker, loaded by loadMakerTx) an invite keeps
// every named channel that exists. Otherwise it keeps only the channels its
// maker is still a member of, so an invite never outlives its maker's access
// (ADR-014 design §7.3), and of those a private channel only while its maker
// manages it (issue #3213, legacyLandingTx).
//
// A member link has no per-channel grant: it lands its joiner in the default
// channels as they are now, which may be none. A link whose maker named
// landing channels (O5) lands in those instead, and only while its maker
// still holds manage_channels; without it nothing is kept and every landing
// channel is dropped, so the link fails closed (usableInviteTx).
//
// An archived channel is dropped as one a joiner may not enter (issue #844):
// the redemption still succeeds for the others, and an invite left with no
// channel fails as one whose maker lost access does.
//
// A live temporary room among those left fails the whole redemption, or the
// preview, with ErrTemporaryRoomNotAllowed (03 §6.9, issue #3235): no link is
// made with one, so a row that names one is not to be trusted, and dropping it
// would hide that. Nothing is written and no use is spent.
func effectiveChannelsTx(ctx context.Context, tx execer, r inviteRow) (kept []schema.InviteChannelV1, dropped []droppedChannel, err error) {
	kept, dropped, err = permittedChannelsTx(ctx, tx, r)
	if err != nil {
		return nil, nil, err
	}
	live := kept[:0:0]
	for _, c := range kept {
		switch err := channelNotArchivedTx(ctx, tx, c.ID); {
		case errors.Is(err, ErrChannelArchived):
			dropped = append(dropped, droppedChannel{c, dropArchived})
		case err != nil:
			return nil, nil, err
		default:
			if err := refuseRoomTx(ctx, tx, c.ID, roomNotLanding); err != nil {
				return nil, nil, err
			}
			live = append(live, c)
		}
	}
	return live, dropped, nil
}

// droppedChannel is a channel an invite names that a redemption left out,
// with why (one of the drop* reasons), for the invite_redeemed audit row
// (droppedDetail).
type droppedChannel struct {
	schema.InviteChannelV1
	reason string
}

// Why a redemption left a named channel out. Each is a word for the audit
// row and says nothing about the code.
const (
	// dropNoManageChannels: a member link's landing channel, whose maker no
	// longer holds manage_channels.
	dropNoManageChannels = "maker_lacks_manage_channels"
	// dropNotMember: a legacy invite's channel its maker is no longer in.
	dropNotMember = "maker_not_member"
	// dropNotManager: a legacy invite's private channel its maker is in but
	// does not manage, and holds no manage_channels for (issue #3213).
	dropNotManager = "maker_not_manager"
	// dropArchived: a channel archived since (issue #844).
	dropArchived = "archived"
)

// droppedDetail is the dropped part of an invite_redeemed detail:
// dropped_channels=<ids> (or none), as it always read, then, when anything
// was dropped, dropped_why=<id>:<reason>,... in the same order.
func droppedDetail(dropped []droppedChannel) string {
	if len(dropped) == 0 {
		return "dropped_channels=none"
	}
	ids := make([]string, len(dropped))
	why := make([]string, len(dropped))
	for i, c := range dropped {
		ids[i] = strconv.FormatInt(c.ID, 10)
		why[i] = ids[i] + ":" + c.reason
	}
	return "dropped_channels=" + strings.Join(ids, ",") + " dropped_why=" + strings.Join(why, ",")
}

// permittedChannelsTx is effectiveChannelsTx before the archived filter: the
// split by what the invite's maker still stands behind.
func permittedChannelsTx(ctx context.Context, tx execer, r inviteRow) (kept []schema.InviteChannelV1, dropped []droppedChannel, err error) {
	all, err := inviteChannelsTx(ctx, tx, r.id)
	if err != nil {
		return nil, nil, err
	}
	if r.link == linkMember {
		switch {
		case len(all) == 0:
			kept, err = openChannelsTx(ctx, tx)
			return kept, nil, err
		case r.maker.channels:
			return all, nil, nil
		default:
			return nil, dropAll(all, dropNoManageChannels), nil
		}
	}
	if r.maker.channels {
		return all, nil, nil
	}
	for _, c := range all {
		reason, err := legacyLandingTx(ctx, tx, c.ID, r.createdBy)
		switch {
		case err != nil:
			return nil, nil, err
		case reason == "":
			kept = append(kept, c)
		default:
			dropped = append(dropped, droppedChannel{c, reason})
		}
	}
	return kept, dropped, nil
}

// dropAll is every channel of all, dropped for reason.
func dropAll(all []schema.InviteChannelV1, reason string) []droppedChannel {
	out := make([]droppedChannel, len(all))
	for i, c := range all {
		out[i] = droppedChannel{c, reason}
	}
	return out
}

// legacyLandingTx says whether a legacy (v1, not member link) invite made by
// makerID, who holds no manage_channels now (the caller has asked), may land
// a joiner in channelID: "" when it may, else why not (dropNotMember,
// dropNotManager). It is the rule CreateInvite applies too, so an invite is
// judged by what its maker may do now, as a member link's landing is
// (issue #3213): the maker must be a member of the channel, and of a private
// one also a manager, ordinary or on standing. A plain member's legacy
// invite, made before #1134, no longer lands its joiner in a private channel
// without its manager. A public channel the joiner could join themselves,
// so membership is enough there, as it always was.
func legacyLandingTx(ctx context.Context, tx execer, channelID, makerID int64) (string, error) {
	var manages bool
	var visibility string
	switch err := tx.QueryRowContext(ctx,
		`SELECT `+managesSQL("m")+`, c.visibility FROM `+liveMembers+` m JOIN channels c ON c.id = m.channel_id
		 WHERE m.channel_id = ? AND m.principal_id = ?`, channelID, makerID).Scan(&manages, &visibility); {
	case errors.Is(err, sql.ErrNoRows):
		return dropNotMember, nil
	case err != nil:
		return "", fmt.Errorf("store: invite maker membership of channel %d: %w", channelID, err)
	}
	if visibility == string(schema.ChannelPublic) || manages {
		return "", nil
	}
	return dropNotManager, nil
}

// notLanded is dropped without the channels landed holds.
func notLanded(dropped []droppedChannel, landed []schema.InviteChannelV1) []droppedChannel {
	in := make(map[int64]bool, len(landed))
	for _, c := range landed {
		in[c.ID] = true
	}
	out := dropped[:0:0]
	for _, d := range dropped {
		if !in[d.ID] {
			out = append(out, d)
		}
	}
	return out
}

// unionChannels is a with each channel of b it does not hold already
// appended, in b's order.
func unionChannels(a, b []schema.InviteChannelV1) []schema.InviteChannelV1 {
	seen := make(map[int64]bool, len(a))
	for _, c := range a {
		seen[c.ID] = true
	}
	out := append([]schema.InviteChannelV1{}, a...)
	for _, c := range b {
		if !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c)
		}
	}
	return out
}

func invitesPausedTx(ctx context.Context, tx execer) (bool, error) {
	var v string
	switch err := tx.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", settingInvitesPaused).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: read invites_paused: %w", err)
	}
	// Anything that is not a clear "false" counts as paused: a pause switch
	// that cannot be read must not let people in.
	paused, perr := strconv.ParseBool(v)
	return paused || perr != nil, nil
}

// usableInviteTx finds the invite whose code hashes to codeHash and returns it
// with the channels a joiner would get, or ErrInviteInvalid. The caller has
// already checked the pause switch. The stored hash is compared in constant
// time even though the row was found by it, as for credentials.
func usableInviteTx(ctx context.Context, tx execer, codeHash string, now time.Time) (inviteRow, []schema.InviteChannelV1, []droppedChannel, error) {
	r, err := scanInvite(tx.QueryRowContext(ctx,
		`SELECT `+inviteColumns+` FROM invites i JOIN principals p ON p.id = i.created_by WHERE i.code_hash = ?`, codeHash))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return inviteRow{}, nil, nil, ErrInviteInvalid
	case err != nil:
		return inviteRow{}, nil, nil, fmt.Errorf("store: find invite: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(r.codeHash), []byte(codeHash)) != 1 {
		return inviteRow{}, nil, nil, ErrInviteInvalid
	}
	if err := r.loadMakerTx(ctx, tx); err != nil {
		return inviteRow{}, nil, nil, err
	}
	if r.state(now) != InviteStateOpen || !r.makerStillAllowed() {
		return inviteRow{}, nil, nil, ErrInviteInvalid
	}
	kept, dropped, err := effectiveChannelsTx(ctx, tx, r)
	if err != nil {
		return inviteRow{}, nil, nil, err
	}
	// A member link with no default channels is good: its joiner is a member
	// in no channel. One whose landing channels were all dropped is not.
	if len(kept) == 0 && (r.link != linkMember || len(dropped) > 0) {
		return inviteRow{}, nil, nil, ErrInviteInvalid
	}
	return r, kept, dropped, nil
}

// outstandingMemberLinksTx counts creatorID's member links and personal
// invites that are still open at now: not closed, not expired, and not used
// up. A link with no use cap is never used up, so it counts as open
// (max_uses IS NULL OR uses < max_uses). It is the one rule the allowance is
// counted by, for CreateMemberLink, the v1 CreateInvite and InvitesRemaining
// alike, so a member cannot hold the allowance twice, once as v1 personal
// invites and once as v2 links. A legacy open invite is neither, and is not
// counted.
func outstandingMemberLinksTx(ctx context.Context, tx execer, creatorID int64, now time.Time) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM invites
		 WHERE created_by = ? AND (link = 'member' OR kind = 'personal') AND closed_at IS NULL AND expires_at > ?
		   AND (max_uses IS NULL OR uses < max_uses)`,
		creatorID, now.UnixMilli()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count outstanding member links: %w", err)
	}
	return n, nil
}

// InvitesRemaining reports how many more member links or personal invites principalID may make at
// now: the member link allowance (memberLinkAllowanceTx) less their open member links and personal
// invites, never below zero (an operator may have lowered the allowance
// since). It does not ask whether they may invite at all, and operators have
// no allowance: the caller decides whether the number applies.
func (s *Store) InvitesRemaining(ctx context.Context, principalID int64, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("store: invites remaining: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	outstanding, err := outstandingMemberLinksTx(ctx, tx, principalID, now.Truncate(time.Millisecond))
	if err != nil {
		return 0, fmt.Errorf("store: invites remaining: %w", err)
	}
	allowance, err := s.memberLinkAllowanceTx(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("store: invites remaining: %w", err)
	}
	return max(allowance-outstanding, 0), nil
}

// CreateInvite makes an invite for creatorID and returns it with its code,
// which is shown only here. It validates req, applies the defaults for what it
// leaves out, and checks in one IMMEDIATE transaction with the insert that:
//
//   - invites are not paused (ErrInvitesPaused);
//   - the creator is an enabled human who may make this kind, by what it
//     holds now (ADR-014 design §7.3): a personal invite needs
//     make_member_links (an operator, or a member with the right to invite),
//     an open link needs manage_members (ErrInviteNotAllowed);
//   - an invite grants only what its maker holds: without manage_channels
//     the maker must be a member of every channel named, and a manager of
//     each private one (issue #3213); voice needs
//     voice_allowed; only a holder of manage_members grants the right to
//     invite, issue #457 (ErrInviteGrantExceedsInviter; a channel that does
//     not exist is the same answer without manage_channels, and ErrNotFound
//     with it);
//   - without manage_members, the creator has fewer outstanding personal
//     invites than the allowance (ErrInviteAllowanceExceeded).
//
// invite_created is audited in the same transaction. The code is not.
func (s *Store) CreateInvite(ctx context.Context, actor string, creatorID int64, req schema.CreateInviteRequestV1, opts InviteOptions, now time.Time) (schema.CreateInviteResponseV1, error) {
	now = now.Truncate(time.Millisecond)
	if err := req.Validate(now); err != nil {
		return schema.CreateInviteResponseV1{}, fmt.Errorf("%w: %w", ErrInviteRequestInvalid, err)
	}
	expires := req.EffectiveExpiry(now).Truncate(time.Millisecond)
	mayInvite := req.EffectiveMayInvite()
	lifetimeMs := req.EffectiveCredentialLifetime().Milliseconds()
	joinAs := req.EffectiveJoinAs()
	// Guests are removed for now (issue #1005): an invite admits accounts
	// only. Refused before anything is read, so the answer says nothing else.
	if InviteAdmitsGuests(joinAs) {
		return schema.CreateInviteResponseV1{}, fmt.Errorf("%w: an invite may admit accounts only", ErrGuestsRemoved)
	}
	code, err := NewInviteCode()
	if err != nil {
		return schema.CreateInviteResponseV1{}, err
	}

	var out schema.InviteV1
	err = s.withImmediateTx(ctx, func(tx execer) error {
		if paused, err := invitesPausedTx(ctx, tx); err != nil {
			return err
		} else if paused {
			return ErrInvitesPaused
		}

		creator, found, err := queryPrincipal(ctx, tx, creatorID)
		switch {
		case err != nil:
			return fmt.Errorf("store: create invite: find creator: %w", err)
		case !found:
			return ErrPrincipalNotFound
		}
		if creator.DisabledAt != nil || creator.Kind != PrincipalHuman {
			return ErrInviteNotAllowed
		}
		// What the maker may do is what it holds now, by permission (ADR-014
		// design §7.2.1, §7.3), never its role: manage_members for an open
		// link, its allowance and a may_invite grant; manage_channels for a
		// channel it is not in; make_member_links (with a member's may_invite
		// brake) for a personal invite.
		rights, err := makerRightsTx(ctx, tx, creatorID, false)
		if err != nil {
			return fmt.Errorf("store: create invite: %w", err)
		}
		// Each refusal names the permission it lacks (ADR-014 design §7.4):
		// a *PermissionError wrapping the sentinel, which errors.Is still
		// matches. The handler tells only a caller whose role could hold it.
		switch req.Kind {
		case schema.InviteKindOpen:
			if !rights.members {
				return inviteRefusal(ErrInviteNotAllowed, schema.PermManageMembers, "only an operator makes an open link")
			}
		default:
			if !rights.links {
				return inviteRefusal(ErrInviteNotAllowed, schema.PermMakeMemberLinks, "you may not invite")
			}
		}
		if req.Voice && !creator.VoiceAllowed {
			return fmt.Errorf("%w: you do not hold voice", ErrInviteGrantExceedsInviter)
		}
		// Only a holder of manage_members grants the right to invite (issue
		// #457): a tester who may invite still cannot pass the right on.
		if mayInvite && !rights.members {
			return inviteRefusal(ErrInviteGrantExceedsInviter, schema.PermManageMembers, "only an operator grants the right to invite")
		}

		channelIDs := make([]int64, 0, len(req.Channels))
		for _, name := range req.Channels {
			var id int64
			switch err := tx.QueryRowContext(ctx, "SELECT id FROM channels WHERE name = ?", name).Scan(&id); {
			case errors.Is(err, sql.ErrNoRows):
				if rights.channels {
					return fmt.Errorf("store: create invite: channel %q: %w", name, ErrNotFound)
				}
				// Not told apart from a channel the creator is not in, so
				// naming channels does not reveal which exist.
				return inviteRefusal(ErrInviteGrantExceedsInviter, schema.PermManageChannels, "a channel you are not in")
			case err != nil:
				return fmt.Errorf("store: create invite: find channel: %w", err)
			}
			// Without manage_channels the creator must be in the channel,
			// and manage it when it is private: the rule redemption judges
			// the invite by (legacyLandingTx, issue #3213).
			if !rights.channels {
				switch reason, err := legacyLandingTx(ctx, tx, id, creatorID); {
				case err != nil:
					return fmt.Errorf("store: create invite: %w", err)
				case reason == dropNotMember:
					return inviteRefusal(ErrInviteGrantExceedsInviter, schema.PermManageChannels, "a channel you are not in")
				case reason != "":
					return inviteRefusal(ErrInviteGrantExceedsInviter, schema.PermManageChannels, "a private channel you do not manage")
				}
			}
			// A temporary room is no invite's channel (03 §6.9, issue #3235).
			if err := refuseRoomTx(ctx, tx, id, roomNotLanding); err != nil {
				return err
			}
			// The archived guard of an invite naming the channel (issue
			// #844): after the creator's standing in it is established.
			if err := channelNotArchivedTx(ctx, tx, id); err != nil {
				return err
			}
			channelIDs = append(channelIDs, id)
		}

		// The allowance binds anyone without manage_members, a restricted
		// operator included (ADR-014 design §7.3, N1).
		if req.Kind == schema.InviteKindPersonal && !rights.members {
			outstanding, err := outstandingMemberLinksTx(ctx, tx, creatorID, now)
			if err != nil {
				return fmt.Errorf("store: create invite: %w", err)
			}
			allowance, err := s.memberLinkAllowanceTx(ctx, tx)
			if err != nil {
				return err
			}
			if outstanding >= allowance {
				return ErrInviteAllowanceExceeded
			}
		}

		var maxUses any
		switch {
		case req.Kind == schema.InviteKindPersonal:
			maxUses = 1
		case req.MaxUses != nil:
			maxUses = *req.MaxUses
		}
		// Whose credential made it, so its landings are judged by that
		// principal too (issue #3147, landingViaTx).
		issuer, err := inviteCredentialIssuerTx(ctx, tx, creatorID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO invites (kind, code_hash, created_by, created_at, expires_at, max_uses, voice, may_invite, credential_lifetime_ms, join_as, credential_issuer)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(req.Kind), HashInviteCode(code), creatorID, now.UnixMilli(), expires.UnixMilli(), maxUses,
			boolInt(req.Voice), boolInt(mayInvite), lifetimeMs, string(joinAs), issuer)
		if err != nil {
			return fmt.Errorf("store: create invite: insert: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: create invite: id: %w", err)
		}
		for _, cid := range channelIDs {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO invite_channels (invite_id, channel_id) VALUES (?, ?)", id, cid); err != nil {
				return fmt.Errorf("store: create invite: insert channel: %w", err)
			}
		}

		r, err := scanInvite(tx.QueryRowContext(ctx,
			`SELECT `+inviteColumns+` FROM invites i JOIN principals p ON p.id = i.created_by WHERE i.id = ?`, id))
		if err != nil {
			return fmt.Errorf("store: create invite: read back: %w", err)
		}
		channels, err := inviteChannelsTx(ctx, tx, id)
		if err != nil {
			return err
		}
		out = r.wire(channels)

		ids := make([]string, len(channels))
		for i, c := range channels {
			ids[i] = strconv.FormatInt(c.ID, 10)
		}
		uses := "none"
		if out.MaxUses != nil {
			uses = strconv.FormatInt(*out.MaxUses, 10)
		}
		detail := fmt.Sprintf("invite=%d kind=%s channels=%s voice=%t may_invite=%t expires=%s max_uses=%s",
			id, req.Kind, strings.Join(ids, ","), req.Voice, mayInvite, out.ExpiresAt.Time().Format(time.RFC3339), uses)
		// Said only when it is not the default, so an account invite's row
		// reads exactly as it did before invites had modes.
		if joinAs != schema.InviteJoinAccount {
			detail += " join_as=" + string(joinAs)
		}
		return appendAuditEventTx(ctx, tx, actor, AuditInviteCreated, inviteSubject(id), detail, now)
	})
	if err != nil {
		return schema.CreateInviteResponseV1{}, err
	}
	return schema.CreateInviteResponseV1{Invite: out, Code: code}, nil
}

// PreviewInvite says what the invite with this code hash would grant, without
// using it: who made it and the channels a joiner would be added to. It
// returns ErrInvitesPaused while invites are paused (checked before the code,
// so a pause says nothing about any code) and ErrInviteInvalid for a code that
// is unknown, expired, used up, closed, or whose maker may no longer stand
// behind it. Join is what the invite offers now, by the rule redemption
// applies (inviteJoinOptions): its join_as under the server's guest switch
// and the cap on live visits; the per-address cap is the server's to apply.
// It writes nothing.
func (s *Store) PreviewInvite(ctx context.Context, codeHash string, now time.Time) (schema.InvitePreviewV1, error) {
	if paused, err := s.InvitesPaused(ctx); err != nil {
		return schema.InvitePreviewV1{}, err
	} else if paused {
		return schema.InvitePreviewV1{}, ErrInvitesPaused
	}
	// A read, not a write transaction: this is the unauthenticated route, and
	// it must not queue behind (or hold up) writers.
	r, kept, _, err := usableInviteTx(ctx, s.db, codeHash, now)
	if err != nil {
		return schema.InvitePreviewV1{}, err
	}
	settings, err := joinSettingsTx(ctx, s.db)
	if err != nil {
		return schema.InvitePreviewV1{}, err
	}
	live, err := liveGuestsTx(ctx, s.db, credentialNow())
	if err != nil {
		return schema.InvitePreviewV1{}, err
	}
	join := inviteJoinOptions(r.joinAs, settings, live)
	names := make([]string, len(kept))
	for i, c := range kept {
		names[i] = c.Name
	}
	// Voice is what the joiner gets, and every joiner gets it now, whatever
	// the invite said (issue #986): a preview that said otherwise would tell
	// the newcomer less than redemption gives.
	return schema.InvitePreviewV1{
		Kind:      r.kind,
		Inviter:   r.creatorName,
		Channels:  names,
		Voice:     true,
		ExpiresAt: schema.NewTimestamp(time.UnixMilli(r.expiresAt)),
		Join:      &join,
	}, nil
}

// RedeemInvite uses the invite with this code hash to make a new human member
// called name, in one IMMEDIATE transaction: it checks the invite (as
// PreviewInvite does), spends one use, creates the principal with the invite's
// grants and the invite and inviter it came through, adds its memberships,
// issues its first credential (label "invite <id>", renewable with the
// invite's credential lifetime) and audits invite_redeemed, principal_created,
// member_added for each channel and credential_created. If anything fails
// nothing is written. A name already taken is ErrDuplicate, found only after
// the invite proved good, so a name is never probed without a valid code.
//
// A personal invite adds the joiner only to the channels its maker is still in,
// and of those the private ones only while its maker manages them or holds
// manage_channels (issue #3213); the rest are dropped and named, each with
// why, in the invite_redeemed detail (droppedDetail). Two concurrent
// redemptions of a personal invite serialize on the write lock: one wins.
//
// All audit rows are attributed to "invite:<id>": the joiner has no identity
// before the redemption commits.
//
// The account it makes has no password. No route calls it any more: POST
// /v1/invites/redeem answers password_required (#713) and POST
// /v2/invites/redeem uses RedeemInviteWithPassword (issue #707). It stays
// for tests that need a member made through an invite without a password.
func (s *Store) RedeemInvite(ctx context.Context, codeHash, name string, now time.Time) (RedeemedInvite, error) {
	return s.redeemInvite(ctx, codeHash, name, "", now)
}

// RedeemInviteWithPassword is RedeemInvite for an account made with its
// password (POST /v2/invites/redeem, issue #707): record is the encoded
// Argon2id record the server made, outside this transaction, of the
// password the joiner chose. It is stored with the principal in the same
// transaction, and password_set is audited after principal_created, so the
// account exists only with a usable password, and a redemption that fails
// stores neither and does not use the invite. A record that is not one is
// ErrPasswordRecordInvalid, before anything is read.
func (s *Store) RedeemInviteWithPassword(ctx context.Context, codeHash, name, record string, now time.Time) (RedeemedInvite, error) {
	if !strings.HasPrefix(record, passwordRecordPrefix) {
		return RedeemedInvite{}, ErrPasswordRecordInvalid
	}
	return s.redeemInvite(ctx, codeHash, name, record, now)
}

// ErrJoiningClosed is an entry point asked to make an account it does not
// offer (ErrorCodeJoiningClosed, design §7.2): an invite that admits guests
// only (join_as guest), or the bare address while open_joining is off or
// guest-only (JoinAsAccount, issue #711).
var ErrJoiningClosed = errors.New("store: this entry point makes no account now")

// inviteAdmitsAccountTx returns ErrJoiningClosed when invite id admits
// guests only. Absent, as every invite from before guests is, join_as is
// account.
func inviteAdmitsAccountTx(ctx context.Context, tx execer, id int64) error {
	var joinAs string
	if err := tx.QueryRowContext(ctx, "SELECT join_as FROM invites WHERE id = ?", id).Scan(&joinAs); err != nil {
		return fmt.Errorf("store: invite join mode: %w", err)
	}
	if schema.InviteJoinMode(joinAs) == schema.InviteJoinGuest {
		return ErrJoiningClosed
	}
	return nil
}

// CheckInviteForAccount is what POST /v2/invites/redeem asks before it
// hashes anything: whether the invite with this code hash could make an
// account now. It reads as PreviewInvite does (ErrInvitesPaused,
// ErrInviteInvalid) and then refuses an invite that admits guests only with
// ErrJoiningClosed, so an invalid code is never told apart by its mode. The
// redeeming transaction checks all of it again.
func (s *Store) CheckInviteForAccount(ctx context.Context, codeHash string, now time.Time) error {
	if paused, err := s.InvitesPaused(ctx); err != nil {
		return err
	} else if paused {
		return ErrInvitesPaused
	}
	r, _, _, err := usableInviteTx(ctx, s.db, codeHash, now)
	if err != nil {
		return err
	}
	return inviteAdmitsAccountTx(ctx, s.db, r.id)
}

// redeemInvite is RedeemInvite, storing record as the new account's
// password when it is not empty.
func (s *Store) redeemInvite(ctx context.Context, codeHash, name, record string, now time.Time) (RedeemedInvite, error) {
	now = now.Truncate(time.Millisecond)
	if err := (schema.CreatePrincipalRequest{Kind: schema.PrincipalHuman, Name: name}).Validate(); err != nil {
		return RedeemedInvite{}, fmt.Errorf("%w: %w", ErrInviteRequestInvalid, err)
	}
	token, err := newCredentialToken()
	if err != nil {
		return RedeemedInvite{}, err
	}
	var out RedeemedInvite
	err = s.withImmediateTx(ctx, func(tx execer) error {
		out = RedeemedInvite{}
		if paused, err := invitesPausedTx(ctx, tx); err != nil {
			return err
		} else if paused {
			return ErrInvitesPaused
		}
		r, kept, dropped, err := usableInviteTx(ctx, tx, codeHash, now)
		if err != nil {
			return err
		}
		// An invite for guests only makes no account, whichever caller asks:
		// a guest invite must not mint a member through it (#710). POST
		// /v1/invites/redeem no longer reaches here (#713). Said only
		// once the code proved good, so the mode is told only to its holder.
		if !admitsAccount(r.joinAs) {
			return ErrJoiningClosed
		}
		actor := inviteSubject(r.id)

		// The guarded update, not the read above, decides who gets the use.
		res, err := tx.ExecContext(ctx,
			`UPDATE invites SET uses = uses + 1
			 WHERE id = ? AND closed_at IS NULL AND (max_uses IS NULL OR uses < max_uses)`, r.id)
		if err != nil {
			return fmt.Errorf("store: redeem invite: spend use: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: redeem invite: spend use: %w", err)
		} else if n != 1 {
			return ErrInviteInvalid
		}

		// Every member the community model makes has voice and the may_invite
		// brake on: both are per-person switches that only take away (ADR-014),
		// set as for open sign-up (#987). That holds for a member link and for
		// a legacy invite alike, whatever the legacy row said (issue #986,
		// design §2.1); an operator turns either off for one person.
		voice, mayInvite := true, true
		// A legacy invite that makes a member lands its joiner in its own
		// channels its maker still stands behind (usableInviteTx refused one
		// with none left) and also in the default channels as they are now. A
		// member link already lands in the defaults, or in its landing
		// channels (effectiveChannelsTx).
		if r.link != linkMember {
			defaults, err := openChannelsTx(ctx, tx)
			if err != nil {
				return err
			}
			kept = unionChannels(kept, defaults)
			// A channel the invite names that is also a default is landed
			// as a default, so it is not dropped (issue #3213): a private
			// default its maker does not manage included.
			dropped = notLanded(dropped, kept)
		}
		// A name that clashes with another by case or look-alike
		// characters is taken (issue #441).
		keys, err := s.claimNameTx(ctx, tx, name, 0)
		if err != nil {
			return fmt.Errorf("store: redeem invite: %w", err)
		}
		res, err = tx.ExecContext(ctx,
			`INSERT INTO principals (kind, name, name_key, name_skel, role, created_at, invited_by, invite_id, may_invite, voice_allowed)
			 VALUES ('human', ?, ?, ?, 'member', ?, ?, ?, ?, ?)`,
			name, keys.Folded, keys.Skeletal, now.UnixMilli(), r.createdBy, r.id, boolInt(mayInvite), boolInt(voice))
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("store: redeem invite: create principal %q: %w", name, ErrDuplicate)
		}
		if err != nil {
			return fmt.Errorf("store: redeem invite: create principal: %w", err)
		}
		pid, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: redeem invite: principal id: %w", err)
		}
		out.Principal = Principal{
			ID: pid, Kind: PrincipalHuman, Name: name, Role: RoleMember, CreatedAt: now,
			InvitedBy: r.createdBy, InviteID: r.id, MayInvite: mayInvite, VoiceAllowed: voice,
		}

		if err := addJoinerMembershipsTx(ctx, tx, pid, sql.NullInt64{Int64: r.createdBy, Valid: true}, r.id, kept, now); err != nil {
			return fmt.Errorf("store: redeem invite: %w", err)
		}

		// The joiner's credential renews by being used (issue #439): its
		// expiry moves to the invite's lifetime past each day's first use.
		lifetime := time.Duration(r.lifetimeMs) * time.Millisecond
		exp := now.Add(lifetime)
		// Issued by the invite, not by a principal: issued_by stays NULL
		// (issue #1024). Self-made (issue #2042): the redeemer is the
		// person this redemption creates, so nobody else's credential it is.
		cred, err := insertCredentialTx(ctx, tx, pid, fmt.Sprintf("invite %d", r.id), token, now, &exp, lifetime, 0, madeBySelf, madeWithNothing())
		if err != nil {
			return err
		}
		out.Credential = cred

		for _, c := range dropped {
			out.DroppedChannels = append(out.DroppedChannels, c.ID)
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditInviteRedeemed, inviteSubject(r.id),
			fmt.Sprintf("invite=%d principal=%d uses=%d %s", r.id, pid, r.uses+1, droppedDetail(dropped)), now); err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditPrincipalCreated, principalActor(pid),
			fmt.Sprintf("kind=human invite=%d inviter=%d", r.id, r.createdBy), now); err != nil {
			return err
		}
		if record != "" {
			if _, err := setPasswordTx(ctx, tx, pid, record, now); err != nil {
				return err
			}
			if err := appendAuditEventTx(ctx, tx, actor, AuditPasswordSet, principalActor(pid),
				fmt.Sprintf("via=invite invite=%d", r.id), now); err != nil {
				return err
			}
		}
		for _, c := range kept {
			if err := appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(c.ID), memberDetail(pid), now); err != nil {
				return err
			}
		}
		return appendAuditEventTx(ctx, tx, actor, "credential_created", principalActor(pid),
			credentialDetail(cred.ID, cred.Label), now)
	})
	if err != nil {
		return RedeemedInvite{}, err
	}
	out.Token = token
	return out, nil
}

// CloseInvite closes an invite so it can no longer be used; uses already made
// stand. closerID must be the invite's maker or hold manage_members, both
// enabled;
// anyone else gets ErrNotFound, as for an id that does not exist, so ids are
// not probed. Closing a closed invite succeeds, changes nothing and writes no
// audit row (changed is false). invite_closed is audited in the same
// transaction.
func (s *Store) CloseInvite(ctx context.Context, actor string, closerID, inviteID int64, now time.Time) (changed bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		changed = false
		r, err := scanInvite(tx.QueryRowContext(ctx,
			`SELECT `+inviteColumns+` FROM invites i JOIN principals p ON p.id = i.created_by WHERE i.id = ?`, inviteID))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("store: close invite %d: %w", inviteID, ErrNotFound)
		case err != nil:
			return fmt.Errorf("store: close invite: find: %w", err)
		}
		_, _, disabled, err := principalState(ctx, tx, closerID)
		switch {
		case errors.Is(err, ErrPrincipalNotFound):
			return fmt.Errorf("store: close invite %d: %w", inviteID, ErrNotFound)
		case err != nil:
			return err
		}
		if disabled {
			return fmt.Errorf("store: close invite %d: %w", inviteID, ErrNotFound)
		}
		// Someone else's invite needs manage_members (ADR-014 design §7.3).
		if closerID != r.createdBy {
			ok, err := permittedTx(ctx, tx, closerID, schema.PermManageMembers)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("store: close invite %d: %w", inviteID, ErrNotFound)
			}
		}
		if r.closedAt.Valid {
			return nil
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE invites SET closed_at = ?, closed_by = ? WHERE id = ? AND closed_at IS NULL",
			now.UnixMilli(), closerID, inviteID); err != nil {
			return fmt.Errorf("store: close invite: %w", err)
		}
		changed = true
		reason := InviteCloseCreator
		if closerID != r.createdBy {
			reason = InviteCloseOperator
		}
		return appendAuditEventTx(ctx, tx, actor, AuditInviteClosed, inviteSubject(inviteID),
			inviteClosedDetail(inviteID, r.kind, r.link, r.uses, reason), now)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// inviteClosedDetail is the invite_closed row's detail. A member link says
// link=member, since its kind is open like a legacy open link's; a legacy
// invite's row reads as it always did.
func inviteClosedDetail(id int64, kind schema.InviteKind, link string, uses int64, reason string) string {
	if link == linkMember {
		return fmt.Sprintf("invite=%d kind=%s link=%s uses=%d reason=%s", id, kind, link, uses, reason)
	}
	return fmt.Sprintf("invite=%d kind=%s uses=%d reason=%s", id, kind, uses, reason)
}

// inviteSelector says which of a maker's open invites a close or a count
// touches: those of kind (every kind when empty) that also satisfy where, a
// fixed SQL condition from the values below whose ? placeholders take args.
// No caller value is ever part of the SQL text.
type inviteSelector struct {
	kind  schema.InviteKind
	where string
	args  []any
}

// clause is the selector's SQL, to append to a WHERE, and its arguments.
func (sel inviteSelector) clause() (string, []any) {
	var q string
	var args []any
	if sel.kind != "" {
		q += " AND kind = ?"
		args = append(args, string(sel.kind))
	}
	if sel.where != "" {
		q += " AND " + sel.where
		args = append(args, sel.args...)
	}
	return q, args
}

// The selections of the three callers (community model §2.1). A member link
// is told from a legacy invite of the same kind by its link column.
var (
	// selectEveryInvite: a maker who was disabled loses every invite.
	selectEveryInvite = inviteSelector{}
	// selectBrakedInvites: the may_invite brake going off closes the maker's
	// member links and, as before, their legacy personal invites.
	selectBrakedInvites = inviteSelector{where: "(kind = 'personal' OR link = 'member')"}
)

// selectDemotedInvites: demoting an operator closes the invites that stood
// on the role: their legacy open links (every legacy kind when kind is
// empty), and the member links a member in their new state could not hold.
// A member holds make_member_links only with the may_invite brake on
// (brakeOn), and even then cannot ask for a link that never expires. So with
// the brake off every member link goes, and with it on only the
// never-expiring ones do; the rest stand, as for any member who may invite.
// Closing at demotion, not when the brake is next turned off, is what stops
// a link made under the role from outliving it and coming back with the
// brake (issue #1165).
//
// Two near cases are left as they are, on purpose. When the default member
// link expiry is 0, a member's own default link never expires either; such
// a link is closed here all the same, which errs on the closed side. And the
// member allowance binds making a link, not holding one, as when an
// operator lowers it: a demoted maker over it keeps the links they have,
// each one a member could make, and makes no more until under it. Landing
// channels need no close: redemption drops each one the maker can no longer
// manage, and a link left with none is refused (effectiveChannelsTx).
func selectDemotedInvites(kind schema.InviteKind, brakeOn bool) inviteSelector {
	var args []any
	legacy := "link <> 'member'"
	if kind != "" {
		legacy += " AND kind = ?"
		args = append(args, string(kind))
	}
	member := "link = 'member'"
	if brakeOn {
		member += " AND expires_at >= ?"
		args = append(args, schema.NoExpiryMillis)
	}
	return inviteSelector{where: "((" + legacy + ") OR (" + member + "))", args: args}
}

// closeCreatorInvitesTx closes every open invite creatorID made that sel
// selects, writing one invite_closed row each with reason. Open means usable
// at now: not closed, not used up and not expired; the others need no
// closing. closed_by is left empty, since no principal closed them by hand.
// The caller holds the write lock.
func closeCreatorInvitesTx(ctx context.Context, tx execer, actor string, creatorID int64, sel inviteSelector, reason string, now time.Time) error {
	q := `SELECT id, kind, link, uses FROM invites
		 WHERE created_by = ? AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)`
	args := []any{creatorID, now.UnixMilli()}
	extra, extraArgs := sel.clause()
	q += extra
	args = append(args, extraArgs...)
	rows, err := tx.QueryContext(ctx, q+" ORDER BY id", args...)
	if err != nil {
		return fmt.Errorf("store: list open invites: %w", err)
	}
	type open struct {
		id   int64
		kind schema.InviteKind
		link string
		uses int64
	}
	var found []open
	for rows.Next() {
		var o open
		var k string
		if err := rows.Scan(&o.id, &k, &o.link, &o.uses); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: list open invites: scan: %w", err)
		}
		o.kind = schema.InviteKind(k)
		found = append(found, o)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: list open invites: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: list open invites: %w", err)
	}
	for _, o := range found {
		if _, err := tx.ExecContext(ctx,
			"UPDATE invites SET closed_at = ? WHERE id = ? AND closed_at IS NULL", now.UnixMilli(), o.id); err != nil {
			return fmt.Errorf("store: close invite %d: %w", o.id, err)
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditInviteClosed, inviteSubject(o.id),
			inviteClosedDetail(o.id, o.kind, o.link, o.uses, reason), now); err != nil {
			return err
		}
	}
	return nil
}

// ListInvites returns the invites matching f, newest first (ties by id
// descending). The result is never nil.
func (s *Store) ListInvites(ctx context.Context, f InviteFilter, now time.Time) ([]schema.InviteV1, error) {
	q := `SELECT ` + inviteColumns + ` FROM invites i JOIN principals p ON p.id = i.created_by WHERE 1 = 1`
	var args []any
	if f.CreatedBy != 0 {
		q += " AND i.created_by = ?"
		args = append(args, f.CreatedBy)
	}
	if f.Kind != "" {
		q += " AND i.kind = ?"
		args = append(args, string(f.Kind))
	}
	q += " ORDER BY i.created_at DESC, i.id DESC"
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list invites: %w", err)
	}
	var found []inviteRow
	for rows.Next() {
		r, err := scanInvite(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: list invites: scan: %w", err)
		}
		if f.State == "" || r.state(now) == f.State {
			found = append(found, r)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("store: list invites: %w", err)
	}
	_ = rows.Close()
	out := []schema.InviteV1{}
	for _, r := range found {
		channels, err := inviteChannelsTx(ctx, s.db, r.id)
		if err != nil {
			return nil, err
		}
		// A member link with no landing channels lands in the default
		// channels as they are now, which is what v1 lists for it.
		if r.link == linkMember && len(channels) == 0 {
			if channels, err = openChannelsTx(ctx, s.db); err != nil {
				return nil, err
			}
		}
		out = append(out, r.wire(channels))
	}
	return out, nil
}

// InviteJoiners returns the principals that came through invite inviteID, by
// id. The result is never nil. An unknown invite is ErrNotFound.
func (s *Store) InviteJoiners(ctx context.Context, inviteID int64) ([]Principal, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx, "SELECT 1 FROM invites WHERE id = ?", inviteID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("store: invite %d: %w", inviteID, ErrNotFound)
	case err != nil:
		return nil, fmt.Errorf("store: invite joiners: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM principals WHERE invite_id = ? ORDER BY id`, inviteID)
	if err != nil {
		return nil, fmt.Errorf("store: invite joiners: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: invite joiners: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("store: invite joiners: %w", err)
	}
	_ = rows.Close()
	out := []Principal{}
	for _, id := range ids {
		p, err := s.PrincipalByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Invitees returns the principals rootID invited, by following
// principals.invited_by down from it, in the order the walk meets them (by
// generation, then by id). depth 1 is the people rootID invited themselves;
// depth 0 or less is everyone under them, however deep. rootID itself is never
// in the result. The result is never nil. An unknown rootID is
// ErrPrincipalNotFound.
//
// No cycle should exist, since an invite always makes a new principal; the
// walk still keeps a visited set, so a cycle written some other way ends it
// rather than looping, and no principal is returned twice.
func (s *Store) Invitees(ctx context.Context, rootID int64, depth int) ([]Principal, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx, "SELECT 1 FROM principals WHERE id = ?", rootID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrPrincipalNotFound
	case err != nil:
		return nil, fmt.Errorf("store: invitees: find root: %w", err)
	}
	visited := map[int64]bool{rootID: true}
	var ids []int64
	frontier := []int64{rootID}
	for level := 1; len(frontier) > 0 && (depth <= 0 || level <= depth); level++ {
		var next []int64
		for _, parent := range frontier {
			children, err := s.invitedBy(ctx, parent)
			if err != nil {
				return nil, err
			}
			for _, id := range children {
				if visited[id] {
					continue
				}
				visited[id] = true
				next = append(next, id)
			}
		}
		ids = append(ids, next...)
		frontier = next
	}
	out := []Principal{}
	for _, id := range ids {
		p, err := s.PrincipalByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// invitedBy returns the ids of the principals whose invited_by is parent.
func (s *Store) invitedBy(ctx context.Context, parent int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM principals WHERE invited_by = ? ORDER BY id", parent)
	if err != nil {
		return nil, fmt.Errorf("store: invitees: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: invitees: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: invitees: %w", err)
	}
	return ids, nil
}

// InvitesPaused reports whether an operator has paused invites.
func (s *Store) InvitesPaused(ctx context.Context) (bool, error) {
	return invitesPausedTx(ctx, s.db)
}

// SetInvitesPaused pauses or resumes invites. While paused, no invite can be
// made, previewed or redeemed; accounts already made are untouched. It audits
// invites_paused or invites_resumed in the same transaction, and does nothing
// (changed is false, no audit row) when the switch already has that value.
func (s *Store) SetInvitesPaused(ctx context.Context, actor string, paused bool) (changed bool, err error) {
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		changed = false
		// The route guard asked manage_members; ask again under the write
		// lock: pausing or resuming invites changes who can be admitted (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		cur, err := invitesPausedTx(ctx, tx)
		if err != nil {
			return err
		}
		if cur == paused {
			return nil
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			settingInvitesPaused, strconv.FormatBool(paused), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: set invites_paused: %w", err)
		}
		changed = true
		action := AuditInvitesResumed
		if paused {
			action = AuditInvitesPaused
		}
		return appendAuditEventTx(ctx, tx, actor, action, "server", "", now)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// SetMayInvite grants or takes away a human's right to make member links (and,
// as before, personal invites).
// Operators can always invite whatever it says. An agent cannot hold it
// (ErrInviteNotAllowed). It audits invite_permission_changed in the same
// transaction and does nothing when the value already stands. Taking the right
// away from someone the brake binds also closes the member links and personal
// invites they left open, in the same transaction, each audited as invite_closed with
// reason=permission_revoked (issue #438): giving the right back does not
// revive them. It returns ErrPrincipalNotFound for an unknown id.
func (s *Store) SetMayInvite(ctx context.Context, actor string, principalID int64, may bool, forbidOwner ...bool) (changed bool, err error) {
	changed, _, err = s.setMayInvite(ctx, actor, 0, principalID, may, len(forbidOwner) > 0 && forbidOwner[0], false)
	return changed, err
}

// SetMayInviteDry is SetMayInvite, run to the end of its transaction and
// rolled back (Permissions V2 B7a, permissions_dry_run.go): the same checks
// and refusals, nothing committed, and the consequences, naming only the
// principals callerID may see now (0, no caller: nobody is named).
func (s *Store) SetMayInviteDry(ctx context.Context, actor string, callerID, principalID int64, may, forbidOwner bool) (changed bool, c DryRunConsequences, err error) {
	return s.setMayInvite(ctx, actor, callerID, principalID, may, forbidOwner, true)
}

func (s *Store) setMayInvite(ctx context.Context, actor string, callerID, principalID int64, may, forbidOwner, dry bool) (changed bool, c DryRunConsequences, err error) {
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		if !dry {
			return setMayInviteTx(ctx, tx, actor, principalID, may, forbidOwner, now, &changed)
		}
		var err error
		c, err = s.dryRunTx(ctx, tx, callerID, now, func() error {
			return setMayInviteTx(ctx, tx, actor, principalID, may, forbidOwner, now, &changed)
		})
		return err
	})
	if err = finishDryRun(err); err != nil {
		return false, DryRunConsequences{}, err
	}
	return changed, c, nil
}

// setMayInviteTx is SetMayInvite's transaction; it sets *changed.
func setMayInviteTx(ctx context.Context, tx execer, actor string, principalID int64, may, forbidOwner bool, now time.Time, changed *bool) error {
	*changed = false
	// manage_members again under the write lock, and the actor's owner
	// mark as this transaction reads it (G04): granting the right to
	// invite loosens admission.
	if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
		return err
	}
	forbid, err := forbidOwnerTx(ctx, tx, actor, forbidOwner)
	if err != nil {
		return err
	}
	if err := ownerProtectedTx(ctx, tx, principalID, forbid); err != nil {
		return err
	}
	var (
		kind string
		cur  bool
	)
	switch err := tx.QueryRowContext(ctx, "SELECT kind, may_invite FROM principals WHERE id = ?", principalID).Scan(&kind, &cur); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrPrincipalNotFound
	case err != nil:
		return fmt.Errorf("store: set may_invite: find principal: %w", err)
	}
	if PrincipalKind(kind) != PrincipalHuman {
		return fmt.Errorf("%w: only a person may invite", ErrInviteNotAllowed)
	}
	// A guest holds no durable right while it is a guest, not even one an
	// operator grants (issue #706, design §4.3). Clearing is allowed: it
	// grants nothing.
	if may {
		var guest int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM principals p WHERE p.id = ? AND `+activeGuestSQL, principalID).Scan(&guest); err != nil {
			return fmt.Errorf("store: set may_invite: read guest state: %w", err)
		}
		if guest > 0 {
			return ErrGuestNotAllowed
		}
	}
	if cur == may {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE principals SET may_invite = ? WHERE id = ?", boolInt(may), principalID); err != nil {
		return fmt.Errorf("store: set may_invite: %w", err)
	}
	*changed = true
	if err := appendAuditEventTx(ctx, tx, actor, AuditInvitePermissionChanged, principalActor(principalID),
		fmt.Sprintf("may_invite=%t", may), now); err != nil {
		return err
	}
	if may {
		return nil
	}
	// The flag is a brake on make_member_links for members only (ADR-014
	// design §5): an operator's or an owner's invites stand. Whether the
	// brake binds is asked alone, not whether the principal holds the
	// permission now: a permission the document switched off suspends
	// invites (reversible) and must not be taken for the brake, which
	// closes them for good.
	binds, err := mayInviteBrakeBindsTx(ctx, tx, principalID)
	if err != nil || !binds {
		return err
	}
	return closeCreatorInvitesTx(ctx, tx, actor, principalID, selectBrakedInvites, InviteClosePermissionRevoked, now)
}
