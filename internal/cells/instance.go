package cells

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

	// The pure-Go SQLite driver, registered as "sqlite"; store uses the same.
	_ "modernc.org/sqlite"

	"github.com/njdaniel/conch/pkg/schema"
)

// Audience values. A community audience is the community id itself.
const audienceInstance = "instance"

// ErrInvalid is every refusal of a bearer at the instance resolver: unknown,
// malformed, revoked, expired, superseded or belonging to a disabled account.
// One error, so no caller can tell them apart.
var ErrInvalid = errors.New("cells: credential invalid")

// instanceSchema is the spike's instance.db: accounts, the single credential
// resolver, the community registry, membership links and the terminal
// shadow-revocation record (04 §4.1). Slice 2 adds the tables the §4.5
// write-order rows need (writeOrderSchema). MFA is out of the slice.
const instanceSchema = `
CREATE TABLE IF NOT EXISTS accounts (
	id INTEGER PRIMARY KEY,
	username TEXT NOT NULL UNIQUE,
	auth_generation INTEGER NOT NULL DEFAULT 1,
	disabled_at INTEGER,
	state TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleting', 'deleted'))
);
CREATE TABLE IF NOT EXISTS credentials (
	id INTEGER PRIMARY KEY,
	account_id INTEGER NOT NULL REFERENCES accounts(id),
	token_hash TEXT NOT NULL UNIQUE,
	audience TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER,
	revoked_at INTEGER,
	auth_generation INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS communities (
	id TEXT PRIMARY KEY,
	slug TEXT NOT NULL UNIQUE,
	is_default INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'active',
	restore_generation INTEGER NOT NULL DEFAULT 0,
	restore_generation_started_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS communities_one_default ON communities(is_default) WHERE is_default = 1;
CREATE TABLE IF NOT EXISTS membership_links (
	account_id INTEGER NOT NULL REFERENCES accounts(id),
	community_id TEXT NOT NULL REFERENCES communities(id),
	principal_id INTEGER NOT NULL,
	link_ref BLOB NOT NULL UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('live', 'suspended', 'removing', 'removed')),
	PRIMARY KEY (account_id, community_id)
);
CREATE TABLE IF NOT EXISTS shadow_revocations (
	instance_credential_id INTEGER NOT NULL,
	community_id TEXT NOT NULL,
	revoked_at INTEGER NOT NULL,
	PRIMARY KEY (instance_credential_id, community_id)
);
` + writeOrderSchema

// sqliteDSN is the DSN store.Open uses, so instance.db and the cells run
// under the same pragmas.
func sqliteDSN(path string, foreignKeys bool) string {
	fk := "1"
	if !foreignKeys {
		fk = "0"
	}
	return "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(" + fk + ")" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=secure_delete(1)" +
		// Every write transaction takes the write lock at BEGIN, as the
		// store's own transactions do, so a read-then-write never fails
		// with SQLITE_BUSY on the upgrade.
		"&_txlock=immediate"
}

// Instance is instance.db: the only place a bearer is resolved.
type Instance struct {
	db  *sql.DB
	now func() time.Time
}

// OpenInstance opens or creates instance.db at path.
func OpenInstance(ctx context.Context, path string) (*Instance, error) {
	db, err := sql.Open("sqlite", sqliteDSN(path, true))
	if err != nil {
		return nil, fmt.Errorf("cells: open instance: %w", err)
	}
	if _, err := db.ExecContext(ctx, instanceSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cells: instance schema: %w", err)
	}
	return &Instance{db: db, now: time.Now}, nil
}

// Close closes instance.db.
func (in *Instance) Close() error { return in.db.Close() }

// Account is one instance account.
type Account struct {
	ID       int64
	Username string
}

// Credential is what the resolver knows of one instance credential. It never
// carries the token or its hash.
type Credential struct {
	ID        int64
	AccountID int64
	Audience  string
	CreatedAt time.Time
	ExpiresAt *time.Time
}

// Community is one registry row.
type Community struct {
	ID                  string
	Slug                string
	Default             bool
	State               string
	RestoreGeneration   int64
	RestoreGenerationAt time.Time
}

// Link is one membership link, as the instance holds it.
type Link struct {
	AccountID   int64
	CommunityID string
	PrincipalID int64
	Ref         []byte
	State       string
}

func newToken() (string, error) {
	b := make([]byte, schema.CredentialTokenRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cells: token: %w", err)
	}
	return schema.CredentialTokenPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func wellFormed(tok string) bool {
	if len(tok) != schema.CredentialTokenLength || !strings.HasPrefix(tok, schema.CredentialTokenPrefix) {
		return false
	}
	for _, c := range []byte(tok[len(schema.CredentialTokenPrefix):]) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func newRef() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("cells: link ref: %w", err)
	}
	return b, nil
}

// CreateAccount makes an account.
func (in *Instance) CreateAccount(ctx context.Context, username string) (Account, error) {
	res, err := in.db.ExecContext(ctx, `INSERT INTO accounts (username) VALUES (?)`, username)
	if err != nil {
		return Account{}, fmt.Errorf("cells: create account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Account{}, fmt.Errorf("cells: create account: %w", err)
	}
	return Account{ID: id, Username: username}, nil
}

// IssueCredential mints a credential for accountID with the given audience
// (audienceInstance or a community id) and returns the token, shown once.
func (in *Instance) IssueCredential(ctx context.Context, accountID int64, audience string, expiresAt *time.Time) (Credential, string, error) {
	tok, err := newToken()
	if err != nil {
		return Credential{}, "", err
	}
	now := in.now().Truncate(time.Millisecond)
	var exp any
	if expiresAt != nil {
		exp = expiresAt.UnixMilli()
	}
	res, err := in.db.ExecContext(ctx,
		`INSERT INTO credentials (account_id, token_hash, audience, created_at, expires_at, auth_generation)
		 SELECT id, ?, ?, ?, ?, auth_generation FROM accounts WHERE id = ?`,
		hashToken(tok), audience, now.UnixMilli(), exp, accountID)
	if err != nil {
		return Credential{}, "", fmt.Errorf("cells: issue credential: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Credential{}, "", fmt.Errorf("cells: issue credential: %w", err)
	}
	return Credential{ID: id, AccountID: accountID, Audience: audience, CreatedAt: now, ExpiresAt: expiresAt}, tok, nil
}

// Resolve is the single resolver: a bearer is live only here.
func (in *Instance) Resolve(ctx context.Context, tok string) (Credential, error) {
	if !wellFormed(tok) {
		return Credential{}, ErrInvalid
	}
	return in.resolveWhere(ctx, `c.token_hash = ?`, hashToken(tok))
}

// CredentialByID is Resolve by id, for the repair pass and approach (b).
func (in *Instance) CredentialByID(ctx context.Context, id int64) (Credential, error) {
	return in.resolveWhere(ctx, `c.id = ?`, id)
}

func (in *Instance) resolveWhere(ctx context.Context, where string, arg any) (Credential, error) {
	var (
		c       Credential
		created int64
		exp     sql.NullInt64
	)
	now := in.now().UnixMilli()
	err := in.db.QueryRowContext(ctx,
		`SELECT c.id, c.account_id, c.audience, c.created_at, c.expires_at
		 FROM credentials c JOIN accounts a ON a.id = c.account_id
		 WHERE `+where+` AND c.revoked_at IS NULL AND a.disabled_at IS NULL AND a.state = 'active'
		   AND c.auth_generation = a.auth_generation
		   AND (c.expires_at IS NULL OR c.expires_at > ?)`, arg, now, // #nosec G202 -- where is a constant of this file
	).Scan(&c.ID, &c.AccountID, &c.Audience, &created, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return Credential{}, ErrInvalid
	}
	if err != nil {
		return Credential{}, fmt.Errorf("cells: resolve: %w", err)
	}
	c.CreatedAt = time.UnixMilli(created)
	if exp.Valid {
		t := time.UnixMilli(exp.Int64)
		c.ExpiresAt = &t
	}
	return c, nil
}

// RevokeCredential revokes an instance credential everywhere. The router
// refuses it from this commit on; shadows are revoked by the fan-out after.
func (in *Instance) RevokeCredential(ctx context.Context, id int64) error {
	_, err := in.db.ExecContext(ctx, `UPDATE credentials SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		in.now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("cells: revoke credential: %w", err)
	}
	return nil
}

// BumpGeneration ends every credential of an account (password change, sign
// out everywhere, reset): one write, before any fan-out.
func (in *Instance) BumpGeneration(ctx context.Context, accountID int64) error {
	_, err := in.db.ExecContext(ctx, `UPDATE accounts SET auth_generation = auth_generation + 1 WHERE id = ?`, accountID)
	if err != nil {
		return fmt.Errorf("cells: bump generation: %w", err)
	}
	return nil
}

// RegisterCommunity adds a community to the registry.
func (in *Instance) RegisterCommunity(ctx context.Context, id, slug string, isDefault bool) error {
	_, err := in.db.ExecContext(ctx, `INSERT INTO communities (id, slug, is_default) VALUES (?, ?, ?)`, id, slug, isDefault)
	if err != nil {
		return fmt.Errorf("cells: register community: %w", err)
	}
	return nil
}

// SetCommunityState sets a registry row's state (active, suspended, ...).
func (in *Instance) SetCommunityState(ctx context.Context, id, state string) error {
	_, err := in.db.ExecContext(ctx, `UPDATE communities SET state = ? WHERE id = ?`, state, id)
	if err != nil {
		return fmt.Errorf("cells: community state: %w", err)
	}
	return nil
}

// MarkRestored is step 2 of the §4.5 restore row, alone: bump the restore
// generation and set the issued-after time. Slice 2 builds the whole row.
func (in *Instance) MarkRestored(ctx context.Context, id string) error {
	_, err := in.db.ExecContext(ctx,
		`UPDATE communities SET restore_generation = restore_generation + 1, restore_generation_started_at = ? WHERE id = ?`,
		in.now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("cells: mark restored: %w", err)
	}
	return nil
}

func (in *Instance) communityWhere(ctx context.Context, where string, arg any) (Community, bool, error) {
	var (
		c       Community
		started int64
	)
	err := in.db.QueryRowContext(ctx,
		`SELECT id, slug, is_default, state, restore_generation, restore_generation_started_at FROM communities WHERE `+where, arg, // #nosec G202 -- where is a constant of this file
	).Scan(&c.ID, &c.Slug, &c.Default, &c.State, &c.RestoreGeneration, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return Community{}, false, nil
	}
	if err != nil {
		return Community{}, false, fmt.Errorf("cells: community: %w", err)
	}
	c.RestoreGenerationAt = time.UnixMilli(started)
	return c, true, nil
}

// CommunityBySlug looks a community up by slug.
func (in *Instance) CommunityBySlug(ctx context.Context, slug string) (Community, bool, error) {
	return in.communityWhere(ctx, `slug = ?`, slug)
}

// DefaultCommunity returns the default community.
func (in *Instance) DefaultCommunity(ctx context.Context) (Community, bool, error) {
	return in.communityWhere(ctx, `is_default = ?`, 1)
}

// PutLink writes (or replaces) a membership link.
func (in *Instance) PutLink(ctx context.Context, l Link) error {
	_, err := in.db.ExecContext(ctx,
		`INSERT INTO membership_links (account_id, community_id, principal_id, link_ref, state) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (account_id, community_id) DO UPDATE SET principal_id = excluded.principal_id, link_ref = excluded.link_ref, state = excluded.state`,
		l.AccountID, l.CommunityID, l.PrincipalID, l.Ref, l.State)
	if err != nil {
		return fmt.Errorf("cells: put link: %w", err)
	}
	return nil
}

// LinkOf returns an account's link into a community.
func (in *Instance) LinkOf(ctx context.Context, accountID int64, communityID string) (Link, bool, error) {
	l := Link{AccountID: accountID, CommunityID: communityID}
	err := in.db.QueryRowContext(ctx,
		`SELECT principal_id, link_ref, state FROM membership_links WHERE account_id = ? AND community_id = ?`,
		accountID, communityID).Scan(&l.PrincipalID, &l.Ref, &l.State)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, false, nil
	}
	if err != nil {
		return Link{}, false, fmt.Errorf("cells: link: %w", err)
	}
	return l, true, nil
}

// LinksOfCommunity returns every link into a community.
func (in *Instance) LinksOfCommunity(ctx context.Context, communityID string) ([]Link, error) {
	rows, err := in.db.QueryContext(ctx,
		`SELECT account_id, principal_id, link_ref, state FROM membership_links WHERE community_id = ?`, communityID)
	if err != nil {
		return nil, fmt.Errorf("cells: links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Link
	for rows.Next() {
		l := Link{CommunityID: communityID}
		if err := rows.Scan(&l.AccountID, &l.PrincipalID, &l.Ref, &l.State); err != nil {
			return nil, fmt.Errorf("cells: links: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// RecordShadowRevocation writes the terminal record for (credential,
// community). It is idempotent and authoritative: the router reads it before
// it mints, and nothing deletes it.
func (in *Instance) RecordShadowRevocation(ctx context.Context, credentialID int64, communityID string) error {
	return in.recordShadowRevocation(ctx, in.db, credentialID, communityID)
}

// recordShadowRevocation is RecordShadowRevocation on any executor.
func (in *Instance) recordShadowRevocation(ctx context.Context, db execer, credentialID int64, communityID string) error {
	if err := instanceWriteAllowed(ctx); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx,
		`INSERT OR IGNORE INTO shadow_revocations (instance_credential_id, community_id, revoked_at) VALUES (?, ?, ?)`,
		credentialID, communityID, in.now().UnixMilli())
	if err != nil {
		return fmt.Errorf("cells: record shadow revocation: %w", err)
	}
	return nil
}

// ShadowRevoked reports whether (credential, community) is terminal.
func (in *Instance) ShadowRevoked(ctx context.Context, credentialID int64, communityID string) (bool, error) {
	var one int
	err := in.db.QueryRowContext(ctx,
		`SELECT 1 FROM shadow_revocations WHERE instance_credential_id = ? AND community_id = ?`,
		credentialID, communityID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cells: shadow revoked: %w", err)
	}
	return true, nil
}

// LiveCredentialIDs returns the live credentials of accountID that may act in
// communityID (audience instance or that community). Approach (b) needs this
// on every path that today joins the cell's credentials table.
func (in *Instance) LiveCredentialIDs(ctx context.Context, accountID int64, communityID string) ([]int64, error) {
	rows, err := in.db.QueryContext(ctx,
		`SELECT c.id FROM credentials c JOIN accounts a ON a.id = c.account_id
		 WHERE c.account_id = ? AND c.revoked_at IS NULL AND a.disabled_at IS NULL AND a.state = 'active'
		   AND c.auth_generation = a.auth_generation
		   AND (c.expires_at IS NULL OR c.expires_at > ?)
		   AND (c.audience = 'instance' OR c.audience = ?)
		   AND NOT EXISTS (SELECT 1 FROM shadow_revocations r WHERE r.instance_credential_id = c.id AND r.community_id = ?)
		 ORDER BY c.id`, accountID, in.now().UnixMilli(), communityID, communityID)
	if err != nil {
		return nil, fmt.Errorf("cells: live credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("cells: live credentials: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CredentialLiveIn is approach (b)'s replacement for the cell's
// liveCredentialWhere: one instance round trip per question.
func (in *Instance) CredentialLiveIn(ctx context.Context, credentialID int64, communityID string) (bool, error) {
	c, err := in.CredentialByID(ctx, credentialID)
	if errors.Is(err, ErrInvalid) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if c.Audience != audienceInstance && c.Audience != communityID {
		return false, nil
	}
	revoked, err := in.ShadowRevoked(ctx, credentialID, communityID)
	return !revoked, err
}

// ownerAbleToSignIn is the instance half of the owner guard: a live link
// with this ref, on an account that can sign in. A read, so a cell
// transaction may call it.
func (in *Instance) ownerAbleToSignIn(ctx context.Context, communityID string, ref []byte) (bool, error) {
	var n int
	err := in.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM membership_links l JOIN accounts a ON a.id = l.account_id
		 WHERE l.community_id = ? AND l.link_ref = ? AND l.state = 'live' AND a.state = 'active' AND a.disabled_at IS NULL`,
		communityID, ref).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("cells: owner able: %w", err)
	}
	return n > 0, nil
}
