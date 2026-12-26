package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Temporary servers and password-only operators (issues #866 and #875,
// docs/adr/ADR-011-temporary-servers.md, docs/adr/ADR-012-optional-operator-totp.md).
//
// Two settings are fixed when a server starts: its mode, normal or temporary
// (ADR-011 item 1), and whether an operator's authenticator is required or
// optional (ADR-012 item 1). Temporary mode turns optional on (ADR-012 item
// 2): password-only is allowed when the server is temporary or its operator
// TOTP is optional, and then an operator's second factor is asked for only
// when one is enrolled (ADR-011 item 2.1).
//
// The store keeps both as one row (migration 36): the mode the server last
// started in, and whether password-only was allowed. StartMode, called once
// at start before anything is served, records them. Every store-side check
// that lets a password-only operator through reads the stored flag again in
// its own transaction (storedPasswordOnlyTx), so a server and its store never
// disagree into a weaker check: if either says required, the code is asked
// for.
//
// Turning password-only off ends what it made (ADR-011 item 5, as ADR-012
// item 4 amends it): every browser session of every operator, every
// recent-authentication proof, every pending login and every unfinished
// setup credential, in the one transaction that records the change. Script
// credentials are untouched, and no authentication generation moves, since
// a generation covers script credentials too. Turning it on, or a change of
// mode alone, revokes nothing: not even kept sign-ins, which were minted
// with a code and rely on nothing the switch weakens (ADR-012 amendment
// "Two-factor is each operator's choice", Q22).

// Mode is a server's mode as conchd is configured with it and the store
// keeps it. It is not a wire value: /healthz and whoami say only
// schema.ServerModeTemporary, and say nothing in normal mode.
type Mode string

// The modes. Exactly these, lower case (ADR-011 item 1).
const (
	ModeNormal    Mode = "normal"
	ModeTemporary Mode = "temporary"
)

// ParseMode reads a CONCHD_MODE value: empty is normal, so every existing
// server is unchanged, "normal" and "temporary" are themselves, and anything
// else is an error, which stops conchd at start (ADR-011 item 1). The error
// quotes the value: it is configuration, not a secret.
func ParseMode(raw string) (Mode, error) {
	switch Mode(raw) {
	case "", ModeNormal:
		return ModeNormal, nil
	case ModeTemporary:
		return ModeTemporary, nil
	default:
		return "", fmt.Errorf("%q is not a server mode; use temporary or normal (or leave it unset for normal)", raw)
	}
}

// OperatorTOTP is whether an operator needs a confirmed authenticator to
// sign in to the browser (ADR-012 item 1), as conchd is configured with it.
// It is not a wire value.
type OperatorTOTP string

// The settings. Exactly these, lower case.
const (
	OperatorTOTPRequired OperatorTOTP = "required"
	OperatorTOTPOptional OperatorTOTP = "optional"
)

// ParseOperatorTOTP reads a CONCHD_OPERATOR_TOTP value for a server of mode.
// Empty is optional on every server, normal and temporary: two-factor is
// each operator's choice unless the host requires it (ADR-012 amendment
// "Two-factor is each operator's choice", item 2), so a normal server with
// no line moves from required to optional on its first start of this
// release. "required" and "optional" are themselves; and anything else is
// an error, which stops conchd at start. So is an explicit "required" on a
// temporary server: the two settings may not contradict each other
// (ADR-012 item 2).
func ParseOperatorTOTP(raw string, mode Mode) (OperatorTOTP, error) {
	switch OperatorTOTP(raw) {
	case "", OperatorTOTPOptional:
		return OperatorTOTPOptional, nil
	case OperatorTOTPRequired:
		if mode == ModeTemporary {
			return "", errors.New(`"required" contradicts CONCHD_MODE=temporary, which lets operators sign in with a password alone; unset it, or set CONCHD_MODE=normal`)
		}
		return OperatorTOTPRequired, nil
	default:
		return "", fmt.Errorf("%q is not an operator TOTP setting; use optional or required (or leave it unset)", raw)
	}
}

// ParseOperatorKeepSignIn reads CONCHD_OPERATOR_KEEP_SIGNIN. Empty means on.
func ParseOperatorKeepSignIn(raw string) (bool, error) {
	switch raw {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, fmt.Errorf("%q is not an operator keep sign-in setting; use off or on (or leave it unset)", raw)
	}
}

// PasswordOnlyAllowed reports whether a server of mode with setting lets an
// operator with no authenticator sign in with a password alone (ADR-012
// item 2).
func PasswordOnlyAllowed(mode Mode, setting OperatorTOTP) bool {
	return mode == ModeTemporary || setting == OperatorTOTPOptional
}

// AuditServerMode is the settings a server started with, written on the
// first start (detail mode, password_only and first_start=true) and on every
// start where either differs from the last one's (detail each as
// old->new, and, when password-only stopped being allowed, what was ended
// and how many operators are left without an authenticator, as counts).
// Actor system, subject server.
const AuditServerMode = "server_mode"

// ModeStart is what StartMode did.
type ModeStart struct {
	// Previous and PreviousPasswordOnly are what the server last started
	// with; Previous is empty on the first start.
	Previous             Mode
	PreviousPasswordOnly bool
	// Changed says either differs from last time, or there was no last time.
	Changed bool
	// Ended says password-only went from allowed to not allowed, and what
	// follows was ended (ADR-011 item 5); all zero otherwise.
	// SessionsRevoked are operators' browser sessions, ProofsCleared
	// credentials whose recent-authentication proof was cleared,
	// PendingLoginsSpent pending logins and SetupCredentialsRevoked setup
	// credentials.
	Ended                                                                       bool
	SessionsRevoked, ProofsCleared, PendingLoginsSpent, SetupCredentialsRevoked int64
	// OperatorsWithoutAuthenticator are, on every start that does not allow
	// password-only, the enabled, unhidden operators (owners among them)
	// with a password and no confirmed authenticator, who cannot sign in to
	// the browser until they are set up again on the host (ADR-012 item 4);
	// zero on a start that allows it. conchd warns while it is above zero.
	OperatorsWithoutAuthenticator int64
	KeptSignInsRevoked            int64
	// Opened says password-only went from not allowed to allowed: on every
	// normal server with no CONCHD_OPERATOR_TOTP line, the first start of
	// the release that made optional the default (issue #3093).
	// OperatorsPasswordOnly then counts the enabled, unhidden operators
	// (owners among them) with a password and no confirmed authenticator,
	// who from now on sign in with the password alone; the switch's audit
	// row carries the count and conchd logs it. Zero on any other start.
	Opened                bool
	OperatorsPasswordOnly int64
}

// operatorsWithoutAuthenticatorTx counts the enabled, unhidden operators
// (owners among them) with a password and no confirmed authenticator.
func operatorsWithoutAuthenticatorTx(ctx context.Context, tx execer) (int64, error) {
	var n int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM principals p
	 WHERE p.role = 'operator' AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL
	   AND EXISTS (SELECT 1 FROM passwords pw WHERE pw.principal_id = p.id)
	   AND NOT EXISTS (SELECT 1 FROM totp t WHERE t.principal_id = p.id AND t.secret IS NOT NULL AND t.enrolled_at IS NOT NULL)`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: start mode: count operators without an authenticator: %w", err)
	}
	return n, nil
}

// modeRevokedReason is the reason of the credential_revoked rows written
// when password-only stops being allowed.
const modeRevokedReason = "password_only_ended"

// StartMode records mode and passwordOnly (PasswordOnlyAllowed of the
// server's settings) as what the server starts with, in one IMMEDIATE
// transaction, before the server accepts traffic:
//
//   - on the first start (no row) it writes the row and audits server_mode;
//   - with the same mode and flag as last time it writes nothing;
//   - on any other change it updates the row and audits server_mode, naming
//     the old and new mode and flag, so turning password-only on is recorded
//     too;
//   - when, and only when, password-only goes from allowed to not allowed,
//     it also revokes every browser session (a sign-in session,
//     signInSessionSQL) of every operator, whether or not they have since
//     enrolled an authenticator; clears every recent-authentication proof;
//     spends every pending login; and revokes every setup credential still
//     live. Each revocation is audited credential_revoked with reason
//     password_only_ended and ends the credential's sessions, as any
//     revocation does. Script credentials are untouched, and no
//     authentication generation moves;
//   - on every start that does not allow password-only, whether anything
//     changed or not, it counts the operators with a password and no
//     authenticator (ModeStart.OperatorsWithoutAuthenticator), and the
//     switch's audit row carries the count. The count is not a refusal: the
//     host re-enrols each of them with conchd operator setup;
//   - when password-only goes from not allowed to allowed, it counts the
//     operators with a password and no authenticator, who now sign in with
//     the password alone (ModeStart.OperatorsPasswordOnly), into the
//     switch's audit row. It revokes nothing (Q22).
//
// Either all of it commits or none of it does. A mode that is not one of the
// two, or temporary mode with password-only off, is refused before anything
// is read.
func (s *Store) StartMode(ctx context.Context, mode Mode, passwordOnly bool, now time.Time) (ModeStart, error) {
	return s.StartModeWithKeepSignIn(ctx, mode, passwordOnly, true, now)
}

// StartModeWithKeepSignIn also records the kept operator sign-in policy and
// revokes every kept sign-in when keeping is disabled or password-only stops
// being allowed. Password-only becoming allowed revokes none (Q22).
func (s *Store) StartModeWithKeepSignIn(ctx context.Context, mode Mode, passwordOnly, keepSignIn bool, now time.Time) (ModeStart, error) {
	switch {
	case mode != ModeNormal && mode != ModeTemporary:
		return ModeStart{}, fmt.Errorf("store: start mode: %q is not a server mode", mode)
	case mode == ModeTemporary && !passwordOnly:
		return ModeStart{}, errors.New("store: start mode: a temporary server always allows password-only operators")
	}
	now = now.Truncate(time.Millisecond)
	var (
		out  ModeStart
		runs []EndedRun
	)
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, runs = ModeStart{}, nil
		// Counted on every start that requires the authenticator, not only
		// at the switch, so the warning repeats until each is set up again.
		if !passwordOnly {
			n, err := operatorsWithoutAuthenticatorTx(ctx, tx)
			if err != nil {
				return err
			}
			out.OperatorsWithoutAuthenticator = n
		}
		var stored string
		var previousKeep bool
		switch err := tx.QueryRowContext(ctx, "SELECT mode, password_only, keep_operator_signin FROM server_mode WHERE id = 1").
			Scan(&stored, &out.PreviousPasswordOnly, &previousKeep); {
		case errors.Is(err, sql.ErrNoRows):
			out.Changed = true
			if !keepSignIn {
				if err := endKeptSignInsTx(ctx, tx, &out, "operator_keep_signin_off", now, &runs); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO server_mode (id, mode, password_only, updated_at, keep_operator_signin) VALUES (1, ?, ?, ?, ?)",
				string(mode), passwordOnly, now.UnixMilli(), keepSignIn); err != nil {
				return fmt.Errorf("store: start mode: %w", err)
			}
			// Every server's trail says what it began with.
			detail := fmt.Sprintf("mode=%s password_only=%t first_start=true", mode, passwordOnly)
			if !keepSignIn {
				detail += fmt.Sprintf(" operator_keep_signin=false kept_sign_ins_revoked=%d", out.KeptSignInsRevoked)
			}
			return appendAuditEventTx(ctx, tx, hostActor, AuditServerMode, "server", detail, now)
		case err != nil:
			return fmt.Errorf("store: start mode: %w", err)
		}
		out.Previous = Mode(stored)
		if out.Previous == mode && out.PreviousPasswordOnly == passwordOnly && previousKeep == keepSignIn {
			return nil
		}
		out.Changed = true
		detail := fmt.Sprintf("mode=%s->%s password_only=%t->%t", out.Previous, mode, out.PreviousPasswordOnly, passwordOnly)
		if out.PreviousPasswordOnly && !passwordOnly {
			if err := endPasswordOnlyTx(ctx, tx, &out, now, &runs); err != nil {
				return err
			}
			detail += fmt.Sprintf(" sessions_revoked=%d proofs_cleared=%d pending_logins_spent=%d setup_credentials_revoked=%d operators_without_authenticator=%d",
				out.SessionsRevoked, out.ProofsCleared, out.PendingLoginsSpent, out.SetupCredentialsRevoked, out.OperatorsWithoutAuthenticator)
		}
		if !out.PreviousPasswordOnly && passwordOnly {
			out.Opened = true
			n, err := operatorsWithoutAuthenticatorTx(ctx, tx)
			if err != nil {
				return err
			}
			out.OperatorsPasswordOnly = n
			detail += fmt.Sprintf(" operators_password_only=%d", out.OperatorsPasswordOnly)
		}
		// Kept sign-ins end when keeping is turned off, and when the server
		// starts requiring the authenticator: a password-minted one must not
		// outlive the rule, and every kept one goes with it, as before. The
		// move from required to optional ends none (Q22): each was minted
		// with a code, and the switch weakens nothing it relies on.
		if !keepSignIn || (out.PreviousPasswordOnly && !passwordOnly) {
			reason := "operator_totp_policy_changed"
			if !keepSignIn {
				reason = "operator_keep_signin_off"
			}
			if err := endKeptSignInsTx(ctx, tx, &out, reason, now, &runs); err != nil {
				return err
			}
		}
		if previousKeep != keepSignIn || out.KeptSignInsRevoked != 0 {
			detail += fmt.Sprintf(" operator_keep_signin=%t->%t kept_sign_ins_revoked=%d", previousKeep, keepSignIn, out.KeptSignInsRevoked)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE server_mode SET mode = ?, password_only = ?, updated_at = ?, keep_operator_signin = ? WHERE id = 1",
			string(mode), passwordOnly, now.UnixMilli(), keepSignIn); err != nil {
			return fmt.Errorf("store: start mode: %w", err)
		}
		return appendAuditEventTx(ctx, tx, hostActor, AuditServerMode, "server", detail, now)
	})
	if err != nil {
		return ModeStart{}, err
	}
	s.announceRunsEnded(runs)
	return out, nil
}

func endKeptSignInsTx(ctx context.Context, tx execer, out *ModeStart, reason string, now time.Time, runs *[]EndedRun) error {
	var err error
	out.KeptSignInsRevoked, err = revokeMatchingTx(ctx, tx,
		"SELECT id, principal_id, label FROM credentials WHERE kept = 1 AND revoked_at IS NULL ORDER BY id", reason, now, runs)
	return err
}

// endPasswordOnlyTx ends, in the caller's transaction, what a server that
// allowed password-only operators may have made with a password alone
// (ADR-011 item 5, ADR-012 item 4), counting into out.
func endPasswordOnlyTx(ctx context.Context, tx execer, out *ModeStart, now time.Time, runs *[]EndedRun) error {
	out.Ended = true
	// Any operator's session may have been signed in with a password alone,
	// enrolled since or not: signing in again is cheap on a switch that
	// happens rarely. A script credential is neither renewable nor
	// idle-bounded, so it is not one of these.
	sessions, err := revokeMatchingTx(ctx, tx,
		`SELECT c.id, c.principal_id, c.label FROM credentials c JOIN principals p ON p.id = c.principal_id
		 WHERE p.role = 'operator' AND c.revoked_at IS NULL AND c.scope = 'full' AND c.kept = 0 AND `+signInSessionSQL+` ORDER BY c.id`,
		modeRevokedReason, now, runs)
	if err != nil {
		return err
	}
	out.SessionsRevoked = sessions
	res, err := tx.ExecContext(ctx, clearRecentAuthSQL+" WHERE recent_auth_until IS NOT NULL")
	if err != nil {
		return fmt.Errorf("store: start mode: clear proofs: %w", err)
	}
	if out.ProofsCleared, err = res.RowsAffected(); err != nil {
		return fmt.Errorf("store: start mode: clear proofs: %w", err)
	}
	res, err = tx.ExecContext(ctx, "UPDATE pending_logins SET spent_at = ? WHERE spent_at IS NULL", now.UnixMilli())
	if err != nil {
		return fmt.Errorf("store: start mode: spend pending logins: %w", err)
	}
	if out.PendingLoginsSpent, err = res.RowsAffected(); err != nil {
		return fmt.Errorf("store: start mode: spend pending logins: %w", err)
	}
	// A setup credential that set a password then may still be live, and so
	// may one that set none; either would finish a setup by the
	// password-only rule. The operator starts again with a token made on
	// the host.
	out.SetupCredentialsRevoked, err = revokeMatchingTx(ctx, tx,
		"SELECT id, principal_id, label FROM credentials WHERE scope = 'setup' AND revoked_at IS NULL ORDER BY id", modeRevokedReason, now, runs)
	return err
}

// revokeMatchingTx revokes every credential query selects (id, principal_id,
// label), each audited credential_revoked with the given policy reason
// and its sessions ended, and returns how many it revoked. The last-operator
// guard does not apply: an owner still signs in afterwards with a password
// and a code, or with a setup token made on the host.
func revokeMatchingTx(ctx context.Context, tx execer, query, reason string, now time.Time, runs *[]EndedRun) (int64, error) {
	type cred struct {
		id, principalID int64
		label           string
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return 0, fmt.Errorf("store: start mode: list credentials: %w", err)
	}
	var creds []cred
	for rows.Next() {
		var c cred
		if err := rows.Scan(&c.id, &c.principalID, &c.label); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("store: start mode: list credentials: %w", err)
		}
		creds = append(creds, c)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("store: start mode: list credentials: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("store: start mode: list credentials: %w", err)
	}
	for _, c := range creds {
		if _, err := tx.ExecContext(ctx, "UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), c.id); err != nil {
			return 0, fmt.Errorf("store: start mode: revoke credential: %w", err)
		}
		if err := appendAuditEventTx(ctx, tx, hostActor, "credential_revoked", principalActor(c.principalID),
			credentialDetail(c.id, c.label)+" reason="+reason, now); err != nil {
			return 0, err
		}
		if err := endCredentialNotificationsTx(ctx, tx, hostActor, c.id, now); err != nil {
			return 0, err
		}
		if err := endCredentialSessionsTx(ctx, tx, hostActor, c.id, SessionEndedByRevocation, now, runs); err != nil {
			return 0, err
		}
	}
	return int64(len(creds)), nil
}

// StoredMode returns the mode the server last started in, and whether it
// allowed password-only operators: ModeNormal and false when no server has
// started since migration 36.
func (s *Store) StoredMode(ctx context.Context) (Mode, bool, error) {
	var (
		stored       string
		passwordOnly bool
	)
	switch err := s.db.QueryRowContext(ctx, "SELECT mode, password_only FROM server_mode WHERE id = 1").Scan(&stored, &passwordOnly); {
	case errors.Is(err, sql.ErrNoRows):
		return ModeNormal, false, nil
	case err != nil:
		return "", false, fmt.Errorf("store: server mode: %w", err)
	}
	return Mode(stored), passwordOnly, nil
}

// operatorTOTPRequiredKey marks a context as served by a process whose own
// configuration requires an operator's authenticator.
type operatorTOTPRequiredKey struct{}

// WithOperatorTOTPRequired marks ctx as served by a process configured to
// require an operator's authenticator (CONCHD_OPERATOR_TOTP=required, or a
// normal server's empty setting in a server Config). The stored flag is the
// last start's, and another process on the same data directory may have
// written it (a second conchd serve that then failed to bind): for a marked
// request storedPasswordOnlyTx answers false whatever the row says, so every
// store check that reads it fails closed. mode.go's rule holds per request:
// if either the configuration or the store says required, the code is
// asked for.
func WithOperatorTOTPRequired(ctx context.Context) context.Context {
	return context.WithValue(ctx, operatorTOTPRequiredKey{}, true)
}

// operatorTOTPRequiredBy reports whether ctx carries WithOperatorTOTPRequired.
func operatorTOTPRequiredBy(ctx context.Context) bool {
	v, _ := ctx.Value(operatorTOTPRequiredKey{}).(bool)
	return v
}

// storedPasswordOnlyTx reports, on tx, whether the server's last start
// allowed password-only operators. A missing row is false: the stricter
// rule, so a store nobody started fails closed. It is what every store-side
// check reads (ADR-012 item 3), never the mode alone. A request of a process
// configured to require the authenticator (WithOperatorTOTPRequired) is
// false too, whatever the row says.
func storedPasswordOnlyTx(ctx context.Context, tx execer) (bool, error) {
	if operatorTOTPRequiredBy(ctx) {
		return false, nil
	}
	var passwordOnly bool
	switch err := tx.QueryRowContext(ctx, "SELECT password_only FROM server_mode WHERE id = 1").Scan(&passwordOnly); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: server mode: %w", err)
	}
	return passwordOnly, nil
}

// passwordOnlyOperatorTx reports, inside the caller's transaction, whether
// principalID may sign in with a password alone: the stored flag says
// password-only is allowed and the principal has no confirmed second factor
// (ADR-011 item 2.1, ADR-012 item 3). An operator who has enrolled is asked
// for the code at sign-in whatever the settings, so they never undo an
// enrolment.
func passwordOnlyOperatorTx(ctx context.Context, tx execer, principalID int64) (bool, error) {
	allowed, err := storedPasswordOnlyTx(ctx, tx)
	if err != nil || !allowed {
		return false, err
	}
	enrolled, err := totpEnrolledTx(ctx, tx, principalID)
	if err != nil {
		return false, err
	}
	return !enrolled, nil
}

// operatorsAsMembersTx reports, inside the caller's transaction, whether the
// server's last start allowed password-only operators: then an operator, once
// signed in, stays signed in and proves themself exactly as a member does
// (issue #3093). Their sign-in is a member's renewable credential, a
// kept sign-in needs no code of its own to re-authenticate (an enrolled
// operator still gives theirs), and nothing asks for a recent proof. A store nobody
// started is false: required, the stricter rule.
func operatorsAsMembersTx(ctx context.Context, tx execer) (bool, error) {
	return storedPasswordOnlyTx(ctx, tx)
}

// issueSignInCredentialTx issues p the credential a member's password
// sign-in earns: renewable, labelled "password sign-in", with the lifetime
// of the invite p came through (or the default), as a sign-in link's is
// (signInLinkCredentialLifetimeTx). Where password-only is allowed an
// operator's sign-in, with a code or without, is this one too (issue #3093).
func issueSignInCredentialTx(ctx context.Context, tx execer, principalID int64, token string, now time.Time) (schema.CredentialV1, error) {
	lifetime, err := signInLinkCredentialLifetimeTx(ctx, tx, principalID)
	if err != nil {
		return schema.CredentialV1{}, err
	}
	exp := now.Add(lifetime)
	// A password sign-in is the person's own (issue #2042).
	return insertCredentialTx(ctx, tx, principalID, PasswordSignInLabel, token, now, &exp, lifetime, principalID, madeBySelf, madeWithNothing())
}

// IssuePasswordOnlyOperatorSession issues an operator the sign-in a verified
// password earns where password-only is allowed, without a second factor
// (ADR-011 item 2.1, ADR-012): the credential a member's sign-in earns
// (issueSignInCredentialTx), on every client, in one IMMEDIATE transaction
// that re-checks the sign-in (recheckLoginTx, for an operator), that the
// stored flag allows password-only and that the operator has no confirmed
// second factor (passwordOnlyOperatorTx). Anything else is ErrLoginStale and
// writes nothing: an operator who enrolled meanwhile, or a store that says
// required, gets no credential without the code. login and
// credential_created are audited, as for any sign-in.
func (s *Store) IssuePasswordOnlyOperatorSession(ctx context.Context, in LoginIssue, now time.Time) (IssuedLogin, error) {
	now = now.Truncate(time.Millisecond)
	token, err := newCredentialToken()
	if err != nil {
		return IssuedLogin{}, err
	}
	var out IssuedLogin
	err = s.withImmediateTx(ctx, func(tx execer) error {
		out = IssuedLogin{}
		p, err := recheckLoginTx(ctx, tx, in, RoleOperator, now)
		if err != nil {
			return err
		}
		if ok, err := passwordOnlyOperatorTx(ctx, tx, in.PrincipalID); err != nil {
			return err
		} else if !ok {
			return ErrLoginStale
		}
		cred, err := issueSignInCredentialTx(ctx, tx, p.ID, token, now)
		if err != nil {
			return err
		}
		out.Principal, out.Credential = p, cred
		actor := principalActor(p.ID)
		if err := appendAuditEventTx(ctx, tx, actor, AuditLogin, actor, fmt.Sprintf("credential=%d", cred.ID), now); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, actor, "credential_created", actor, credentialDetail(cred.ID, cred.Label), now)
	})
	if err != nil {
		return IssuedLogin{}, err
	}
	out.Token = token
	return out, nil
}

// RecordPasswordOnlyOperatorRecentAuth is RecordOperatorRecentAuth without a
// code, for an operator with no confirmed authenticator where password-only
// is allowed (an enrolled operator gives the code; issue #3093). It re-checks
// everything RecordRecentAuth does and, in the same transaction, the stored
// flag and the enrolment (passwordOnlyOperatorTx): otherwise it is
// ErrSecondFactorRequired and writes nothing, so a store that says required
// still needs the code.
func (s *Store) RecordPasswordOnlyOperatorRecentAuth(ctx context.Context, in LoginIssue, credentialID int64, now time.Time) (time.Time, error) {
	return s.recordRecentAuth(ctx, in, credentialID, RoleOperator, nil, now)
}
