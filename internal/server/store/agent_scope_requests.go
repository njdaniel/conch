package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Agent scope re-approval (Permissions V2 B5g, issue #3151; ADR-010
// amendment of 2026-12-19, item 4; docs/design/permissions-v2/03-design.md
// §5.0 "Scope re-approval", §5.3 item 3 and §3.9, invariant I9). A manifest
// write that widens an agent's manifest (manifestWidens: an added capability
// or channel permission, a rate limit removed or loosened, anything not
// classified) by anyone but an owner or the host is held: nothing is
// written, and the write raises a gated approval in the server's agent-scope
// approval channel. agent_scope_requests is its gate table, registered in
// the approval gate registry (approval_gates.go) with the permission
// manage_members. Neither a requester (the writer, and the issuer of the
// credential the write came with when someone else issued it) nor the
// agent's sponsor decides it unless an owner, and nor does anyone deciding
// with a credential either of them issued (agentScopeRequestPartiesTx, read
// by checkDeciderAuthorityTx).
//
// After an approved decision the requester or a holder of manage_members
// applies it once (ApplyAgentScopeRequest): the stored manifest is written,
// never client input (I9 (f)), in the transaction that marks the row
// applied, after the ceiling, the sponsor and the manifest's base are read
// again. A check that fails voids the request and nothing applies. A write
// that applies (a narrowing one included), a reassignment and a pause void
// every open request for the agent (voidAgentScopeRequestsTx).
//
// Decision D-B5-3, as decided on 2026-12-18 and proposed in the amendment:
// (a) an owner's own widening applies directly, audited agent_scope_applied
// direct=owner; (b) a sponsor's first manifest is a widening like any other
// and raises a request unless the sponsor is an owner; (c) the host's writes
// apply directly (its manifest_* row is the record); (d) a write that widens and narrows is
// held whole; (e) an approved request is applied once, in one step, from
// the stored row.
//
// No credential, token or code is written to a request, its approval, a
// notification or an audit row here.

// agentScopeRequestsMigration is migration 88. The stored manifest is the
// writer's request exactly as it was validated; base_updated_at is the
// manifest's updated_at it was computed against (NULL: there was none);
// issuer_id is the principal who issued the writer's credential when that
// was someone else (NULL otherwise). The CHECKs keep the row's end states
// apart: applied or voided, never both, and a void always has its reason.
var agentScopeRequestsMigration = []string{
	`CREATE TABLE agent_scope_requests (
	id              INTEGER PRIMARY KEY,
	approval_id     INTEGER NOT NULL UNIQUE REFERENCES approvals (id),
	agent_id        INTEGER NOT NULL REFERENCES principals (id),
	requested_by    INTEGER NOT NULL REFERENCES principals (id),
	issuer_id       INTEGER,
	sponsor_id      INTEGER NOT NULL,
	manifest        TEXT    NOT NULL,
	base_updated_at INTEGER,
	created_at      INTEGER NOT NULL,
	applied_at      INTEGER,
	applied_by      INTEGER,
	voided_at       INTEGER,
	void_reason     TEXT    NOT NULL DEFAULT '',
	CHECK (applied_at IS NULL OR voided_at IS NULL),
	CHECK ((voided_at IS NULL) = (void_reason = ''))
)`,
	`CREATE INDEX agent_scope_requests_by_agent ON agent_scope_requests (agent_id, created_at)`,
	`CREATE INDEX agent_scope_requests_by_requester ON agent_scope_requests (requested_by, created_at)`,
}

// settingAgentScopeChannel is the server_settings key naming the agent-scope
// approval channel by id. No row means held writes are refused.
const settingAgentScopeChannel = "agent_scope_request_channel_id"

const (
	// AgentScopeApproveOption and AgentScopeRefuseOption are the options of
	// a scope request's approval.
	AgentScopeApproveOption = "approve"
	AgentScopeRefuseOption  = "refuse"
	// agentScopeRequestListLimit bounds one listing: the newest requests.
	agentScopeRequestListLimit = 200
)

var (
	// ErrAgentScopeRequestNeeded: the manifest write widens and its writer
	// is neither an owner nor the host, so it is held. Nothing was written;
	// the caller raises the request (AgentScopeRequestParams).
	ErrAgentScopeRequestNeeded = errors.New("store: the manifest write widens and needs an approval")
	// ErrAgentScopeRequestsOff: a held write on a server that names no
	// agent-scope approval channel. Nothing was written.
	ErrAgentScopeRequestsOff = errors.New("store: agent scope requests are off")
	// ErrAgentScopeRequestNotNeeded: the request's transaction found the
	// write no longer held (it no longer widens, or the writer is an owner
	// now). Nothing was raised; the writer writes again.
	ErrAgentScopeRequestNotNeeded = errors.New("store: the manifest write no longer needs an approval")
	// ErrAgentScopeChannelChanged: the agent-scope approval channel changed
	// between the handler's read and the request's transaction.
	ErrAgentScopeChannelChanged = errors.New("store: the agent-scope approval channel changed")
	// ErrAgentScopeAuthorityLost: the apply cannot run because the approver
	// no longer holds manage_members. Nothing applies; the request stays
	// approved and unapplied.
	ErrAgentScopeAuthorityLost = errors.New("store: the agent scope request's approval no longer stands")
)

// AgentScopeRequestVoidedError is an apply refused because the request is
// voided, now or before. Reason says why.
type AgentScopeRequestVoidedError struct {
	Reason schema.AgentScopeVoidReason
}

func (e *AgentScopeRequestVoidedError) Error() string {
	return "store: the agent scope request is voided (" + string(e.Reason) + ")"
}

// agentScopeRequestGatePermission is the agent_scope_requests entry of the
// gate registry: deciding a request needs manage_members (§5.3 item 3).
func agentScopeRequestGatePermission(context.Context, *Store, execer, int64) (schema.Permission, error) {
	return schema.PermManageMembers, nil
}

// agentScopeRequestPartiesTx is the agent_scope_requests entry's parties:
// the principals who may not decide approvalID's request unless an owner,
// and whose credential decides nothing either (ADR-010 amendment item 4):
// the writer, everyone who stands behind the writer's credential (issue
// #3415; for a request from before migration 93 only its issuer, issuer_id,
// is on record), the sponsor when the request was raised, and the agent's
// sponsor now. found is false when no request row links approvalID. Makers
// who cannot be told are an error, so nobody decides: a request is never
// raised with such a credential.
func agentScopeRequestPartiesTx(ctx context.Context, tx execer, approvalID int64) ([]int64, bool, error) {
	var requestedBy, sponsor, agent int64
	var issuer, credential sql.NullInt64
	switch err := tx.QueryRowContext(ctx,
		"SELECT requested_by, issuer_id, sponsor_id, agent_id, credential_id FROM agent_scope_requests WHERE approval_id = ?", approvalID,
	).Scan(&requestedBy, &issuer, &sponsor, &agent, &credential); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("store: read the parties of approval %d: %w", approvalID, err)
	}
	parties := []int64{requestedBy, sponsor}
	if issuer.Valid {
		parties = append(parties, issuer.Int64)
	}
	if credential.Int64 != 0 {
		makers, err := credentialMakersTx(ctx, tx, credential.Int64, requestedBy)
		if err != nil {
			return nil, false, err
		}
		if makers.unknown {
			return nil, false, fmt.Errorf("store: the makers of the credential behind approval %d cannot be told", approvalID)
		}
		parties = append(parties, makers.ids...)
	}
	if now, _, found, err := agentSponsorTx(ctx, tx, agent); err != nil {
		return nil, false, err
	} else if found && !slices.Contains(parties, now) {
		parties = append(parties, now)
	}
	return parties, true, nil
}

// agentScopeChannelTx reads the agent-scope approval channel. No row, or one
// that cannot be read as a positive id, is no channel.
func agentScopeChannelTx(ctx context.Context, tx execer) (int64, bool, error) {
	var v string
	switch err := tx.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", settingAgentScopeChannel).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: read agent-scope approval channel: %w", err)
	}
	id, ok := positiveID(v)
	return id, ok, nil
}

// AgentScopeChannel reports the agent-scope approval channel, and whether
// one is named.
func (s *Store) AgentScopeChannel(ctx context.Context) (int64, bool, error) {
	return agentScopeChannelTx(ctx, s.db)
}

// AgentSettings returns the agent settings (GET /v1/agents/settings).
func (s *Store) AgentSettings(ctx context.Context) (schema.AgentSettingsV1, error) {
	id, named, err := agentScopeChannelTx(ctx, s.db)
	if err != nil || !named {
		return schema.AgentSettingsV1{}, err
	}
	return schema.AgentSettingsV1{ScopeRequestChannelID: &id}, nil
}

// PutAgentSettings names the agent-scope approval channel (0: none) for
// actor, in one IMMEDIATE transaction, and returns the settings as they now
// are. The writer is the host or an enabled human who holds
// change_server_settings now (an owner always does); an agent never names
// or clears it (ErrManifestActorNotHuman, whatever route asked). A channel
// is named only if it exists, is not archived, the writer is in it or holds
// manage_channels (to any other writer an unknown id and a channel they are
// not in answer the same), and every member who may decide approvals there
// holds manage_members now (*DeciderLacksManageMembersError, the check #2307
// made for AI-admin approval channels). A change is audited
// agent_scope_channel_set.
func (s *Store) PutAgentSettings(ctx context.Context, actor string, req schema.PutAgentSettingsRequestV1) (schema.AgentSettingsV1, error) {
	if err := req.Validate(); err != nil {
		return schema.AgentSettingsV1{}, invalidSettings(err.Error())
	}
	next := *req.ScopeRequestChannelID
	var out schema.AgentSettingsV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		var actorID int64
		if actor != systemActor {
			ok, err := actorIsHumanTx(ctx, tx, actor)
			if err != nil {
				return err
			}
			if !ok {
				return ErrManifestActorNotHuman
			}
			actorID, _ = principalOfActor(actor)
		}
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermChangeServerSettings); err != nil {
			return err
		}
		now := time.Now().Truncate(time.Millisecond)
		if err := setAgentScopeChannelTx(ctx, tx, actor, actorID, next, now); err != nil {
			return err
		}
		if id, named, err := agentScopeChannelTx(ctx, tx); err != nil {
			return err
		} else if named {
			out.ScopeRequestChannelID = &id
		}
		return nil
	})
	if err != nil {
		return schema.AgentSettingsV1{}, err
	}
	return out, nil
}

// setAgentScopeChannelTx is setLinkRequestChannelTx's rule for the
// agent-scope approval channel; see PutAgentSettings.
func setAgentScopeChannelTx(ctx context.Context, tx execer, actor string, actorID, next int64, now time.Time) error {
	cur, named, err := agentScopeChannelTx(ctx, tx)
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
			return fmt.Errorf("store: put agent settings: find channel: %w", err)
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
					return fmt.Errorf("store: put agent settings: check membership: %w", err)
				default:
					sees = true
				}
			}
			if !sees {
				return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermManageChannels,
					Reason: "naming a channel you are not in as the agent-scope approval channel needs manage_channels"}
			}
		}
		if !exists {
			return invalidSettings("scope_request_channel_id names no channel on this server")
		}
		if archived.Valid {
			return conflict("the agent-scope approval channel cannot be an archived channel")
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
			settingAgentScopeChannel, strconv.FormatInt(next, 10), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: put agent settings: write channel: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, "DELETE FROM server_settings WHERE key = ?", settingAgentScopeChannel); err != nil {
		return fmt.Errorf("store: put agent settings: clear channel: %w", err)
	}
	name := func(id int64) string {
		if id == 0 {
			return "none"
		}
		return strconv.FormatInt(id, 10)
	}
	return appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentScopeChannelSet, "server",
		"channel="+name(cur)+"->"+name(next), now)
}

// widenMode is how a manifest write is applied: widenNone for a write that
// does not widen (it applies), widenOwner and widenHost for a widening that
// applies directly (D-B5-3 (a), (c)), and widenHeld for one held for
// approval. The first three spell the audit detail's direct= value.
type widenMode string

const (
	widenNone  widenMode = ""
	widenOwner widenMode = "owner"
	widenHost  widenMode = "host"
	widenHeld  widenMode = "held"
)

// widenDirectlyTx decides how the write of req over prev by actor applies.
// It runs after prepareManifestWriteTx, whose ceiling rule has already
// refused a widening by anyone who is not an owner, the sponsor or the host.
//
// An owner's widening applies directly only when it is the owner's own act
// (ADR-010: an act made with a credential someone else issued is the
// issuer's too). Made with a credential another issued, or a sign-in link
// another made, it applies directly only if everyone who stands behind that
// credential (actingMakersTx, issue #3415) is an owner too; otherwise, and
// when they cannot be told (fail closed), it is held.
func widenDirectlyTx(ctx context.Context, tx execer, actor string, prev *schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) (widenMode, error) {
	if !manifestWidens(prev, req) {
		return widenNone, nil
	}
	if actor == systemActor {
		return widenHost, nil
	}
	owner, err := actorIsOwnerTx(ctx, tx, actor)
	if err != nil {
		return "", err
	}
	if !owner {
		return widenHeld, nil
	}
	makers, err := actingMakersTx(ctx, tx, parsePrincipalActor(actor))
	if err != nil {
		return "", err
	}
	allOwners, err := makers.every(func(id int64) (bool, error) { return actorIsOwnerTx(ctx, tx, principalActor(id)) })
	if err != nil {
		return "", err
	}
	if allOwners {
		return widenOwner, nil
	}
	return widenHeld, nil
}

// AgentScopeRequestFacts are what the request's transaction read: what the
// approval's title and body tell the decider. Added names each element the
// write adds (addedElementsTx), channels by name.
type AgentScopeRequestFacts struct {
	AgentID       int64
	AgentName     string
	WriterID      int64
	WriterName    string
	SponsorID     int64
	SponsorName   string
	First         bool
	Added         []ScopeElement
	ChannelID     int64
	ChannelName   string
	ViaIssuerName string
}

// AgentScopeRequestParams makes CreateApproval a scope request's approval:
// in the same transaction it runs every rule of the held write again, has
// Compose write the approval's title and body from what it read, and writes
// the gate row and agent_scope_requested after approval_created. Set only
// by the manifest route. ApprovalParams.RequesterID is the writer.
type AgentScopeRequestParams struct {
	AgentID int64
	Request schema.PutAgentManifestRequestV1
	// Compose returns the approval's title and body. It must not fail; it
	// runs under the write lock.
	Compose func(AgentScopeRequestFacts) (title, body string)
}

// agentScopeRequestRow is what checkAgentScopeRequestTx hands
// insertAgentScopeRequestTx.
type agentScopeRequestRow struct {
	facts      AgentScopeRequestFacts
	issuer     int64 // the nearest maker; 0: the writer's own credential
	credential int64 // the writer's credential; 0: the request came with none
	manifest   string
	base       sql.NullInt64
}

// checkAgentScopeRequestTx runs inside CreateApproval's transaction before
// the approval is inserted: the agent-scope approval channel is the one
// named now and not archived; every rule of the write holds
// (prepareManifestWriteTx) and the write is still held
// (ErrAgentScopeRequestNotNeeded otherwise); a credential the writer did
// not make has a known issuer (refused as a widening otherwise, fail
// closed).
func checkAgentScopeRequestTx(ctx context.Context, tx execer, p *ApprovalParams) (agentScopeRequestRow, error) {
	var row agentScopeRequestRow
	sp := p.AgentScopeRequest
	ch, named, err := agentScopeChannelTx(ctx, tx)
	if err != nil {
		return row, err
	}
	if !named {
		return row, ErrAgentScopeRequestsOff
	}
	if ch != p.ChannelID {
		return row, ErrAgentScopeChannelChanged
	}
	if err := channelNotArchivedTx(ctx, tx, ch); err != nil {
		return row, err
	}
	actor := principalActor(p.RequesterID)
	prev, err := prepareManifestWriteTx(ctx, tx, actor, sp.AgentID, sp.Request)
	if err != nil {
		return row, err
	}
	switch mode, err := widenDirectlyTx(ctx, tx, actor, prev, sp.Request); {
	case err != nil:
		return row, err
	case mode != widenHeld:
		return row, ErrAgentScopeRequestNotNeeded
	}
	issuer, foreign, err := foreignIssuerTx(ctx, tx, p.RequesterID)
	if err != nil {
		return row, err
	}
	if foreign && issuer == 0 {
		return row, ErrManifestWidenNotPermitted
	}
	sponsor, _, found, err := agentSponsorTx(ctx, tx, sp.AgentID)
	if err != nil {
		return row, err
	}
	if !found {
		// A held write is the sponsor's (checkManifestCeilingTx): an agent
		// with no sponsor row is never held, only refused.
		return row, ErrManifestWidenNotPermitted
	}
	encoded, err := marshalStored(sp.Request)
	if err != nil {
		return row, err
	}
	row.manifest = encoded
	if prev != nil {
		row.base = sql.NullInt64{Int64: prev.UpdatedAt.Time().UnixMilli(), Valid: true}
	}
	if foreign {
		row.issuer = issuer
	}
	row.credential, _ = actingCredential(ctx)
	name := func(id int64) (string, error) {
		q, found, err := queryPrincipal(ctx, tx, id)
		if err != nil || !found {
			return "", err
		}
		return q.Name, nil
	}
	f := AgentScopeRequestFacts{AgentID: sp.AgentID, WriterID: p.RequesterID, SponsorID: sponsor, First: prev == nil, ChannelID: ch}
	if f.AgentName, err = name(sp.AgentID); err != nil {
		return row, err
	}
	if f.WriterName, err = name(p.RequesterID); err != nil {
		return row, err
	}
	if f.SponsorName, err = name(sponsor); err != nil {
		return row, err
	}
	if foreign {
		if f.ViaIssuerName, err = name(issuer); err != nil {
			return row, err
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT name FROM channels WHERE id = ?", ch).Scan(&f.ChannelName); err != nil {
		return row, fmt.Errorf("store: read the agent-scope approval channel: %w", err)
	}
	if f.Added, err = addedElementsTx(ctx, tx, prev, sp.Request); err != nil {
		return row, err
	}
	row.facts = f
	return row, nil
}

// insertAgentScopeRequestTx writes the gate row for approvalID and audits
// agent_scope_requested, after approval_created, in the approval's
// transaction.
func insertAgentScopeRequestTx(ctx context.Context, tx execer, approvalID int64, p *ApprovalParams, row agentScopeRequestRow, now time.Time) error {
	var issuer any
	if row.issuer != 0 {
		issuer = row.issuer
	}
	var base any
	if row.base.Valid {
		base = row.base.Int64
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO agent_scope_requests (approval_id, agent_id, requested_by, issuer_id, sponsor_id, manifest, base_updated_at, created_at, credential_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		approvalID, row.facts.AgentID, p.RequesterID, issuer, row.facts.SponsorID, row.manifest, base, now.UnixMilli(), row.credential)
	if err != nil {
		return fmt.Errorf("store: insert agent scope request: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: insert agent scope request: %w", err)
	}
	detail := fmt.Sprintf("request=%d agent=%s sponsor=%s adds=%s", id, principalActor(row.facts.AgentID),
		principalActor(row.facts.SponsorID), elementKeys(row.facts.Added))
	if row.issuer != 0 {
		detail += " via_credential_of=" + principalActor(row.issuer)
	}
	return appendAuditEventTx(ctx, tx, principalActor(p.RequesterID), schema.AuditActionAgentScopeRequested, approvalSubject(approvalID), detail, now)
}

// ScopeElement is one element a widening write adds: Text as the
// approval's body shows it (a channel by its name), Key as the audit detail
// spells it ("channel:9/read").
type ScopeElement struct {
	Text, Key string
}

// Voice reports whether the element is a voice grant: voice.join, or
// voice_listen or voice_talk in a channel.
func (e ScopeElement) Voice() bool {
	if e.Key == "capability:"+string(schema.CapabilityVoiceJoin) {
		return true
	}
	channel, perm, _ := strings.Cut(e.Key, "/")
	return strings.HasPrefix(channel, "channel:") && isVoiceChannelPermission(schema.ChannelPermission(perm))
}

// elementKeys is the audit detail's list of added elements.
func elementKeys(added []ScopeElement) string {
	keys := make([]string, len(added))
	for i, a := range added {
		keys[i] = a.Key
	}
	return strings.Join(keys, ",")
}

// addedElementsTx lists what writing req over prev adds, in manifest order.
// It follows manifestWidens's rules, so every widening it finds names at
// least one element.
func addedElementsTx(ctx context.Context, tx execer, prev *schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) ([]ScopeElement, error) {
	var was schema.AgentManifestV1
	if prev != nil {
		was = *prev
	}
	var out []ScopeElement
	add := func(text, key string) { out = append(out, ScopeElement{Text: text, Key: key}) }
	if prev != nil && req.Tier != was.Tier {
		add(fmt.Sprintf("tier %s (was %s)", req.Tier, was.Tier), "tier:"+string(req.Tier))
	}
	for _, c := range req.Capabilities {
		if !was.Allows(c) {
			add("capability "+string(c), "capability:"+string(c))
		}
	}
	for _, g := range req.Channels {
		var name string
		switch err := tx.QueryRowContext(ctx, "SELECT name FROM channels WHERE id = ?", g.ChannelID).Scan(&name); {
		case errors.Is(err, sql.ErrNoRows):
			name = strconv.FormatInt(g.ChannelID, 10)
		case err != nil:
			return nil, fmt.Errorf("store: read channel %d: %w", g.ChannelID, err)
		}
		for _, p := range g.Permissions {
			if !was.AllowsChannel(g.ChannelID, p) {
				add(fmt.Sprintf("%s in #%s", p, name), fmt.Sprintf("channel:%d/%s", g.ChannelID, p))
			}
		}
	}
	for _, p := range req.Permissions {
		if !slices.Contains(was.Permissions, p) {
			add("permission "+string(p), "permission:"+string(p))
		}
	}
	if req.Admin != nil && (was.Admin == nil || !adminEqual(*was.Admin, *req.Admin)) {
		add("the admin settings", "admin")
	}
	for _, old := range was.RateLimits {
		l, ok := findRateLimit(req.RateLimits, old.Capability)
		switch {
		case !ok:
			add("no rate limit on "+string(old.Capability), "rate_limit:"+string(old.Capability)+"/removed")
		case l.Max > old.Max || l.WindowSeconds < old.WindowSeconds:
			add(fmt.Sprintf("rate limit on %s loosened to %d per %ds", old.Capability, l.Max, l.WindowSeconds),
				"rate_limit:"+string(old.Capability)+"/loosened")
		}
	}
	return out, nil
}

// marshalStored encodes the request as the row stores it: the request's own
// JSON, which agentScopeManifestOf decodes strictly.
func marshalStored(req schema.PutAgentManifestRequestV1) (string, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("store: encode agent scope request: %w", err)
	}
	return string(b), nil
}

// agentScopeRequestColumns is the SELECT list scanAgentScopeRequest reads:
// the row, the agent's and the writer's names, the approval's channel and
// state, and its resolution.
const agentScopeRequestColumns = `r.id, r.approval_id, r.agent_id, ag.name, r.requested_by, w.name, r.sponsor_id,
	a.channel_id, r.manifest, r.base_updated_at, r.created_at, r.applied_at, r.voided_at, r.void_reason,
	a.state, coalesce(res.outcome, '')`

// agentScopeRequestFromSQL is the FROM clause of every request read. It
// joins principals twice, for the agent's name and the writer's, so it is a
// function and not a constant: the principal-read guard
// (TestPrincipalReadsStayBehindTheMayKnowPredicate) sees the literal here.
// Its readers are the writer (their own requests) and holders of
// manage_members.
func agentScopeRequestFromSQL() string {
	return ` FROM agent_scope_requests r
	JOIN principals ag ON ag.id = r.agent_id
	JOIN principals w ON w.id = r.requested_by
	JOIN approvals a ON a.id = r.approval_id
	LEFT JOIN approval_resolutions res ON res.approval_id = r.approval_id`
}

// agentScopeRequestRecord is one request as read with its approval.
type agentScopeRequestRecord struct {
	id, approvalID, agentID int64
	agentName               string
	requestedBy             int64
	writerName              string
	sponsorID, channelID    int64
	manifest                string
	base                    sql.NullInt64
	createdAt               int64
	appliedAt, voidedAt     sql.NullInt64
	voidReason              string
	approvalState, outcome  string
}

func scanAgentScopeRequest(row interface{ Scan(...any) error }) (agentScopeRequestRecord, error) {
	var r agentScopeRequestRecord
	err := row.Scan(&r.id, &r.approvalID, &r.agentID, &r.agentName, &r.requestedBy, &r.writerName, &r.sponsorID,
		&r.channelID, &r.manifest, &r.base, &r.createdAt, &r.appliedAt, &r.voidedAt, &r.voidReason,
		&r.approvalState, &r.outcome)
	return r, err
}

// approved reports whether the request's approval resolved approved.
func (r agentScopeRequestRecord) approved() bool {
	return r.approvalState == string(schema.ApprovalStateResolved) && r.outcome == string(schema.OutcomeApproved)
}

// request decodes the stored manifest request strictly; a row that does not
// decode or validate is never applied (fail closed).
func (r agentScopeRequestRecord) request() (schema.PutAgentManifestRequestV1, error) {
	var req schema.PutAgentManifestRequestV1
	if err := unmarshalStrict(r.manifest, &req); err != nil {
		return req, fmt.Errorf("store: agent scope request %d: decode manifest: %w", r.id, err)
	}
	if err := req.Validate(); err != nil {
		return req, fmt.Errorf("store: agent scope request %d: %w", r.id, err)
	}
	return req, nil
}

// wire is the request as AgentScopeRequestV1 says it.
func (r agentScopeRequestRecord) wire() schema.AgentScopeRequestV1 {
	out := schema.AgentScopeRequestV1{
		ID: r.id, ApprovalID: r.approvalID, AgentID: r.agentID, AgentName: r.agentName,
		RequestedBy: r.requestedBy, RequestedByName: r.writerName, SponsorID: r.sponsorID, ChannelID: r.channelID,
		CreatedAt: schema.NewTimestamp(time.UnixMilli(r.createdAt)),
	}
	// A row that does not decode is shown with an empty manifest; it never
	// applies (request).
	if req, err := r.request(); err == nil {
		out.Manifest = req
	}
	switch {
	case r.appliedAt.Valid:
		out.State = schema.AgentScopeRequestApplied
		out.AppliedAt = msToTimestampPtr(r.appliedAt)
	case r.voidedAt.Valid:
		out.State = schema.AgentScopeRequestVoided
		out.VoidedAt = msToTimestampPtr(r.voidedAt)
		out.VoidReason = schema.AgentScopeVoidReason(r.voidReason)
	case r.approved():
		out.State = schema.AgentScopeRequestApproved
	case r.approvalState == string(schema.ApprovalStateResolved):
		out.State = schema.AgentScopeRequestRefused
	case r.approvalState == string(schema.ApprovalStateExpired):
		out.State = schema.AgentScopeRequestExpired
	default:
		out.State = schema.AgentScopeRequestPending
	}
	return out
}

// AgentScopeRequestByApproval returns the request whose approval is
// approvalID; ErrNotFound when there is none.
func (s *Store) AgentScopeRequestByApproval(ctx context.Context, approvalID int64) (schema.AgentScopeRequestV1, error) {
	r, err := scanAgentScopeRequest(s.db.QueryRowContext(ctx,
		"SELECT "+agentScopeRequestColumns+agentScopeRequestFromSQL()+" WHERE r.approval_id = ?", approvalID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return schema.AgentScopeRequestV1{}, ErrNotFound
	case err != nil:
		return schema.AgentScopeRequestV1{}, fmt.Errorf("store: read agent scope request: %w", err)
	}
	return r.wire(), nil
}

// ListAgentScopeRequests returns requesterID's requests (every requester's
// when 0), newest first, at most agentScopeRequestListLimit of them. The
// caller decides whose requests the reader may see. The result is never
// nil.
func (s *Store) ListAgentScopeRequests(ctx context.Context, requesterID int64) ([]schema.AgentScopeRequestV1, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+agentScopeRequestColumns+agentScopeRequestFromSQL()+ //nolint:gosec // G202: fixed fragments only; every value is bound
		" WHERE (? = 0 OR r.requested_by = ?) ORDER BY r.created_at DESC, r.id DESC LIMIT ?",
		requesterID, requesterID, agentScopeRequestListLimit)
	if err != nil {
		return nil, fmt.Errorf("store: list agent scope requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.AgentScopeRequestV1{}
	for rows.Next() {
		r, err := scanAgentScopeRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list agent scope requests: %w", err)
		}
		out = append(out, r.wire())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list agent scope requests: %w", err)
	}
	return out, nil
}

// voidAgentScopeRequestsTx voids every open request for agentID (one not
// applied, not voided, and whose approval is open or approved), auditing
// agent_scope_voided for each with reason. Called by a manifest write that
// applies, a reassignment and a pause (disablePrincipalTx), in their own
// transactions. A principal with no request voids nothing.
func voidAgentScopeRequestsTx(ctx context.Context, tx execer, actor string, agentID int64, reason schema.AgentScopeVoidReason, now time.Time) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT r.id, r.approval_id FROM agent_scope_requests r
		 JOIN approvals a ON a.id = r.approval_id
		 LEFT JOIN approval_resolutions res ON res.approval_id = r.approval_id
		 WHERE r.agent_id = ? AND r.applied_at IS NULL AND r.voided_at IS NULL
		   AND (a.state IN ('pending', 'escalated') OR (a.state = 'resolved' AND res.outcome = 'approved'))
		 ORDER BY r.id`, agentID)
	if err != nil {
		return fmt.Errorf("store: list open agent scope requests: %w", err)
	}
	type open struct{ id, approval int64 }
	var list []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.id, &o.approval); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: list open agent scope requests: %w", err)
		}
		list = append(list, o)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: list open agent scope requests: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: list open agent scope requests: %w", err)
	}
	for _, o := range list {
		if err := voidAgentScopeRequestTx(ctx, tx, actor, agentID, o.id, o.approval, reason, now); err != nil {
			return err
		}
	}
	return nil
}

// voidAgentScopeRequestTx voids one request and audits it.
func voidAgentScopeRequestTx(ctx context.Context, tx execer, actor string, agentID, requestID, approvalID int64, reason schema.AgentScopeVoidReason, now time.Time) error {
	res, err := tx.ExecContext(ctx,
		"UPDATE agent_scope_requests SET voided_at = ?, void_reason = ? WHERE id = ? AND applied_at IS NULL AND voided_at IS NULL",
		now.UnixMilli(), string(reason), requestID)
	if err != nil {
		return fmt.Errorf("store: void agent scope request %d: %w", requestID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: void agent scope request %d: %w", requestID, err)
	} else if n != 1 {
		return nil
	}
	return appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentScopeVoided, principalActor(agentID),
		fmt.Sprintf("request=%d approval=%d reason=%s", requestID, approvalID, reason), now)
}

// AgentScopeApplyResult is what an apply wrote: the request as it now is,
// the manifest written, and the credentials a widened permission grant
// revoked (none for a held write, which never adds a permission).
type AgentScopeApplyResult struct {
	Request  schema.AgentScopeRequestV1
	Manifest schema.AgentManifestV1
	Revoked  []int64
}

// ApplyAgentScopeRequest is the one-shot apply (D-B5-3 (e); I9 (f)), in one
// IMMEDIATE transaction, in this order:
//
//   - the request exists and callerID holds manage_members now: anyone
//     else is answered ErrNotFound (the uniform answer), the requester
//     without it a *PermissionError; callerID 0 is the host;
//   - it was never applied (ErrApprovalAlreadyRun) and is not voided
//     (*AgentScopeRequestVoidedError); its approval resolved approved
//     (ErrApprovalNotApproved);
//   - the approver, the decider of the newest decision for the winning
//     option, still holds manage_members (ErrAgentScopeAuthorityLost);
//   - the agent is enabled, its sponsor is the one the request was raised
//     under and may sponsor now, the manifest is the one the request was
//     computed against, and every element it adds, a voice grant included
//     (issue #3247), is within the sponsor's ceiling now. If any of
//     these fails the request is voided, with its reason, and committed so;
//     nothing applies and the answer is *AgentScopeRequestVoidedError.
//
// Then it writes the stored manifest, never client input, as the writer's
// (the trail's manifest_replaced names the writer), marks the row applied
// and audits agent_scope_applied as actor's. SQLite's single writer lets
// exactly one apply of a request succeed.
func (s *Store) ApplyAgentScopeRequest(ctx context.Context, actor string, callerID, requestID int64) (AgentScopeApplyResult, error) {
	var out AgentScopeApplyResult
	var voided schema.AgentScopeVoidReason
	var runs []EndedRun
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, voided, runs = AgentScopeApplyResult{}, "", nil
		r, err := scanAgentScopeRequest(tx.QueryRowContext(ctx,
			"SELECT "+agentScopeRequestColumns+agentScopeRequestFromSQL()+" WHERE r.id = ?", requestID))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: apply agent scope request: %w", err)
		}
		// Everyone who applies holds manage_members now, the requester
		// included: applying writes a manifest, which needs it. Anyone but
		// the requester without it is told the request does not exist; the
		// requester, who knows it does, is refused the permission.
		if callerID != 0 {
			may, err := permittedTx(ctx, tx, callerID, schema.PermManageMembers)
			if err != nil {
				return err
			}
			switch {
			case !may && callerID != r.requestedBy:
				return ErrNotFound
			case !may:
				return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermManageMembers,
					Reason: "applying a scope request writes the agent's manifest, which needs manage_members"}
			}
		}
		if r.appliedAt.Valid {
			return ErrApprovalAlreadyRun
		}
		if r.voidedAt.Valid {
			return &AgentScopeRequestVoidedError{Reason: schema.AgentScopeVoidReason(r.voidReason)}
		}
		if !r.approved() {
			return ErrApprovalNotApproved
		}
		var approver int64
		switch err := tx.QueryRowContext(ctx,
			`SELECT d.principal_id FROM approval_decisions d JOIN approval_resolutions res ON res.approval_id = d.approval_id
			 WHERE d.approval_id = ? AND d.option_id = res.option_id ORDER BY d.id DESC LIMIT 1`, r.approvalID).Scan(&approver); {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w: no approver on record", ErrAgentScopeAuthorityLost)
		case err != nil:
			return fmt.Errorf("store: apply agent scope request: read approver: %w", err)
		}
		if held, err := permittedTx(ctx, tx, approver, schema.PermManageMembers); err != nil {
			return err
		} else if !held {
			return fmt.Errorf("%w: the approver no longer holds manage_members", ErrAgentScopeAuthorityLost)
		}
		req, err := r.request()
		if err != nil {
			return err
		}
		now := time.Now().Truncate(time.Millisecond)
		void := func(reason schema.AgentScopeVoidReason) error {
			voided = reason
			return voidAgentScopeRequestTx(ctx, tx, actor, r.agentID, r.id, r.approvalID, reason, now)
		}
		agent, found, err := queryPrincipal(ctx, tx, r.agentID)
		if err != nil {
			return err
		}
		if !found || agent.DisabledAt != nil || agent.Kind != PrincipalAgent {
			return void(schema.AgentScopeVoidPaused)
		}
		sponsor, _, hasSponsor, err := agentSponsorTx(ctx, tx, r.agentID)
		if err != nil {
			return err
		}
		if !hasSponsor || sponsor != r.sponsorID {
			return void(schema.AgentScopeVoidSponsorChanged)
		}
		var prev *schema.AgentManifestV1
		var base sql.NullInt64
		switch stored, err := agentManifestTx(ctx, tx, r.agentID); {
		case err == nil:
			prev = &stored
			base = sql.NullInt64{Int64: stored.UpdatedAt.Time().UnixMilli(), Valid: true}
		case errors.Is(err, ErrNotFound):
		case errors.Is(err, ErrInvalidManifest):
			// A row that no longer decodes is not the base the request was
			// computed against.
			return void(schema.AgentScopeVoidStale)
		default:
			return err
		}
		if base != r.base {
			return void(schema.AgentScopeVoidStale)
		}
		sp, err := agentCeilingSponsorTx(ctx, tx, r.agentID)
		if err != nil {
			return err
		}
		if !sp.found || !sp.eligible {
			return void(schema.AgentScopeVoidOverCeiling)
		}
		// The ceiling, as the sponsor's own write would be held to it. It is
		// also what ends a request that adds voice the sponsor could not
		// give (issue #3543): such a request is voided whole.
		var exceeds *DelegationExceedsSponsorError
		switch err := checkManifestCeilingTx(ctx, tx, principalActor(r.sponsorID), r.agentID, prev, req); {
		case errors.As(err, &exceeds), errors.Is(err, ErrManifestWidenNotPermitted):
			return void(schema.AgentScopeVoidOverCeiling)
		case err != nil:
			return err
		}
		// The rest of the write's rules that do not depend on who wrote it:
		// a held write never carries Permissions (only an owner grants
		// them), and its channels and a bot's policy are read again.
		if len(req.Permissions) > 0 || req.Admin != nil {
			return void(schema.AgentScopeVoidOverCeiling)
		}
		if bot, err := botStatusTx(ctx, tx, r.agentID); err != nil {
			return err
		} else if bot.Profiled {
			if err := CheckBotManifestPolicy(req.Capabilities, req.Channels, req.RateLimits, req.Permissions, req.Admin); err != nil {
				return err
			}
		}
		if err := manifestChannelsExistTx(ctx, tx, req); err != nil {
			return err
		}
		enc, err := encodeManifestRequest(req)
		if err != nil {
			return err
		}
		upd, err := tx.ExecContext(ctx,
			"UPDATE agent_scope_requests SET applied_at = ?, applied_by = ? WHERE id = ? AND applied_at IS NULL AND voided_at IS NULL",
			now.UnixMilli(), nullableID(callerID), r.id)
		if err != nil {
			return fmt.Errorf("store: apply agent scope request: %w", err)
		}
		if n, err := upd.RowsAffected(); err != nil || n != 1 {
			return ErrApprovalAlreadyRun
		}
		m, _, err := writeManifestTx(ctx, tx, principalActor(r.requestedBy), r.agentID, req, enc, now, &runs, &out.Revoked)
		if err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentScopeApplied, principalActor(r.agentID),
			fmt.Sprintf("request=%d approval=%d approved_by=%s requested_by=%s", r.id, r.approvalID,
				principalActor(approver), principalActor(r.requestedBy)), now); err != nil {
			return err
		}
		// Any other open request was raised against the manifest this one
		// replaced.
		if err := voidAgentScopeRequestsTx(ctx, tx, actor, r.agentID, schema.AgentScopeVoidStale, now); err != nil {
			return err
		}
		applied, err := scanAgentScopeRequest(tx.QueryRowContext(ctx,
			"SELECT "+agentScopeRequestColumns+agentScopeRequestFromSQL()+" WHERE r.id = ?", r.id))
		if err != nil {
			return fmt.Errorf("store: apply agent scope request: read back: %w", err)
		}
		out.Request, out.Manifest = applied.wire(), m
		return nil
	})
	if err != nil {
		return AgentScopeApplyResult{}, err
	}
	if voided != "" {
		return AgentScopeApplyResult{}, &AgentScopeRequestVoidedError{Reason: voided}
	}
	s.announceRunsEnded(runs)
	return out, nil
}

// principalIsOwnerTx reports whether principal id is an owner, read inside
// tx, as the requester rule of checkDeciderAuthorityTx reads it. An id with
// no principal is not.
func principalIsOwnerTx(ctx context.Context, tx execer, id int64) (bool, error) {
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	return p.IsOwner(), nil
}
