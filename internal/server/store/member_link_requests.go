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

// Member link requests (Permissions V2 B2b, issue #2949;
// docs/design/permissions-v2/03-design.md §3.2 point 3, §3.9 invariant I9,
// §9 row B2). A member who may not make member links asks for one; the
// request is a gated approval raised in the server's link-request channel,
// and member_link_requests is its gate table, registered in the approval
// gate registry (approval_gates.go) with the permission manage_members. After
// an approved decision the requester claims the link once: the claim mints
// it from the stored row, never from client input, in the transaction that
// marks the row claimed (clause (f)).
//
// The link's maker is the requester: invited_by names them, the link counts
// against their allowance, and their brake, disable or demotion closes it as
// it closes any member link of theirs (closeCreatorInvitesTx). The authority
// behind it is the approver's: invites.approved_by names them, and preview
// and redemption re-check that they still hold manage_members
// (inviteRow.makerStillAllowed). An older binary ignores approved_by and
// judges the link by the requester's make_member_links, which a requester
// lacks, so a downgrade refuses the link (fail closed, §9 B2).
//
// No code, hash or token appears in an approval, a notification, an audit
// row, a log line or an error string here: the code exists only in the
// claim's answer.

// memberLinkRequestsMigration is migration 75. invites.request_id refers to
// the request a link was minted from, and approved_by to its approver; both
// are NULL on every other link. The CHECKs hold the clamps of §3.2 in the
// table itself, so no writer can store a request the schema refuses.
var memberLinkRequestsMigration = []string{
	`CREATE TABLE member_link_requests (
	id                 INTEGER PRIMARY KEY,
	approval_id        INTEGER NOT NULL UNIQUE REFERENCES approvals (id),
	requester_id       INTEGER NOT NULL REFERENCES principals (id),
	channel_id         INTEGER NOT NULL REFERENCES channels (id),
	note               TEXT    NOT NULL DEFAULT '',
	max_uses           INTEGER NOT NULL CHECK (max_uses BETWEEN 1 AND 5),
	expires_in_seconds INTEGER NOT NULL CHECK (expires_in_seconds BETWEEN 3600 AND 604800),
	braked             INTEGER NOT NULL DEFAULT 0 CHECK (braked IN (0, 1)),
	braked_by          INTEGER,
	braked_at          INTEGER,
	created_at         INTEGER NOT NULL,
	claimed_at         INTEGER,
	invite_id          INTEGER REFERENCES invites (id),
	CHECK ((claimed_at IS NULL) = (invite_id IS NULL))
)`,
	`CREATE INDEX member_link_requests_by_requester ON member_link_requests (requester_id, created_at)`,
	// No foreign key on the two invite columns: SQLite cannot drop a column
	// a foreign key uses, and a rollback that drops them must be possible.
	// Both are written only by ClaimMemberLinkRequest, from rows it read.
	`ALTER TABLE invites ADD COLUMN approved_by INTEGER`,
	`ALTER TABLE invites ADD COLUMN request_id INTEGER`,
}

// settingLinkRequestChannel is the server_settings key naming the
// link-request channel by id. No row means requests are off.
const settingLinkRequestChannel = "link_request_channel_id"

const (
	// MemberLinkRequestClaimWindow is how long after an approved decision
	// the requester may claim the link. After it the request reads expired
	// and the requester asks again. The design names no window; seven days,
	// the longest a requested link may live, is the choice made here.
	MemberLinkRequestClaimWindow = 7 * 24 * time.Hour
	// MemberLinkRequestApproveOption and MemberLinkRequestRefuseOption are
	// the options of a request's approval.
	MemberLinkRequestApproveOption = "approve"
	MemberLinkRequestRefuseOption  = "refuse"
	// memberLinkRequestListLimit bounds one listing: the newest requests.
	memberLinkRequestListLimit = 200
)

var (
	// ErrLinkRequestsOff: the server names no link-request channel.
	ErrLinkRequestsOff = errors.New("store: member link requests are off")
	// ErrLinkRequestChannelChanged: the link-request channel changed between
	// the handler's read and the request's transaction.
	ErrLinkRequestChannelChanged = errors.New("store: the link-request channel changed")
	// ErrLinkRequestNotNeeded: the requester holds make_member_links now.
	ErrLinkRequestNotNeeded = errors.New("store: the requester may make member links")
	// ErrLinkRequestOpen: the requester has an open request, one awaiting a
	// decision or approved and not yet claimed.
	ErrLinkRequestOpen = errors.New("store: a member link request is already open")
	// ErrLinkRequestDailyLimit: the requester made
	// schema.MaxMemberLinkRequestsPerDay requests in the last 24 hours.
	ErrLinkRequestDailyLimit = errors.New("store: too many member link requests today")
	// ErrLinkRequestNotMember: the requester is not an enabled human member
	// (an agent, a guest, a disabled or hidden person).
	ErrLinkRequestNotMember = errors.New("store: only a member may request a member link")
	// ErrLinkRequestAuthorityLost: the claim cannot mint because the approver
	// no longer holds manage_members, the requester is no longer a member,
	// or the requester was braked after asking. Nothing is claimed.
	ErrLinkRequestAuthorityLost = errors.New("store: the member link request no longer stands")
	// ErrLinkRequestBanned: the requester is banned from the link-request
	// channel, where the request would be posted.
	ErrLinkRequestBanned = errors.New("store: the requester is banned from the link-request channel")
)

// MemberLinkRequestFacts are what the request's transaction read about the
// requester: what the approval's title and body tell the decider.
type MemberLinkRequestFacts struct {
	RequesterID      int64
	RequesterName    string
	Note             string
	MaxUses          int64
	ExpiresInSeconds int64
	// Braked is whether the requester's may_invite brake withholds
	// make_member_links now. BrakedBy and BrakedByName name the operator
	// and BrakedAt the time, from the audit log's newest brake row; zero
	// when the log does not say.
	Braked       bool
	BrakedBy     int64
	BrakedByName string
	BrakedAt     time.Time
}

// MemberLinkRequestParams makes CreateApproval a member link request's
// approval: in the same transaction it checks the requester, the channel
// and the limits, has Compose write the approval's title and body from what
// it read, and writes the gate row and link_requested after
// approval_created. Set only by the request route.
type MemberLinkRequestParams struct {
	Request schema.CreateMemberLinkRequestRequestV1
	// Compose returns the approval's title and body. It must not fail; it
	// runs under the write lock.
	Compose func(MemberLinkRequestFacts) (title, body string)
}

// memberLinkRequestGatePermission is the member_link_requests entry of the
// gate registry: deciding a request needs manage_members (§3.2).
func memberLinkRequestGatePermission(context.Context, *Store, execer, int64) (schema.Permission, error) {
	return schema.PermManageMembers, nil
}

// linkRequestChannelTx reads the link-request channel. No row, or one that
// cannot be read as a positive id, is no channel: requests stay off.
func linkRequestChannelTx(ctx context.Context, tx execer) (int64, bool, error) {
	var v string
	switch err := tx.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", settingLinkRequestChannel).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: read link-request channel: %w", err)
	}
	// A value that is not a positive id names no channel: requests are off.
	id, ok := positiveID(v)
	return id, ok, nil
}

// positiveID parses a stored id; ok is false for anything but a positive
// integer.
func positiveID(v string) (int64, bool) {
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// LinkRequestChannel reports the link-request channel, and whether one is
// named.
func (s *Store) LinkRequestChannel(ctx context.Context) (int64, bool, error) {
	return linkRequestChannelTx(ctx, s.db)
}

// setLinkRequestChannelTx names the link-request channel (0: none) for a
// joining-settings write by actorID (0: the system), and audits
// link_request_channel_set when it changed. A channel is named only if it
// exists, is not archived, the writer is in it or holds manage_channels (to
// any other writer an unknown id and a channel they are not in answer the
// same, so the setting probes nothing), and every member who may decide
// approvals there holds manage_members now (*DeciderLacksManageMembersError,
// the check #2307 made for AI-admin approval channels).
func setLinkRequestChannelTx(ctx context.Context, tx execer, actor string, actorID, next int64, now time.Time) error {
	cur, named, err := linkRequestChannelTx(ctx, tx)
	if err != nil {
		return err
	}
	if !named {
		cur = 0
	}
	if cur == next {
		return nil
	}
	if next > 0 {
		var archived sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT archived_at FROM channels WHERE id = ?", next).Scan(&archived)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: put join settings: find link-request channel: %w", err)
		}
		if actorID != 0 {
			sees, err := permittedTx(ctx, tx, actorID, schema.PermManageChannels)
			if err != nil {
				return err
			}
			if !sees && exists {
				var one int
				switch err := tx.QueryRowContext(ctx,
					"SELECT 1 FROM "+liveMembers+" WHERE channel_id = ? AND principal_id = ?", next, actorID).Scan(&one); {
				case errors.Is(err, sql.ErrNoRows):
				case err != nil:
					return fmt.Errorf("store: put join settings: check membership: %w", err)
				default:
					sees = true
				}
			}
			if !sees {
				return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermManageChannels,
					Reason: "naming a channel you are not in as the link-request channel needs manage_channels"}
			}
		}
		if !exists {
			return invalidSettings("link_request_channel_id names no channel on this server")
		}
		if archived.Valid {
			return conflict("the link-request channel cannot be an archived channel")
		}
		if err := refuseRoomApprovalChannelTx(ctx, tx, next); err != nil {
			return err
		}
		if err := decidersHoldManageMembersTx(ctx, tx, next); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			settingLinkRequestChannel, strconv.FormatInt(next, 10), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: put join settings: write link-request channel: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, "DELETE FROM server_settings WHERE key = ?", settingLinkRequestChannel); err != nil {
		return fmt.Errorf("store: put join settings: clear link-request channel: %w", err)
	}
	name := func(id int64) string {
		if id == 0 {
			return "none"
		}
		return strconv.FormatInt(id, 10)
	}
	return appendAuditEventTx(ctx, tx, actor, schema.AuditActionLinkRequestChannelSet, "server",
		"channel="+name(cur)+"->"+name(next), now)
}

// brakeFactsTx reads who last turned principalID's may_invite brake off and
// when, from the audit log (SetMayInvite's invite_permission_changed row).
// Nothing found leaves the facts zero.
func brakeFactsTx(ctx context.Context, tx execer, principalID int64, f *MemberLinkRequestFacts) error {
	var actor string
	var at int64
	switch err := tx.QueryRowContext(ctx,
		`SELECT actor, created_at FROM audit_events
		 WHERE action = ? AND subject = ? AND detail = 'may_invite=false'
		 ORDER BY id DESC LIMIT 1`, AuditInvitePermissionChanged, principalActor(principalID)).Scan(&actor, &at); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("store: read brake: %w", err)
	}
	f.BrakedAt = time.UnixMilli(at)
	// A brake set by "system" or an unparseable actor names nobody.
	rest, isPrincipal := strings.CutPrefix(actor, "principal:")
	id, ok := positiveID(rest)
	if !isPrincipal || !ok {
		return nil
	}
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil {
		return err
	}
	if found {
		f.BrakedBy, f.BrakedByName = id, p.Name
	}
	return nil
}

// checkMemberLinkRequestTx runs inside CreateApproval's transaction before
// the approval is inserted: the link-request channel is the one named now
// and not archived; the requester is an enabled human member
// (ErrLinkRequestNotMember) who does not hold make_member_links
// (ErrLinkRequestNotNeeded: an owner always does); they have no open
// request (ErrLinkRequestOpen) and fewer than the day's requests
// (ErrLinkRequestDailyLimit). It returns the facts the approval tells.
func checkMemberLinkRequestTx(ctx context.Context, tx execer, p *ApprovalParams, now time.Time) (MemberLinkRequestFacts, error) {
	var f MemberLinkRequestFacts
	ch, named, err := linkRequestChannelTx(ctx, tx)
	if err != nil {
		return f, err
	}
	if !named {
		return f, ErrLinkRequestsOff
	}
	if ch != p.ChannelID {
		return f, ErrLinkRequestChannelChanged
	}
	if err := channelNotArchivedTx(ctx, tx, ch); err != nil {
		return f, err
	}
	member, err := isMemberTx(ctx, tx, p.RequesterID)
	if err != nil {
		return f, err
	}
	requester, found, err := queryPrincipal(ctx, tx, p.RequesterID)
	if err != nil {
		return f, err
	}
	if !member || !found || requester.Kind != PrincipalHuman {
		return f, ErrLinkRequestNotMember
	}
	// A request is a post in the link-request channel: someone banned from
	// it may not make one (ErrLinkRequestBanned).
	if banned, err := channelBannedTx(ctx, tx, ch, p.RequesterID); err != nil {
		return f, err
	} else if banned {
		return f, ErrLinkRequestBanned
	}
	rights, err := makerRightsTx(ctx, tx, p.RequesterID, false)
	if err != nil {
		return f, err
	}
	if rights.links {
		return f, ErrLinkRequestNotNeeded
	}
	var open int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM member_link_requests r JOIN approvals a ON a.id = r.approval_id
		 LEFT JOIN approval_resolutions res ON res.approval_id = r.approval_id
		 WHERE r.requester_id = ? AND (a.state IN ('pending', 'escalated')
		   OR (a.state = 'resolved' AND res.outcome = 'approved' AND r.claimed_at IS NULL AND res.resolved_at > ?))`,
		p.RequesterID, now.Add(-MemberLinkRequestClaimWindow).UnixMilli()).Scan(&open); err != nil {
		return f, fmt.Errorf("store: count open link requests: %w", err)
	}
	if open >= schema.MaxOpenMemberLinkRequests {
		return f, ErrLinkRequestOpen
	}
	var today int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM member_link_requests WHERE requester_id = ? AND created_at > ?",
		p.RequesterID, now.Add(-24*time.Hour).UnixMilli()).Scan(&today); err != nil {
		return f, fmt.Errorf("store: count link requests today: %w", err)
	}
	if today >= schema.MaxMemberLinkRequestsPerDay {
		return f, ErrLinkRequestDailyLimit
	}
	req := p.MemberLinkRequest.Request
	f = MemberLinkRequestFacts{
		RequesterID: requester.ID, RequesterName: requester.Name, Note: req.Note,
		MaxUses: req.EffectiveMaxUses(), ExpiresInSeconds: req.EffectiveExpiresInSeconds(),
		Braked: brakeWithholds(requester, schema.PermMakeMemberLinks),
	}
	if f.Braked {
		if err := brakeFactsTx(ctx, tx, requester.ID, &f); err != nil {
			return f, err
		}
	}
	return f, nil
}

// insertMemberLinkRequestTx writes the gate row for approvalID and audits
// link_requested, after approval_created, in the approval's transaction.
func insertMemberLinkRequestTx(ctx context.Context, tx execer, approvalID int64, p *ApprovalParams, f MemberLinkRequestFacts, now time.Time) error {
	var brakedBy, brakedAt any
	if f.BrakedBy != 0 {
		brakedBy = f.BrakedBy
	}
	if !f.BrakedAt.IsZero() {
		brakedAt = f.BrakedAt.UnixMilli()
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO member_link_requests (approval_id, requester_id, channel_id, note, max_uses, expires_in_seconds,
		   braked, braked_by, braked_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		approvalID, p.RequesterID, p.ChannelID, f.Note, f.MaxUses, f.ExpiresInSeconds,
		boolInt(f.Braked), brakedBy, brakedAt, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("store: insert member link request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: insert member link request: %w", err)
	}
	detail := fmt.Sprintf("request=%d channel=%d max_uses=%d expires_in=%d", id, p.ChannelID, f.MaxUses, f.ExpiresInSeconds)
	if f.Braked {
		by := "unknown"
		if f.BrakedBy != 0 {
			by = principalActor(f.BrakedBy)
		}
		detail += " braked=true braked_by=" + by
	}
	return appendAuditEventTx(ctx, tx, principalActor(p.RequesterID), schema.AuditActionLinkRequested, approvalSubject(approvalID), detail, now)
}

// memberLinkRequestColumns is the SELECT list scanMemberLinkRequest reads:
// the row, the requester's name, the approval's state, its resolution, the
// approver (the newest decision for the winning option of an approved
// request, or the minted link's approved_by), and the braking operator's
// name.
const memberLinkRequestColumns = `r.id, r.approval_id, r.requester_id, p.name, r.channel_id, r.note, r.max_uses,
	r.expires_in_seconds, r.braked, r.braked_by, r.braked_at, r.created_at, r.claimed_at, r.invite_id,
	a.state, coalesce(res.outcome, ''), coalesce(res.resolved_at, 0),
	coalesce(i.approved_by, (SELECT d.principal_id FROM approval_decisions d
	  WHERE d.approval_id = r.approval_id AND res.outcome = 'approved' AND d.option_id = res.option_id
	  ORDER BY d.id DESC LIMIT 1)),
	coalesce(bp.name, '')`

// memberLinkRequestFromSQL is the FROM clause of every request read. It
// joins principals twice, for the requester's name and the braking
// operator's, so it is a function and not a constant: the principal-read
// guard (TestPrincipalReadsStayBehindTheMayKnowPredicate) sees the
// literal here and lists it. Its readers are the requester (their own
// requests) and holders of manage_members; the handlers keep the braking
// operator from anyone else.
func memberLinkRequestFromSQL() string {
	return ` FROM member_link_requests r
	JOIN principals p ON p.id = r.requester_id
	JOIN approvals a ON a.id = r.approval_id
	LEFT JOIN approval_resolutions res ON res.approval_id = r.approval_id
	LEFT JOIN invites i ON i.id = r.invite_id
	LEFT JOIN principals bp ON bp.id = r.braked_by`
}

// memberLinkRequestRow is one request as read with its approval.
type memberLinkRequestRow struct {
	id, approvalID, requesterID int64
	requesterName               string
	channelID                   int64
	note                        string
	maxUses, expiresIn          int64
	braked                      bool
	brakedBy, brakedAt          sql.NullInt64
	createdAt                   int64
	claimedAt, inviteID         sql.NullInt64
	approvalState               string
	outcome                     string
	resolvedAt                  int64
	approvedBy                  sql.NullInt64
	brakedByName                string
}

func scanMemberLinkRequest(row interface{ Scan(...any) error }) (memberLinkRequestRow, error) {
	var r memberLinkRequestRow
	err := row.Scan(&r.id, &r.approvalID, &r.requesterID, &r.requesterName, &r.channelID, &r.note, &r.maxUses,
		&r.expiresIn, &r.braked, &r.brakedBy, &r.brakedAt, &r.createdAt, &r.claimedAt, &r.inviteID,
		&r.approvalState, &r.outcome, &r.resolvedAt, &r.approvedBy, &r.brakedByName)
	return r, err
}

// approved reports whether the request's approval resolved approved.
func (r memberLinkRequestRow) approved() bool {
	return r.approvalState == string(schema.ApprovalStateResolved) && r.outcome == string(schema.OutcomeApproved)
}

// claimBy is the end of the claim window of an approved request.
func (r memberLinkRequestRow) claimBy() time.Time {
	return time.UnixMilli(r.resolvedAt).Add(MemberLinkRequestClaimWindow)
}

// wire is the request as MemberLinkRequestV1 says it at now.
func (r memberLinkRequestRow) wire(now time.Time) schema.MemberLinkRequestV1 {
	out := schema.MemberLinkRequestV1{
		ID: r.id, ApprovalID: r.approvalID, RequesterID: r.requesterID, RequesterName: r.requesterName,
		ChannelID: r.channelID, Note: r.note, MaxUses: r.maxUses, ExpiresInSeconds: r.expiresIn,
		CreatedAt:       schema.NewTimestamp(time.UnixMilli(r.createdAt)),
		RequesterBraked: r.braked,
	}
	if r.braked {
		if r.brakedBy.Valid {
			out.BrakedBy = r.brakedBy.Int64
			out.BrakedByName = r.brakedByName
		}
		out.BrakedAt = msToTimestampPtr(r.brakedAt)
	}
	switch {
	case r.claimedAt.Valid:
		out.State = schema.MemberLinkRequestClaimed
		out.ClaimedAt = msToTimestampPtr(r.claimedAt)
		id := r.inviteID.Int64
		out.InviteID = &id
	case r.approved():
		if now.After(r.claimBy()) {
			out.State = schema.MemberLinkRequestExpired
		} else {
			out.State = schema.MemberLinkRequestApproved
			by := schema.NewTimestamp(r.claimBy())
			out.ClaimBy = &by
		}
	case r.approvalState == string(schema.ApprovalStateResolved):
		out.State = schema.MemberLinkRequestRefused
	case r.approvalState == string(schema.ApprovalStateExpired):
		out.State = schema.MemberLinkRequestExpired
	default:
		out.State = schema.MemberLinkRequestPending
	}
	if r.approvedBy.Valid && (r.claimedAt.Valid || r.approved()) {
		by := r.approvedBy.Int64
		out.ApprovedBy = &by
	}
	return out
}

// MemberLinkRequestByApproval returns the request whose approval is
// approvalID, at now; ErrNotFound when there is none.
func (s *Store) MemberLinkRequestByApproval(ctx context.Context, approvalID int64, now time.Time) (schema.MemberLinkRequestV1, error) {
	r, err := scanMemberLinkRequest(s.db.QueryRowContext(ctx,
		"SELECT "+memberLinkRequestColumns+memberLinkRequestFromSQL()+" WHERE r.approval_id = ?", approvalID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return schema.MemberLinkRequestV1{}, ErrNotFound
	case err != nil:
		return schema.MemberLinkRequestV1{}, fmt.Errorf("store: read member link request: %w", err)
	}
	return r.wire(now), nil
}

// ListMemberLinkRequests returns requesterID's requests (every requester's
// when 0), newest first, at most memberLinkRequestListLimit of them, as they
// stand at now. The caller decides whose requests the reader may see. The
// result is never nil.
func (s *Store) ListMemberLinkRequests(ctx context.Context, requesterID int64, now time.Time) ([]schema.MemberLinkRequestV1, error) {
	// One requester's requests, or everyone's when requesterID is 0.
	rows, err := s.db.QueryContext(ctx, "SELECT "+memberLinkRequestColumns+memberLinkRequestFromSQL()+ //nolint:gosec // G202: fixed fragments only; every value is bound

		" WHERE (? = 0 OR r.requester_id = ?) ORDER BY r.created_at DESC, r.id DESC LIMIT ?",
		requesterID, requesterID, memberLinkRequestListLimit)
	if err != nil {
		return nil, fmt.Errorf("store: list member link requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.MemberLinkRequestV1{}
	for rows.Next() {
		r, err := scanMemberLinkRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list member link requests: %w", err)
		}
		out = append(out, r.wire(now))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list member link requests: %w", err)
	}
	return out, nil
}

// ClaimMemberLinkRequest is the one-shot claim (§3.2, §3.9 (f)), in one
// IMMEDIATE transaction, in this order:
//
//   - the request exists and requesterID made it (ErrNotFound otherwise,
//     the uniform answer);
//   - its approval resolved approved (ErrApprovalNotApproved), within
//     MemberLinkRequestClaimWindow of the resolution
//     (ErrApprovalRunWindowPassed), and it was never claimed
//     (ErrApprovalAlreadyRun);
//   - the requester is still an enabled human member, and was not braked
//     after asking (a brake the decider saw stands); the approver, the
//     decider of the newest decision for the winning option, still holds
//     manage_members or is an owner (ErrLinkRequestAuthorityLost);
//   - invites are not paused (ErrInvitesPaused) and the requester has fewer
//     open member links than the allowance (ErrInviteAllowanceExceeded).
//
// A refusal claims nothing. Then it mints the link from the stored clamps (no
// landing channels, an expiry, the default credential lifetime; the requester
// as maker, the approver as approved_by), marks the row claimed, and audits
// invite_created and link_request_claimed. The code is returned here only.
// SQLite's single writer lets exactly one claim of a request succeed.
func (s *Store) ClaimMemberLinkRequest(ctx context.Context, actor string, requestID, requesterID int64, now time.Time) (schema.ClaimMemberLinkRequestResponseV1, error) {
	now = now.Truncate(time.Millisecond)
	code, err := NewInviteCode()
	if err != nil {
		return schema.ClaimMemberLinkRequestResponseV1{}, err
	}
	var out schema.ClaimMemberLinkRequestResponseV1
	err = s.withImmediateTx(ctx, func(tx execer) error {
		r, err := scanMemberLinkRequest(tx.QueryRowContext(ctx,
			"SELECT "+memberLinkRequestColumns+memberLinkRequestFromSQL()+" WHERE r.id = ?", requestID))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: claim member link request: %w", err)
		}
		if r.requesterID != requesterID {
			return ErrNotFound
		}
		if r.claimedAt.Valid {
			return ErrApprovalAlreadyRun
		}
		if !r.approved() {
			return ErrApprovalNotApproved
		}
		if now.After(r.claimBy()) {
			return ErrApprovalRunWindowPassed
		}
		requester, found, err := queryPrincipal(ctx, tx, requesterID)
		if err != nil {
			return err
		}
		member, err := isMemberTx(ctx, tx, requesterID)
		if err != nil {
			return err
		}
		if !found || !member || requester.Kind != PrincipalHuman {
			return fmt.Errorf("%w: the requester is no longer a member", ErrLinkRequestAuthorityLost)
		}
		if brakeWithholds(requester, schema.PermMakeMemberLinks) {
			// A brake the decider was shown stands; one set after the
			// request was made does not. A requester braked when asking
			// whose brake was lifted and set again has a newer brake row
			// than the request: that is a fresh brake, and refuses too.
			fresh := !r.braked
			if !fresh {
				var latest MemberLinkRequestFacts
				if err := brakeFactsTx(ctx, tx, requesterID, &latest); err != nil {
					return err
				}
				fresh = latest.BrakedAt.UnixMilli() > r.createdAt
			}
			if fresh {
				return fmt.Errorf("%w: the requester's invite permission was turned off after asking", ErrLinkRequestAuthorityLost)
			}
		}
		if !r.approvedBy.Valid {
			return fmt.Errorf("%w: no approver on record", ErrLinkRequestAuthorityLost)
		}
		approver := r.approvedBy.Int64
		rights, err := makerRightsTx(ctx, tx, approver, true)
		if err != nil {
			return err
		}
		if !rights.members {
			return fmt.Errorf("%w: the approver no longer holds manage_members", ErrLinkRequestAuthorityLost)
		}
		if paused, err := invitesPausedTx(ctx, tx); err != nil {
			return err
		} else if paused {
			return ErrInvitesPaused
		}
		outstanding, err := outstandingMemberLinksTx(ctx, tx, requesterID, now)
		if err != nil {
			return fmt.Errorf("store: claim member link request: %w", err)
		}
		// The allowance is re-read here, at the claim, under the write lock
		// (ADR-014 amendment B6-D): a limit lowered since the approval binds.
		allowance, err := s.memberLinkAllowanceTx(ctx, tx)
		if err != nil {
			return err
		}
		if outstanding >= allowance {
			return ErrInviteAllowanceExceeded
		}

		expires := now.Add(time.Duration(r.expiresIn) * time.Second).UnixMilli()
		// Whose credential claimed it, so its landings are judged by that
		// principal too (issue #3147, landingViaTx).
		issuer, err := inviteCredentialIssuerTx(ctx, tx, requesterID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO invites (kind, code_hash, created_by, created_at, expires_at, max_uses, voice, may_invite,
			   credential_lifetime_ms, join_as, link, approved_by, request_id, credential_issuer)
			 VALUES ('open', ?, ?, ?, ?, ?, 0, 0, ?, 'account', 'member', ?, ?, ?)`,
			HashInviteCode(code), requesterID, now.UnixMilli(), expires, r.maxUses,
			schema.DefaultInviteCredentialLifetimeSeconds*1000, approver, r.id, issuer)
		if err != nil {
			return fmt.Errorf("store: claim member link request: insert link: %w", err)
		}
		inviteID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: claim member link request: link id: %w", err)
		}
		if err := recordInviteCredentialTx(ctx, tx, inviteID, requesterID, issuer); err != nil {
			return err
		}
		upd, err := tx.ExecContext(ctx,
			"UPDATE member_link_requests SET claimed_at = ?, invite_id = ? WHERE id = ? AND claimed_at IS NULL",
			now.UnixMilli(), inviteID, r.id)
		if err != nil {
			return fmt.Errorf("store: claim member link request: %w", err)
		}
		if n, err := upd.RowsAffected(); err != nil || n != 1 {
			return ErrApprovalAlreadyRun
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditInviteCreated, inviteSubject(inviteID),
			fmt.Sprintf("invite=%d kind=%s link=%s channels=none expires=%s max_uses=%d request=%d approved_by=%s",
				inviteID, schema.InviteKindOpen, linkMember, time.UnixMilli(expires).UTC().Format(time.RFC3339),
				r.maxUses, r.id, principalActor(approver)), now); err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionLinkRequestClaimed, approvalSubject(r.approvalID),
			fmt.Sprintf("request=%d invite=%d approved_by=%s", r.id, inviteID, principalActor(approver)), now); err != nil {
			return err
		}

		inv, err := scanInvite(tx.QueryRowContext(ctx,
			`SELECT `+inviteColumns+` FROM invites i JOIN principals p ON p.id = i.created_by WHERE i.id = ?`, inviteID))
		if err != nil {
			return fmt.Errorf("store: claim member link request: read back: %w", err)
		}
		claimed, err := scanMemberLinkRequest(tx.QueryRowContext(ctx,
			"SELECT "+memberLinkRequestColumns+memberLinkRequestFromSQL()+" WHERE r.id = ?", r.id))
		if err != nil {
			return fmt.Errorf("store: claim member link request: read back: %w", err)
		}
		out = schema.ClaimMemberLinkRequestResponseV1{Request: claimed.wire(now), Invite: inv.wireV2(nil, 0)}
		return nil
	})
	if err != nil {
		return schema.ClaimMemberLinkRequestResponseV1{}, err
	}
	out.Code = code
	return out, nil
}
