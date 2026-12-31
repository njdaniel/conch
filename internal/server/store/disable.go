package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// ErrLastOperator is returned when an action would leave the instance with no
// owner able to sign in: disabling, revoking the credentials of, demoting, or
// clearing the mark of the only enabled owner that can still sign in (issue
// #788, docs/design/delegated-administration.md §5.5). Without this guard the
// instance could only be recovered on the host.
var ErrLastOperator = errors.New("store: this would leave no owner able to sign in")

// liveOperatorCredentialsTx counts the ways an owner could still sign
// in: the live credentials held by enabled owners, leaving out one
// principal's and one credential (pass 0 to leave nothing out), and the
// enabled, unhidden human owners who hold both factors, a password and a
// confirmed TOTP, and so can sign in with them (issue #709), leaving out
// factorsExceptPrincipalID's. Live includes current (currentAuthSQL, issue
// #707): a credential from an old authentication generation signs nobody
// in. It is what the lock-out guards ask: "if this principal, or this
// credential, went away, could an owner still sign in?" A caller that
// ends a principal (a disable or role/mark removal) leaves its factors out;
// one that ends only credentials (a revoke, a sign-out everywhere) keeps
// them, since a password and a code still sign that owner in afterwards.
//
// Where password-only is allowed (the flag StartMode recorded, read in the
// same transaction) a password alone signs an owner in (ADR-011 item 2.1,
// ADR-012 item 3), so an owner with a password counts, with or without a
// confirmed TOTP: the guard counts what the server really allows. Otherwise
// it is as it always was, and either way an owner with no password, holding
// only a setup credential, is not counted.
func liveOperatorCredentialsTx(ctx context.Context, tx execer, exceptPrincipalID, exceptCredentialID, factorsExceptPrincipalID int64, now time.Time) (int, error) {
	passwordOnly, err := storedPasswordOnlyTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	var n int
	err = tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM credentials c JOIN principals p ON p.id = c.principal_id
		         WHERE p.role = 'operator' AND p.owner = 1 AND p.disabled_at IS NULL
		           AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > ?)
		           AND `+currentAuthSQL+`
		           AND p.id <> ? AND c.id <> ?)
		      + (SELECT COUNT(*) FROM principals p
		         WHERE p.role = 'operator' AND p.owner = 1 AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL
		           AND p.id <> ?
		           AND EXISTS (SELECT 1 FROM passwords pw WHERE pw.principal_id = p.id)
		           AND (? OR EXISTS (SELECT 1 FROM totp t WHERE t.principal_id = p.id AND t.secret IS NOT NULL AND t.enrolled_at IS NOT NULL)))`,
		now.UnixMilli(), exceptPrincipalID, exceptCredentialID, factorsExceptPrincipalID, passwordOnly,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count live operator credentials: %w", err)
	}
	return n, nil
}

// revokePrincipalCredentialsTx revokes every unrevoked credential of
// principalID, writing one credential_revoked event each with the given
// reason, and returns how many it revoked. Expired credentials are revoked
// too: an expired-but-unrevoked row would resolve again if the clock were set
// back, and "enable revives nothing" must hold regardless. Each credential's
// sessions end with it (issue #265), with the given session cause. The caller
// must hold the write lock (withImmediateTx) so the set it reads is the set it
// revokes.
func revokePrincipalCredentialsTx(ctx context.Context, tx execer, actor string, principalID int64, reason, sessionCause string, now time.Time, ended *[]EndedRun) (int, error) {
	return revokeCredentialsExceptTx(ctx, tx, actor, principalID, 0, reason, sessionCause, now, ended)
}

// revokeCredentialsExceptTx is revokePrincipalCredentialsTx leaving out one
// credential, except (0 leaves out none): a password change or an
// operator's recovery revokes every credential but the one the request came
// with (issue #708).
func revokeCredentialsExceptTx(ctx context.Context, tx execer, actor string, principalID, except int64, reason, sessionCause string, now time.Time, ended *[]EndedRun) (int, error) {
	ids, err := revokeCredentialsWhereTx(ctx, tx, actor, principalID, except, "", reason, sessionCause, now, ended)
	return len(ids), err
}

// revokeCredentialsWhereTx is revokeCredentialsExceptTx narrowed by where, an
// SQL condition over the credentials table made of constants and row ids
// (never built from input), or "" for no narrowing. The one such condition
// today is revokeForeignIssuedAccessTx's (issues #2286 and #3415). It returns
// the ids it revoked, so a caller can drop their open sockets.
func revokeCredentialsWhereTx(ctx context.Context, tx execer, actor string, principalID, except int64, where, reason, sessionCause string, now time.Time, ended *[]EndedRun) ([]int64, error) {
	if where != "" {
		where = " AND (" + where + ")"
	}
	type live struct {
		id    int64
		label string
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, label FROM credentials
		 WHERE principal_id = ? AND revoked_at IS NULL AND id <> ?`+where+` ORDER BY id`,
		principalID, except)
	if err != nil {
		return nil, fmt.Errorf("store: list live credentials: %w", err)
	}
	var found []live
	for rows.Next() {
		var c live
		if err := rows.Scan(&c.id, &c.label); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: scan credential: %w", err)
		}
		found = append(found, c)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: list live credentials: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list live credentials: %w", err)
	}
	for _, c := range found {
		res, err := tx.ExecContext(ctx,
			"UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), c.id)
		if err != nil {
			return nil, fmt.Errorf("store: revoke credential %d: %w", c.id, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, fmt.Errorf("store: revoke credential %d: %w", c.id, err)
		} else if n != 1 {
			return nil, fmt.Errorf("store: revoke credential %d: affected %d rows", c.id, n)
		}
		if err := appendAuditEventTx(ctx, tx, actor, "credential_revoked", principalActor(principalID),
			credentialDetail(c.id, c.label)+" reason="+reason, now); err != nil {
			return nil, err
		}
		if err := endCredentialNotificationsTx(ctx, tx, actor, c.id, now); err != nil {
			return nil, err
		}
		if err := endCredentialSessionsTx(ctx, tx, actor, c.id, sessionCause, now, ended); err != nil {
			return nil, err
		}
	}
	ids := make([]int64, 0, len(found))
	for _, c := range found {
		ids = append(ids, c.id)
	}
	return ids, nil
}

// principalState reads role, owner and disabled_at of principalID inside tx.
func principalState(ctx context.Context, tx execer, principalID int64) (role Role, owner, disabled bool, err error) {
	var (
		r          string
		disabledAt sql.NullInt64
	)
	switch err := tx.QueryRowContext(ctx, "SELECT role, owner, disabled_at FROM principals WHERE id = ?", principalID).Scan(&r, &owner, &disabledAt); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, false, ErrPrincipalNotFound
	case err != nil:
		return "", false, false, fmt.Errorf("store: find principal: %w", err)
	}
	return Role(r), owner, disabledAt.Valid, nil
}

// DisablePrincipal switches principalID off in one transaction: it sets
// disabled_at, revokes every live credential, closes every open invite the
// principal made or stands behind (closeInvitesBehindTx) and every open
// sign-in link for or by it, and appends principal_disabled plus one
// credential_revoked per credential, one invite_closed
// (reason=creator_disabled) per invite and one sign_in_link_closed per link
// (all attributed to actor, none containing token material). It also moves the
// authentication generation on (bumpAuthGenerationTx, audited
// auth_generation_bumped), which ends the principal's pending logins and
// recent-password proofs. A disabled principal cannot authenticate and cannot
// be issued credentials.
//
// It is idempotent: disabling an already-disabled principal changes nothing,
// writes no audit event, and reports changed == false. It returns
// ErrPrincipalNotFound for an unknown id and ErrLastOperator, writing
// nothing, if the target is the only enabled operator. The guard runs inside
// the same BEGIN IMMEDIATE transaction as the update, so two concurrent
// disables of the last two operators serialize and exactly one succeeds.
//
// Disabling an agent's sponsor pauses each of its agents in the same
// transaction (issue #3148, pauseAgentsOfLostSponsorTx); the paused agents
// are announced to OnAgentsPaused after the commit.
func (s *Store) DisablePrincipal(ctx context.Context, actor string, principalID int64, forbidOwner ...bool) (changed bool, err error) {
	var runs []EndedRun
	var guests []EndedGuest
	var paused []int64
	var moved []RoomOwnerChange
	err = s.withPrivateCallTx(ctx, func(tx execer) error {
		runs, guests, paused, moved = nil, nil, nil, nil
		// The route guard asked manage_members; ask again under the write
		// lock, so a permission removed since is seen (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		forbid, err := forbidOwnerTx(ctx, tx, actor, len(forbidOwner) > 0 && forbidOwner[0])
		if err != nil {
			return err
		}
		now := credentialNow().Truncate(time.Millisecond)
		if changed, err = disablePrincipalTx(ctx, tx, actor, principalID, now, &runs, forbid); err != nil {
			return err
		}
		if changed {
			if err := pauseAgentsOfLostSponsorTx(ctx, tx, actor, principalID, SponsorLostDisabled, now, &runs, &paused); err != nil {
				return err
			}
			// A disabled person owns no temporary room (issue #3237).
			if err := s.settleRoomOwnersTx(ctx, tx, &moved, now, principalID); err != nil {
				return err
			}
		}
		// Disabling a guest ends its visit for good (issue #705): enabling
		// it later revives nothing.
		return endIfGuestTx(ctx, tx, actor, principalID, schema.GuestEndOperator, now, &runs, &guests)
	})
	if err != nil {
		return false, err
	}
	s.announceRunsEnded(runs)
	s.announceGuestsEnded(guests)
	s.announceAgentsPaused(paused)
	s.announceRoomOwners(moved)
	return changed, nil
}

// disablePrincipalTx is DisablePrincipal inside the caller's IMMEDIATE
// transaction: hiding a principal (issue #445) disables it this way first, in
// its own transaction. The runs its ended sessions failed are added to runs,
// for the caller to announce after the commit.
func disablePrincipalTx(ctx context.Context, tx execer, actor string, principalID int64, now time.Time, runs *[]EndedRun, forbidOwner bool) (bool, error) {
	role, owner, disabled, err := principalState(ctx, tx, principalID)
	if err != nil {
		return false, err
	}
	if err := ownerProtectedTx(ctx, tx, principalID, forbidOwner); err != nil {
		return false, err
	}
	if disabled {
		return false, nil
	}
	if role == RoleOperator && owner {
		// Another enabled owner is not enough: it must also be able to sign in,
		// or nobody could sign in to undo this.
		others, err := liveOperatorCredentialsTx(ctx, tx, principalID, 0, principalID, now)
		if err != nil {
			return false, err
		}
		if others == 0 {
			return false, ErrLastOperator
		}
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE principals SET disabled_at = ? WHERE id = ? AND disabled_at IS NULL", now.UnixMilli(), principalID)
	if err != nil {
		return false, fmt.Errorf("store: disable principal: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("store: disable principal: %w", err)
	} else if n != 1 {
		return false, nil
	}
	if err := invalidateRecoveryCodesTx(ctx, tx, principalID); err != nil {
		return false, err
	}
	if err := revokeHeldPrivateCall(ctx, tx, principalID, 0, 0, now); err != nil {
		return false, err
	}
	if err := appendAuditEventTx(ctx, tx, actor, "principal_disabled", principalActor(principalID), "", now); err != nil {
		return false, err
	}
	// A pause, or any disable, of an agent voids its open scope requests
	// (issue #3151; ADR-010 amendment item 4 (e)). A person has none.
	if err := voidAgentScopeRequestsTx(ctx, tx, actor, principalID, schema.AgentScopeVoidPaused, now); err != nil {
		return false, err
	}
	// Disabling an AI administrator revokes it (issue #1326,
	// ai-administrators §3.1, §4.5): its grant is cleared here, so enabling
	// the agent again gives it nothing back, and only an owner can grant
	// it again. The trail records the change and the revocation beside the
	// disable. Hiding disables first, so it revokes too.
	var prevPerms, prevAdmin string
	switch err := tx.QueryRowContext(ctx,
		"SELECT permissions, admin FROM agent_manifests WHERE principal_id = ?", principalID).Scan(&prevPerms, &prevAdmin); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("store: disable principal: read grant: %w", err)
	case prevPerms != "[]" || prevAdmin != "":
		if _, err := tx.ExecContext(ctx,
			"UPDATE agent_manifests SET permissions = '[]', admin = '' WHERE principal_id = ?", principalID); err != nil {
			return false, fmt.Errorf("store: disable principal: clear grant: %w", err)
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditAdminGrantChanged, principalActor(principalID),
			fmt.Sprintf("permissions=%s->[] approval_channel=0 reason=disabled", prevPerms), now); err != nil {
			return false, err
		}
		if prevPerms != "[]" {
			if err := appendAuditEventTx(ctx, tx, actor, AuditAIAdminRevoked, principalActor(principalID), "reason=disabled", now); err != nil {
				return false, err
			}
		}
	}
	// Every session of the principal ends first, whatever credential it
	// was made with, so each is recorded as ended by the disabling and not
	// by the revocations that follow (issue #265).
	if err := endPrincipalSessionsTx(ctx, tx, actor, principalID, SessionEndedPrincipalDisabled, now, runs); err != nil {
		return false, err
	}
	if _, err := revokePrincipalCredentialsTx(ctx, tx, actor, principalID, "principal disabled", SessionEndedPrincipalDisabled, now, runs); err != nil {
		return false, err
	}
	// Redemption already refuses a disabled maker's invites; closing them
	// makes the invite list say so too (issue #438), and enabling the
	// principal again does not revive them.
	if err := closeCreatorInvitesTx(ctx, tx, actor, principalID, selectEveryInvite, InviteCloseCreatorDisabled, now); err != nil {
		return false, err
	}
	// Those somebody else made with a credential of theirs close too (issue
	// #3556): redemption asks about the maker alone and would still take them.
	if _, err := closeInvitesBehindTx(ctx, tx, actor, principalID, InviteCloseCreatorDisabled, now); err != nil {
		return false, err
	}
	// Likewise the sign-in links for them or made by them (issue #493).
	if err := closeSignInLinksTx(ctx, tx, actor, principalID, now); err != nil {
		return false, err
	}
	// And whatever else was issued under their present authentication
	// (issue #708): pending logins and recent-password proofs. Last, so the
	// links above are closed for the disable, not for the bump.
	if _, err := bumpAuthGenerationTx(ctx, tx, actor, principalID, "principal_disabled", now); err != nil {
		return false, err
	}
	return true, nil
}

// EnablePrincipal clears disabled_at and appends principal_enabled. It revives
// no credential: the ones revoked by DisablePrincipal stay revoked and new
// ones must be issued. A hidden principal is unhidden too (issue #445):
// hidden_at is cleared and principal_unhidden appended, but its old name and
// its memberships are not restored. Idempotent: enabling an enabled principal
// writes nothing and reports changed == false. It returns
// ErrPrincipalNotFound for an unknown id.
//
// An agent is enabled only while its sponsor is eligible, by anyone
// (ErrSponsorNotEligible: an owner reassigns it first), and one paused for
// its sponsor only by an owner (ErrSponsorPauseOwnerOnly); issue #3148,
// enableAgentSponsorTx. Enabling the sponsor itself enables none of its
// agents.
func (s *Store) EnablePrincipal(ctx context.Context, actor string, principalID int64, forbidOwner ...bool) (changed bool, err error) {
	err = s.withImmediateTx(ctx, func(tx execer) error {
		// manage_members again, under the write lock (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		p, err := principalByIDTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		forbid, err := forbidOwnerTx(ctx, tx, actor, len(forbidOwner) > 0 && forbidOwner[0])
		if err != nil {
			return err
		}
		if err := ownerProtectedTx(ctx, tx, principalID, forbid); err != nil {
			return err
		}
		if p.DisabledAt == nil {
			return nil
		}
		if p.Kind == PrincipalAgent {
			if err := enableAgentSponsorTx(ctx, tx, actor, principalID); err != nil {
				return err
			}
		}
		now := credentialNow().Truncate(time.Millisecond)
		res, err := tx.ExecContext(ctx,
			"UPDATE principals SET disabled_at = NULL, hidden_at = NULL WHERE id = ? AND disabled_at IS NOT NULL", principalID)
		if err != nil {
			return fmt.Errorf("store: enable principal: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: enable principal: %w", err)
		} else if n != 1 {
			return nil
		}
		changed = true
		if err := appendAuditEventTx(ctx, tx, actor, "principal_enabled", principalActor(principalID), "", now); err != nil {
			return err
		}
		if p.HiddenAt == nil {
			return nil
		}
		return appendAuditEventTx(ctx, tx, actor, AuditPrincipalUnhidden, principalActor(principalID), "", now)
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// RevokeAllCredentials revokes every unrevoked credential of principalID in
// one transaction and returns how many it revoked. The principal stays
// enabled. It writes one credential_revoked event per credential
// (reason=revoke-all) and always one credentials_revoked_all event recording
// the operator's action and the count, even when the count is zero. It moves
// the authentication generation on too (issue #708), closing the
// principal's open links and ending its pending logins and recent-password
// proofs, audited auth_generation_bumped and sign_in_link_closed. It
// returns ErrPrincipalNotFound for an unknown id, and ErrLastOperator, writing
// nothing, when the target is an enabled operator and no other enabled
// operator holds a live credential, and no operator, the target included,
// holds a password and a confirmed TOTP.
func (s *Store) RevokeAllCredentials(ctx context.Context, actor string, principalID int64, forbidOwner ...bool) (int, error) {
	return s.RevokeAllCredentialsAs(ctx, actor, 0, principalID, len(forbidOwner) > 0 && forbidOwner[0])
}

// RevokeAllCredentialsAs is RevokeAllCredentials by actorID, whose standing
// is decided in the revoking transaction (selfOrAdministratorTx, ADR-014
// design §7.2): a holder of manage_members signs anyone out everywhere,
// anyone else only itself, and anyone else's is ErrManageMembersRequired,
// decided before the target is read. actorID 0 is RevokeAllCredentials.
func (s *Store) RevokeAllCredentialsAs(ctx context.Context, actor string, actorID, principalID int64, forbidOwner bool) (int, error) {
	n, _, err := s.revokeAllCredentials(ctx, actor, actorID, principalID, forbidOwner, nil)
	return n, err
}

// OwnSignOut is the holder's own sign-out everywhere (design §7.1): the
// credential the request came with, and the passkeys it keeps.
type OwnSignOut struct {
	CredentialID int64
	KeepPasskeys []int64
}

// SignOutEverywhere is RevokeAllCredentialsAs by the holder themself
// (principalID's own request, on credential own.CredentialID), which also
// decides their passkeys in the same transaction (ADR-025 decision 5,
// design §7.1, P4, F4): from a credential the person made themself
// (self_made) it removes, as a password change does, a member's every
// passkey not named in own.KeepPasskeys and an operator's every passkey
// registered with two_factor not named, each with its chain, and reports
// them; from any other credential it removes none and says so
// (PasskeysLeft not_self_made). A revoke-all on another principal never
// comes here: it leaves passkeys alone and ignores any keep list.
func (s *Store) SignOutEverywhere(ctx context.Context, actor string, principalID int64, own OwnSignOut, forbidOwner bool) (int, schema.PasskeysRemovedV1, error) {
	n, removed, err := s.revokeAllCredentials(ctx, actor, principalID, principalID, forbidOwner, &own)
	if err != nil {
		return 0, schema.PasskeysRemovedV1{}, err
	}
	return n, *removed, nil
}

func (s *Store) revokeAllCredentials(ctx context.Context, actor string, actorID, principalID int64, forbidOwner bool, own *OwnSignOut) (int, *schema.PasskeysRemovedV1, error) {
	var (
		n       int
		removed *schema.PasskeysRemovedV1
	)
	var runs []EndedRun
	var guests []EndedGuest
	err := s.withPrivateCallTx(ctx, func(tx execer) error {
		runs, guests, removed = nil, nil, nil
		if _, err := selfOrAdministratorTx(ctx, tx, actorID, principalID); err != nil {
			return err
		}
		forbidOwner, err := forbidOwnerTx(ctx, tx, actor, forbidOwner)
		if err != nil {
			return err
		}
		role, owner, disabled, err := principalState(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if err := ownerProtectedTx(ctx, tx, principalID, forbidOwner); err != nil {
			return err
		}
		now := credentialNow().Truncate(time.Millisecond)
		if role == RoleOperator && owner && !disabled {
			// The owner's own password and code survive a sign-out
			// everywhere, so they count (issue #709).
			others, err := liveOperatorCredentialsTx(ctx, tx, principalID, 0, 0, now)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrLastOperator
			}
		}
		if n, err = revokePrincipalCredentialsTx(ctx, tx, actor, principalID, "revoke-all", SessionEndedByRevocation, now, &runs); err != nil {
			return err
		}
		if err := revokeHeldPrivateCall(ctx, tx, principalID, 0, 0, now); err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, "credentials_revoked_all", principalActor(principalID), fmt.Sprintf("count=%d", n), now); err != nil {
			return err
		}
		// Signing out everywhere ends more than credentials (issue #708):
		// open links, pending logins and recent-password proofs too.
		if _, err := bumpAuthGenerationTx(ctx, tx, actor, principalID, "revoke_all", now); err != nil {
			return err
		}
		if own != nil {
			selfMade, err := credentialSelfMadeTx(ctx, tx, own.CredentialID, principalID)
			if err != nil {
				return err
			}
			if selfMade == madeBySelf {
				p, found, err := queryPrincipal(ctx, tx, principalID)
				if err != nil {
					return err
				}
				if !found {
					return ErrPrincipalNotFound
				}
				ids, err := removeUnkeptPasskeysTx(ctx, tx, actor, p, own.KeepPasskeys, PasskeyRemovedSignOut, now, &runs)
				if err != nil {
					return err
				}
				removed = &schema.PasskeysRemovedV1{Removed: ids}
			} else {
				removed = &schema.PasskeysRemovedV1{Removed: []int64{}, PasskeysLeft: schema.PasskeysLeftNotSelfMade}
			}
		}
		// For a guest, signing out everywhere is End visit (design B4); an
		// operator's revoke-all ends it too.
		end := schema.GuestEndOperator
		if actor == principalActor(principalID) {
			end = schema.GuestEndVisit
		}
		return endIfGuestTx(ctx, tx, actor, principalID, end, now, &runs, &guests)
	})
	if err != nil {
		return 0, nil, err
	}
	s.announceRunsEnded(runs)
	s.announceGuestsEnded(guests)
	return n, removed, nil
}
