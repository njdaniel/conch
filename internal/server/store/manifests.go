package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Errors returned by the manifest store, in addition to ErrNotFound (no
// manifest stored for the principal).
var (
	// ErrPrincipalNotFound is returned when the manifest's principal does not exist.
	ErrPrincipalNotFound = errors.New("store: principal not found")
	// ErrPrincipalNotAgent is returned when the manifest's principal is not an agent.
	ErrPrincipalNotAgent = errors.New("store: principal is not an agent")
	// ErrInvalidManifest is returned when a stored manifest row cannot be
	// decoded or fails schema validation. The row is never returned as a
	// usable manifest (fail closed).
	ErrInvalidManifest = errors.New("store: stored manifest is invalid")
	// ErrManifestActorNotHuman is a manifest write by an actor that is
	// neither the host (system) nor an enabled human (issue #1326).
	ErrManifestActorNotHuman = errors.New("store: only a person or the host writes an agent's manifest")
	// ErrAdminChannelNotGranted is a manifest whose admin approval channel is
	// not among its channel grants with read (issue #1326, ai-administrators
	// §3.1): the agent could not watch its own approvals there.
	ErrAdminChannelNotGranted = errors.New("store: the approval channel must be one of the manifest's channels, granted read")
)

// DeciderLacksManageMembersError is a manifest whose admin approval channel
// has a can_decide member that does not hold manage_members (issue #2307,
// inventory G06; ai-administrators §3.4). Whoever decides an AI
// administrator's approvals decides what it may do, so each decider must be
// someone who could do it themselves. Principals names them.
type DeciderLacksManageMembersError struct {
	ChannelID  int64
	Principals []DeciderRef
}

// DeciderRef names one such member.
type DeciderRef struct {
	ID   int64
	Name string
}

func (e *DeciderLacksManageMembersError) Error() string {
	names := make([]string, len(e.Principals))
	for i, p := range e.Principals {
		names[i] = fmt.Sprintf("%s (#%d)", p.Name, p.ID)
	}
	return fmt.Sprintf("store: approval channel %d has deciders without manage_members: %s", e.ChannelID, strings.Join(names, ", "))
}

// The audit actions of an AI administrator's grant (issue #1326,
// ai-administrators §3.7). admin_grant_changed is written on every change of
// the grant or its admin settings; ai_admin_created when an agent that held
// no grant gains one, ai_admin_revoked when one that held a grant loses it.
const (
	AuditAdminGrantChanged = "admin_grant_changed"
	AuditAIAdminCreated    = "ai_admin_created"
	AuditAIAdminRevoked    = "ai_admin_revoked"
)

// ChannelNotFoundError reports a channel grant naming a channel that does not exist.
type ChannelNotFoundError struct{ ChannelID int64 }

func (e *ChannelNotFoundError) Error() string {
	return fmt.Sprintf("store: channel %d not found", e.ChannelID)
}

// PutAgentManifest creates or fully replaces the manifest of an agent
// principal and appends a manifest_created or manifest_replaced audit event in
// the same transaction. Lists are stored exactly as given. On replacement
// created_at is preserved and updated_at strictly advances. It reports whether
// the manifest was newly created.
//
// It returns ErrPrincipalNotFound, ErrPrincipalNotAgent, *ChannelNotFoundError,
// *BotManifestPolicyError (a profiled bot's manifest breaking the store rules
// of server-chatbots.md §2.1), ErrManifestWidenNotPermitted (a widening write
// by someone who is neither an owner, the agent's sponsor nor the host),
// *DelegationExceedsSponsorError (an element added above the sponsor's
// ceiling; issue #3150), ErrAgentScopeRequestNeeded or
// ErrAgentScopeRequestsOff (a widening held for approval, issue #3151), or
// the request's validation error without writing anything. An added voice
// grant is a *DelegationExceedsSponsorError for anybody but the host and an
// owner acting for themselves (checkVoiceGrantTx, issue #3241).
func (s *Store) PutAgentManifest(ctx context.Context, actor string, principalID int64, req schema.PutAgentManifestRequestV1) (schema.AgentManifestV1, bool, error) {
	m, created, _, err := s.PutAgentManifestRevoking(ctx, actor, principalID, req)
	return m, created, err
}

// PutAgentManifestRevoking is PutAgentManifest that also returns the ids of
// the credentials a widened grant or an added voice grant revoked (issues
// #2286 and #3241), for the caller to drop their open sockets.
//
// A write that widens the manifest (manifestWidens) by anyone but an owner or
// the host is held (Permissions V2 B5g, issue #3151; ADR-010 amendment item
// 4): nothing is written, and it returns ErrAgentScopeRequestNeeded, or
// ErrAgentScopeRequestsOff when the server names no agent-scope approval
// channel. The caller raises the request through CreateApproval
// (AgentScopeRequestParams), whose transaction checks all of this again. A
// write that widens and narrows at once is held whole (D-B5-3 (d)). Every
// write that applies voids the agent's open requests (their base is gone).
// An owner's own widening is audited agent_scope_applied direct=owner
// (D-B5-3 (a)); the host's applies directly with no such row (D-B5-3 (c)).
func (s *Store) PutAgentManifestRevoking(ctx context.Context, actor string, principalID int64, req schema.PutAgentManifestRequestV1) (schema.AgentManifestV1, bool, []int64, error) {
	if principalID <= 0 {
		return schema.AgentManifestV1{}, false, nil, fmt.Errorf("store: put manifest: principal id must be positive, got %d", principalID)
	}
	enc, err := encodeManifestRequest(req)
	if err != nil {
		return schema.AgentManifestV1{}, false, nil, err
	}

	var out schema.AgentManifestV1
	var created bool
	var runs []EndedRun
	var revokedIDs []int64
	err = s.withImmediateTx(ctx, func(tx execer) error {
		runs, revokedIDs = nil, nil
		prev, err := prepareManifestWriteTx(ctx, tx, actor, principalID, req)
		if err != nil {
			return err
		}
		// Scope re-approval (issue #3151): a widening by anyone but an owner
		// or the host is held, before anything is written.
		direct, err := widenDirectlyTx(ctx, tx, actor, prev, req)
		if err != nil {
			return err
		}
		if direct == widenHeld {
			if _, named, err := agentScopeChannelTx(ctx, tx); err != nil {
				return err
			} else if !named {
				return ErrAgentScopeRequestsOff
			}
			return ErrAgentScopeRequestNeeded
		}
		now := time.Now().Truncate(time.Millisecond)
		out, created, err = writeManifestTx(ctx, tx, actor, principalID, req, enc, now, &runs, &revokedIDs)
		if err != nil {
			return err
		}
		// An owner's own widening applies directly and is audited
		// (D-B5-3 (a)). The host's applies directly too (D-B5-3 (c)), and
		// its manifest_* row is its record: the host is no principal.
		if direct == widenOwner {
			if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentScopeApplied, principalActor(principalID),
				"direct="+string(direct), now); err != nil {
				return err
			}
		}
		// The write moved the manifest: every open request for this agent
		// was raised against what it replaced (ADR-010 amendment item 4
		// (e): a narrowing write voids them).
		return voidAgentScopeRequestsTx(ctx, tx, actor, principalID, schema.AgentScopeVoidStale, now)
	})
	if err != nil {
		return schema.AgentManifestV1{}, false, nil, err
	}
	s.announceRunsEnded(runs)
	return out, created, revokedIDs, nil
}

// manifestEncoding is a manifest request's stored columns.
type manifestEncoding struct {
	caps, channels, limits, perms, admin string
}

// encodeManifestRequest validates req and encodes its stored columns. A
// manifest whose admin approval channel is not among its read grants is
// refused (ErrAdminChannelNotGranted).
func encodeManifestRequest(req schema.PutAgentManifestRequestV1) (manifestEncoding, error) {
	var enc manifestEncoding
	if err := req.Validate(); err != nil {
		return enc, err
	}
	var err error
	if enc.caps, err = marshalList(req.Capabilities); err != nil {
		return enc, fmt.Errorf("store: put manifest: %w", err)
	}
	if enc.channels, err = marshalList(req.Channels); err != nil {
		return enc, fmt.Errorf("store: put manifest: %w", err)
	}
	if enc.limits, err = marshalList(req.RateLimits); err != nil {
		return enc, fmt.Errorf("store: put manifest: %w", err)
	}
	if enc.perms, err = marshalList(req.Permissions); err != nil {
		return enc, fmt.Errorf("store: put manifest: %w", err)
	}
	if req.Admin != nil {
		b, err := json.Marshal(req.Admin)
		if err != nil {
			return enc, fmt.Errorf("store: put manifest: %w", err)
		}
		enc.admin = string(b)
	}
	if req.Admin != nil && !grantsRead(req.Channels, req.Admin.ApprovalChannelID) {
		return enc, ErrAdminChannelNotGranted
	}
	return enc, nil
}

// prepareManifestWriteTx runs every rule a manifest write by actor must pass
// before it is written or held, inside the write's transaction, and returns
// the stored manifest (nil when none, or when the row does not decode). The
// held write's request runs it again in its own transaction
// (checkAgentScopeRequestTx), so a request is never raised for a write the
// store would refuse.
func prepareManifestWriteTx(ctx context.Context, tx execer, actor string, principalID int64, req schema.PutAgentManifestRequestV1) (*schema.AgentManifestV1, error) {
	var kind string
	switch err := tx.QueryRowContext(ctx, "SELECT kind FROM principals WHERE id = ?", principalID).Scan(&kind); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrPrincipalNotFound
	case err != nil:
		return nil, fmt.Errorf("store: put manifest: find principal: %w", err)
	}
	if PrincipalKind(kind) != PrincipalAgent {
		return nil, ErrPrincipalNotAgent
	}
	// Joint validation, the other order (issue #2925, server-chatbots.md
	// §2.1): a profiled bot's manifest is held to the store rules its
	// profile was written against, so a manifest write cannot loosen
	// them (a wider limit, a dropped one, another window, a forbidden
	// capability or grant).
	switch bot, err := botStatusTx(ctx, tx, principalID); {
	case err != nil:
		return nil, err
	case bot.Profiled:
		if err := CheckBotManifestPolicy(req.Capabilities, req.Channels, req.RateLimits, req.Permissions, req.Admin); err != nil {
			return nil, err
		}
	}
	// Granting permissions is an owner's act (issue #1326,
	// ai-administrators §3.1; ADR-010 D4 as amended): the actor is
	// re-read here, under the write lock. Emptying a grant is any
	// manage_members holder's, which the route already decided. The host
	// (system, offline) may grant: conchd ai-admin create runs there.
	if len(req.Permissions) > 0 && actor != "system" {
		ok, err := actorIsOwnerTx(ctx, tx, actor)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotOwner
		}
	}
	// Whatever it says, a manifest is written by a person or by the
	// host, never by an agent (ai-administrators §3.3: the manifest
	// routes are outside the catalog; this holds the line in the store
	// too, so no path can let an AI administrator reshape another agent
	// or itself).
	if actor != "system" {
		ok, err := actorIsHumanTx(ctx, tx, actor)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrManifestActorNotHuman
		}
	}
	// The route guard asked manage_members; after the owner and person
	// rules above (each keeps its own refusal), the non-owner write asks
	// manage_members again under the write lock (G04). The host
	// ("system") names no principal and is not asked.
	if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
		return nil, err
	}
	// The grant ceiling (issue #3150, checkManifestCeilingTx): only an
	// owner, the agent's sponsor or the host widens, and nothing is added
	// above the sponsor's ceiling. Before any channel is looked up, so a
	// channel id that names no channel is refused as one the sponsor is
	// not in.
	var prev *schema.AgentManifestV1
	switch stored, err := agentManifestTx(ctx, tx, principalID); {
	case err == nil:
		prev = &stored
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
	default:
		return nil, err
	}
	// A voice grant is an owner's to add, by their own act, or the host's
	// (issue #3241): asked first, so everyone else gets one answer, and
	// before the caller could hold the write for approval.
	if err := checkVoiceGrantTx(ctx, tx, actor, prev, req); err != nil {
		return nil, err
	}
	if err := checkManifestCeilingTx(ctx, tx, actor, principalID, prev, req); err != nil {
		return nil, err
	}
	if err := manifestChannelsExistTx(ctx, tx, req); err != nil {
		return nil, err
	}
	// Here so that no request is raised for it, and again where it is
	// written (writeManifestTx).
	if err := refuseRoomGrantsTx(ctx, tx, req.Channels); err != nil {
		return nil, err
	}
	// Whoever decides this agent's approvals decides what it may do, so
	// every decider there must hold manage_members (G06): refused here,
	// under the write lock, with their names.
	if req.Admin != nil {
		if err := refuseRoomApprovalChannelTx(ctx, tx, req.Admin.ApprovalChannelID); err != nil {
			return nil, err
		}
		if err := decidersHoldManageMembersTx(ctx, tx, req.Admin.ApprovalChannelID); err != nil {
			return nil, err
		}
	}
	return prev, nil
}

// manifestChannelsExistTx refuses, with *ChannelNotFoundError, a manifest
// granting a channel that does not exist.
func manifestChannelsExistTx(ctx context.Context, tx execer, req schema.PutAgentManifestRequestV1) error {
	for _, g := range req.Channels {
		var one int
		switch err := tx.QueryRowContext(ctx, "SELECT 1 FROM channels WHERE id = ?", g.ChannelID).Scan(&one); {
		case errors.Is(err, sql.ErrNoRows):
			return &ChannelNotFoundError{ChannelID: g.ChannelID}
		case err != nil:
			return fmt.Errorf("store: put manifest: find channel %d: %w", g.ChannelID, err)
		}
	}
	return nil
}

// writeManifestTx writes req, already checked, as principalID's manifest,
// audits it as actor's, and records the ceiling's view of it: the write's
// own half, shared by a direct write and the apply of an approved scope
// request. It reports whether the manifest was newly created; credentials a
// widened permission grant or an added voice grant revoked are added to
// revokedIDs and the sessions that ended to runs.
func writeManifestTx(ctx context.Context, tx execer, actor string, principalID int64, req schema.PutAgentManifestRequestV1, enc manifestEncoding, now time.Time, runs *[]EndedRun, revokedIDs *[]int64) (schema.AgentManifestV1, bool, error) {
	// A grant that names a temporary room is refused at the write itself, so
	// that applying an approved scope request meets it too (issue #3235).
	if err := refuseRoomGrantsTx(ctx, tx, req.Channels); err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	var created bool
	createdAt, updatedAt := now, now
	var prevCreated, prevUpdated int64
	prevPerms, prevAdmin := "[]", ""
	switch err := tx.QueryRowContext(ctx,
		"SELECT created_at, updated_at, permissions, admin FROM agent_manifests WHERE principal_id = ?", principalID,
	).Scan(&prevCreated, &prevUpdated, &prevPerms, &prevAdmin); {
	case errors.Is(err, sql.ErrNoRows):
		created = true
	case err != nil:
		return schema.AgentManifestV1{}, false, fmt.Errorf("store: put manifest: read existing: %w", err)
	default:
		createdAt = time.UnixMilli(prevCreated)
		if !updatedAt.After(time.UnixMilli(prevUpdated)) {
			updatedAt = time.UnixMilli(prevUpdated + 1)
		}
	}

	// The voice the write adds, against the row it replaces. A row that does
	// not decode grants nothing, so all of req's voice is added.
	var prev *schema.AgentManifestV1
	switch stored, err := agentManifestTx(ctx, tx, principalID); {
	case err == nil:
		prev = &stored
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
	default:
		return schema.AgentManifestV1{}, false, err
	}
	addsVoice := len(addedVoiceGrants(prev, req)) > 0

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agent_manifests
		 (principal_id, display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id) DO UPDATE SET
		   display_name = excluded.display_name, tier = excluded.tier,
		   capabilities = excluded.capabilities, channels = excluded.channels,
		   rate_limits = excluded.rate_limits, permissions = excluded.permissions,
		   admin = excluded.admin, updated_at = excluded.updated_at`,
		principalID, req.DisplayName, string(req.Tier), enc.caps, enc.channels, enc.limits, enc.perms, enc.admin,
		createdAt.UnixMilli(), updatedAt.UnixMilli()); err != nil {
		return schema.AgentManifestV1{}, false, fmt.Errorf("store: put manifest: %w", err)
	}
	action := "manifest_replaced"
	if created {
		action = "manifest_created"
	}
	if err := appendAuditEventTx(ctx, tx, actor, action, principalActor(principalID), "", now); err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	if prevPerms != enc.perms || prevAdmin != enc.admin {
		var channel int64
		if req.Admin != nil {
			channel = req.Admin.ApprovalChannelID
		}
		detail := fmt.Sprintf("permissions=%s->%s approval_channel=%d", prevPerms, enc.perms, channel)
		if err := appendAuditEventTx(ctx, tx, actor, AuditAdminGrantChanged, principalActor(principalID), detail, now); err != nil {
			return schema.AgentManifestV1{}, false, err
		}
		// A widened grant ends what stands on someone else's authority
		// (issue #2286, ADR-010 D1's precedent for the owner mark): the
		// credentials and hooks an operator issued to this agent. What
		// the agent's provisioning, the host or an owner made stays.
		if widens(decodePermissions(prevPerms), req.Permissions) {
			credIDs, hooks, err := revokeForeignIssuedAccessTx(ctx, tx, actor, principalID, "agent permissions widened", now, runs)
			if err != nil {
				return schema.AgentManifestV1{}, false, err
			}
			*revokedIDs = append(*revokedIDs, credIDs...)
			if creds := len(credIDs); creds+hooks > 0 {
				if err := appendAuditEventTx(ctx, tx, actor, AuditAgentAccessRevoked, principalActor(principalID),
					fmt.Sprintf("credentials=%d hooks=%d reason=permissions widened", creds, hooks), now); err != nil {
					return schema.AgentManifestV1{}, false, err
				}
			}
		}
		var err error
		switch had, has := prevPerms != "[]", enc.perms != "[]"; {
		case !had && has:
			err = appendAuditEventTx(ctx, tx, actor, AuditAIAdminCreated, principalActor(principalID), "", now)
		case had && !has:
			err = appendAuditEventTx(ctx, tx, actor, AuditAIAdminRevoked, principalActor(principalID), "", now)
		}
		if err != nil {
			return schema.AgentManifestV1{}, false, err
		}
	}

	// An added voice grant ends what stands on the authority of somebody who
	// could not hold it (issue #3241), after the wider rule above.
	if addsVoice {
		credIDs, hooks, err := revokeVoiceForeignAccessTx(ctx, tx, actor, principalID, req, now, runs)
		if err != nil {
			return schema.AgentManifestV1{}, false, err
		}
		*revokedIDs = append(*revokedIDs, credIDs...)
		if creds := len(credIDs); creds+hooks > 0 {
			if err := appendAuditEventTx(ctx, tx, actor, AuditAgentAccessRevoked, principalActor(principalID),
				fmt.Sprintf("credentials=%d hooks=%d reason=voice widened", creds, hooks), now); err != nil {
				return schema.AgentManifestV1{}, false, err
			}
		}
	}

	// A grant the write dropped leaves the record of suspended grants
	// (issue #3150); the write adds none above the ceiling.
	if err := reconcileAgentCeilingTx(ctx, tx, actor, principalID, now); err != nil {
		return schema.AgentManifestV1{}, false, err
	}

	return schema.AgentManifestV1{
		Schema:       schema.AgentManifestSchemaV1,
		PrincipalID:  principalID,
		DisplayName:  req.DisplayName,
		Tier:         req.Tier,
		Capabilities: emptyToNil(req.Capabilities),
		Channels:     emptyToNil(req.Channels),
		RateLimits:   emptyToNil(req.RateLimits),
		Permissions:  emptyToNil(req.Permissions),
		Admin:        req.Admin,
		CreatedAt:    schema.NewTimestamp(createdAt),
		UpdatedAt:    schema.NewTimestamp(updatedAt),
	}, created, nil
}

// decidersHoldManageMembersTx refuses, with *DeciderLacksManageMembersError,
// a channel with a member who may decide there (the rule of DecideApproval:
// a live, human, enabled, non-guest member with can_decide) but does not hold
// manage_members now. An owner always holds it (principalHolds).
func decidersHoldManageMembersTx(ctx context.Context, tx execer, channelID int64) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT m.principal_id FROM `+liveMembers+` m
		 JOIN principals p ON p.id = m.principal_id AND p.kind = 'human' AND p.disabled_at IS NULL AND NOT `+activeGuestSQL+`
		 WHERE m.channel_id = ? AND m.can_decide = 1 ORDER BY m.principal_id`, channelID)
	if err != nil {
		return fmt.Errorf("store: put manifest: list deciders: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: put manifest: scan decider: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("store: put manifest: list deciders: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: put manifest: list deciders: %w", err)
	}
	var lacking []DeciderRef
	for _, id := range ids {
		p, found, err := queryPrincipal(ctx, tx, id)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		ok, err := principalPermittedTx(ctx, tx, p, schema.PermManageMembers)
		if err != nil {
			return err
		}
		if !ok {
			lacking = append(lacking, DeciderRef{ID: id, Name: p.Name})
		}
	}
	if len(lacking) > 0 {
		return &DeciderLacksManageMembersError{ChannelID: channelID, Principals: lacking}
	}
	return nil
}

// AgentManifestByPrincipal returns the manifest of an agent principal. It
// returns ErrNotFound when none is stored, and an error wrapping
// ErrInvalidManifest when the stored row does not decode or fails Validate;
// an invalid row is never returned as a usable manifest.
func (s *Store) AgentManifestByPrincipal(ctx context.Context, principalID int64) (schema.AgentManifestV1, error) {
	return agentManifestTx(ctx, s.db, principalID)
}

// agentManifestTx is AgentManifestByPrincipal inside tx, so a transaction
// deciding a permission reads the manifest it decides by (issue #1326).
func agentManifestTx(ctx context.Context, tx execer, principalID int64) (schema.AgentManifestV1, error) {
	var (
		displayName, tier, capsJSON, channelsJSON, limitsJSON, permsJSON, adminJSON string
		createdAt, updatedAt                                                        int64
	)
	err := tx.QueryRowContext(ctx,
		`SELECT display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at
		 FROM agent_manifests WHERE principal_id = ?`, principalID,
	).Scan(&displayName, &tier, &capsJSON, &channelsJSON, &limitsJSON, &permsJSON, &adminJSON, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return schema.AgentManifestV1{}, fmt.Errorf("store: find manifest for principal %d: %w", principalID, ErrNotFound)
	}
	if err != nil {
		return schema.AgentManifestV1{}, fmt.Errorf("store: find manifest for principal %d: %w", principalID, err)
	}

	m := schema.AgentManifestV1{
		Schema:      schema.AgentManifestSchemaV1,
		PrincipalID: principalID,
		DisplayName: displayName,
		Tier:        schema.AgentTier(tier),
		CreatedAt:   schema.NewTimestamp(time.UnixMilli(createdAt)),
		UpdatedAt:   schema.NewTimestamp(time.UnixMilli(updatedAt)),
	}
	if err := unmarshalList(capsJSON, &m.Capabilities); err != nil {
		return schema.AgentManifestV1{}, invalidManifest(principalID, "capabilities", err)
	}
	if err := unmarshalList(channelsJSON, &m.Channels); err != nil {
		return schema.AgentManifestV1{}, invalidManifest(principalID, "channels", err)
	}
	if err := unmarshalList(limitsJSON, &m.RateLimits); err != nil {
		return schema.AgentManifestV1{}, invalidManifest(principalID, "rate_limits", err)
	}
	if err := unmarshalList(permsJSON, &m.Permissions); err != nil {
		return schema.AgentManifestV1{}, invalidManifest(principalID, "permissions", err)
	}
	if adminJSON != "" {
		var a schema.AgentAdminV1
		if err := unmarshalStrict(adminJSON, &a); err != nil {
			return schema.AgentManifestV1{}, invalidManifest(principalID, "admin", err)
		}
		m.Admin = &a
	}
	if err := m.Validate(); err != nil {
		return schema.AgentManifestV1{}, fmt.Errorf("store: manifest for principal %d: %w: %w", principalID, ErrInvalidManifest, err)
	}
	return m, nil
}

// grantsRead reports whether grants give channelID the read permission.
func grantsRead(grants []schema.ChannelGrant, channelID int64) bool {
	for _, g := range grants {
		if g.ChannelID != channelID {
			continue
		}
		for _, p := range g.Permissions {
			if p == schema.ChannelPermissionRead {
				return true
			}
		}
	}
	return false
}

// agentApprovalChannelTx is the approval channel the agent's manifest names
// (admin.approval_channel_id), 0 when it names none or does not validate.
func agentApprovalChannelTx(ctx context.Context, tx execer, agentID int64) (int64, error) {
	m, err := agentManifestTx(ctx, tx, agentID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return 0, nil
	case err != nil:
		return 0, err
	}
	if m.Admin == nil {
		return 0, nil
	}
	return m.Admin.ApprovalChannelID, nil
}

// agentStandingTx is the standing of a non-human actor in channelID (issue
// #1326, ai-administrators §3.2, §3.5.6): operator standing where it holds
// manage_channels (which only the admin door's context grants), never a
// manager's, and none at all in its own approval channel, whatever it holds.
// The channel that decides what the agent may do is the one it may not
// shape: that is wall 3 of §3.5.4, kept here so that no path, the door's
// dispatcher included, can seat a decider there.
func agentStandingTx(ctx context.Context, tx execer, actor Principal, channelID int64) (bool, error) {
	approvalChannel, err := agentApprovalChannelTx(ctx, tx, actor.ID)
	if err != nil {
		return false, err
	}
	if approvalChannel != 0 && approvalChannel == channelID {
		return false, nil
	}
	return principalPermittedTx(ctx, tx, actor, schema.PermManageChannels)
}

// actorIsHumanTx reports whether the audit actor ("principal:<id>") is, read
// inside tx, an enabled, visible human. Any other actor is not.
func actorIsHumanTx(ctx context.Context, tx execer, actor string) (bool, error) {
	idText, ok := strings.CutPrefix(actor, "principal:")
	if !ok {
		return false, nil
	}
	id, perr := strconv.ParseInt(idText, 10, 64)
	if perr != nil || id <= 0 {
		return false, nil //nolint:nilerr // a malformed actor is refused, not an error
	}
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	return p.Kind == PrincipalHuman && p.DisabledAt == nil && p.HiddenAt == nil && !p.guestTarget(), nil
}

// actorIsOwnerTx reports whether the audit actor ("principal:<id>") is,
// read inside tx, an enabled, visible human owner. Any other actor is not.
func actorIsOwnerTx(ctx context.Context, tx execer, actor string) (bool, error) {
	idText, ok := strings.CutPrefix(actor, "principal:")
	if !ok {
		return false, nil
	}
	// An actor that does not parse names nobody, so it is not an owner.
	id, perr := strconv.ParseInt(idText, 10, 64)
	if perr != nil || id <= 0 {
		return false, nil //nolint:nilerr // a malformed actor is refused, not an error
	}
	p, found, err := queryPrincipal(ctx, tx, id)
	if err != nil || !found {
		return false, err
	}
	return p.Kind == PrincipalHuman && p.DisabledAt == nil && p.HiddenAt == nil && !p.guestTarget() && p.IsOwner(), nil
}

func invalidManifest(principalID int64, column string, err error) error {
	return fmt.Errorf("store: manifest for principal %d: %w: decode %s: %w", principalID, ErrInvalidManifest, column, err)
}

// marshalList encodes a policy list, spelling an empty list "[]" rather than "null".
func marshalList[T any](list []T) (string, error) {
	if len(list) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// unmarshalList strictly decodes a stored policy list; unknown fields and
// trailing data are errors.
func unmarshalList[T any](text string, dst *[]T) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var list []T
	if err := dec.Decode(&list); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	*dst = emptyToNil(list)
	return nil
}

// unmarshalStrict strictly decodes one stored JSON object; unknown fields
// and trailing data are errors.
func unmarshalStrict[T any](text string, dst *T) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var v T
	if err := dec.Decode(&v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	*dst = v
	return nil
}

func emptyToNil[T any](list []T) []T {
	if len(list) == 0 {
		return nil
	}
	return list
}

// CountAgentsWithoutManifest returns how many agent principals have no
// manifest row. Such an agent is denied everything once enforcement applies.
func (s *Store) CountAgentsWithoutManifest(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM principals p
		 WHERE p.kind = 'agent' AND NOT EXISTS (SELECT 1 FROM agent_manifests m WHERE m.principal_id = p.id)`,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count agents without a manifest: %w", err)
	}
	return n, nil
}
