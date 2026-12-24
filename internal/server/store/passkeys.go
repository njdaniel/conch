package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Passkeys (ADR-025, docs/design/passkeys.md §4, §7, §8.4, §9.3; issue
// #3084, PK3): their storage, registration, listing, renaming and removal,
// and every rule that removes them. Nothing here signs anyone in or writes a
// proof with a passkey (PK4, PK5): those read the columns this file writes
// and the paths that clear them.
//
// A passkey row is never deleted. Removal sets removed_at, so its credential
// id stays taken (a removed passkey never comes back under the same id) and
// the audit trail can still name it. Every rule below reads only live rows
// (removed_at IS NULL).
//
// Removing a passkey ends what it made (M7): in the same transaction every
// credential it minted (credentials.minted_by_passkey_id) is revoked and
// every proof it made (credentials.recent_auth_passkey_id) is cleared, and
// the removal follows registered_by_passkey_id down, transitively, doing the
// same for every passkey registered under it (R1 c). Each removal is audited
// passkey_removed and leaves the holder an account notice.

// passkeysMigrationStatements make the passkeys table and the columns of
// principals and credentials the passkey rules read (design §9.3). Nothing
// is backfilled: no passkey exists before it, and every existing credential
// was minted without one and holds no passkey proof.
//
// credentials.mint_factors (design §9.3) is not added here: no path in this
// slice mints a credential, and the column it would extend (#2989 P2) was
// withdrawn with ADR-012's password-only kept amendment. PK4 adds what it
// needs when it mints.
var passkeysMigrationStatements = []string{
	`CREATE TABLE passkeys (
	id                       INTEGER PRIMARY KEY,
	principal_id             INTEGER NOT NULL REFERENCES principals (id),
	credential_id            BLOB    NOT NULL UNIQUE,
	rp_id                    TEXT    NOT NULL,
	public_key               BLOB    NOT NULL,
	algorithm                INTEGER NOT NULL,
	sign_count               INTEGER NOT NULL DEFAULT 0 CHECK (sign_count >= 0),
	aaguid                   BLOB    NOT NULL,
	backup_eligible          INTEGER NOT NULL CHECK (backup_eligible IN (0, 1)),
	backed_up                INTEGER NOT NULL CHECK (backed_up IN (0, 1) AND (backed_up = 0 OR backup_eligible = 1)),
	uv_at_registration       INTEGER NOT NULL CHECK (uv_at_registration IN (0, 1)),
	transports               TEXT    NOT NULL DEFAULT '',
	label                    TEXT    NOT NULL,
	added_by_credential_id   INTEGER,
	added_from               TEXT    NOT NULL DEFAULT '',
	registered_with          TEXT    NOT NULL CHECK (registered_with IN ('setup', 'password', 'two_factor', 'passkey')),
	registered_by_passkey_id INTEGER REFERENCES passkeys (id),
	operator_confirmed       INTEGER NOT NULL CHECK (operator_confirmed IN (0, 1)),
	created_at               INTEGER NOT NULL,
	last_used_at             INTEGER,
	removed_at               INTEGER,
	removed_reason           TEXT,
	CHECK (registered_with <> 'setup' OR registered_by_passkey_id IS NULL),
	CHECK (registered_with <> 'passkey' OR registered_by_passkey_id IS NOT NULL),
	CHECK (registered_by_passkey_id IS NULL OR registered_by_passkey_id <> id)
)`,
	`CREATE INDEX passkeys_live_principal ON passkeys (principal_id) WHERE removed_at IS NULL`,
	`CREATE INDEX passkeys_parent ON passkeys (registered_by_passkey_id) WHERE registered_by_passkey_id IS NOT NULL`,
	`ALTER TABLE principals ADD COLUMN webauthn_user_handle BLOB`,
	`CREATE UNIQUE INDEX principals_webauthn_user_handle ON principals (webauthn_user_handle) WHERE webauthn_user_handle IS NOT NULL`,
	`ALTER TABLE principals ADD COLUMN passkey_enrolled_at INTEGER`,
	`ALTER TABLE credentials ADD COLUMN minted_by_passkey_id INTEGER`,
	`ALTER TABLE credentials ADD COLUMN recent_auth_passkey_id INTEGER`,
	`CREATE INDEX credentials_minted_by_passkey ON credentials (minted_by_passkey_id) WHERE minted_by_passkey_id IS NOT NULL`,
	`CREATE INDEX credentials_recent_auth_passkey ON credentials (recent_auth_passkey_id) WHERE recent_auth_passkey_id IS NOT NULL`,
}

// MaxPasskeysPerPrincipal bounds one principal's live passkeys: a
// subject-bound assertion's allowCredentials carries at most
// schema.MaxPasskeyCredentials of them (internal/webauthn refuses more).
const MaxPasskeysPerPrincipal = schema.MaxPasskeyCredentials

// webauthnUserHandleBytes is the length of a principal's WebAuthn user
// handle: random, never the row id or the name (design §9.3).
const webauthnUserHandleBytes = 32

// Audit actions of the passkey store. None carries a credential id, a key,
// a user handle or a challenge.
const (
	// AuditPasskeyAdded is a passkey registered: subject the principal,
	// detail the passkey's row id, how it was registered and its parent.
	AuditPasskeyAdded = "passkey_added"
	// AuditPasskeyRemoved is a passkey removed: subject its principal,
	// detail its row id, the reason, and how many credentials it minted
	// were revoked and proofs it made were cleared.
	AuditPasskeyRemoved = "passkey_removed"
	// AuditPasskeyRenamed is a passkey's label changed by its holder.
	AuditPasskeyRenamed = "passkey_renamed"
	// AuditPasskeySettings is the relying party a start recorded, when it
	// differs from the last one's (or on the first start with one).
	AuditPasskeySettings = "passkey_settings"
)

// Reasons a passkey is removed, as passkey_removed records them.
const (
	PasskeyRemovedByHolder   = "removed"
	PasskeyRemovedByOther    = "removed_by_other"
	PasskeyRemovedChain      = "registered_under_removed"
	PasskeyRemovedPromoted   = "promoted"
	PasskeyRemovedPassword   = "password_changed"
	PasskeyRemovedSignOut    = "signed_out_everywhere"
	PasskeyRemovedReset      = "password_reset"
	PasskeyRemovedRestore    = "restore"
	PasskeyRemovedTOTP       = "two_factor_removed" //nolint:gosec // G101: a removal reason, not a credential
	PasskeyRemovedRecover    = "operator_recovered"
	settingPasskeyRPID       = "passkey_rp_id" //nolint:gosec // G101: a server_settings key, not a credential
	settingPasskeyOrigin     = "passkey_origin"
	passkeyMaxTransportsJoin = schema.MaxPasskeyTransports
)

var (
	// ErrPasskeyNotFound is a passkey that is not live, or not the
	// caller's (or the target's), or never existed: one answer for all.
	ErrPasskeyNotFound = errors.New("store: passkey not found")
	// ErrPasskeyCredentialTaken is a registration whose credential id is
	// already stored, for anyone (WebAuthn L3 §7.1 step 23, design §8.4).
	ErrPasskeyCredentialTaken = errors.New("store: this passkey is already registered")
	// ErrPasskeyNotAllowed is a registration by someone who may not add a
	// passkey: a guest, an agent, a person with no password, a credential
	// that is not a full sign-in session the person made themself, or an
	// operator who is not enrolled or whose proof was not two-factor.
	ErrPasskeyNotAllowed = errors.New("store: this account may not add a passkey here")
	// ErrPasskeyLimit is a registration past MaxPasskeysPerPrincipal.
	ErrPasskeyLimit = errors.New("store: too many passkeys")
	// ErrPasskeyLastFactor is an operator's removal of their own passkey
	// that would leave them no usable second factor, decided after the
	// registration chain is followed (design §3.2, P1).
	ErrPasskeyLastFactor = errors.New("store: this would remove the operator's last usable second factor")
)

// Passkey is a live passkey as the store keeps it.
type Passkey struct {
	ID, PrincipalID   int64
	CredentialID      []byte
	RPID              string
	PublicKey         []byte
	Algorithm         int64
	SignCount         uint32
	BackupEligible    bool
	BackedUp          bool
	UserVerifying     bool
	Transports        []string
	Label, AddedFrom  string
	RegisteredWith    schema.PasskeyRegisteredWith
	RegisteredBy      int64 // 0 when it has no parent
	OperatorConfirmed bool
	CreatedAt         time.Time
	LastUsedAt        *time.Time
}

// Wire is the passkey as its holder (or an operator acting for them) sees
// it: usable when it belongs to rpID, the RP ID the server runs with.
func (p Passkey) Wire(rpID string) schema.PasskeyV1 {
	out := schema.PasskeyV1{
		ID: p.ID, Label: p.Label, CreatedAt: schema.NewTimestamp(p.CreatedAt), AddedFrom: p.AddedFrom,
		RegisteredWith: p.RegisteredWith, BackupEligible: p.BackupEligible, BackedUp: p.BackedUp,
		UserVerifying: p.UserVerifying, Transports: slices.Clone(p.Transports),
		Usable: rpID != "" && p.RPID == rpID,
	}
	if p.RegisteredBy != 0 {
		parent := p.RegisteredBy
		out.RegisteredBy = &parent
	}
	if p.LastUsedAt != nil {
		ts := schema.NewTimestamp(*p.LastUsedAt)
		out.LastUsedAt = &ts
	}
	return out
}

const passkeyColumns = `id, principal_id, credential_id, rp_id, public_key, algorithm, sign_count, backup_eligible, backed_up,
	uv_at_registration, transports, label, added_from, registered_with, registered_by_passkey_id, operator_confirmed,
	created_at, last_used_at`

func scanPasskey(sc interface{ Scan(...any) error }) (Passkey, error) {
	var (
		p          Passkey
		signCount  int64
		transports string
		with       string
		parent     sql.NullInt64
		created    int64
		lastUsed   sql.NullInt64
	)
	if err := sc.Scan(&p.ID, &p.PrincipalID, &p.CredentialID, &p.RPID, &p.PublicKey, &p.Algorithm, &signCount,
		&p.BackupEligible, &p.BackedUp, &p.UserVerifying, &transports, &p.Label, &p.AddedFrom, &with, &parent,
		&p.OperatorConfirmed, &created, &lastUsed); err != nil {
		return Passkey{}, err
	}
	p.SignCount = uint32(signCount) //nolint:gosec // G115: stored from a uint32 and checked non-negative
	p.Transports = splitTransports(transports)
	p.RegisteredWith = schema.PasskeyRegisteredWith(with)
	p.RegisteredBy = parent.Int64
	p.CreatedAt = time.UnixMilli(created)
	p.LastUsedAt = millisPtr(lastUsed)
	return p, nil
}

func splitTransports(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// livePasskeysTx lists principalID's live passkeys, oldest first.
func livePasskeysTx(ctx context.Context, tx execer, principalID int64) ([]Passkey, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+passkeyColumns+` FROM passkeys WHERE principal_id = ? AND removed_at IS NULL ORDER BY id`, principalID)
	if err != nil {
		return nil, fmt.Errorf("store: list passkeys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Passkey{}
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list passkeys: scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list passkeys: %w", err)
	}
	return out, nil
}

// ListPasskeys returns principalID's live passkeys, usable or not, oldest
// first; never nil.
func (s *Store) ListPasskeys(ctx context.Context, principalID int64) ([]Passkey, error) {
	return livePasskeysTx(ctx, s.db, principalID)
}

// passkeyChain is the registration chain of roots among live (design §7.1):
// the roots and, transitively, every passkey registered under one of them
// (registered_by_passkey_id). Only passkeys of live are reached, so a chain
// never leaves the principal. The result is sorted.
func passkeyChain(live []Passkey, roots []int64) []int64 {
	in := make(map[int64]bool, len(live))
	known := make(map[int64]bool, len(live))
	for _, p := range live {
		known[p.ID] = true
	}
	for _, r := range roots {
		if known[r] {
			in[r] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range live {
			if !in[p.ID] && p.RegisteredBy != 0 && in[p.RegisteredBy] {
				in[p.ID], changed = true, true
			}
		}
	}
	out := make([]int64, 0, len(in))
	for id := range in {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// usableAfter reports whether an operator with totp (a confirmed TOTP)
// keeps a usable second factor once removed are gone from live: a TOTP, or
// a remaining passkey of rpID confirmed for operator use (design §3.2).
func usableAfter(live []Passkey, removed []int64, totp bool, rpID string) bool {
	if totp {
		return true
	}
	for _, p := range live {
		if !slices.Contains(removed, p.ID) && p.OperatorConfirmed && rpID != "" && p.RPID == rpID {
			return true
		}
	}
	return false
}

// removePasskeysTx removes ids, live passkeys of principalID, in the
// caller's transaction: each is marked removed with reason (the first of
// ids keeps reason; the rest, when chain is true, are recorded as
// registered under a removed one), every live credential it minted is
// revoked and every proof it made cleared, passkey_removed is audited with
// the counts, and the holder gets a passkey_removed notice naming byName
// (empty when they removed it themself). ids must already be the whole
// chain (passkeyChain).
func removePasskeysTx(ctx context.Context, tx execer, actor string, principalID int64, ids []int64, roots []int64,
	reason, byName string, now time.Time, runs *[]EndedRun,
) error {
	for _, id := range ids {
		why := reason
		if !slices.Contains(roots, id) {
			why = PasskeyRemovedChain
		}
		label, revoked, cleared, err := retirePasskeyTx(ctx, tx, actor, principalID, id, why, now, runs)
		if err != nil {
			return err
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditPasskeyRemoved, principalActor(principalID),
			fmt.Sprintf("passkey=%d reason=%s credentials_revoked=%d proofs_cleared=%d", id, why, revoked, cleared), now); err != nil {
			return err
		}
		if err := passkeyRemovedNoticeTx(ctx, tx, principalID, byName, label, now); err != nil {
			return err
		}
	}
	return nil
}

// removePasskeysSummarizedTx is removePasskeysTx for a removal that is a
// consequence of another change (an operator removing their TOTP): each of
// ids is retired as removePasskeysTx retires it, but the removal leaves one
// passkey_removed audit row, with the count, and one notice, naming the
// passkey when there was one alone. Nothing is written when ids is empty.
func removePasskeysSummarizedTx(ctx context.Context, tx execer, actor string, principalID int64, ids []int64, roots []int64,
	reason string, now time.Time, runs *[]EndedRun,
) error {
	if len(ids) == 0 {
		return nil
	}
	var (
		label   string
		revoked int
		cleared int64
	)
	for _, id := range ids {
		why := reason
		if !slices.Contains(roots, id) {
			why = PasskeyRemovedChain
		}
		l, r, c, err := retirePasskeyTx(ctx, tx, actor, principalID, id, why, now, runs)
		if err != nil {
			return err
		}
		label, revoked, cleared = l, revoked+r, cleared+c
	}
	if len(ids) > 1 {
		label = ""
	}
	strs := make([]string, len(ids))
	for i, id := range ids {
		strs[i] = strconv.FormatInt(id, 10)
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditPasskeyRemoved, principalActor(principalID),
		fmt.Sprintf("passkeys=%d ids=%s reason=%s credentials_revoked=%d proofs_cleared=%d",
			len(ids), strings.Join(strs, ","), reason, revoked, cleared), now); err != nil {
		return err
	}
	return passkeyRemovedNoticeTx(ctx, tx, principalID, "", label, now)
}

// retirePasskeyTx marks live passkey id of principalID removed with why,
// revokes every live credential it minted and clears every proof it made.
// It returns the passkey's label and the counts; it writes no audit row and
// no notice.
func retirePasskeyTx(ctx context.Context, tx execer, actor string, principalID, id int64, why string, now time.Time, runs *[]EndedRun) (string, int, int64, error) {
	var label string
	switch err := tx.QueryRowContext(ctx,
		`UPDATE passkeys SET removed_at = ?, removed_reason = ? WHERE id = ? AND principal_id = ? AND removed_at IS NULL RETURNING label`,
		now.UnixMilli(), why, id, principalID).Scan(&label); {
	case errors.Is(err, sql.ErrNoRows):
		return "", 0, 0, ErrPasskeyNotFound
	case err != nil:
		return "", 0, 0, fmt.Errorf("store: remove passkey: %w", err)
	}
	// The where is built from one integer, never from input text.
	revoked, err := revokeCredentialsWhereTx(ctx, tx, actor, principalID, 0,
		"minted_by_passkey_id = "+strconv.FormatInt(id, 10),
		"passkey removed", SessionEndedByRevocation, now, runs)
	if err != nil {
		return "", 0, 0, err
	}
	res, err := tx.ExecContext(ctx, clearRecentAuthSQL+" WHERE recent_auth_passkey_id = ?", id)
	if err != nil {
		return "", 0, 0, fmt.Errorf("store: remove passkey: clear proofs: %w", err)
	}
	cleared, err := res.RowsAffected()
	if err != nil {
		return "", 0, 0, fmt.Errorf("store: remove passkey: clear proofs: %w", err)
	}
	return label, len(revoked), cleared, nil
}

// passkeyRemovedNoticeTx leaves principalID a passkey_removed notice naming
// the passkey (label, empty when it stands for several) and who removed it
// (byName, empty for the holder or a consequence of their own change).
func passkeyRemovedNoticeTx(ctx context.Context, tx execer, principalID int64, byName, label string, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO account_notices (principal_id, kind, by_name, at, device_name) VALUES (?, ?, ?, ?, ?)`,
		principalID, string(schema.AccountNoticeKindPasskeyRemoved), byName, now.UnixMilli(), label); err != nil {
		return fmt.Errorf("store: remove passkey: notice: %w", err)
	}
	return nil
}

// twoFactorPasskeyChainTx is principalID's live passkeys (live), those
// registered with two_factor (the roots) and, with them, every passkey
// registered under one of them (ids, sorted).
func twoFactorPasskeyChainTx(ctx context.Context, tx execer, principalID int64) (live []Passkey, roots, ids []int64, err error) {
	live, err = livePasskeysTx(ctx, tx, principalID)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, k := range live {
		if k.RegisteredWith == schema.PasskeyRegisteredWithTwoFactor {
			roots = append(roots, k.ID)
		}
	}
	return live, roots, passkeyChain(live, roots), nil
}

// operatorFactorRequiredTx reports, in tx, whether operator principalID
// must keep a usable second factor to sign in: always where the server
// requires the authenticator (read through the stored flag, so a required
// process's mark applies), and where operators sign in like members only
// once they have enrolled a passkey (passkey_enrolled_at), which, like a
// confirmed TOTP, is asked for at sign-in whatever the setting. An operator
// who has neither signs in with the password alone there, so no passkey
// removal can leave them without a factor the server requires.
func operatorFactorRequiredTx(ctx context.Context, tx execer, principalID int64) (bool, error) {
	asMembers, err := operatorsAsMembersTx(ctx, tx)
	if err != nil || !asMembers {
		return true, err
	}
	var enrolled bool
	if err := tx.QueryRowContext(ctx, "SELECT passkey_enrolled_at IS NOT NULL FROM principals WHERE id = ?", principalID).Scan(&enrolled); err != nil {
		return true, fmt.Errorf("store: passkey enrolled: %w", err)
	}
	return enrolled, nil
}

// removeAllPasskeysTx removes every live passkey of principalID with
// reason, as removePasskeysTx does, and returns their ids.
func removeAllPasskeysTx(ctx context.Context, tx execer, actor string, principalID int64, reason, byName string, now time.Time, runs *[]EndedRun) ([]int64, error) {
	live, err := livePasskeysTx(ctx, tx, principalID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(live))
	for i, p := range live {
		ids[i] = p.ID
	}
	if err := removePasskeysTx(ctx, tx, actor, principalID, ids, ids, reason, byName, now, runs); err != nil {
		return nil, err
	}
	return ids, nil
}

// removeUnkeptPasskeysTx is what a password change and the holder's own
// sign-out everywhere do to their passkeys (design §7.1, R1, R2, F1): for a
// member every live passkey not named in keep, for an operator every live
// passkey registered with two_factor not named in keep, whatever its
// parent, each with its chain, so a child named without its parent goes
// with it. Ids in keep that are not the principal's live passkeys are
// passed over silently, as unknown ids are. It returns what it removed,
// never nil.
func removeUnkeptPasskeysTx(ctx context.Context, tx execer, actor string, p Principal, keep []int64, reason string, now time.Time, runs *[]EndedRun) ([]int64, error) {
	live, err := livePasskeysTx(ctx, tx, p.ID)
	if err != nil {
		return nil, err
	}
	var roots []int64
	for _, k := range live {
		if slices.Contains(keep, k.ID) {
			continue
		}
		if p.Role == RoleOperator && k.RegisteredWith != schema.PasskeyRegisteredWithTwoFactor {
			continue
		}
		roots = append(roots, k.ID)
	}
	ids := passkeyChain(live, roots)
	if ids == nil {
		ids = []int64{}
	}
	if err := removePasskeysTx(ctx, tx, actor, p.ID, ids, roots, reason, "", now, runs); err != nil {
		return nil, err
	}
	return ids, nil
}

// removeTwoFactorPasskeysTx is an operator's recovery-code reset (design
// §7.1): every live passkey registered with two_factor, whatever its
// parent, with its chain, and no keep list. Setup roots and the passkeys
// registered under them with a passkey's own proof stay. (The reset that
// completes with a passkey keeps that one: PK4.)
func removeTwoFactorPasskeysTx(ctx context.Context, tx execer, actor string, principalID int64, now time.Time, runs *[]EndedRun) ([]int64, error) {
	return removeUnkeptPasskeysTx(ctx, tx, actor, Principal{ID: principalID, Role: RoleOperator}, nil, PasskeyRemovedReset, now, runs)
}

// passkeyRegistrant is what a registration was authorised by, read in the
// registering transaction (design §8.4, §7.1 P3).
type passkeyRegistrant struct {
	principal         Principal
	credentialLabel   string
	registeredWith    schema.PasskeyRegisteredWith
	parent            int64
	operatorConfirmed bool
	live              []Passkey
}

// passkeyRegistrantTx decides, in tx, whether credentialID of principalID
// may register a passkey now, and how (design §9.4, §8.4): a person (not a
// guest or an agent), enabled and not hidden, with a password; the
// credential a live, full-scope sign-in session the person made themself
// (self_made), holding a standing proof. The proof decides the rest:
//
//   - a proof made with a passkey (recent_auth_passkey_id, PK5) registers
//     with "passkey", that passkey the parent; it must be live and the
//     principal's, and for an operator usable and confirmed for operator use;
//   - otherwise an operator needs a confirmed TOTP, and the proof made after
//     it was confirmed (so a password-only proof from before is no
//     two-factor proof): "two_factor";
//   - otherwise a member's password proof: "password".
//
// Without a passkey in the proof, the parent is the passkey that minted the
// session, if any (P3). An operator must also be enrolled. Each failure is
// ErrPasskeyNotAllowed, a missing proof ErrReauthRequired, a dead
// credential ErrLoginStale.
func passkeyRegistrantTx(ctx context.Context, tx execer, principalID, credentialID int64, rpID string, now time.Time) (passkeyRegistrant, error) {
	p, err := passwordPrincipalTx(ctx, tx, principalID)
	switch {
	case errors.Is(err, ErrPasswordNotAllowed), errors.Is(err, ErrGuestNotAllowed):
		return passkeyRegistrant{}, ErrPasskeyNotAllowed
	case err != nil:
		return passkeyRegistrant{}, err
	}
	cred, err := callerCredentialTx(ctx, tx, principalID, credentialID, now)
	if err != nil {
		return passkeyRegistrant{}, err
	}
	if cred.scope != schema.CredentialScopeFull || !cred.session {
		return passkeyRegistrant{}, ErrPasskeyNotAllowed
	}
	var (
		label                             string
		selfMade, hasPassword             bool
		recent, proofPasskey, mintPasskey sql.NullInt64
		enrolledMark, totpAt, recentSince sql.NullInt64
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT c.label, c.self_made, c.recent_auth_until, c.recent_auth_since, c.recent_auth_passkey_id, c.minted_by_passkey_id,
		        EXISTS (SELECT 1 FROM passwords pw WHERE pw.principal_id = p.id), p.passkey_enrolled_at,
		        (SELECT t.enrolled_at FROM totp t WHERE t.principal_id = p.id AND t.secret IS NOT NULL AND t.enrolled_at IS NOT NULL)
		 FROM credentials c JOIN principals p ON p.id = c.principal_id WHERE c.id = ?`, credentialID,
	).Scan(&label, &selfMade, &recent, &recentSince, &proofPasskey, &mintPasskey, &hasPassword, &enrolledMark, &totpAt); err != nil {
		return passkeyRegistrant{}, fmt.Errorf("store: passkey registrant: %w", err)
	}
	if !selfMade || !hasPassword {
		return passkeyRegistrant{}, ErrPasskeyNotAllowed
	}
	if !recent.Valid || recent.Int64 <= now.UnixMilli() {
		return passkeyRegistrant{}, ErrReauthRequired
	}
	live, err := livePasskeysTx(ctx, tx, principalID)
	if err != nil {
		return passkeyRegistrant{}, err
	}
	liveOf := func(id int64) (Passkey, bool) {
		for _, k := range live {
			if k.ID == id {
				return k, true
			}
		}
		return Passkey{}, false
	}
	operator := p.Role == RoleOperator
	out := passkeyRegistrant{principal: p, credentialLabel: label, operatorConfirmed: operator, live: live}
	switch {
	case proofPasskey.Valid:
		k, ok := liveOf(proofPasskey.Int64)
		if !ok || (operator && (!k.OperatorConfirmed || rpID == "" || k.RPID != rpID)) {
			// A proof whose passkey is gone was cleared with it; one that
			// does not count for this account proves nothing here.
			return passkeyRegistrant{}, ErrReauthRequired
		}
		out.registeredWith, out.parent = schema.PasskeyRegisteredWithPasskey, k.ID
	case operator:
		// When the proof was made: recent_auth_since. A proof slides on use
		// (ADR-012 step-up amendment, item 3), so its end says nothing
		// exact of its start; only a proof made before the column existed
		// has none, and that one never slides, so its end less the
		// lifetime is when it was made.
		madeAt := recent.Int64 - schema.RecentAuthLifetimeSeconds*1000
		if recentSince.Valid {
			madeAt = recentSince.Int64
		}
		if !totpAt.Valid || madeAt <= totpAt.Int64 {
			return passkeyRegistrant{}, ErrPasskeyNotAllowed
		}
		out.registeredWith = schema.PasskeyRegisteredWithTwoFactor
	default:
		out.registeredWith = schema.PasskeyRegisteredWithPassword
	}
	if operator && !totpAt.Valid && !enrolledMark.Valid {
		return passkeyRegistrant{}, ErrPasskeyNotAllowed
	}
	if out.parent == 0 && mintPasskey.Valid {
		if _, ok := liveOf(mintPasskey.Int64); ok {
			out.parent = mintPasskey.Int64
		}
	}
	return out, nil
}

// PasskeyRegistrationStart is what beginning a registration needs: the
// principal's WebAuthn user handle (made now if it had none), its name, and
// the credential ids and transports of its live passkeys (the options'
// excludeCredentials).
type PasskeyRegistrationStart struct {
	UserHandle []byte
	Name       string
	Existing   []Passkey
}

// BeginPasskeyRegistration checks, as RegisterPasskey will again, that
// credentialID of principalID may register a passkey now
// (passkeyRegistrantTx), and that the principal is under
// MaxPasskeysPerPrincipal (ErrPasskeyLimit). It gives the principal a
// WebAuthn user handle if it has none: 32 random bytes, kept for good.
func (s *Store) BeginPasskeyRegistration(ctx context.Context, principalID, credentialID int64, rpID string, now time.Time) (PasskeyRegistrationStart, error) {
	now = now.Truncate(time.Millisecond)
	var out PasskeyRegistrationStart
	err := s.withImmediateTx(ctx, func(tx execer) error {
		reg, err := passkeyRegistrantTx(ctx, tx, principalID, credentialID, rpID, now)
		if err != nil {
			return err
		}
		if len(reg.live) >= MaxPasskeysPerPrincipal {
			return ErrPasskeyLimit
		}
		handle, err := userHandleTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		out = PasskeyRegistrationStart{UserHandle: handle, Name: reg.principal.Name, Existing: reg.live}
		return nil
	})
	return out, err
}

// userHandleTx returns principalID's WebAuthn user handle, making it first
// if it has none.
func userHandleTx(ctx context.Context, tx execer, principalID int64) ([]byte, error) {
	var handle []byte
	if err := tx.QueryRowContext(ctx, "SELECT webauthn_user_handle FROM principals WHERE id = ?", principalID).Scan(&handle); err != nil {
		return nil, fmt.Errorf("store: user handle: %w", err)
	}
	if len(handle) > 0 {
		return handle, nil
	}
	handle = make([]byte, webauthnUserHandleBytes)
	if _, err := rand.Read(handle); err != nil {
		return nil, fmt.Errorf("store: user handle: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE principals SET webauthn_user_handle = ? WHERE id = ? AND webauthn_user_handle IS NULL", handle, principalID); err != nil {
		return nil, fmt.Errorf("store: user handle: %w", err)
	}
	return handle, nil
}

// PasskeyRegistration is a registration the server verified
// (internal/webauthn) outside any transaction, for the principal and the
// credential the ceremony was begun with.
type PasskeyRegistration struct {
	PrincipalID, CredentialID int64
	RPID                      string
	Label                     string
	CredentialIDBytes         []byte
	PublicKey                 []byte
	Algorithm                 int64
	SignCount                 uint32
	AAGUID                    [16]byte
	UserVerified              bool
	BackupEligible, BackedUp  bool
	Transports                []string
}

// RegisterPasskey stores a verified registration in one IMMEDIATE
// transaction that first decides again who may register and how
// (passkeyRegistrantTx), so a sign-out, a password change, a role change
// or a removal that commits while the server verified wins. A credential
// id already stored, for anyone, live or removed, is
// ErrPasskeyCredentialTaken; a principal at MaxPasskeysPerPrincipal
// ErrPasskeyLimit. passkey_added is audited and the holder gets a notice
// naming the passkey and the sign-in it was added from.
func (s *Store) RegisterPasskey(ctx context.Context, actor string, in PasskeyRegistration, now time.Time) (Passkey, error) {
	now = now.Truncate(time.Millisecond)
	if in.RPID == "" || len(in.CredentialIDBytes) == 0 || len(in.PublicKey) == 0 {
		return Passkey{}, errors.New("store: register passkey: incomplete registration")
	}
	if len(in.Transports) > passkeyMaxTransportsJoin {
		in.Transports = in.Transports[:passkeyMaxTransportsJoin]
	}
	var out Passkey
	err := s.withImmediateTx(ctx, func(tx execer) error {
		reg, err := passkeyRegistrantTx(ctx, tx, in.PrincipalID, in.CredentialID, in.RPID, now)
		if err != nil {
			return err
		}
		if len(reg.live) >= MaxPasskeysPerPrincipal {
			return ErrPasskeyLimit
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM passkeys WHERE credential_id = ?)", in.CredentialIDBytes).Scan(&taken); err != nil {
			return fmt.Errorf("store: register passkey: %w", err)
		}
		if taken {
			return ErrPasskeyCredentialTaken
		}
		if _, err := userHandleTx(ctx, tx, in.PrincipalID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO passkeys (principal_id, credential_id, rp_id, public_key, algorithm, sign_count, aaguid,
			        backup_eligible, backed_up, uv_at_registration, transports, label, added_by_credential_id, added_from,
			        registered_with, registered_by_passkey_id, operator_confirmed, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.PrincipalID, in.CredentialIDBytes, in.RPID, in.PublicKey, in.Algorithm, int64(in.SignCount), in.AAGUID[:],
			in.BackupEligible, in.BackedUp && in.BackupEligible, in.UserVerified, strings.Join(in.Transports, ","),
			in.Label, in.CredentialID, reg.credentialLabel, string(reg.registeredWith), nullableID(reg.parent),
			reg.operatorConfirmed, now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: register passkey: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: register passkey: %w", err)
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditPasskeyAdded, principalActor(in.PrincipalID),
			fmt.Sprintf("passkey=%d credential=%d registered_with=%s registered_by=%d operator_confirmed=%t",
				id, in.CredentialID, reg.registeredWith, reg.parent, reg.operatorConfirmed), now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO account_notices (principal_id, kind, by_name, at, device_name) VALUES (?, ?, ?, ?, ?)`,
			in.PrincipalID, string(schema.AccountNoticeKindPasskeyAdded), reg.credentialLabel, now.UnixMilli(), in.Label); err != nil {
			return fmt.Errorf("store: register passkey: notice: %w", err)
		}
		out, err = scanPasskey(tx.QueryRowContext(ctx, `SELECT `+passkeyColumns+` FROM passkeys WHERE id = ?`, id))
		if err != nil {
			return fmt.Errorf("store: register passkey: read back: %w", err)
		}
		// The write used the proof: it slides, in this transaction, so only
		// if the registration commits (step-up amendment, item 3).
		return slideRecentAuthTx(ctx, tx, in.CredentialID, now)
	})
	if err != nil {
		return Passkey{}, err
	}
	return out, nil
}

// RenamePasskey sets the label of principalID's live passkey passkeyID,
// audited. Another's passkey, or one not live, is ErrPasskeyNotFound.
func (s *Store) RenamePasskey(ctx context.Context, actor string, principalID, passkeyID int64, label string, now time.Time) error {
	now = now.Truncate(time.Millisecond)
	return s.withImmediateTx(ctx, func(tx execer) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE passkeys SET label = ? WHERE id = ? AND principal_id = ? AND removed_at IS NULL", label, passkeyID, principalID)
		if err != nil {
			return fmt.Errorf("store: rename passkey: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("store: rename passkey: %w", err)
		} else if n != 1 {
			return ErrPasskeyNotFound
		}
		return appendAuditEventTx(ctx, tx, actor, AuditPasskeyRenamed, principalActor(principalID), fmt.Sprintf("passkey=%d", passkeyID), now)
	})
}

// PasskeyRemoval is a removal of one passkey and its chain.
type PasskeyRemoval struct {
	// ActorID is who removes it; CredentialID the credential the request
	// came with, which must hold a standing proof.
	ActorID, CredentialID int64
	// PasskeyID is the passkey named.
	PasskeyID int64
	// Own says the route was the holder's own (DELETE
	// /v1/passkeys/mine/{id}); otherwise it is someone else's (DELETE
	// /v1/passkeys/{id}).
	Own bool
	// RPID is the RP ID the server runs with, which decides usability.
	RPID string
}

// PasskeysRemoved is what a removal did: the principal whose passkeys
// went, and every passkey removed, the chain included.
type PasskeysRemoved struct {
	PrincipalID int64
	Removed     []int64
}

// RemovePasskey removes in.PasskeyID with its chain (design §7.1, §9.4) in
// one IMMEDIATE transaction that reads everything again:
//
//   - the actor is an enabled, unhidden person whose credential is live and
//     holds a standing proof (ErrReauthRequired without one); for another's
//     passkey, where operators sign in like members, a full-scope sign-in
//     session stands in for the proof (otherPasskeysProofTx);
//   - own: the passkey must be the actor's (ErrPasskeyNotFound otherwise); an
//     operator for whom it would leave no usable second factor, after the
//     chain, where the server requires one of them (operatorFactorRequiredTx:
//     under required, or once they enrolled a passkey), gets
//     ErrPasskeyLastFactor, and nothing changes;
//   - someone else's: a member's passkey needs act_as_members, an owner's
//     or an operator's needs the actor to be an owner; anything else is
//     ErrPasskeyNotFound, so it says nothing of whose the passkey is.
//     Removing the last usable factor of the last owner who could sign in
//     is ErrLastOperator, decided after the chain;
//   - then the chain goes (removePasskeysTx).
func (s *Store) RemovePasskey(ctx context.Context, actor string, in PasskeyRemoval, now time.Time) (PasskeysRemoved, error) {
	now = now.Truncate(time.Millisecond)
	var (
		out  PasskeysRemoved
		runs []EndedRun
	)
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, runs = PasskeysRemoved{}, nil
		actorP, err := passkeyActorTx(ctx, tx, in.ActorID)
		if err != nil {
			return err
		}
		// Any removal, the holder's own or another person's, asks a
		// standing proof whatever the server's operator setting, and slides
		// it, in this transaction, so only if the removal commits. Removing
		// another's passkeys ends every sign-in they made, so a left-open or
		// stolen session must not do it unproved where operators sign in
		// like members (Nick, 2026-12-24: a fresh proof for the sensitive
		// actions on every server; only reading another's list keeps
		// otherPasskeysProofTx's session-only answer).
		if err := ownPasskeyProofTx(ctx, tx, in.ActorID, in.CredentialID, now); err != nil {
			return err
		}
		if err := slideRecentAuthTx(ctx, tx, in.CredentialID, now); err != nil {
			return err
		}
		var targetID int64
		switch err := tx.QueryRowContext(ctx, "SELECT principal_id FROM passkeys WHERE id = ? AND removed_at IS NULL", in.PasskeyID).Scan(&targetID); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrPasskeyNotFound
		case err != nil:
			return fmt.Errorf("store: remove passkey: %w", err)
		}
		if in.Own != (targetID == in.ActorID) {
			// The own route names only the caller's passkeys, and the other
			// route never the caller's own (it has no 409).
			return ErrPasskeyNotFound
		}
		target, found, err := queryPrincipal(ctx, tx, targetID)
		if err != nil {
			return err
		}
		if !found {
			return ErrPasskeyNotFound
		}
		if !in.Own {
			if target.Role == RoleOperator {
				if !actorP.IsOwner() {
					return ErrPasskeyNotFound
				}
			} else if err := actAsMembersTx(ctx, tx, in.ActorID); err != nil {
				return notFoundIfDenied(err, ErrPasskeyNotFound)
			}
		}
		live, err := livePasskeysTx(ctx, tx, targetID)
		if err != nil {
			return err
		}
		ids := passkeyChain(live, []int64{in.PasskeyID})
		if target.Role == RoleOperator {
			totp, err := totpEnrolledTx(ctx, tx, targetID)
			if err != nil {
				return err
			}
			required, err := operatorFactorRequiredTx(ctx, tx, targetID)
			if err != nil {
				return err
			}
			if required && !usableAfter(live, ids, totp, in.RPID) {
				if in.Own {
					return ErrPasskeyLastFactor
				}
				if target.Owner && target.DisabledAt == nil {
					others, err := liveOperatorCredentialsTx(ctx, tx, targetID, 0, targetID, now)
					if err != nil {
						return err
					}
					if others == 0 {
						return ErrLastOperator
					}
				}
			}
		}
		reason, byName := PasskeyRemovedByHolder, ""
		if !in.Own {
			reason, byName = PasskeyRemovedByOther, actorP.Name
		}
		if err := removePasskeysTx(ctx, tx, actor, targetID, ids, []int64{in.PasskeyID}, reason, byName, now, &runs); err != nil {
			return err
		}
		out = PasskeysRemoved{PrincipalID: targetID, Removed: ids}
		return nil
	})
	if err != nil {
		return PasskeysRemoved{}, err
	}
	s.announceRunsEnded(runs)
	return out, nil
}

// PrincipalPasskeys lists targetID's live passkeys for actorID, who must
// hold act_as_members for a member's and be an owner for an operator's or
// an owner's (design §4, §9.4); anything else, an unknown target included,
// is ErrPrincipalNotFound. The actor's credential must hold a standing
// proof, or be a full-scope sign-in session where operators sign in like
// members (otherPasskeysProofTx); ErrReauthRequired otherwise.
func (s *Store) PrincipalPasskeys(ctx context.Context, actorID, credentialID, targetID int64, now time.Time) ([]Passkey, error) {
	var out []Passkey
	err := s.withImmediateTx(ctx, func(tx execer) error {
		actorP, err := passkeyActorTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		if err := otherPasskeysProofTx(ctx, tx, actorID, credentialID, now); err != nil {
			return err
		}
		target, found, err := queryPrincipal(ctx, tx, targetID)
		switch {
		case err != nil:
			return err
		case !found, target.Kind != PrincipalHuman:
			return ErrPrincipalNotFound
		case target.Role == RoleOperator && !actorP.IsOwner():
			return ErrPrincipalNotFound
		case target.Role != RoleOperator:
			if err := actAsMembersTx(ctx, tx, actorID); err != nil {
				return notFoundIfDenied(err, ErrPrincipalNotFound)
			}
		}
		out, err = livePasskeysTx(ctx, tx, targetID)
		return err
	})
	return out, err
}

// ownPasskeyProofTx requires, in tx, a standing proof on credentialID, which
// must be actorID's (ErrLoginStale otherwise, ErrReauthRequired without the
// proof).
func ownPasskeyProofTx(ctx context.Context, tx execer, actorID, credentialID int64, now time.Time) error {
	st, err := recentAuthTx(ctx, tx, credentialID, now)
	switch {
	case err != nil:
		return err
	case st.owner != actorID:
		return ErrLoginStale
	case !st.stands:
		return ErrReauthRequired
	}
	return nil
}

// otherPasskeysProofTx is the proof reading another person's passkeys
// asks (removing them asks a standing proof on every server, RemovePasskey) (design §9.4; routes in recentAuthRoutes). Where operators
// sign in like members (ADR-012 amendment, issue #3093; read here through
// the stored flag, so a required process's mark applies) no route of that
// class asks a proof: a live, full-scope sign-in session of actorID's
// stands in for it, so a script credential is still refused
// (ErrReauthRequired, the answer it gets under required). Otherwise it is
// ownPasskeyProofTx. It does not slide the proof: the recent-auth gate
// slides a write's after its 2xx answer.
func otherPasskeysProofTx(ctx context.Context, tx execer, actorID, credentialID int64, now time.Time) error {
	asMembers, err := operatorsAsMembersTx(ctx, tx)
	if err != nil {
		return err
	}
	if !asMembers {
		return ownPasskeyProofTx(ctx, tx, actorID, credentialID, now)
	}
	cred, err := callerCredentialTx(ctx, tx, actorID, credentialID, now)
	if err != nil {
		return err
	}
	if cred.scope != schema.CredentialScopeFull || !cred.session {
		return ErrReauthRequired
	}
	return nil
}

// passkeyActorTx reads the person acting on passkeys: an enabled,
// unhidden human who is not a guest. An agent or a guest is
// ErrPasskeyNotAllowed (no AI-admin action reaches passkeys, ADR-025
// decision 7); anyone else gone ErrLoginStale.
func passkeyActorTx(ctx context.Context, tx execer, actorID int64) (Principal, error) {
	p, err := passwordPrincipalTx(ctx, tx, actorID)
	switch {
	case errors.Is(err, ErrPasswordNotAllowed), errors.Is(err, ErrGuestNotAllowed):
		return Principal{}, ErrPasskeyNotAllowed
	case errors.Is(err, ErrPrincipalNotFound), errors.Is(err, ErrPrincipalDisabled), errors.Is(err, ErrPrincipalHidden):
		return Principal{}, ErrLoginStale
	case err != nil:
		return Principal{}, err
	}
	return p, nil
}

// actAsMembersTx requires act_as_members of actorID, read in tx.
func actAsMembersTx(ctx context.Context, tx execer, actorID int64) error {
	return requireActorPermissionTx(ctx, tx, principalActor(actorID), schema.PermActAsMembers)
}

// notFoundIfDenied answers a permission refusal as notFound, so a refused
// caller learns nothing of the target, and passes any other error on.
func notFoundIfDenied(err, notFound error) error {
	if pe := (*PermissionError)(nil); errors.As(err, &pe) {
		return notFound
	}
	return err
}

// PasskeyStart is what StartPasskeys did.
type PasskeyStart struct {
	// Changed says the RP ID or the origin differs from the last start's,
	// or there was no last start with passkeys on.
	Changed bool
	// PreviousRPID is the RP ID of the last start, empty when none.
	PreviousRPID string
	// Unusable is how many live passkeys are of another RP ID than this
	// start's: kept, and no longer usable (design §6.4).
	Unusable int64
	// SetupUnfinished names the enabled, unhidden operators (owners among
	// them) who are enrolled (a confirmed TOTP or the passkey-enrolled mark)
	// with nothing usable under this RP ID: no sign-in until the host
	// re-enrols them with conchd operator setup.
	SetupUnfinished []string
}

// StartPasskeys records the relying party a start runs with (design §6.1,
// §6.4): rpID and origin, normalised by the caller, empty when passkeys are
// off. When either differs from the last start's it writes them and audits
// passkey_settings with old and new and the count of live passkeys left
// unusable; an unchanged start writes nothing. Old rows are kept, never
// revoked: moving back makes them usable again. Every start reports the
// operators left with nothing usable, so conchd can log them.
func (s *Store) StartPasskeys(ctx context.Context, rpID, origin string, now time.Time) (PasskeyStart, error) {
	now = now.Truncate(time.Millisecond)
	var out PasskeyStart
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out = PasskeyStart{}
		var prevOrigin string
		for key, dst := range map[string]*string{settingPasskeyRPID: &out.PreviousRPID, settingPasskeyOrigin: &prevOrigin} {
			switch err := tx.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", key).Scan(dst); {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return fmt.Errorf("store: start passkeys: %w", err)
			}
		}
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM passkeys WHERE removed_at IS NULL AND rp_id <> ?", rpID).Scan(&out.Unusable); err != nil {
			return fmt.Errorf("store: start passkeys: count unusable: %w", err)
		}
		names, err := setupUnfinishedTx(ctx, tx, rpID)
		if err != nil {
			return err
		}
		out.SetupUnfinished = names
		if out.PreviousRPID == rpID && prevOrigin == origin {
			return nil
		}
		out.Changed = true
		for key, v := range map[string]string{settingPasskeyRPID: rpID, settingPasskeyOrigin: origin} {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, ?)
				 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				key, v, now.UnixMilli()); err != nil {
				return fmt.Errorf("store: start passkeys: %w", err)
			}
		}
		return appendAuditEventTx(ctx, tx, hostActor, AuditPasskeySettings, "server",
			fmt.Sprintf("rp_id=%q->%q origin=%q->%q passkeys_unusable=%d operators_setup_unfinished=%d",
				out.PreviousRPID, rpID, prevOrigin, origin, out.Unusable, len(out.SetupUnfinished)), now)
	})
	return out, err
}

// setupUnfinishedTx names the enabled, unhidden human operators who are
// enrolled (a confirmed TOTP or the passkey-enrolled mark) and have nothing
// usable: no confirmed TOTP and no live passkey of rpID confirmed for
// operator use (design §3.2). rpID empty makes every passkey unusable.
func setupUnfinishedTx(ctx context.Context, tx execer, rpID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT p.name FROM principals p
		 WHERE p.role = 'operator' AND p.kind = 'human' AND p.disabled_at IS NULL AND p.hidden_at IS NULL
		   AND p.passkey_enrolled_at IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM totp t WHERE t.principal_id = p.id AND t.secret IS NOT NULL AND t.enrolled_at IS NOT NULL)
		   AND NOT EXISTS (SELECT 1 FROM passkeys k WHERE k.principal_id = p.id AND k.removed_at IS NULL
		                     AND k.operator_confirmed = 1 AND k.rp_id = ? AND ? <> '')
		 ORDER BY p.name`, rpID, rpID)
	if err != nil {
		return nil, fmt.Errorf("store: setup unfinished operators: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("store: setup unfinished operators: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: setup unfinished operators: %w", err)
	}
	return out, nil
}
