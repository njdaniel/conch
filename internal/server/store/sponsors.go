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

// Agent sponsors (Permissions V2 B5d, issue #3148; ADR-010 amendment of
// 2026-12-19, item 1; docs/design/permissions-v2/03-design.md §5.0 and §5.3
// item 1, 04-multi-community.md §5.3). Every agent has one human sponsor, the
// person accountable for it, stored in agent_sponsors in the community
// database. Being a sponsor gives no standing: nothing here is read to decide
// what the sponsor may do, only what the agent may.
//
// The rules, each enforced inside the transaction that needs it:
//   - Eligibility (D-B5-4): an enabled, visible, non-guest human operator of
//     this server (an owner is an operator). sponsorEligibleSQL is the one
//     spelling of it.
//   - Set at creation, on every path: createPrincipal writes the row in the
//     creating transaction, or refuses the agent (setCreatedAgentSponsorTx).
//   - Reassignment is an owner's alone (SetAgentSponsor), and a move
//     ends every credential and hook the agent had, whoever made them, and
//     the invite links it made (issue #3416).
//   - Sponsor lost: a disable, a hide or a demotion of the sponsor pauses
//     (disables) each of its enabled agents in the same transaction
//     (pauseAgentsOfLostSponsorTx), audited and noticed to every enabled
//     owner.
//   - At use: an agent whose sponsor is not eligible now holds nothing
//     (agentSponsorEligibleTx, read by withAgentGrantTx and
//     AgentManifestForAct), whether or not the pause ran.
//   - Enabling an agent needs an eligible sponsor, and one paused for its
//     sponsor is enabled only by an owner (EnablePrincipal).

var (
	// ErrSponsorNotEligible: the principal named, or the one a creation
	// path would name, may not sponsor an agent; or the agent being enabled
	// has no eligible sponsor (schema.ErrorCodeSponsorNotEligible, HTTP 409).
	// A principal that does not exist is refused with it too, so the answer
	// does not tell which ids exist. Nothing was written.
	ErrSponsorNotEligible = errors.New("store: the principal may not sponsor an agent")
	// ErrNotAnAgent: a sponsor write named a principal that is not an
	// agent. Only an agent has a sponsor.
	ErrNotAnAgent = errors.New("store: only an agent has a sponsor")
	// ErrSponsorPauseOwnerOnly: an enable of an agent paused because its
	// sponsor was lost, by an actor that is not an owner now. Only an owner
	// enables such an agent, after reassigning it if needed.
	ErrSponsorPauseOwnerOnly = errors.New("store: only an owner enables an agent paused for its sponsor")
	// ErrAgentMayNotAct: a write an agent made was refused inside its own
	// transaction (agentMayActTx), because the agent may not act now. Its
	// two causes, ErrAgentSponsorIneligible and ErrAgentDisabled, each match
	// it with errors.Is. Nothing was written.
	ErrAgentMayNotAct = errors.New("store: the agent may not act now")
	// ErrAgentSponsorIneligible: the agent's sponsor may not sponsor it now
	// (audited by the server as access_denied reason=sponsor_ceiling).
	ErrAgentSponsorIneligible = fmt.Errorf("%w: its sponsor may not sponsor it", ErrAgentMayNotAct)
	// ErrAgentDisabled: the agent was disabled (a pause among them) after
	// the server's gate let the request through.
	ErrAgentDisabled = fmt.Errorf("%w: it is disabled", ErrAgentMayNotAct)
)

// agentMayActTx is the at-use check inside the act's own transaction
// (ADR-010 amendment item 1, "read at use, in the act's transaction"; the
// security review of #3148, S1): when principalID is an agent, its sponsor
// must be eligible now and the agent itself enabled, or the write is
// refused with ErrAgentSponsorIneligible or ErrAgentDisabled. The server's
// gate (AgentManifestForAct) reads the same before the transaction; this
// closes the gap between that read and the write, so a request let through a
// moment before a sponsor's loss, or before the agent's own disable, stores
// nothing. A person, and an id with no principal (left to the caller or the
// foreign key), passes.
//
// It refuses an agent with no sponsor row only through the gate (see the
// body). It is called by every write transaction an agent's act reaches:
// channelPostingTx (channel-wide and scoped messages and replies, approval
// requests, uploads and their attaching, edits of its own message, run
// creation, intervention acknowledgements), and the reaction, own-removal,
// run-state, run-activity, session-create and heartbeat writes.
func agentMayActTx(ctx context.Context, tx execer, principalID int64) error {
	var kind string
	var disabled sql.NullInt64
	switch err := tx.QueryRowContext(ctx, "SELECT kind, disabled_at FROM principals WHERE id = ?", principalID).Scan(&kind, &disabled); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("store: read principal %d for an agent act: %w", principalID, err)
	}
	if kind != string(PrincipalAgent) {
		return nil
	}
	// The sponsor first: a sponsor's loss pauses (disables) its agents in
	// the same transaction, and the refusal then names the cause. An agent
	// with no sponsor row (made with no owner to sponsor it, rule 3) is not
	// refused here: it never passes the gate (AgentManifestForAct reads no
	// row as ineligible), and a row is never removed, so it cannot have
	// passed a gate that this transaction then contradicts. Every agent
	// that did pass has a row, and its sponsor is read again here.
	sponsor, _, found, err := agentSponsorTx(ctx, tx, principalID)
	if err != nil {
		return err
	}
	if found {
		ok, err := sponsorEligibleTx(ctx, tx, sponsor)
		if err != nil {
			return err
		}
		if !ok {
			return ErrAgentSponsorIneligible
		}
	}
	if disabled.Valid {
		return ErrAgentDisabled
	}
	return nil
}

// Causes of a sponsor loss, the cause= of an agent_paused_sponsor_lost row.
const (
	SponsorLostDisabled = "disabled"
	SponsorLostHidden   = "hidden"
	SponsorLostDemoted  = "demoted"
)

// agentSponsorsMigrationNumber is the schema version agentSponsorsMigration
// produces.
const agentSponsorsMigrationNumber = 82

// agentSponsorsMigration is migration 82 (issue #3148): the agent_sponsors
// table, the name an agent notice carries (schema.AccountNoticeV1.AgentName),
// and the backfill of every existing agent (backfillAgentSponsors).
//
// paused_at is set when the agent was disabled because its sponsor was lost,
// and cleared when it is enabled again: it is what lets EnablePrincipal hold
// such an agent for an owner. It is not a new state of the agent, which is
// disabled like any other; it records why.
var agentSponsorsMigration = []string{
	`CREATE TABLE agent_sponsors (
	agent_id   INTEGER PRIMARY KEY REFERENCES principals (id),
	sponsor_id INTEGER NOT NULL REFERENCES principals (id),
	set_by     TEXT    NOT NULL,
	set_at     INTEGER NOT NULL,
	paused_at  INTEGER,
	CHECK (agent_id <> sponsor_id)
)`,
	`CREATE INDEX agent_sponsors_sponsor ON agent_sponsors (sponsor_id)`,
	`ALTER TABLE account_notices ADD COLUMN agent_name TEXT NOT NULL DEFAULT ''`,
}

// sponsorEligibleSQL is the condition, over principals p, that p may sponsor
// an agent now (D-B5-4): an enabled, unhidden human operator (owners are
// operators) who is not and was not a guest. A converted guest is a member
// like any other. Constant SQL, never built from input.
const sponsorEligibleSQL = `p.kind = 'human' AND p.role = 'operator' AND p.disabled_at IS NULL AND p.hidden_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM guest_visits g WHERE g.principal_id = p.id AND g.state IN ('active', 'ended'))`

// sponsorEligibleTx reports whether principal id may sponsor an agent now,
// read inside tx. An id with no principal is not eligible.
func sponsorEligibleTx(ctx context.Context, tx execer, id int64) (bool, error) {
	var ok bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = ? AND `+sponsorEligibleSQL+`)`, id).Scan(&ok); err != nil {
		return false, fmt.Errorf("store: read sponsor eligibility: %w", err)
	}
	return ok, nil
}

// lowestEligibleOwnerTx is the host's and the backfill's fallback sponsor
// (04 §5.3): the lowest-id owner who may sponsor now. found is false when
// there is none.
func lowestEligibleOwnerTx(ctx context.Context, tx execer) (int64, bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx,
		`SELECT p.id FROM principals p WHERE p.owner = 1 AND `+sponsorEligibleSQL+` ORDER BY p.id LIMIT 1`).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: find the lowest-id owner: %w", err)
	}
	return id, true, nil
}

// LowestEligibleOwner is lowestEligibleOwnerTx read outside a transaction,
// for a host command that must refuse before it writes when no owner may
// sponsor (conchd agent fixture, issue #3153). The answer is advisory: the
// creating transaction checks the sponsor's eligibility again.
func (s *Store) LowestEligibleOwner(ctx context.Context) (id int64, found bool, err error) {
	return lowestEligibleOwnerTx(ctx, s.db)
}

// AgentSponsorEligible is agentSponsorEligibleTx read outside a
// transaction, for a host command deciding before it writes whether an
// agent's sponsor still may sponsor it (conchd agent fixture --replace,
// issue #3153). An agent with no sponsor row answers false.
func (s *Store) AgentSponsorEligible(ctx context.Context, agentID int64) (bool, error) {
	return agentSponsorEligibleTx(ctx, s.db, agentID)
}

// agentSponsorEligibleTx reports whether agentID's sponsor may sponsor it
// now, read inside tx: the at-use check (ADR-010 amendment item 1,
// "Eligibility is read at use"). An agent with no sponsor row answers false,
// fail closed: the store never makes one, but nothing here assumes so.
func agentSponsorEligibleTx(ctx context.Context, tx execer, agentID int64) (bool, error) {
	var ok bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM agent_sponsors s JOIN principals p ON p.id = s.sponsor_id
		                WHERE s.agent_id = ? AND `+sponsorEligibleSQL+`)`, agentID).Scan(&ok); err != nil {
		return false, fmt.Errorf("store: read agent sponsor eligibility: %w", err)
	}
	return ok, nil
}

// agentSponsorTx reads agentID's sponsor and whether the agent was paused
// for its sponsor. found is false when the agent has no row.
func agentSponsorTx(ctx context.Context, tx execer, agentID int64) (sponsorID int64, paused, found bool, err error) {
	var pausedAt sql.NullInt64
	err = tx.QueryRowContext(ctx,
		"SELECT sponsor_id, paused_at FROM agent_sponsors WHERE agent_id = ?", agentID).Scan(&sponsorID, &pausedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, false, nil
	case err != nil:
		return 0, false, false, fmt.Errorf("store: read agent sponsor: %w", err)
	}
	return sponsorID, pausedAt.Valid, true, nil
}

// AgentSponsor returns agentID's sponsor. found is false for a principal with
// no sponsor row: a person, or an agent of a server that had no owner when
// it was backfilled.
func (s *Store) AgentSponsor(ctx context.Context, agentID int64) (sponsorID int64, found bool, err error) {
	sponsorID, _, found, err = agentSponsorTx(ctx, s.db, agentID)
	return sponsorID, found, err
}

// setCreatedAgentSponsorTx gives agentID, created in tx by actor, its sponsor
// (rule 3 of #3148), or refuses the creation with ErrSponsorNotEligible:
//   - requested > 0, the host's --sponsor, names the sponsor, who must be
//     eligible. Only the host (actor "system") may name one;
//   - a principal actor sponsors what it creates, and must be eligible: an
//     agent creating an agent is refused (no re-delegation, amendment
//     item 3), and so is a person who may not sponsor;
//   - the host ("system", also every create under --auth=off, where no
//     caller is known) and the unaudited seeding path ("", CreatePrincipal,
//     which no route and no host command reaches: TestCreatesAreAudited)
//     take the lowest-id eligible owner, and with none write no row. Such an
//     agent is refused at use, as every agent with no sponsor row is
//     (agentSponsorEligibleTx), until an owner exists and reassigns it, so
//     creating it grants nothing the rule would not.
//
// It writes agent_sponsor_set beside principal_created when it writes a
// row, except on the seeding path, which writes no audit row.
func setCreatedAgentSponsorTx(ctx context.Context, tx execer, actor string, agentID, requested int64, now time.Time) error {
	var sponsor int64
	switch id, isPrincipal := principalOfActor(actor); {
	case requested > 0:
		if actor != systemActor {
			return fmt.Errorf("store: create agent: only the host names a sponsor: %w", ErrSponsorNotEligible)
		}
		sponsor = requested
	case isPrincipal:
		sponsor = id
	case actor == systemActor || actor == "":
		owner, found, err := lowestEligibleOwnerTx(ctx, tx)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		sponsor = owner
	default:
		return fmt.Errorf("store: create agent: actor %q may not sponsor it: %w", actor, ErrSponsorNotEligible)
	}
	ok, err := sponsorEligibleTx(ctx, tx, sponsor)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("store: create agent: %w", ErrSponsorNotEligible)
	}
	setBy := actor
	if setBy == "" {
		setBy = systemActor
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO agent_sponsors (agent_id, sponsor_id, set_by, set_at) VALUES (?, ?, ?, ?)",
		agentID, sponsor, setBy, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: set agent sponsor: %w", err)
	}
	if actor == "" {
		return nil
	}
	return appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentSponsorSet, principalActor(agentID),
		"sponsor="+principalActor(sponsor), now)
}

// SetAgentSponsor moves agent agentID to sponsor sponsorID (PUT
// /v1/principals/{id}/sponsor; rule 5 of #3148). Only an owner may: actorID's
// owner mark is read again inside the write transaction, so an owner demoted
// since the route guard is refused with ErrNotOwner. Actor 0 with actor
// "system" is the host or a server run with --auth off, which act as the
// other owner routes let them. The target must be a visible agent
// (ErrPrincipalNotFound, ErrNotAnAgent) and the sponsor eligible now
// (ErrSponsorNotEligible, also for an id with no principal).
//
// A move to the sponsor the agent has already writes nothing. Otherwise the
// row is written and agent_sponsor_reassigned audited, from and to, and every
// live credential and hook of the agent is revoked and every link it made
// closed (revokeMovedAgentAccessTx), except when the agent had no sponsor: naming its first moves it from nobody,
// and an agent from before sponsors keeps the access it was run with. A paused
// agent stays paused: reassigning lets an owner enable it, and does not. The
// answer is the agent's admin record as it now is.
func (s *Store) SetAgentSponsor(ctx context.Context, actor string, actorID, agentID, sponsorID int64) (schema.PrincipalAdminV1, error) {
	adm, _, err := s.SetAgentSponsorRevoking(ctx, actor, actorID, agentID, sponsorID)
	return adm, err
}

// SetAgentSponsorRevoking is SetAgentSponsor that also returns the ids of the
// credentials the move revoked (issue #3416), for the caller to drop their
// open sockets.
func (s *Store) SetAgentSponsorRevoking(ctx context.Context, actor string, actorID, agentID, sponsorID int64) (schema.PrincipalAdminV1, []int64, error) {
	var runs []EndedRun
	var revokedIDs []int64
	var out schema.PrincipalAdminV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		runs, revokedIDs = nil, nil
		switch {
		case actorID != 0:
			owner, err := actorIsOwnerTx(ctx, tx, principalActor(actorID))
			if err != nil {
				return err
			}
			if !owner {
				return ErrNotOwner
			}
		case actor != systemActor:
			return ErrNotOwner
		}
		target, found, err := queryPrincipal(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if !found || target.HiddenAt != nil {
			return ErrPrincipalNotFound
		}
		if target.Kind != PrincipalAgent {
			return ErrNotAnAgent
		}
		ok, err := sponsorEligibleTx(ctx, tx, sponsorID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrSponsorNotEligible
		}
		now := credentialNow().Truncate(time.Millisecond)
		prev, _, had, err := agentSponsorTx(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if !had || prev != sponsorID {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO agent_sponsors (agent_id, sponsor_id, set_by, set_at) VALUES (?, ?, ?, ?)
				 ON CONFLICT (agent_id) DO UPDATE SET sponsor_id = excluded.sponsor_id, set_by = excluded.set_by, set_at = excluded.set_at`,
				agentID, sponsorID, actor, now.UnixMilli()); err != nil {
				return fmt.Errorf("store: reassign agent sponsor: %w", err)
			}
			from := "none"
			if had {
				from = principalActor(prev)
			}
			if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentSponsorReassigned, principalActor(agentID),
				"from="+from+" to="+principalActor(sponsorID), now); err != nil {
				return err
			}
			// Whoever ran the agent for the sponsor it leaves is cut off
			// (issue #3416). A first sponsor takes it from nobody.
			if had {
				if revokedIDs, err = revokeMovedAgentAccessTx(ctx, tx, actor, agentID, now, &runs); err != nil {
					return err
				}
			}
			// The agent's grants are held to the new sponsor's ceiling
			// from this transaction on (issue #3150).
			if err := reconcileAgentCeilingTx(ctx, tx, actor, agentID, now); err != nil {
				return err
			}
			// A reassignment voids the agent's open scope requests: each
			// was raised under the sponsor it replaced (issue #3151).
			if err := voidAgentScopeRequestsTx(ctx, tx, actor, agentID, schema.AgentScopeVoidSponsorChanged, now); err != nil {
				return err
			}
		}
		out, err = principalAdminTx(ctx, tx, agentID, now)
		return err
	})
	if err != nil {
		return schema.PrincipalAdminV1{}, nil, err
	}
	s.announceRunsEnded(runs)
	return out, revokedIDs, nil
}

// sponsorMovedReason is the reason= of the rows a move writes for the access
// it ended.
const sponsorMovedReason = "sponsor changed"

// InviteCloseSponsorChanged is the reason= of the invite_closed row of a link
// an agent made, closed because the agent was moved to another sponsor (issue
// #3416).
const InviteCloseSponsorChanged = "sponsor_changed"

// revokeMovedAgentAccessTx revokes every live credential and hook of agent
// agentID, just moved to another sponsor in tx (issue #3416). From this
// transaction on the agent is held to the new sponsor's ceiling, so whoever
// still held one could read and post through it what only the new sponsor may.
//
// It asks nothing of who made them, unlike revokeForeignIssuedAccessTx:
// issued_by says who made a credential, not who holds it. An owner (or the
// host) commonly makes one for the sponsor, who runs the agent with it, and
// that owner may be the very person the agent is moved to. So the rule is the
// one a person can check: after a move, only what was made since works.
//
// Each is audited credential_revoked or hook_revoked, and one
// agent_access_revoked row counts them. A paused agent has no live credential
// left, only the hooks a disable leaves in place, so nothing is revoked or
// audited twice.
//
// The invite links the agent made close too, as a disable closes them, each
// audited invite_closed: a link lets people in for as long as its maker may
// invite, which is now judged by the new sponsor's ceiling, and whoever ran
// the agent may still hold one.
//
// It returns the ids of the credentials it revoked; the runs their sessions
// failed are added to ended.
func revokeMovedAgentAccessTx(ctx context.Context, tx execer, actor string, agentID int64, now time.Time, ended *[]EndedRun) ([]int64, error) {
	credIDs, err := revokeCredentialsWhereTx(ctx, tx, actor, agentID, 0, "", sponsorMovedReason, SessionEndedByRevocation, now, ended)
	if err != nil {
		return nil, err
	}
	hooks, err := revokePrincipalHooksTx(ctx, tx, actor, agentID, sponsorMovedReason, now)
	if err != nil {
		return nil, err
	}
	if err := closeCreatorInvitesTx(ctx, tx, actor, agentID, selectEveryInvite, InviteCloseSponsorChanged, now); err != nil {
		return nil, err
	}
	if len(credIDs)+hooks == 0 {
		return nil, nil
	}
	return credIDs, appendAuditEventTx(ctx, tx, actor, AuditAgentAccessRevoked, principalActor(agentID),
		fmt.Sprintf("credentials=%d hooks=%d reason=%s", len(credIDs), hooks, sponsorMovedReason), now)
}

// pauseAgentsOfLostSponsorTx pauses the agents of sponsorID if, after the
// change the caller has just written in tx, sponsorID may no longer sponsor
// (rule 6 of #3148). Each of its enabled agents is disabled as any disable
// does it (disablePrincipalTx: credentials revoked, sessions ended, an AI
// administrator's grant cleared), marked paused, audited
// agent_paused_sponsor_lost with the sponsor and the cause, and every enabled
// owner gets an agent_paused_sponsor_lost notice naming the agent. The paused
// agents' ids are added to paused, for the caller to close their sockets and
// voice after the commit. A sponsor still eligible pauses nothing.
func pauseAgentsOfLostSponsorTx(ctx context.Context, tx execer, actor string, sponsorID int64, cause string, now time.Time, runs *[]EndedRun, paused *[]int64) error {
	ok, err := sponsorEligibleTx(ctx, tx, sponsorID)
	if err != nil || ok {
		return err
	}
	type agent struct {
		id   int64
		name string
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT a.id, a.name FROM agent_sponsors s JOIN principals a ON a.id = s.agent_id
		 WHERE s.sponsor_id = ? AND a.disabled_at IS NULL ORDER BY a.id`, sponsorID)
	if err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	var agents []agent
	for rows.Next() {
		var a agent
		if err := rows.Scan(&a.id, &a.name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: list sponsored agents: %w", err)
		}
		agents = append(agents, a)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	for _, a := range agents {
		changed, err := disablePrincipalTx(ctx, tx, actor, a.id, now, runs, false)
		if err != nil {
			return fmt.Errorf("store: pause agent %d: %w", a.id, err)
		}
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE agent_sponsors SET paused_at = ? WHERE agent_id = ?", now.UnixMilli(), a.id); err != nil {
			return fmt.Errorf("store: mark agent %d paused: %w", a.id, err)
		}
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentPausedSponsorLost, principalActor(a.id),
			"sponsor="+principalActor(sponsorID)+" cause="+cause, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO account_notices (principal_id, kind, by_name, at, agent_name)
			 SELECT p.id, ?, '', ?, ? FROM principals p WHERE p.owner = 1 AND `+sponsorEligibleSQL,
			string(schema.AccountNoticeKindAgentPausedSponsorLost), now.UnixMilli(), a.name); err != nil {
			return fmt.Errorf("store: notify owners of paused agent %d: %w", a.id, err)
		}
		*paused = append(*paused, a.id)
	}
	return nil
}

// OnAgentsPaused sets the function the store calls, after the commit and
// never inside a transaction, with the agents a sponsor loss paused, so the
// server closes their sockets and removes them from voice as it does after
// any disable. There is one such function, as for OnRunsEnded.
func (s *Store) OnAgentsPaused(fn func([]int64)) { s.agentsPaused = fn }

// announceAgentsPaused tells the OnAgentsPaused function about ids, if any.
func (s *Store) announceAgentsPaused(ids []int64) {
	if len(ids) > 0 && s.agentsPaused != nil {
		s.agentsPaused(ids)
	}
}

// enableAgentSponsorTx is EnablePrincipal's sponsor rule for agent agentID
// (rule 8 of #3148, amendment item 1): an agent paused for its sponsor is
// enabled only by an owner (or the host), and no agent is enabled while its
// sponsor is not eligible, by anyone: an owner reassigns it first. On
// success the pause mark is cleared, in the enabling transaction.
func enableAgentSponsorTx(ctx context.Context, tx execer, actor string, agentID int64) error {
	_, paused, _, err := agentSponsorTx(ctx, tx, agentID)
	if err != nil {
		return err
	}
	if paused && actor != systemActor {
		owner, err := actorIsOwnerTx(ctx, tx, actor)
		if err != nil {
			return err
		}
		if !owner {
			return ErrSponsorPauseOwnerOnly
		}
	}
	ok, err := agentSponsorEligibleTx(ctx, tx, agentID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrSponsorNotEligible
	}
	if _, err := tx.ExecContext(ctx, "UPDATE agent_sponsors SET paused_at = NULL WHERE agent_id = ?", agentID); err != nil {
		return fmt.Errorf("store: clear agent pause: %w", err)
	}
	return nil
}

// AgentManifestForAct is AgentManifestByPrincipal for an act of the agent:
// it reads the manifest and whether the agent's sponsor is eligible now in
// one snapshot. The manifest's own errors are AgentManifestByPrincipal's
// and come first, so an id with no manifest is still told no_manifest. With
// a manifest, the server's agent gate refuses the act, audited
// sponsor_ceiling, when sponsorEligible is false, whatever the manifest
// grants: m is then empty with a nil error.
//
// m is the manifest the agent may use now: every grant its sponsor's ceiling
// suspends is removed (issue #3150, AgentManifestForActCeiling), read in the
// same snapshot.
func (s *Store) AgentManifestForAct(ctx context.Context, principalID int64) (m schema.AgentManifestV1, sponsorEligible bool, err error) {
	m, _, sponsorEligible, err = s.AgentManifestForActCeiling(ctx, principalID)
	return m, sponsorEligible, err
}

// backfillAgentSponsors is migration 82's Go step (rule 4 of #3148; 03 §9
// row B5, 04 §5.3). Each existing agent gets as sponsor the last human writer
// of its manifest, the actor of its latest manifest_created or
// manifest_replaced row, if that principal may sponsor now; an AI
// administrator (a manifest holding Permissions or an Admin block), an agent
// whose manifest only the host wrote, one with no manifest and one whose
// writer may not sponsor now get the lowest-id eligible owner instead. One
// agent_sponsors_backfilled row lists the pairs, and none is written on a
// server with no agent.
//
// Nothing else changes: no grant is added or taken, no agent is paused. A
// server with no eligible owner leaves the agents it cannot sponsor without a
// row, listed as "none"; each is refused at use until an owner reassigns it
// (SetAgentSponsor writes the row).
func backfillAgentSponsors(ctx context.Context, tx *sql.Tx) error {
	type agent struct {
		id       int64
		aiAdmin  bool
		lastBy   string
		sponsor  int64
		resolved bool
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT a.id,
		        COALESCE((SELECT m.permissions <> '[]' OR m.admin <> '' FROM agent_manifests m WHERE m.principal_id = a.id), 0),
		        COALESCE((SELECT e.actor FROM audit_events e
		                  WHERE e.subject = 'principal:' || a.id AND e.action IN ('manifest_created', 'manifest_replaced')
		                  ORDER BY e.id DESC LIMIT 1), '')
		 FROM principals a WHERE a.kind = 'agent' ORDER BY a.id`)
	if err != nil {
		return fmt.Errorf("store: backfill sponsors: list agents: %w", err)
	}
	var agents []agent
	for rows.Next() {
		var a agent
		if err := rows.Scan(&a.id, &a.aiAdmin, &a.lastBy); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: backfill sponsors: %w", err)
		}
		agents = append(agents, a)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: backfill sponsors: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: backfill sponsors: %w", err)
	}
	if len(agents) == 0 {
		return nil
	}
	owner, haveOwner, err := lowestEligibleOwnerTx(ctx, tx)
	if err != nil {
		return err
	}
	now := time.Now().Truncate(time.Millisecond)
	pairs := make([]string, 0, len(agents))
	for _, a := range agents {
		if id, ok := principalOfActor(a.lastBy); ok && !a.aiAdmin && id != a.id {
			eligible, err := sponsorEligibleTx(ctx, tx, id)
			if err != nil {
				return err
			}
			if eligible {
				a.sponsor, a.resolved = id, true
			}
		}
		if !a.resolved && haveOwner && owner != a.id {
			a.sponsor, a.resolved = owner, true
		}
		if !a.resolved {
			pairs = append(pairs, principalActor(a.id)+"=none")
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO agent_sponsors (agent_id, sponsor_id, set_by, set_at) VALUES (?, ?, ?, ?)",
			a.id, a.sponsor, migrationActor, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: backfill sponsor of agent %d: %w", a.id, err)
		}
		pairs = append(pairs, principalActor(a.id)+"="+principalActor(a.sponsor))
	}
	return appendAuditEventTx(ctx, tx, migrationActor, schema.AuditActionAgentSponsorsBackfilled, "server",
		"sponsors="+strings.Join(pairs, ","), now)
}
