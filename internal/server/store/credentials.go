package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Errors returned by the credential store, in addition to ErrPrincipalNotFound.
var (
	// ErrCredentialInvalid is the single error ResolveCredential returns for a
	// token that is malformed, unknown, expired, or revoked. The cases are
	// deliberately indistinguishable to callers.
	ErrCredentialInvalid = errors.New("store: credential invalid")
	// ErrCredentialNotFound is returned when a credential id does not exist.
	ErrCredentialNotFound = errors.New("store: credential not found")
	// ErrCredentialRevoked is returned when rotating a revoked credential.
	ErrCredentialRevoked = errors.New("store: credential revoked")
	// ErrKeptCredentialRotation is returned when trying to rotate a kept sign-in.
	ErrKeptCredentialRotation = errors.New("store: kept operator sign-in cannot be rotated")
	// ErrCredentialExpired is returned when rotating a credential whose expiry
	// has passed: its expiry cannot be carried over and silently dropping it
	// would turn a time-limited credential into a permanent one.
	// Renewal refuses the same dead target rather than reviving it.
	ErrCredentialExpired = errors.New("store: credential expired")
	// ErrCredentialNotFixedExpiry is returned when renewal targets a credential
	// with no expiry, an idle bound, or an expiry that moves on use.
	ErrCredentialNotFixedExpiry = errors.New("store: credential does not have a fixed expiry")
	// ErrCredentialExpiryPast is returned when a new credential's expiry is
	// not in the future.
	ErrCredentialExpiryPast = errors.New("store: credential expiry must be in the future")
	// ErrPrincipalDisabled is returned when issuing or rotating a credential
	// for a disabled principal (issue #101).
	ErrPrincipalDisabled = errors.New("store: principal disabled")
)

// credentialNow is the clock used for credential creation, expiry, and
// resolution. It is a variable only so tests can control expiry without
// sleeping; production code never reassigns it.
var credentialNow = time.Now

// newCredentialToken returns a fresh token: the "conch_" prefix followed by 32
// bytes from crypto/rand in unpadded base64url.
func newCredentialToken() (string, error) {
	b := make([]byte, schema.CredentialTokenRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("store: generate credential token: %w", err)
	}
	return schema.CredentialTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// hashCredentialToken returns the lowercase hex SHA-256 of token.
func hashCredentialToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// wellFormedCredentialToken reports whether token has the exact shape
// newCredentialToken produces. It is a cheap pre-check so malformed input
// never reaches the database.
func wellFormedCredentialToken(token string) bool {
	if len(token) != schema.CredentialTokenLength || !strings.HasPrefix(token, schema.CredentialTokenPrefix) {
		return false
	}
	for _, c := range []byte(token[len(schema.CredentialTokenPrefix):]) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func credentialDetail(id int64, label string) string {
	return fmt.Sprintf("credential=%d label=%q", id, label)
}

func msToTimestampPtr(ms sql.NullInt64) *schema.Timestamp {
	if !ms.Valid {
		return nil
	}
	ts := schema.NewTimestamp(time.UnixMilli(ms.Int64))
	return &ts
}

func nullableMillis(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

// insertCredentialTx inserts a credential row for token and returns its wire
// form. A renew above zero makes it renewable (issue #439): its expiry then
// moves to renew past each day's first use. A renewable credential must have
// an expiry, which the table enforces. The row records the principal's
// authentication generation as it is in this transaction (issue #707), so a
// credential lives only until the generation next moves. issuedBy is the
// principal issuing it (issue #1024): the operator creating or rotating it,
// the person signing in, or 0 when no principal is (a bootstrap, a link or
// invite redemption), stored NULL. It is what the credential_created or
// credential_rotated row's actor says, so the column and the trail agree.
// maker is who made it, for credentials.self_made (issue #2042,
// provenance.go): madeBySelf only on a path that proves the principal is
// the one asking, madeByAnother everywhere else.
// madeWith is the credential it was made with (issue #3415,
// credential_chain.go): madeWithTx for a principal's request, the link's for
// a redeemed link, madeWithNothing where no credential made it. It is never
// NULL but for a link from before the column.
func insertCredentialTx(ctx context.Context, tx execer, principalID int64, label, token string, now time.Time, expiresAt *time.Time, renew time.Duration, issuedBy int64, maker credentialMaker, madeWith sql.NullInt64) (schema.CredentialV1, error) {
	var renewMs any
	if renew > 0 {
		renewMs = renew.Milliseconds()
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO credentials (principal_id, label, token_hash, created_at, expires_at, renew_ms, auth_generation, issued_by, self_made, made_with)
		 SELECT ?, ?, ?, ?, ?, ?, auth_generation, ?, ?, ? FROM principals WHERE id = ?`,
		principalID, label, hashCredentialToken(token), now.UnixMilli(), nullableMillis(expiresAt), renewMs, nullableID(issuedBy), bool(maker), madeWith, principalID)
	if err != nil {
		return schema.CredentialV1{}, fmt.Errorf("store: insert credential: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return schema.CredentialV1{}, fmt.Errorf("store: insert credential: %w", err)
	} else if n != 1 {
		return schema.CredentialV1{}, ErrPrincipalNotFound
	}
	id, err := res.LastInsertId()
	if err != nil {
		return schema.CredentialV1{}, fmt.Errorf("store: credential id: %w", err)
	}
	c := schema.CredentialV1{
		ID:          id,
		PrincipalID: principalID,
		Label:       label,
		CreatedAt:   schema.NewTimestamp(now),
		Renews:      renew > 0,
	}
	if expiresAt != nil {
		ts := schema.NewTimestamp(*expiresAt)
		c.ExpiresAt = &ts
	}
	return c, nil
}

// CreateCredential issues a new credential for an existing principal (human or
// agent) and returns its description plus the plaintext token, which is shown
// exactly once: only its SHA-256 is stored. A credential_created audit event
// is appended in the same transaction; its detail names the credential id and
// label, never the token or hash.
//
// It returns ErrPrincipalNotFound or ErrCredentialExpiryPast without writing,
// and ErrCredentialInvalid when the credential it is asked with has ended
// (requireActingCredentialTx).
// When forbidOwner is true, an owner target returns ErrOwnerProtected; the
// target's mark is checked in the insertion transaction (issue #790).
func (s *Store) CreateCredential(ctx context.Context, actor string, principalID int64, label string, expiresAt *time.Time, forbidOwner ...bool) (schema.CredentialV1, string, error) {
	now := credentialNow().Truncate(time.Millisecond)
	var exp *time.Time
	if expiresAt != nil {
		e := expiresAt.Truncate(time.Millisecond)
		if !e.After(now) {
			return schema.CredentialV1{}, "", ErrCredentialExpiryPast
		}
		exp = &e
	}
	return s.createCredential(ctx, actor, principalID, label, now, exp, 0, len(forbidOwner) > 0 && forbidOwner[0])
}

// CreateRenewableCredential is CreateCredential for a renewable credential
// (issue #439): it expires lifetime after now, and each day it is used its
// expiry moves to lifetime after that use (ResolveCredentialDetail). It
// returns ErrCredentialExpiryPast for a lifetime that is not positive.
func (s *Store) CreateRenewableCredential(ctx context.Context, actor string, principalID int64, label string, lifetime time.Duration, forbidOwner ...bool) (schema.CredentialV1, string, error) {
	lifetime = lifetime.Truncate(time.Millisecond)
	if lifetime <= 0 {
		return schema.CredentialV1{}, "", ErrCredentialExpiryPast
	}
	now := credentialNow().Truncate(time.Millisecond)
	exp := now.Add(lifetime)
	return s.createCredential(ctx, actor, principalID, label, now, &exp, lifetime, len(forbidOwner) > 0 && forbidOwner[0])
}

func (s *Store) createCredential(ctx context.Context, actor string, principalID int64, label string, now time.Time, exp *time.Time, renew time.Duration, forbidOwner bool) (schema.CredentialV1, string, error) {
	token, err := newCredentialToken()
	if err != nil {
		return schema.CredentialV1{}, "", err
	}

	var out schema.CredentialV1
	err = s.withImmediateTx(ctx, func(tx execer) error {
		if err := requireActingCredentialTx(ctx, tx); err != nil {
			return err
		}
		// The route guard asked act_as_members before the write; ask again
		// under the write lock, so a permission removed since is seen (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermActAsMembers); err != nil {
			return err
		}
		// The actor's owner mark is read here too, not taken from the guard.
		forbidOwner, err := forbidOwnerTx(ctx, tx, actor, forbidOwner)
		if err != nil {
			return err
		}
		// The principal checks and the insert share one IMMEDIATE transaction
		// with disable and owner-promotion revocations, so a credential cannot
		// be issued concurrently with either and survive it.
		var disabledAt sql.NullInt64
		var guest sql.NullString
		var owner bool
		switch err := tx.QueryRowContext(ctx,
			"SELECT disabled_at, owner, (SELECT state FROM guest_visits WHERE principal_id = principals.id) FROM principals WHERE id = ?",
			principalID).Scan(&disabledAt, &owner, &guest); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrPrincipalNotFound
		case err != nil:
			return fmt.Errorf("store: create credential: find principal: %w", err)
		}
		if disabledAt.Valid {
			return ErrPrincipalDisabled
		}
		if forbidOwner && owner {
			return ErrOwnerProtected
		}
		// A guest has exactly one credential, made with its visit (issue
		// #705); an ended one never gets another.
		if (Principal{GuestState: schema.GuestState(guest.String)}).guestTarget() {
			return ErrGuestNotAllowed
		}
		// Never more authority than the issuer holds (issue #2286): checked
		// here, inside the transaction that inserts the credential.
		if err := issuerCoversTargetTx(ctx, tx, actor, principalID); err != nil {
			return err
		}
		// An issued credential is an act-as token (act_as_members), made by
		// another even when the operator issues it to themselves: the route
		// cannot tell which credential the caller holds came from where, and
		// a self-made one is had by signing in (issue #2042).
		// Who made the credential the operator acts with stands behind this
		// one too (issue #3415).
		madeWith, err := madeWithTx(ctx, tx, issuerOf(actor))
		if err != nil {
			return err
		}
		c, err := insertCredentialTx(ctx, tx, principalID, label, token, now, exp, renew, issuerOf(actor), madeByAnother, madeWith)
		if err != nil {
			return err
		}
		out = c
		return appendAuditEventTx(ctx, tx, actor, "credential_created",
			principalActor(principalID), credentialDetail(c.ID, c.Label), now)
	})
	if err != nil {
		return schema.CredentialV1{}, "", err
	}
	return out, token, nil
}

// ListCredentials returns every credential of a principal, revoked and expired
// ones included, newest first (ties by id descending). The result is never
// nil. It returns ErrPrincipalNotFound for an unknown principal.
func (s *Store) ListCredentials(ctx context.Context, principalID int64) ([]schema.CredentialV1, error) {
	var one int
	switch err := s.db.QueryRowContext(ctx, "SELECT 1 FROM principals WHERE id = ?", principalID).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrPrincipalNotFound
	case err != nil:
		return nil, fmt.Errorf("store: list credentials: find principal: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, principal_id, label, created_at, expires_at, revoked_at, renew_ms IS NOT NULL, `+idleExpirySQL+`, kept, device_name
		 FROM credentials WHERE principal_id = ? ORDER BY created_at DESC, id DESC`, principalID)
	if err != nil {
		return nil, fmt.Errorf("store: list credentials: %w", err)
	}
	return scanCredentials(rows)
}

// ListLiveCredentials returns the credentials of a principal that can still
// sign in: neither revoked nor expired. It is how a person sees their own
// sign-ins (issue #496), newest first (ties by id descending). The result is
// never nil; an unknown principal has none.
func (s *Store) ListLiveCredentials(ctx context.Context, principalID int64) ([]schema.CredentialV1, error) {
	now := credentialNow()
	rows, err := s.db.QueryContext(ctx,
		// The generation and scope are checked through a subquery, not a
		// join, so idleExpirySQL's bare column names stay unambiguous; the
		// condition is currentAuthSQL's (issue #707).
		`SELECT id, principal_id, label, created_at, expires_at, revoked_at, renew_ms IS NOT NULL, `+idleExpirySQL+`, kept, device_name
		 FROM credentials
		 WHERE principal_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)
		   AND (idle_ms IS NULL OR COALESCE(last_used_at, created_at) + idle_ms > ?)
		   AND scope = 'full' AND auth_generation = (SELECT auth_generation FROM principals WHERE id = credentials.principal_id)
		 ORDER BY created_at DESC, id DESC`, principalID, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("store: list live credentials: %w", err)
	}
	return scanCredentials(rows)
}

// scanCredentials reads the rows of a credential listing and closes them.
func scanCredentials(rows *sql.Rows) ([]schema.CredentialV1, error) {
	defer func() { _ = rows.Close() }()

	out := []schema.CredentialV1{}
	for rows.Next() {
		var (
			c                          schema.CredentialV1
			createdAt                  int64
			expiresAt, revokedAt, idle sql.NullInt64
			kept                       bool
		)
		if err := rows.Scan(&c.ID, &c.PrincipalID, &c.Label, &createdAt, &expiresAt, &revokedAt, &c.Renews, &idle, &kept, &c.DeviceName); err != nil {
			return nil, fmt.Errorf("store: list credentials: scan: %w", err)
		}
		c.CreatedAt = schema.NewTimestamp(time.UnixMilli(createdAt))
		c.ExpiresAt = msToTimestampPtr(expiresAt)
		c.RevokedAt = msToTimestampPtr(revokedAt)
		c.IdleExpiresAt = msToTimestampPtr(idle)
		if kept {
			c.Kept = &kept
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list credentials: %w", err)
	}
	return out, nil
}

// RenewCredential changes only the absolute deadline of a live fixed-expiry
// credential. Its ID, bearer hash, provenance and every other field stay as
// they were. A non-owner may renew only its own credential or a credential it
// issued; an owner or the system may renew any eligible credential. A changed
// deadline and its credential_extended audit row commit in one immediate
// transaction; an identical deadline is a no-op with no audit.
//
// The actor's permission and owner standing are re-read under the write lock.
// Owner targets are masked for a non-owner, and an agent target's current grant
// must be covered before any lifecycle state is exposed. Kept sign-ins have an
// idle bound and are not fixed-expiry credentials, so this path cannot move
// their hard deadline. No non-kept credential gains kept or renewable state.
// An acting credential that has ended is ErrCredentialInvalid
// (requireActingCredentialTx).
func (s *Store) RenewCredential(ctx context.Context, actor string, credentialID int64, expiresAt time.Time, forbidOwner ...bool) (schema.CredentialV1, error) {
	hideOwner := len(forbidOwner) > 0 && forbidOwner[0]
	expiresAt = expiresAt.Truncate(time.Millisecond)
	var out schema.CredentialV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if err := requireActingCredentialTx(ctx, tx); err != nil {
			return err
		}
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermActAsMembers); err != nil {
			return err
		}
		var err error
		if hideOwner, err = forbidOwnerTx(ctx, tx, actor, hideOwner); err != nil {
			return err
		}
		var (
			principalID, createdAt                            int64
			label, role                                       string
			targetOwner, kept, current                        bool
			expiresAtMs, issuedBy, revokedAt, renewMs, idleMs sql.NullInt64
			disabledAt                                        sql.NullInt64
		)
		switch err := tx.QueryRowContext(ctx,
			`SELECT c.principal_id, c.label, c.created_at, c.expires_at, c.issued_by, c.revoked_at, c.renew_ms, c.idle_ms, c.kept,
			        p.role, p.owner, p.disabled_at, `+currentAuthSQL+`
			 FROM credentials c JOIN principals p ON p.id = c.principal_id WHERE c.id = ?`, credentialID,
		).Scan(&principalID, &label, &createdAt, &expiresAtMs, &issuedBy, &revokedAt, &renewMs, &idleMs, &kept, &role, &targetOwner, &disabledAt, &current); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrCredentialNotFound
		case err != nil:
			return fmt.Errorf("store: renew credential: read: %w", err)
		}
		if hideOwner && Role(role) == RoleOperator && targetOwner {
			return ErrCredentialNotFound
		}
		actorID := issuerOf(actor)
		if actorID != 0 {
			owner, err := actorIsOwnerTx(ctx, tx, actor)
			if err != nil {
				return err
			}
			if !owner && principalID != actorID && (!issuedBy.Valid || issuedBy.Int64 != actorID) {
				return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermActAsMembers,
					Reason: "renewing another issuer's credential needs owner standing"}
			}
		}
		if err := issuerCoversTargetTx(ctx, tx, actor, principalID); err != nil {
			return err
		}
		if disabledAt.Valid {
			return ErrPrincipalDisabled
		}
		if revokedAt.Valid || !current {
			return ErrCredentialRevoked
		}
		if !expiresAtMs.Valid || renewMs.Valid || idleMs.Valid || kept {
			return ErrCredentialNotFixedExpiry
		}
		now := credentialNow().Truncate(time.Millisecond)
		if !expiresAt.After(now) {
			return ErrCredentialExpiryPast
		}
		if expiresAtMs.Int64 <= now.UnixMilli() {
			return ErrCredentialExpired
		}
		out = schema.CredentialV1{
			ID:          credentialID,
			PrincipalID: principalID,
			Label:       label,
			CreatedAt:   schema.NewTimestamp(time.UnixMilli(createdAt)),
		}
		expires := schema.NewTimestamp(expiresAt)
		out.ExpiresAt = &expires
		if expiresAtMs.Int64 == expiresAt.UnixMilli() {
			return nil
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE credentials AS c SET expires_at = ?
			 WHERE c.id = ? AND c.expires_at = ? AND c.expires_at > ?
			   AND c.revoked_at IS NULL AND c.renew_ms IS NULL AND c.idle_ms IS NULL AND c.kept = 0
			   AND EXISTS (SELECT 1 FROM principals AS p
			               WHERE p.id = c.principal_id AND p.disabled_at IS NULL AND `+currentAuthSQL+`)`,
			expiresAt.UnixMilli(), credentialID, expiresAtMs.Int64, now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: renew credential: update: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: renew credential: update: %w", err)
		} else if n != 1 {
			return ErrCredentialRevoked
		}
		canonical := func(ms int64) string {
			return schema.NewTimestamp(time.UnixMilli(ms)).Time().Format("2006-01-02T15:04:05.000Z")
		}
		detail := fmt.Sprintf("credential=%d from=%s to=%s", credentialID, canonical(expiresAtMs.Int64), canonical(expiresAt.UnixMilli()))
		return appendAuditEventTx(ctx, tx, actor, schema.AuditActionCredentialExtended, principalActor(principalID), detail, now)
	})
	if err != nil {
		return schema.CredentialV1{}, err
	}
	return out, nil
}

// RotateCredential issues a new credential for the same principal with the
// same label and expiry (and, for a renewable one, the same lifetime), and
// revokes the old one, in one transaction; a
// credential_rotated audit event is appended in it. The new token is returned
// once. Concurrent rotations of one credential serialize: exactly one wins and
// the rest get ErrCredentialRevoked.
//
// It returns ErrCredentialNotFound, ErrCredentialRevoked, or ErrCredentialExpired
// (the old credential's expiry has passed) without writing anything. When
// forbidOwner is true, a credential belonging to an owner also returns
// ErrCredentialNotFound without writing anything (issue #790, ADR-010 §4.1).
// An acting credential that has ended is ErrCredentialInvalid
// (requireActingCredentialTx); a live one may be the one rotated.
func (s *Store) RotateCredential(ctx context.Context, actor string, credentialID int64, forbidOwner ...bool) (schema.CredentialV1, string, error) {
	hideOwner := len(forbidOwner) > 0 && forbidOwner[0]
	token, err := newCredentialToken()
	if err != nil {
		return schema.CredentialV1{}, "", err
	}
	var out schema.CredentialV1
	var runs []EndedRun
	err = s.withPrivateCallTx(ctx, func(tx execer) error {
		runs = nil
		// First, and so before this rotation revokes anything: the acting
		// credential may be the one rotated.
		if err := requireActingCredentialTx(ctx, tx); err != nil {
			return err
		}
		// The route guard asked act_as_members; ask again under the write
		// lock (G04).
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermActAsMembers); err != nil {
			return err
		}
		hideOwner, err := forbidOwnerTx(ctx, tx, actor, hideOwner)
		if err != nil {
			return err
		}
		var (
			principalID                   int64
			label, role                   string
			targetOwner, kept             bool
			expiresAt, revokedAt, renewMs sql.NullInt64
			idleMs                        sql.NullInt64
			// current is currentAuthSQL (issue #707): a credential that
			// no longer resolves is dead, and rotating it must not make a
			// live one.
			current bool
		)
		switch err := tx.QueryRowContext(ctx,
			`SELECT c.principal_id, c.label, p.role, p.owner, c.expires_at, c.revoked_at, c.renew_ms, c.idle_ms, c.kept, `+currentAuthSQL+`
			 FROM credentials c JOIN principals p ON p.id = c.principal_id WHERE c.id = ?`, credentialID,
		).Scan(&principalID, &label, &role, &targetOwner, &expiresAt, &revokedAt, &renewMs, &idleMs, &kept, &current); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrCredentialNotFound
		case err != nil:
			return fmt.Errorf("store: rotate credential: read: %w", err)
		}
		if hideOwner && Role(role) == RoleOperator && targetOwner {
			return ErrCredentialNotFound
		}
		var disabledAt sql.NullInt64
		var guest sql.NullString
		if err := tx.QueryRowContext(ctx,
			"SELECT disabled_at, (SELECT state FROM guest_visits WHERE principal_id = principals.id) FROM principals WHERE id = ?",
			principalID).Scan(&disabledAt, &guest); err != nil {
			return fmt.Errorf("store: rotate credential: find principal: %w", err)
		}
		if disabledAt.Valid {
			return ErrPrincipalDisabled
		}
		// Rotation would hand a guest a second credential without its idle
		// bound (issue #705).
		if (Principal{GuestState: schema.GuestState(guest.String)}).guestTarget() {
			return ErrGuestNotAllowed
		}
		if revokedAt.Valid || !current {
			return ErrCredentialRevoked
		}
		if kept {
			return ErrKeptCredentialRotation
		}
		// Rotation hands the rotator a fresh token, so it needs the same
		// standing as an issue (issue #2286): an operator cannot rotate an
		// owner-issued agent credential into their own hands.
		if err := issuerCoversTargetTx(ctx, tx, actor, principalID); err != nil {
			return err
		}
		now := credentialNow().Truncate(time.Millisecond)
		var exp *time.Time
		if expiresAt.Valid {
			e := time.UnixMilli(expiresAt.Int64)
			if !e.After(now) {
				return ErrCredentialExpired
			}
			exp = &e
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), credentialID)
		if err != nil {
			return fmt.Errorf("store: rotate credential: revoke old: %w", err)
		}
		// BEGIN IMMEDIATE already serializes this against other writers, so
		// exactly one row changes. Checking anyway means a second credential
		// can never be issued for one revocation even if that ever changes.
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: rotate credential: revoke old: %w", err)
		} else if n != 1 {
			return ErrCredentialRevoked
		}
		if err := revokeHeldPrivateCall(ctx, tx, principalID, 0, credentialID, now); err != nil {
			return err
		}
		// The replacement is issued by whoever rotates it, not by the
		// maker of the one it replaces (issue #1024), and it is made with
		// the credential the rotator acts with (issue #3415): rotating a
		// credential through itself keeps its maker behind it.
		// The caller (act_as_members) receives the new token, so it is made
		// by another whatever the old one was: rotating a person's own
		// sign-in must not hand an operator a self-made credential (issue
		// #2042).
		madeWith, err := madeWithTx(ctx, tx, issuerOf(actor))
		if err != nil {
			return err
		}
		c, err := insertCredentialTx(ctx, tx, principalID, label, token, now, exp, time.Duration(renewMs.Int64)*time.Millisecond, issuerOf(actor), madeByAnother, madeWith)
		if err != nil {
			return err
		}
		// The replacement keeps the old one's idle bound, so a rotated
		// browser session is still a session (issue #866): still gated by
		// recent auth and still ended when password-only stops.
		if err := carryIdleBoundTx(ctx, tx, &c, idleMs, expiresAt, now); err != nil {
			return err
		}
		out = c
		detail := credentialDetail(c.ID, c.Label) + fmt.Sprintf(" replaces=%d", credentialID)
		if err := appendAuditEventTx(ctx, tx, actor, "credential_rotated", principalActor(principalID), detail, now); err != nil {
			return err
		}
		// The old credential is dead as of this transaction, and so are its
		// sessions; they are not carried over to the new one.
		if err := endCredentialNotificationsTx(ctx, tx, actor, credentialID, now); err != nil {
			return err
		}
		return endCredentialSessionsTx(ctx, tx, actor, credentialID, SessionEndedByRevocation, now, &runs)
	})
	if err != nil {
		return schema.CredentialV1{}, "", err
	}
	s.announceRunsEnded(runs)
	return out, token, nil
}

// RevokeCredential sets revoked_at on a credential, keeping the row. Revoking
// an already-revoked credential succeeds and changes nothing (the original
// revoked_at stands and no second audit event is written). A credential_revoked
// audit event is appended in the same transaction as the first revocation.
// It returns ErrCredentialNotFound for an unknown id. The principal's open
// device links close with it (issue #712, design §6.2: revocation is an
// invalidator), each audited sign_in_link_closed with
// reason=credential_revoked: a thief who held the credential inside its
// proof window may have made some, and revoking it must end them too.
func (s *Store) RevokeCredential(ctx context.Context, actor string, credentialID int64, forbidOwner ...bool) error {
	hideOwner := len(forbidOwner) > 0 && forbidOwner[0]
	return s.revokeCredential(ctx, actor, credentialID, 0, "", SignInLinkCloseCredentialRevoked, hideOwner, schema.PermManageMembers)
}

// RevokeOwnCredential is RevokeCredential for a caller signing itself out
// (issue #439): credentialID must be the credential the request authenticated
// with, which the caller takes from the request, never from its body. The
// audit detail carries reason=self. The last operator guard applies as to any
// revocation. Signing out also closes, in the same transaction, every device
// link the principal has open (issue #712, design §7.2: a sign-out ends
// the ways in it would otherwise leave behind), each audited
// sign_in_link_closed with reason=signed_out; the recent-password proof
// ends with the credential it is bound to.
func (s *Store) RevokeOwnCredential(ctx context.Context, actor string, credentialID int64) error {
	return s.revokeCredential(ctx, actor, credentialID, 0, "self", SignInLinkCloseSignedOut, false, "")
}

// RevokeCredentialOf is RevokeOwnCredential for a person ending one of their
// sign-ins by id (issue #496): credentialID is revoked only if it belongs to
// principalID, the caller. One that belongs to anyone else is
// ErrCredentialNotFound, exactly as an id that was never issued, and nothing
// is written. The audit detail carries reason=self, and the last operator
// guard applies. As for RevokeCredential, the person's open device links
// close with it (reason=credential_revoked): ending a sign-in they do not
// recognize must also end the links it may have made.
func (s *Store) RevokeCredentialOf(ctx context.Context, actor string, principalID, credentialID int64) error {
	if principalID <= 0 {
		// Fail closed: with no owner, revokeCredential would revoke anyone's.
		return ErrCredentialNotFound
	}
	return s.revokeCredential(ctx, actor, credentialID, principalID, "self", SignInLinkCloseCredentialRevoked, false, "")
}

// revokeCredential is RevokeCredential with a reason for the audit detail,
// none when empty. An owner above zero limits it to that principal's
// credentials: another's is ErrCredentialNotFound. When forbidOwner is true, a
// credential belonging to an owner also returns ErrCredentialNotFound (issue
// #790, ADR-010 §4.1). The principal's open device links close with it,
// audited with linkReason. Only a member has any, so for anyone else this
// closes nothing. A non-empty needs is a permission the actor must hold in
// this transaction (RevokeCredential's manage_members, G04); the self-service
// revocations pass none, a person ending their own sign-in needs no permission.
func (s *Store) revokeCredential(ctx context.Context, actor string, credentialID, owner int64, reason, linkReason string, forbidOwner bool, needs schema.Permission) error {
	var runs []EndedRun
	var guests []EndedGuest
	err := s.withPrivateCallTx(ctx, func(tx execer) error {
		runs, guests = nil, nil
		if needs != "" {
			if err := requireActorPermissionTx(ctx, tx, actor, needs); err != nil {
				return err
			}
			var err error
			if forbidOwner, err = forbidOwnerTx(ctx, tx, actor, forbidOwner); err != nil {
				return err
			}
		}
		var (
			principalID        int64
			label, role, scope string
			targetOwner        bool
			revokedAt          sql.NullInt64
			disabledAt         sql.NullInt64
		)
		switch err := tx.QueryRowContext(ctx,
			`SELECT c.principal_id, c.label, c.revoked_at, p.role, p.owner, p.disabled_at, c.scope
			 FROM credentials c JOIN principals p ON p.id = c.principal_id WHERE c.id = ?`, credentialID,
		).Scan(&principalID, &label, &revokedAt, &role, &targetOwner, &disabledAt, &scope); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrCredentialNotFound
		case err != nil:
			return fmt.Errorf("store: revoke credential: read: %w", err)
		}
		if owner > 0 && principalID != owner {
			return ErrCredentialNotFound
		}
		if forbidOwner && Role(role) == RoleOperator && targetOwner {
			return ErrCredentialNotFound
		}
		if revokedAt.Valid {
			return nil
		}
		now := credentialNow().Truncate(time.Millisecond)
		// Refuse to revoke the last live credential any enabled owner
		// holds: nobody could sign in afterwards (see ErrLastOperator). A
		// setup credential is no sign-in and the guard never counts one
		// (liveOperatorCredentialsTx), so ending it, by Skip on the setup
		// page say (ADR-011 item 2.1), leaves the count as it was and is
		// not refused.
		if Role(role) == RoleOperator && targetOwner && !disabledAt.Valid && schema.CredentialScope(scope) != schema.CredentialScopeSetup {
			others, err := liveOperatorCredentialsTx(ctx, tx, 0, credentialID, 0, now)
			if err != nil {
				return err
			}
			if others == 0 {
				return ErrLastOperator
			}
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now.UnixMilli(), credentialID)
		if err != nil {
			return fmt.Errorf("store: revoke credential: %w", err)
		}
		// Same guard as rotation: no audit event unless this call revoked it.
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: revoke credential: %w", err)
		} else if n != 1 {
			return nil
		}
		if err := revokeHeldPrivateCall(ctx, tx, principalID, 0, credentialID, now); err != nil {
			return err
		}
		detail := credentialDetail(credentialID, label)
		if reason != "" {
			detail += " reason=" + reason
		}
		if err := appendAuditEventTx(ctx, tx, actor, "credential_revoked",
			principalActor(principalID), detail, now); err != nil {
			return err
		}
		// Its sessions end with it, in this transaction (issue #265).
		if err := endCredentialNotificationsTx(ctx, tx, actor, credentialID, now); err != nil {
			return err
		}
		if err := endCredentialSessionsTx(ctx, tx, actor, credentialID, SessionEndedByRevocation, now, &runs); err != nil {
			return err
		}
		if err := closeDeviceLinksTx(ctx, tx, actor, principalID, linkReason, now); err != nil {
			return err
		}
		// A guest's one credential is its visit (issue #705, design B4):
		// signing out is End visit, and an operator's revoke ends it too.
		end := schema.GuestEndOperator
		if reason == "self" {
			end = schema.GuestEndVisit
		}
		return endIfGuestTx(ctx, tx, actor, principalID, end, now, &runs, &guests)
	})
	if err != nil {
		return err
	}
	s.announceRunsEnded(runs)
	s.announceGuestsEnded(guests)
	return nil
}
