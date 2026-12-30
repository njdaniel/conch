package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Approval-path sentinel errors, distinguished so the API layer can map each
// to a distinct wire error.
var (
	// ErrTerminalApproval is returned for a decision (or transition) against a
	// resolved or expired approval — a protocol error per approval-object.md §2.
	ErrTerminalApproval = errors.New("store: approval is in a terminal state")
	// ErrUnknownOption is returned when a decision selects an option id the
	// approval does not carry.
	ErrUnknownOption = errors.New("store: option not among the approval's options")
	// ErrDuplicateDecision is returned when a principal casts a second decision
	// on the same approval.
	ErrDuplicateDecision = errors.New("store: principal already decided this approval")
	// ErrNoDecideRight is returned by CastMemberDecision when the decider is a
	// member of the approval's channel but does not hold the right to decide
	// its approvals (issue #450), checked in the deciding transaction (#453).
	ErrNoDecideRight = errors.New("store: member does not hold the right to decide this channel's approvals")
	// ErrDecisionNeedsPermission is returned by CastMemberDecision when the
	// approval gates an administrative action (an AI administrator's catalog
	// action) and the decider does not hold, now, the permission that action
	// needs (issue #2287): approving must never let someone do indirectly what
	// they could not do directly. It is also returned when the action's
	// permission is unknown, so an unregistered action fails closed, and for
	// every other gate the registry cannot resolve to exactly one permission
	// (approval_gates.go, issue #2672): an approval linked from more than one
	// gate table, or from a table that is neither a registered gate nor on
	// the non-gating allowlist.
	ErrDecisionNeedsPermission = errors.New("store: decider does not hold the permission the approved action needs")
	// ErrSelfDecision is returned by CastMemberDecision when the decider is
	// the requester of an approval that gates an administrative action and
	// is not an owner (issue #2287).
	ErrSelfDecision = errors.New("store: the requester of an approval may not decide it")
	// ErrActAsDecision is returned by CastMemberDecision when the decider of
	// an approval that gates an administrative action authenticated with a
	// credential someone else issued for them (act-as) and that issuer is
	// neither an owner nor holds the action's permission (issue #2287).
	ErrActAsDecision = errors.New("store: a credential issued by someone else may not decide approvals")
	// ErrNoDecidingCredential is returned by CastMemberDecision when its
	// context names no deciding credential (WithDecidingCredential): the
	// decider's credential cannot be checked, so nothing is decided (fail
	// closed, issue #2855). It means a caller forgot to name it.
	ErrNoDecidingCredential = errors.New("store: a member decision must name the credential it was made with")
)

// decidingCredentialKey carries the credential a decision was made with and
// the server's clock, so the deciding transaction can check provenance and
// recent authentication.
type decidingCredentialKey struct{}

type decidingCredential struct {
	id  int64
	now func() time.Time
}

// WithDecidingCredential returns ctx carrying the id of the credential the
// caller authenticated with, for CastMemberDecision (issues #2287, #2855).
// Without it CastMemberDecision refuses with ErrNoDecidingCredential; a
// decision under --auth off goes through CastDecision, which checks no
// credential.
func WithDecidingCredential(ctx context.Context, credentialID int64, now func() time.Time) context.Context {
	return context.WithValue(ctx, decidingCredentialKey{}, decidingCredential{id: credentialID, now: now})
}

// noDecidingCredentialKey marks a context whose member decision deliberately
// names no credential. Only this package's tests set it (through
// withoutDecidingCredential in a _test.go file), to exercise the membership
// and authority rules without a credential row; nothing outside the package
// can, so no server path can skip the credential checks.
type noDecidingCredentialKey struct{}

// OnAdminActionPermission tells the store which permission each
// administrative catalog action needs (the server owns the catalog), so a
// decision on an approval that gates such an action can be checked against
// it in the deciding transaction (issue #2287). Without it, a decision on an
// approval that gates an action is refused: fail closed.
func (s *Store) OnAdminActionPermission(fn func(action string) (schema.Permission, bool)) {
	s.adminActionPermission = fn
}

// Audit actions for the approval lifecycle (approval-object.md §6). notify_sent
// and notify_failed are appended by the notification layer, not here.
const (
	AuditApprovalCreated   = "approval_created"
	AuditDecisionCast      = "decision_cast"
	AuditApprovalResolved  = "approval_resolved"
	AuditApprovalEscalated = "approval_escalated"
	AuditApprovalExpired   = "approval_expired"
)

// Approval is a stored approval object (approval-object.md §1). It mirrors
// schema.ApprovalV1 with Go-native field types; ToSchema converts to the wire
// shape.
type Approval struct {
	ID            int64
	RequesterID   int64
	ChannelID     int64
	Title         string
	Body          string
	Payload       *schema.Payload
	Options       []schema.Option
	Deadline      time.Time
	GraceDeadline time.Time
	Quorum        int
	Escalation    *schema.EscalationTarget
	State         schema.ApprovalState
	CreatedAt     time.Time
}

// ToSchema converts the stored approval to its wire shape.
func (a Approval) ToSchema() schema.ApprovalV1 {
	return schema.ApprovalV1{
		ID:               a.ID,
		RequesterID:      a.RequesterID,
		ChannelID:        a.ChannelID,
		Title:            a.Title,
		Body:             a.Body,
		Payload:          a.Payload,
		Options:          a.Options,
		Deadline:         schema.NewTimestamp(a.Deadline),
		Quorum:           a.Quorum,
		EscalationTarget: a.Escalation,
		State:            a.State,
		CreatedAt:        schema.NewTimestamp(a.CreatedAt),
	}
}

// ApprovalParams are the caller-supplied fields of a new approval. The server
// assigns ID, State, and CreatedAt; GraceDeadline is the final deadline after
// which an escalated approval expires.
type ApprovalParams struct {
	RequesterID   int64
	ChannelID     int64
	Title         string
	Body          string
	Payload       *schema.Payload
	Options       []schema.Option
	Deadline      time.Time
	GraceDeadline time.Time
	Quorum        int
	Escalation    *schema.EscalationTarget
	Origin        PostingOrigin
	// AdminAction, set only by the admin door (issue #1330), makes this a
	// gated admin action's approval: see AdminActionRequest.
	AdminAction *AdminActionRequest
	// MemberLinkRequest, set only by the link request route (issue #2949),
	// makes this a member link request's approval: see
	// MemberLinkRequestParams.
	MemberLinkRequest *MemberLinkRequestParams
	// AgentScopeRequest, set only by the manifest route (issue #3151),
	// makes this a held widening's approval: see AgentScopeRequestParams.
	AgentScopeRequest *AgentScopeRequestParams
}

// execer is the subset of *sql.Conn / *sql.DB used inside a transaction body.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// immediateTxInTurn is withImmediateTx for a caller whose turn to write has
// come (takeWriteTurn). It runs fn inside BEGIN IMMEDIATE … COMMIT on a dedicated
// connection. IMMEDIATE takes the write lock up front, so concurrent
// approval-path transactions serialize at begin instead of failing with a
// busy-snapshot error at their first write — this is what makes the in-tx
// quorum check safe under concurrency (approval-object.md §2).
//
// A transaction that was begun is always ended, whatever happens to ctx
// (issue #153). ctx is usually a request's context, and database/sql will not
// run a statement on a cancelled one; a ROLLBACK or COMMIT issued with it
// after the client has gone is silently not executed, and the connection would
// go back to the pool holding an open transaction and SQLite's write lock.
// Every later transaction on it would fail, and plain writes on it would join
// the abandoned transaction: reported as done, never committed. So the
// transaction is ended on a context that cannot be cancelled, and a connection
// that cannot be shown to be clean is discarded instead of reused.
func (s *Store) immediateTxInTurn(ctx context.Context, fn func(tx execer) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire connection: %w", err)
	}
	// clean is set once the connection is known to hold no transaction.
	clean := false
	defer func() {
		if !clean {
			// Closing the underlying connection ends whatever it holds.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()
	// SQLite's busy timeout still bounds these statements.
	end := context.WithoutCancel(ctx)

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		// A cancellation that lands while BEGIN runs can report an error for
		// a transaction that did open.
		clean = s.rollback(end, conn)
		return fmt.Errorf("store: begin immediate: %w", err)
	}
	if err := fn(conn); err != nil {
		clean = s.rollback(end, conn)
		return err
	}
	// Nobody is waiting for the result of a caller whose context is done:
	// its work is rolled back rather than committed behind its back.
	if err := ctx.Err(); err != nil {
		clean = s.rollback(end, conn)
		return fmt.Errorf("store: transaction abandoned: %w", err)
	}
	// From here the commit runs to completion even if ctx is cancelled, so
	// the outcome is never left unknown.
	if _, err := conn.ExecContext(end, "COMMIT"); err != nil {
		clean = s.rollback(end, conn)
		return fmt.Errorf("store: commit: %w", err)
	}
	clean = true
	return nil
}

// rollback ends the transaction on conn and reports whether the connection is
// now known to hold none. SQLite rolls a transaction back by itself when a
// write in it is interrupted, and then answers a ROLLBACK with "no transaction
// is active": that is a clean connection too. Any other failure is not.
func (s *Store) rollback(ctx context.Context, conn *sql.Conn) bool {
	stmt := "ROLLBACK"
	if s.rollbackSQL != "" {
		stmt = s.rollbackSQL
	}
	_, err := conn.ExecContext(ctx, stmt)
	return err == nil || strings.Contains(err.Error(), "no transaction is active")
}

// appendAuditEventTx appends an audit event inside an open transaction, so a
// state transition and its audit entry commit or roll back together. An
// agent actor's row names its sponsor as read in that transaction
// (insertAuditEvent, issue #3149).
func appendAuditEventTx(ctx context.Context, tx execer, actor, action, subject, detail string, at time.Time) error {
	_, _, err := insertAuditEvent(ctx, tx, auditRow{actor: actor, action: action, subject: subject, detail: detail, at: at})
	return err
}

func approvalSubject(id int64) string { return fmt.Sprintf("approval:%d", id) }

func principalActor(id int64) string { return fmt.Sprintf("principal:%d", id) }

// CreateApproval persists a new pending approval and its approval_created
// audit event in one transaction. Validation of the caller-supplied fields is
// the API layer's job (via schema.ApprovalV1.Validate); the store encodes them
// and checks whether the requester may post in the channel.
func (s *Store) CreateApproval(ctx context.Context, p ApprovalParams) (Approval, error) {
	optionsJSON, err := json.Marshal(p.Options)
	if err != nil {
		return Approval{}, fmt.Errorf("store: encode approval options: %w", err)
	}
	var payloadSchema string
	var payloadJSON []byte
	if p.Payload != nil {
		payloadSchema = p.Payload.Schema
		payloadJSON = p.Payload.Data
	}
	var escKind, escTopic string
	var escPrincipal int64
	if p.Escalation != nil {
		escKind = string(p.Escalation.Kind)
		escPrincipal = p.Escalation.PrincipalID
		escTopic = p.Escalation.Topic
	}

	now := time.Now().Truncate(time.Millisecond)
	a := Approval{
		RequesterID:   p.RequesterID,
		ChannelID:     p.ChannelID,
		Title:         p.Title,
		Body:          p.Body,
		Payload:       p.Payload,
		Options:       p.Options,
		Deadline:      p.Deadline.Truncate(time.Millisecond),
		GraceDeadline: p.GraceDeadline.Truncate(time.Millisecond),
		Quorum:        p.Quorum,
		Escalation:    p.Escalation,
		State:         schema.ApprovalStatePending,
		CreatedAt:     now,
	}

	err = s.withImmediateTx(ctx, func(tx execer) error {
		var linkFacts MemberLinkRequestFacts
		var scopeRow agentScopeRequestRow
		if p.AgentScopeRequest != nil {
			// A held widening's approval is the server's, composed from what
			// this transaction reads, like a member link request's, and is
			// raised in the agent-scope approval channel, which the writer
			// need not be in: only the archived guard applies
			// (checkAgentScopeRequestTx), with every rule of the write.
			if p.Payload != nil || p.AdminAction != nil || p.MemberLinkRequest != nil || p.AgentScopeRequest.Compose == nil {
				return ErrAdminPayloadReserved
			}
			row, err := checkAgentScopeRequestTx(ctx, tx, &p)
			if err != nil {
				return err
			}
			scopeRow = row
			a.Title, a.Body = p.AgentScopeRequest.Compose(row.facts)
			p.Title, p.Body = a.Title, a.Body
		} else if p.MemberLinkRequest != nil {
			// A request's approval is the server's, composed from what this
			// transaction reads, and carries no payload; it is raised in the
			// link-request channel, which the requester need not be in, so
			// the channel's posting rule does not apply, only the archived
			// guard (checkMemberLinkRequestTx).
			if p.Payload != nil || p.AdminAction != nil || p.MemberLinkRequest.Compose == nil {
				return ErrAdminPayloadReserved
			}
			f, err := checkMemberLinkRequestTx(ctx, tx, &p, now)
			if err != nil {
				return err
			}
			linkFacts = f
			a.Title, a.Body = p.MemberLinkRequest.Compose(f)
			p.Title, p.Body = a.Title, a.Body
		} else if err := channelPostingTx(ctx, tx, p.ChannelID, p.RequesterID, p.Origin); err != nil {
			// An archived channel takes no new approvals (issue #1296). The
			// check shares the insert's transaction, so an archive cannot
			// slip in between. Approvals already open there are untouched:
			// they can still be decided, escalate and expire.
			return err
		}
		// Nobody decides approvals in a temporary room (issue #3234). It is
		// asked for every kind of approval: naming a room as the link-request
		// or agent-scope channel is refused, and this refuses one that is in
		// the stored setting all the same.
		if err := refuseRoomApprovalChannelTx(ctx, tx, p.ChannelID); err != nil {
			return err
		}
		// The admin door's payload is the door's alone (F1 of #1328's
		// review): an approval carrying it without the door's request is
		// refused here, whatever route asked.
		if (p.Payload != nil && p.Payload.Schema == schema.AdminActionV1Name) != (p.AdminAction != nil) {
			return ErrAdminPayloadReserved
		}
		if p.AdminAction != nil && p.AdminAction.Action.AgentID != p.RequesterID {
			return ErrAdminPayloadReserved
		}
		if p.AdminAction != nil {
			if err := checkAdminActionBoundsTx(ctx, tx, p.AdminAction); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO approvals (requester_id, channel_id, title, body,
			   payload_schema, payload_json, options_json,
			   deadline, grace_deadline, quorum,
			   escalation_kind, escalation_principal_id, escalation_topic,
			   state, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.RequesterID, p.ChannelID, p.Title, p.Body,
			payloadSchema, string(payloadJSON), string(optionsJSON),
			a.Deadline.UnixMilli(), a.GraceDeadline.UnixMilli(), p.Quorum,
			escKind, escPrincipal, escTopic,
			string(schema.ApprovalStatePending), now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: insert approval: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: insert approval: %w", err)
		}
		a.ID = id
		if err := appendAuditEventTx(ctx, tx,
			principalActor(p.RequesterID), AuditApprovalCreated, approvalSubject(id),
			fmt.Sprintf("title=%q deadline=%s quorum=%d", p.Title, schema.NewTimestamp(a.Deadline).Time().Format(time.RFC3339), p.Quorum),
			now); err != nil {
			return err
		}
		// The door's row, in the approval's own transaction: it is how the
		// run proves this approval came from the door (#1330, F1 of #1328's
		// review), and admin_action_requested follows approval_created in
		// the trail (ai-administrators §3.5.1).
		if p.AdminAction != nil {
			return insertAdminActionTx(ctx, tx, id, p.AdminAction, now)
		}
		// The request's gate row, in the approval's own transaction, so the
		// approval is gated from the moment it exists (§3.9), and
		// link_requested follows approval_created in the trail.
		if p.MemberLinkRequest != nil {
			return insertMemberLinkRequestTx(ctx, tx, id, &p, linkFacts, now)
		}
		// Likewise the held widening's gate row (issue #3151):
		// agent_scope_requested follows approval_created.
		if p.AgentScopeRequest != nil {
			return insertAgentScopeRequestTx(ctx, tx, id, &p, scopeRow, now)
		}
		return nil
	})
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

// approvalColumns is the SELECT list scanApproval expects.
const approvalColumns = `id, requester_id, channel_id, title, body,
	payload_schema, payload_json, options_json,
	deadline, grace_deadline, quorum,
	escalation_kind, escalation_principal_id, escalation_topic,
	state, created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanApproval(row rowScanner) (Approval, error) {
	var a Approval
	var payloadSchema, payloadJSON, optionsJSON string
	var deadline, grace, createdAt int64
	var escKind, escTopic string
	var escPrincipal int64
	var state string
	err := row.Scan(&a.ID, &a.RequesterID, &a.ChannelID, &a.Title, &a.Body,
		&payloadSchema, &payloadJSON, &optionsJSON,
		&deadline, &grace, &a.Quorum,
		&escKind, &escPrincipal, &escTopic,
		&state, &createdAt)
	if err != nil {
		return Approval{}, err
	}
	if payloadSchema != "" {
		a.Payload = &schema.Payload{Schema: payloadSchema, Data: json.RawMessage(payloadJSON)}
	}
	if err := json.Unmarshal([]byte(optionsJSON), &a.Options); err != nil {
		return Approval{}, fmt.Errorf("store: decode approval options: %w", err)
	}
	if escKind != "" {
		a.Escalation = &schema.EscalationTarget{
			Kind:        schema.EscalationTargetKind(escKind),
			PrincipalID: escPrincipal,
			Topic:       escTopic,
		}
	}
	a.Deadline = time.UnixMilli(deadline)
	a.GraceDeadline = time.UnixMilli(grace)
	a.State = schema.ApprovalState(state)
	a.CreatedAt = time.UnixMilli(createdAt)
	return a, nil
}

// ApprovalByID returns the approval with id, or ErrNotFound.
func (s *Store) ApprovalByID(ctx context.Context, id int64) (Approval, error) {
	row := s.db.QueryRowContext(ctx,
		"SELECT "+approvalColumns+" FROM approvals WHERE id = ?", id)
	a, err := scanApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, fmt.Errorf("store: find approval %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return Approval{}, fmt.Errorf("store: find approval %d: %w", id, err)
	}
	return a, nil
}

// ListOpenApprovals returns every approval still open for decisions (pending
// or escalated), in ascending ID order. It is the rehydration source for the
// deadline timers on boot.
func (s *Store) ListOpenApprovals(ctx context.Context) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+approvalColumns+" FROM approvals WHERE state IN (?, ?) ORDER BY id ASC",
		string(schema.ApprovalStatePending), string(schema.ApprovalStateEscalated))
	if err != nil {
		return nil, fmt.Errorf("store: list open approvals: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var approvals []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list open approvals: %w", err)
		}
		approvals = append(approvals, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list open approvals: %w", err)
	}
	return approvals, nil
}

// CastDecision records one principal's decision on an approval, appends its
// decision_cast audit event, and — inside the same transaction — checks
// quorum. When this decision is the one that meets quorum it transitions the
// approval to resolved, persists the resolution event, appends
// approval_resolved, and returns the resolution; otherwise resolution is nil.
//
// The whole read-check-write sequence runs under one IMMEDIATE transaction, so
// exactly one concurrent decision can be the resolving one.
//
// CastDecision is the decision of a server without authentication (AuthOff),
// where a decider need not be a member: every decision cast counts toward
// quorum. With a verified caller the decision goes through CastMemberDecision.
func (s *Store) CastDecision(ctx context.Context, approvalID, principalID int64, optionID, reason string) (schema.Decision, *schema.ApprovalResolutionV1, error) {
	return s.castDecision(ctx, approvalID, principalID, optionID, reason, false)
}

// CastMemberDecision is CastDecision for a verified caller (issue #453). In the
// same transaction as the write it checks that the decider is a member of the
// approval's channel (ErrNotFound otherwise, the answer for an approval they
// cannot see) and holds the right to decide its approvals (ErrNoDecideRight),
// so a right revoked after the handler's own check cannot land a decision. And
// quorum counts only the concurring decisions of members who hold the right
// now: a vote cast by someone whose right was since revoked, or who has left
// the channel, stays on the record (and in the resolution's decisions) but
// helps resolve nothing. A revoke itself never resolves or reopens an
// approval; the count is taken again at the next decision.
func (s *Store) CastMemberDecision(ctx context.Context, approvalID, principalID int64, optionID, reason string) (schema.Decision, *schema.ApprovalResolutionV1, error) {
	return s.castDecision(ctx, approvalID, principalID, optionID, reason, true)
}

func (s *Store) castDecision(ctx context.Context, approvalID, principalID int64, optionID, reason string, members bool) (schema.Decision, *schema.ApprovalResolutionV1, error) {
	d := schema.Decision{
		PrincipalID: principalID,
		OptionID:    optionID,
		Reason:      reason,
		At:          schema.NewTimestamp(time.Now()),
	}
	if err := d.Validate(); err != nil {
		return schema.Decision{}, nil, err
	}

	var resolution *schema.ApprovalResolutionV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		// The proof a kept sign-in decides under, recorded in the audit
		// detail (ADR-012 step-up amendment, item 3).
		var proof keptProof
		row := tx.QueryRowContext(ctx,
			"SELECT "+approvalColumns+" FROM approvals WHERE id = ?", approvalID)
		a, err := scanApproval(row)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: find approval %d: %w", approvalID, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("store: find approval %d: %w", approvalID, err)
		}
		if a.State.IsTerminal() {
			return fmt.Errorf("store: decide approval %d in state %s: %w", approvalID, a.State, ErrTerminalApproval)
		}
		valid := false
		for _, o := range a.Options {
			if o.ID == optionID {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("store: decide approval %d with option %q: %w", approvalID, optionID, ErrUnknownOption)
		}
		if members {
			// A disabled principal holds no right, whatever their membership
			// says: disabling is the answer to a compromised account. Nor does
			// a guest, whatever its membership row says (issue #706, review
			// F1): the guest flag is read here, inside the deciding
			// transaction, so no membership written by any path can let a
			// guest decide. Nor an agent (issue #1326, ai-administrators
			// §3.5.4 wall 2): deciding is a human act, whatever an agent's
			// membership row or grant says, so no AI administrator can
			// decide the approval its own gated action raised.
			var can int
			err := tx.QueryRowContext(ctx,
				`SELECT m.can_decide AND p.kind = 'human' AND p.disabled_at IS NULL AND NOT `+activeGuestSQL+` FROM `+liveMembers+` m
				 JOIN principals p ON p.id = m.principal_id
				 WHERE m.channel_id = ? AND m.principal_id = ?`,
				a.ChannelID, principalID).Scan(&can)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("store: decide approval %d as a non-member: %w", approvalID, ErrNotFound)
			case err != nil:
				return fmt.Errorf("store: check decide right on approval %d: %w", approvalID, err)
			case can != 1:
				return fmt.Errorf("store: decide approval %d: %w", approvalID, ErrNoDecideRight)
			}
			if proof, err = s.checkDeciderAuthorityTx(ctx, tx, a, principalID); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx,
			"INSERT INTO approval_decisions (approval_id, principal_id, option_id, reason, created_at) VALUES (?, ?, ?, ?, ?)",
			approvalID, principalID, optionID, reason, d.At.Time().UnixMilli()); err != nil {
			if isUniqueConstraintErr(err) {
				return fmt.Errorf("store: principal %d re-deciding approval %d: %w", principalID, approvalID, ErrDuplicateDecision)
			}
			return fmt.Errorf("store: insert decision: %w", err)
		}
		if err := appendAuditEventTx(ctx, tx,
			principalActor(principalID), AuditDecisionCast, approvalSubject(approvalID),
			fmt.Sprintf("option=%s reason=%q", optionID, reason)+proof.detail(), d.At.Time()); err != nil {
			return err
		}

		// Quorum: concurring decisions select the same option
		// (approval-object.md §1). For members, only the decisions of those
		// who hold the right now, are humans, are not disabled and are not
		// guests, count (issues #453, #706, #1326).
		count := "SELECT COUNT(*) FROM approval_decisions WHERE approval_id = ? AND option_id = ?"
		args := []any{approvalID, optionID}
		if members {
			count = `SELECT COUNT(*) FROM approval_decisions d
			 JOIN ` + liveMembers + ` m ON m.channel_id = ? AND m.principal_id = d.principal_id AND m.can_decide = 1
			 JOIN principals p ON p.id = d.principal_id AND p.kind = 'human' AND p.disabled_at IS NULL AND NOT ` + activeGuestSQL + `
			 WHERE d.approval_id = ? AND d.option_id = ?`
			args = []any{a.ChannelID, approvalID, optionID}
		}
		var concurring int
		if err := tx.QueryRowContext(ctx, count, args...).Scan(&concurring); err != nil {
			return fmt.Errorf("store: count concurring decisions: %w", err)
		}
		// For an approval that gates an administrative action, a concurring
		// decision counts only while its decider still holds the action's
		// permission (issue #2287), as a revoked decide right stops counting
		// (#453): a vote stays on the record but resolves nothing.
		if members {
			if perm, gated, err := s.requiredDecisionPermissionTx(ctx, tx, approvalID); err != nil {
				return err
			} else if gated {
				held, err := s.countHoldersTx(ctx, tx, approvalID, optionID, perm)
				if err != nil {
					return err
				}
				concurring = min(concurring, held)
			}
		}
		if concurring < a.Quorum {
			return nil
		}

		r, err := resolveTx(ctx, tx, a, optionID, concurring, d.At.Time())
		if err != nil {
			return err
		}
		resolution = r
		return nil
	})
	if err != nil {
		// A refusal for an unregistered approval gate (issue #2672) is
		// audited here, after the rollback, so the trace survives it.
		return schema.Decision{}, nil, s.auditUnregisteredGate(ctx, principalID, err)
	}
	return d, resolution, nil
}

// checkDeciderAuthorityTx is the decision-time authority check of issue
// #2287, run in the deciding transaction after membership and the decide
// right:
//
//   - for an approval that gates an administrative action (one that grants
//     authority when approved): a credential someone else issued for the
//     decider (act-as) decides only if everyone who stands behind it (its
//     issuer, the issuer of the credential that one acted with, and so on:
//     credentialMakersTx, issue #3415) is an owner or holds the action's
//     permission now, so no one launders an approval through a credential
//     they made; the requester may not decide it unless an owner; and the
//     decider must hold, now, the permission that action needs. Only an
//     explicit issuer other than the holder counts as act-as, so
//     credentials that predate provenance (migration 52 marked them "not
//     self-made" without an issuer) keep working.
//   - for a gate whose rows name parties (agent scope requests, issue
//     #3151): none of them decides unless an owner, and a credential one of
//     them stands behind decides nothing unless that maker is an owner
//     (approvalPartiesTx).
//   - An ordinary approval, which grants nothing its requester could not
//     do, keeps today's rule: any member with the decide right, the
//     requester included, with any of their credentials (operators issue
//     CLI credentials to approvers; the dogfood loop decides with one).
//   - A kept sign-in must also hold a standing recent-auth proof to decide
//     any approval, gated or ordinary (ADR-012 phone amendment, decision B;
//     issue #2855): the bearer of a kept sign-in alone decides nothing.
//     Ordinary sessions and agent or script credentials are unaffected.
//     The proof slides in this transaction, so only a decision that
//     commits moves it (ADR-012 step-up amendment, item 3), and what is
//     returned says when that proof was made, for the decision's audit.
//   - The deciding credential must be live now (issue #3426): one revoked or
//     expired since the request was authenticated decides nothing, of any
//     approval, however late its body arrived (ErrCredentialInvalid). It is
//     asked last, so that a refusal above keeps its own answer.
func (s *Store) checkDeciderAuthorityTx(ctx context.Context, tx execer, a Approval, principalID int64) (keptProof, error) {
	perm, gated, err := s.requiredDecisionPermissionTx(ctx, tx, a.ID)
	if err != nil {
		return keptProof{}, err
	}
	// The HTTP handler names the deciding credential on every
	// authenticated decision. A member decision without one is refused
	// (fail closed): any new caller must name it, or its decisions would
	// skip the act-as and kept sign-in checks. Only this package's tests
	// opt out, explicitly.
	cred, hasCred := ctx.Value(decidingCredentialKey{}).(decidingCredential)
	if !hasCred {
		if optOut, _ := ctx.Value(noDecidingCredentialKey{}).(bool); !optOut {
			return keptProof{}, fmt.Errorf("store: decide approval %d: %w", a.ID, ErrNoDecidingCredential)
		}
	}
	var parties []int64
	if gated {
		if parties, err = s.approvalPartiesTx(ctx, tx, a.ID); err != nil {
			return keptProof{}, err
		}
	}
	if gated {
		if hasCred {
			// Everyone but the decider who stands behind the credential:
			// who made it, who made the one that maker acted with, and so on
			// (issue #3415). The credential decides only if every one of them
			// could, now (permittedTx: an enabled owner holds everything, a
			// disabled or hidden one nothing), so no one approves through a
			// credential they made, at any number of steps, what they could
			// not approve themselves. Owners and operators issue CLI
			// credentials to approvers; those keep working while their makers
			// could.
			makers, err := credentialMakersTx(ctx, tx, cred.id, principalID)
			if err != nil {
				return keptProof{}, fmt.Errorf("store: decide approval %d: %w", a.ID, err)
			}
			if makers.unknown {
				return keptProof{}, fmt.Errorf("store: decide approval %d with credential %d, whose makers cannot be told: %w", a.ID, cred.id, ErrActAsDecision)
			}
			for _, maker := range makers.ids {
				ok, err := permittedTx(ctx, tx, maker, perm)
				if err != nil {
					return keptProof{}, err
				}
				if !ok {
					return keptProof{}, fmt.Errorf("store: decide approval %d with a credential principal %d stands behind without %s: %w", a.ID, maker, perm, ErrActAsDecision)
				}
				// For a gate with parties (agent scope requests, issue
				// #3151; ADR-010 amendment item 4), "its maker could
				// decide" means the maker passes clause (c) too: a
				// credential a requester or the sponsor stands behind
				// decides nothing, unless that maker is an owner.
				if slices.Contains(parties, maker) {
					owner, err := principalIsOwnerTx(ctx, tx, maker)
					if err != nil {
						return keptProof{}, err
					}
					if !owner {
						return keptProof{}, fmt.Errorf("store: decide approval %d with a credential a party to it stands behind: %w", a.ID, ErrActAsDecision)
					}
				}
			}
		}
		// Clause (c): the requester, and for a gate with parties each of
		// them (the writer, everyone behind the writer's credential, and the
		// agent's sponsor), may not decide unless an owner. Being the
		// sponsor gives no standing (ADR-010 amendment item 1).
		if slices.Contains(parties, principalID) && a.RequesterID != principalID {
			owner, err := principalIsOwnerTx(ctx, tx, principalID)
			if err != nil {
				return keptProof{}, err
			}
			if !owner {
				return keptProof{}, fmt.Errorf("store: decide approval %d as a party to it: %w", a.ID, ErrSelfDecision)
			}
		}
		if a.RequesterID == principalID {
			p, found, err := queryPrincipal(ctx, tx, principalID)
			if err != nil {
				return keptProof{}, err
			}
			if !found || !p.IsOwner() {
				return keptProof{}, fmt.Errorf("store: decide approval %d as its requester: %w", a.ID, ErrSelfDecision)
			}
		}
		held, err := permittedTx(ctx, tx, principalID, perm)
		if err != nil {
			return keptProof{}, err
		}
		if !held {
			return keptProof{}, fmt.Errorf("store: decide approval %d without %s: %w", a.ID, perm, ErrDecisionNeedsPermission)
		}
	}
	if !hasCred {
		return keptProof{}, nil
	}
	proof, err := requireKeptRecentAuthTx(ctx, tx, principalID, cred.id, cred.now())
	if err != nil {
		return keptProof{}, fmt.Errorf("store: decide approval %d: %w", a.ID, err)
	}
	if live, err := credentialLiveTx(ctx, tx, cred.id, currentAuthSQL); err != nil {
		return keptProof{}, fmt.Errorf("store: decide approval %d: %w", a.ID, err)
	} else if !live {
		return keptProof{}, fmt.Errorf("store: decide approval %d: %w", a.ID, ErrCredentialInvalid)
	}
	return proof, nil
}

// countHoldersTx counts the concurring decisions on approvalID for optionID
// whose deciders still count as members (the same filter as the quorum
// count) and hold perm now.
func (s *Store) countHoldersTx(ctx context.Context, tx execer, approvalID int64, optionID string, perm schema.Permission) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT d.principal_id FROM approval_decisions d
		 JOIN approvals a ON a.id = d.approval_id
		 JOIN `+liveMembers+` m ON m.channel_id = a.channel_id AND m.principal_id = d.principal_id AND m.can_decide = 1
		 JOIN principals p ON p.id = d.principal_id AND p.kind = 'human' AND p.disabled_at IS NULL AND NOT `+activeGuestSQL+`
		 WHERE d.approval_id = ? AND d.option_id = ?`, approvalID, optionID)
	if err != nil {
		return 0, fmt.Errorf("store: list concurring deciders: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("store: scan decider: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	held := 0
	for _, id := range ids {
		ok, err := permittedTx(ctx, tx, id, perm)
		if err != nil {
			return 0, err
		}
		if ok {
			held++
		}
	}
	return held, nil
}

// resolveTx transitions an open approval to resolved inside an open
// transaction: it derives the outcome from the winning option's kind, persists
// the resolution event, and appends approval_resolved.
//
// counted is how many concurring decisions met quorum. It can be fewer than
// the decisions on record, which include those that no longer count (issue
// #453), so the audit row says both.
func resolveTx(ctx context.Context, tx execer, a Approval, winningOptionID string, counted int, at time.Time) (*schema.ApprovalResolutionV1, error) {
	var outcome schema.Outcome
	for _, o := range a.Options {
		if o.ID != winningOptionID {
			continue
		}
		switch o.Kind {
		case schema.OptionKindApprove:
			outcome = schema.OutcomeApproved
		case schema.OptionKindReject:
			outcome = schema.OutcomeRejected
		case schema.OptionKindCustom:
			outcome = schema.OutcomeCustom
		}
	}
	if outcome == "" {
		return nil, fmt.Errorf("store: resolve approval %d: option %q not found", a.ID, winningOptionID)
	}

	decisions, err := listDecisionsTx(ctx, tx, a.ID)
	if err != nil {
		return nil, err
	}

	r := schema.ApprovalResolutionV1{
		ApprovalID: a.ID,
		Outcome:    outcome,
		OptionID:   winningOptionID,
		Decisions:  decisions,
		ResolvedAt: schema.NewTimestamp(at),
	}
	if err := insertResolutionTx(ctx, tx, r, schema.ApprovalStateResolved); err != nil {
		return nil, err
	}
	if err := appendAuditEventTx(ctx, tx,
		"system", AuditApprovalResolved, approvalSubject(a.ID),
		fmt.Sprintf("outcome=%s option=%s decisions=%d counted=%d", outcome, winningOptionID, len(decisions), counted), at); err != nil {
		return nil, err
	}
	return &r, nil
}

// insertResolutionTx persists the single resolution event for an approval and
// flips the approval row to its terminal state, guarding against double
// resolution at the SQL level (the state predicate) on top of the state checks.
func insertResolutionTx(ctx context.Context, tx execer, r schema.ApprovalResolutionV1, terminal schema.ApprovalState) error {
	body, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("store: encode resolution: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE approvals SET state = ? WHERE id = ? AND state IN (?, ?)",
		string(terminal), r.ApprovalID,
		string(schema.ApprovalStatePending), string(schema.ApprovalStateEscalated))
	if err != nil {
		return fmt.Errorf("store: transition approval %d to %s: %w", r.ApprovalID, terminal, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: transition approval %d to %s: %w", r.ApprovalID, terminal, err)
	}
	if n == 0 {
		return fmt.Errorf("store: transition approval %d to %s: %w", r.ApprovalID, terminal, ErrTerminalApproval)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO approval_resolutions (approval_id, outcome, option_id, resolution_json, resolved_at) VALUES (?, ?, ?, ?, ?)",
		r.ApprovalID, string(r.Outcome), r.OptionID, string(body), r.ResolvedAt.Time().UnixMilli()); err != nil {
		return fmt.Errorf("store: insert resolution for approval %d: %w", r.ApprovalID, err)
	}
	return nil
}

func listDecisionsTx(ctx context.Context, tx execer, approvalID int64) ([]schema.Decision, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT principal_id, option_id, reason, created_at FROM approval_decisions WHERE approval_id = ? ORDER BY id ASC",
		approvalID)
	if err != nil {
		return nil, fmt.Errorf("store: list decisions for approval %d: %w", approvalID, err)
	}
	defer func() { _ = rows.Close() }()

	decisions := []schema.Decision{}
	for rows.Next() {
		var d schema.Decision
		var at int64
		if err := rows.Scan(&d.PrincipalID, &d.OptionID, &d.Reason, &at); err != nil {
			return nil, fmt.Errorf("store: list decisions for approval %d: %w", approvalID, err)
		}
		d.At = schema.NewTimestamp(time.UnixMilli(at))
		decisions = append(decisions, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list decisions for approval %d: %w", approvalID, err)
	}
	return decisions, nil
}

// EscalateApproval transitions a pending approval to escalated and appends
// approval_escalated, in one transaction. It reports whether the transition
// happened: false when the approval is no longer pending (already decided,
// escalated, or terminal), which callers treat as a benign no-op.
func (s *Store) EscalateApproval(ctx context.Context, id int64) (bool, error) {
	escalated := false
	err := s.withImmediateTx(ctx, func(tx execer) error {
		now := time.Now().Truncate(time.Millisecond)
		res, err := tx.ExecContext(ctx,
			"UPDATE approvals SET state = ? WHERE id = ? AND state = ?",
			string(schema.ApprovalStateEscalated), id, string(schema.ApprovalStatePending))
		if err != nil {
			return fmt.Errorf("store: escalate approval %d: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: escalate approval %d: %w", id, err)
		}
		if n == 0 {
			return nil
		}
		escalated = true
		return appendAuditEventTx(ctx, tx,
			"system", AuditApprovalEscalated, approvalSubject(id), "deadline passed while pending", now)
	})
	if err != nil {
		return false, err
	}
	return escalated, nil
}

// ExpireApproval transitions an open approval whose grace deadline has passed
// to expired, persisting the outcome=expired resolution event and appending
// approval_expired, in one transaction. It returns the resolution, or nil when
// the approval was no longer open (resolved concurrently) — a benign no-op.
func (s *Store) ExpireApproval(ctx context.Context, id int64) (*schema.ApprovalResolutionV1, error) {
	var resolution *schema.ApprovalResolutionV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		row := tx.QueryRowContext(ctx,
			"SELECT "+approvalColumns+" FROM approvals WHERE id = ?", id)
		a, err := scanApproval(row)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: find approval %d: %w", id, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("store: find approval %d: %w", id, err)
		}
		if a.State.IsTerminal() {
			return nil
		}

		now := time.Now().Truncate(time.Millisecond)
		decisions, err := listDecisionsTx(ctx, tx, id)
		if err != nil {
			return err
		}
		r := schema.ApprovalResolutionV1{
			ApprovalID: id,
			Outcome:    schema.OutcomeExpired,
			Decisions:  decisions,
			ResolvedAt: schema.NewTimestamp(now),
		}
		if err := insertResolutionTx(ctx, tx, r, schema.ApprovalStateExpired); err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx,
			"system", AuditApprovalExpired, approvalSubject(id),
			fmt.Sprintf("no quorum by final deadline; decisions=%d", len(decisions)), now); err != nil {
			return err
		}
		resolution = &r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resolution, nil
}

// ResolutionByApprovalID returns the persisted resolution event for an
// approval, or ErrNotFound when the approval has not reached a terminal state.
// Every reader — awaiters, pollers, the audit trail — sees this same event.
func (s *Store) ResolutionByApprovalID(ctx context.Context, approvalID int64) (schema.ApprovalResolutionV1, error) {
	return resolutionByApprovalID(ctx, s.db, approvalID)
}

func resolutionByApprovalID(ctx context.Context, db execer, approvalID int64) (schema.ApprovalResolutionV1, error) {
	var body string
	err := db.QueryRowContext(ctx,
		"SELECT resolution_json FROM approval_resolutions WHERE approval_id = ?", approvalID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return schema.ApprovalResolutionV1{}, fmt.Errorf("store: resolution for approval %d: %w", approvalID, ErrNotFound)
	}
	if err != nil {
		return schema.ApprovalResolutionV1{}, fmt.Errorf("store: resolution for approval %d: %w", approvalID, err)
	}
	var r schema.ApprovalResolutionV1
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return schema.ApprovalResolutionV1{}, fmt.Errorf("store: decode resolution for approval %d: %w", approvalID, err)
	}
	return r, nil
}

// activeGuestSQL is true, over principals p, when p is a guest whose visit is
// active (issue #706): a guest never decides an approval nor counts towards
// its quorum, whatever its membership row says (design §4.3, review F1).
const activeGuestSQL = `EXISTS (SELECT 1 FROM guest_visits gv WHERE gv.principal_id = p.id AND gv.state = 'active')`
