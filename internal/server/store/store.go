// Package store is conchd's embedded SQLite storage layer (ADR-002:
// modernc.org/sqlite, WAL mode, no cgo). It owns the database schema via
// embedded migrations and exposes the queries the server core needs.
//
// Audit events are append-only at this API surface: the package provides no
// function that updates or deletes a row in audit_events, and the schema
// enforces the same with triggers.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/pkg/schema"
)

//go:generate go run ../../../cmd/migrationlock

// migration is one schema migration, declared under a stable name.
//
// The name is what two branches collide on: a new migration appends a line to
// migrations.lock (see migration_lock.go), so two branches that each append
// one conflict in git instead of silently taking the same number. The number
// is still the 1-based position in namedMigrations, and it is the schema
// version a database holds.
type migration struct {
	// name is lower snake case, unique, and never changes once released.
	name string
	// stmts are individual SQL statements executed sequentially in the
	// migration's transaction.
	stmts []string
	// step, when set, is Go code that runs inside the migration's
	// transaction after its statements, for the rare change SQL cannot
	// express.
	step func(ctx context.Context, tx *sql.Tx) error
}

// namedMigrations is the ordered list of schema migrations. The schema version
// of a database (PRAGMA user_version) is the number of migrations applied, so
// entries must never be edited or reordered once released, only appended, and
// each new entry needs its line in migrations.lock (go generate ./internal/server/store).
var namedMigrations = []migration{
	// 1: P0 baseline — principals, channels, messages, audit_events.
	// Message payload columns are deferred to P1 (issue #2).
	{
		name: "baseline",
		stmts: []string{
			`CREATE TABLE principals (
	id         INTEGER PRIMARY KEY,
	kind       TEXT    NOT NULL CHECK (kind IN ('human', 'agent')),
	name       TEXT    NOT NULL UNIQUE,
	created_at INTEGER NOT NULL
)`,
			`CREATE TABLE channels (
	id         INTEGER PRIMARY KEY,
	name       TEXT    NOT NULL UNIQUE,
	created_at INTEGER NOT NULL
)`,
			`CREATE TABLE messages (
	id         INTEGER PRIMARY KEY,
	channel_id INTEGER NOT NULL REFERENCES channels (id),
	author_id  INTEGER NOT NULL REFERENCES principals (id),
	body       TEXT    NOT NULL,
	created_at INTEGER NOT NULL
)`,
			`CREATE INDEX messages_by_channel ON messages (channel_id, id)`,
			// No foreign keys: the audit log must outlive whatever it refers to, so
			// the actor is recorded as text (e.g. "principal:3" or "system").
			`CREATE TABLE audit_events (
	id         INTEGER PRIMARY KEY,
	actor      TEXT    NOT NULL,
	action     TEXT    NOT NULL,
	subject    TEXT    NOT NULL DEFAULT '',
	detail     TEXT    NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
)`,
			`CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events
BEGIN
	SELECT RAISE(ABORT, 'audit_events is append-only');
END`,
			`CREATE TRIGGER audit_events_no_delete BEFORE DELETE ON audit_events
BEGIN
	SELECT RAISE(ABORT, 'audit_events is append-only');
END`,
		},
	},
	// 2: MessageV1 typed payload persistence. NULL columns represent a message
	// without a payload.
	{
		name: "message_payload",
		stmts: []string{
			`ALTER TABLE messages ADD COLUMN payload_schema TEXT`,
			`ALTER TABLE messages ADD COLUMN payload_json BLOB`,
		},
	},
	// 3: P1 approvals (issue #12) — first-class approval entity with its own
	// state machine (docs/design/approval-object.md), decisions, and the shared
	// resolution store. Timestamps are unix milliseconds UTC throughout.
	{
		name: "approvals",
		stmts: []string{
			`CREATE TABLE approvals (
	id             INTEGER PRIMARY KEY,
	requester_id   INTEGER NOT NULL REFERENCES principals (id),
	channel_id     INTEGER NOT NULL REFERENCES channels (id),
	title          TEXT    NOT NULL,
	body           TEXT    NOT NULL,
	payload_schema TEXT    NOT NULL DEFAULT '',
	payload_json   TEXT    NOT NULL DEFAULT '',
	options_json   TEXT    NOT NULL,
	deadline       INTEGER NOT NULL,
	grace_deadline INTEGER NOT NULL,
	quorum         INTEGER NOT NULL CHECK (quorum >= 1),
	escalation_kind         TEXT    NOT NULL DEFAULT '',
	escalation_principal_id INTEGER NOT NULL DEFAULT 0,
	escalation_topic        TEXT    NOT NULL DEFAULT '',
	state          TEXT    NOT NULL CHECK (state IN ('pending', 'escalated', 'resolved', 'expired')),
	created_at     INTEGER NOT NULL
)`,
			`CREATE INDEX approvals_open_by_deadline ON approvals (state, deadline)`,
			`CREATE TABLE approval_decisions (
	id           INTEGER PRIMARY KEY,
	approval_id  INTEGER NOT NULL REFERENCES approvals (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	option_id    TEXT    NOT NULL,
	reason       TEXT    NOT NULL CHECK (reason <> ''),
	created_at   INTEGER NOT NULL,
	UNIQUE (approval_id, principal_id)
)`,
			// The shared resolution store (approval-object.md §3): exactly one
			// resolution event per approval, stored as canonical
			// approval.resolution.v1 JSON — what waiters, pollers, and the audit
			// trail all read.
			`CREATE TABLE approval_resolutions (
	approval_id     INTEGER PRIMARY KEY REFERENCES approvals (id),
	outcome         TEXT    NOT NULL CHECK (outcome IN ('approved', 'rejected', 'custom', 'expired')),
	option_id       TEXT    NOT NULL DEFAULT '',
	resolution_json TEXT    NOT NULL,
	resolved_at     INTEGER NOT NULL
)`,
		},
	},
	// 4: Webhook tokens map unauthenticated ingest requests to an existing
	// channel and principal identity.
	{
		name: "webhook_tokens",
		stmts: []string{
			`CREATE TABLE hooks (
	token        TEXT PRIMARY KEY,
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	created_at   INTEGER NOT NULL
)`,
		},
	},
	// 5: Agent capability manifests (issue #77, docs/design/agent-manifest.md).
	// One row per agent principal; the three policy lists are JSON text and the
	// manifest is always read whole. Creates the table only: existing agent
	// principals get no manifest, which means no access once enforcement lands
	// (#79). Timestamps are unix milliseconds UTC.
	{
		name: "agent_manifests",
		stmts: []string{
			`CREATE TABLE agent_manifests (
	principal_id INTEGER PRIMARY KEY REFERENCES principals (id),
	display_name TEXT    NOT NULL,
	tier         TEXT    NOT NULL,
	capabilities TEXT    NOT NULL,
	channels     TEXT    NOT NULL,
	rate_limits  TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
)`,
		},
	},
	// 6: Bearer credentials (issue #78). Each row binds one token to exactly
	// one principal. Only the SHA-256 of the token (lowercase hex) is stored,
	// never the token. Revocation is a timestamp, not a delete. Creates the
	// table only: existing principals get no credentials. Timestamps are unix
	// milliseconds UTC.
	{
		name: "credentials",
		stmts: []string{
			`CREATE TABLE credentials (
	id           INTEGER PRIMARY KEY,
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	label        TEXT    NOT NULL,
	token_hash   TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	expires_at   INTEGER,
	revoked_at   INTEGER
)`,
			`CREATE UNIQUE INDEX credentials_by_token_hash ON credentials (token_hash)`,
			`CREATE INDEX credentials_by_principal ON credentials (principal_id)`,
		},
	},
	// 7: Principal roles (issue #89). Every existing principal becomes a
	// member; nobody is silently promoted. Operators are created only by
	// Store.BootstrapOperator.
	{
		name: "principal_roles",
		stmts: []string{
			`ALTER TABLE principals ADD COLUMN role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('operator','member'))`,
		},
	},
	// 8: Channel membership (issue #90, ADR-003). An explicit member list per
	// channel. The backfill makes today's effective behaviour (every principal
	// can use every channel) explicit for existing data: one row per existing
	// (channel, principal) pair with added_by NULL. Channels and principals
	// created afterwards are not auto-joined. Timestamps are unix milliseconds
	// UTC.
	{
		name: "channel_members",
		stmts: []string{
			`CREATE TABLE channel_members (
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	added_by     INTEGER REFERENCES principals (id),
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (channel_id, principal_id)
)`,
			`CREATE INDEX channel_members_by_principal ON channel_members (principal_id)`,
			`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at)
	SELECT c.id, p.id, NULL, CAST(strftime('%s', 'now') AS INTEGER) * 1000
	FROM channels c CROSS JOIN principals p`,
		},
	},
	// 9: Principal disabling (issue #101). disabled_at is unix milliseconds
	// UTC; NULL means enabled. Existing principals stay enabled.
	{
		name: "principal_disable",
		stmts: []string{
			`ALTER TABLE principals ADD COLUMN disabled_at INTEGER`,
		},
	},
	// 10: Hashed, revocable webhook hooks (issue #104). The plaintext token
	// primary key is replaced by token_hash (lowercase hex SHA-256, as
	// credentials), plus id, label and revoked_at. Existing rows are copied
	// across by migrationSteps[10], which hashes each token in Go; hashing
	// needs no new SQL function and the hook URLs already handed out keep
	// working. The old table is dropped by that step, with secure_delete on
	// (see Open) so its pages do not keep the plaintext tokens.
	{
		name: "hooks_hashed",
		stmts: []string{
			`ALTER TABLE hooks RENAME TO hooks_plaintext`,
			`CREATE TABLE hooks (
	id           INTEGER PRIMARY KEY,
	token_hash   TEXT    NOT NULL,
	label        TEXT    NOT NULL DEFAULT '',
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	created_at   INTEGER NOT NULL,
	revoked_at   INTEGER
)`,
			`CREATE UNIQUE INDEX hooks_by_token_hash ON hooks (token_hash)`,
		},
		step: hashPlaintextHooks,
	},
	// 11: Nets (issue #115, ADR-005). A net is a named subset of one channel's
	// members. Nets are archived, never deleted, so messages that reference a
	// net keep a valid id; the partial unique index frees a name for reuse once
	// its net is archived. net_members rows are kept when a net is archived
	// (they record who was on it) and removed when the principal leaves the
	// channel. Timestamps are unix milliseconds UTC. No data is backfilled: a
	// database from before this migration has no nets.
	{
		name: "nets",
		stmts: []string{
			`CREATE TABLE nets (
	id          INTEGER PRIMARY KEY,
	channel_id  INTEGER NOT NULL REFERENCES channels (id),
	name        TEXT    NOT NULL,
	created_by  INTEGER REFERENCES principals (id),
	created_at  INTEGER NOT NULL,
	archived_at INTEGER
)`,
			`CREATE UNIQUE INDEX nets_live_name ON nets (channel_id, name) WHERE archived_at IS NULL`,
			`CREATE TABLE net_members (
	net_id       INTEGER NOT NULL REFERENCES nets (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	role         TEXT    NOT NULL CHECK (role IN ('member','monitor')),
	added_by     INTEGER REFERENCES principals (id),
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (net_id, principal_id)
)`,
			`CREATE INDEX net_members_by_principal ON net_members (principal_id)`,
		},
	},
	// 12: Scoped messages (issue #116, ADR-005). audience_kind is NULL for a
	// channel-wide message, which is what every existing row is and stays, and
	// 'net' or 'principals' for a scoped one; net_id is set only for a net
	// message. The people a scoped message reached are resolved once, at post
	// time, and stored in message_recipients: joining a net later reveals no
	// history and leaving it hides nothing already received. Recipient rows
	// are written in the same transaction as the message and are never
	// updated or deleted. A channel-wide message has none. The unique pair is
	// the primary key; the principal index serves "what was I sent".
	{
		name: "scoped_messages",
		stmts: []string{
			`ALTER TABLE messages ADD COLUMN audience_kind TEXT CHECK (audience_kind IN ('net','principals'))`,
			`ALTER TABLE messages ADD COLUMN net_id INTEGER REFERENCES nets (id)`,
			`CREATE TABLE message_recipients (
	message_id   INTEGER NOT NULL REFERENCES messages (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	PRIMARY KEY (message_id, principal_id)
)`,
			`CREATE INDEX message_recipients_by_principal ON message_recipients (principal_id)`,
		},
	},
	// 13: Voice rooms (issue #126, docs/design/voice-control-plane.md §3).
	// conchd names the LiveKit room for an audience and keeps the name; LiveKit
	// itself forgets rooms, so this row is the durable thing. net_id is NULL
	// for the channel-wide room and unused until nets get rooms (V5). SQLite
	// treats NULLs as distinct in a unique index, so "one room per audience"
	// is two partial unique indexes: one for the channel-wide room, one for
	// each net. room_name is unique across all rows. A net room must belong
	// to the net's own channel: the composite foreign key says so (it needs
	// the unique index on nets it references, and is not checked while net_id
	// is NULL), so a row can never pair one channel with another's net.
	{
		name: "voice_rooms",
		stmts: []string{
			`CREATE UNIQUE INDEX nets_id_channel ON nets (id, channel_id)`,
			`CREATE TABLE voice_rooms (
	id         INTEGER PRIMARY KEY,
	channel_id INTEGER NOT NULL REFERENCES channels (id),
	net_id     INTEGER,
	room_name  TEXT    NOT NULL UNIQUE,
	created_at INTEGER NOT NULL,
	FOREIGN KEY (net_id, channel_id) REFERENCES nets (id, channel_id)
)`,
			`CREATE UNIQUE INDEX voice_rooms_channel_wide ON voice_rooms (channel_id) WHERE net_id IS NULL`,
			`CREATE UNIQUE INDEX voice_rooms_by_net ON voice_rooms (net_id) WHERE net_id IS NOT NULL`,
		},
	},
	// 14: Rotating voice rooms (issue #161, docs/design/voice-control-plane.md
	// §5). LiveKit gives every connected participant a renewable token of its
	// own, so removing someone from a room never stops them rejoining; the room
	// has to change name instead. A rotated room is retired, not deleted: its
	// row stays so the name is never handed out again and the sweep can find
	// rooms LiveKit still has to delete. "One room per audience" becomes "one
	// live room per audience", so the two partial unique indexes are dropped
	// (SQLite cannot alter a partial index) and recreated over live rows.
	// room_name stays unique across live and retired rows. voice_room_holders
	// records, durably, every credential a session was issued under for a room:
	// the set of people who may hold a token LiveKit will renew. Its rows go
	// when the room is retired.
	//
	// Rooms that exist before this migration have no holder rows, although
	// tokens for them may be out and LiveKit may be renewing them, so nobody
	// losing their place could ever rotate them. They are all retired here:
	// the first sweep deletes any that LiveKit still has, and the next session
	// for a channel creates its room afresh, with holders recorded.
	{
		name: "voice_room_rotation",
		stmts: []string{
			`ALTER TABLE voice_rooms ADD COLUMN retired_at INTEGER`,
			`UPDATE voice_rooms SET retired_at = CAST(strftime('%s', 'now') AS INTEGER) * 1000`,
			`DROP INDEX voice_rooms_channel_wide`,
			`DROP INDEX voice_rooms_by_net`,
			`CREATE UNIQUE INDEX voice_rooms_channel_wide ON voice_rooms (channel_id) WHERE net_id IS NULL AND retired_at IS NULL`,
			`CREATE UNIQUE INDEX voice_rooms_by_net ON voice_rooms (net_id) WHERE net_id IS NOT NULL AND retired_at IS NULL`,
			`CREATE TABLE voice_room_holders (
	room_id       INTEGER NOT NULL REFERENCES voice_rooms (id),
	principal_id  INTEGER NOT NULL REFERENCES principals (id),
	credential_id INTEGER NOT NULL REFERENCES credentials (id),
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (room_id, principal_id, credential_id)
)`,
			`CREATE INDEX voice_room_holders_by_credential ON voice_room_holders (credential_id)`,
		},
	},
	// 15: Message search (issue #22). messages_fts is an external-content FTS5
	// index over messages.body (default unicode61 tokenizer: case-insensitive
	// whole words), keyed by the message id as its rowid. It stores no text of
	// its own. Messages are never updated or deleted, so an insert trigger is
	// all that keeps it in step; if that ever changes, update and delete
	// triggers are needed with it. The rebuild indexes every message that
	// exists before this migration, scoped ones included: the index knows
	// nothing of audiences, and visibility is applied by the one search query
	// in audience.go, in the same statement as the match.
	{
		name: "message_search",
		stmts: []string{
			`CREATE VIRTUAL TABLE messages_fts USING fts5(body, content='messages', content_rowid='id')`,
			`CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts (rowid, body) VALUES (new.id, new.body);
END`,
			`INSERT INTO messages_fts (messages_fts) VALUES ('rebuild')`,
		},
	},
	// 16: File uploads (issue #23). One row per uploaded file; the bytes live
	// on disk under a path derived from sha256 alone (internal/server/files.go),
	// never from filename. message_id is NULL until a message attaches the
	// file and is set by that message's own insert transaction, so "attached
	// at most once" is decided by the database: the attaching UPDATE matches
	// only rows whose message_id is still NULL. It is deliberately not
	// unique, because one message may attach several files (up to 10). Who may
	// fetch a file is asked in audience.go, with the message visibility rule,
	// since it joins messages. Files are never deleted. Timestamps are unix
	// milliseconds UTC. No data is backfilled.
	{
		name: "file_uploads",
		stmts: []string{
			`CREATE TABLE files (
	id          INTEGER PRIMARY KEY,
	channel_id  INTEGER NOT NULL REFERENCES channels (id),
	uploader_id INTEGER NOT NULL REFERENCES principals (id),
	filename    TEXT    NOT NULL,
	media_type  TEXT    NOT NULL,
	size        INTEGER NOT NULL CHECK (size >= 0),
	sha256      TEXT    NOT NULL CHECK (length(sha256) = 64),
	created_at  INTEGER NOT NULL,
	message_id  INTEGER REFERENCES messages (id)
)`,
			`CREATE INDEX files_by_message ON files (message_id) WHERE message_id IS NOT NULL`,
		},
	},
	// 17: Threads (issue #25). thread_root_id is the message a reply answers,
	// NULL for every message that is not a reply, which includes all that exist
	// before this migration (nothing is backfilled). Threads are one level deep:
	// the server only ever stores a root that is itself not a reply, and the
	// reply's audience is its root's (decided in audience.go, in the insert
	// transaction), so the column carries no access rule of its own. The index
	// serves the thread listing.
	{
		name: "threads",
		stmts: []string{
			`ALTER TABLE messages ADD COLUMN thread_root_id INTEGER REFERENCES messages (id)`,
			`CREATE INDEX messages_by_thread ON messages (thread_root_id, id)`,
		},
	},
	// 18: Sessions (issue #265, P3 epic #263, decision D1). One row per live
	// client or runtime of a principal, human or agent. A session belongs to
	// the credential that created it (credential_id), which is how ownership
	// is decided; revoking or disabling ends it in the same transaction.
	// Rows are never deleted: ended_at is set when a session ends and state
	// then stays 'offline' (the CHECK says so, as SessionV1.Validate does).
	// The server flips state to 'stale' and 'offline' on heartbeat
	// thresholds. interventions is a JSON list, '[]' when none. Timestamps
	// are unix milliseconds UTC. No data is backfilled. The partial index is
	// for the sweeper, which looks only at sessions that can still change.
	{
		name: "sessions",
		stmts: []string{
			`CREATE TABLE sessions (
	id            INTEGER PRIMARY KEY,
	principal_id  INTEGER NOT NULL REFERENCES principals (id),
	credential_id INTEGER NOT NULL REFERENCES credentials (id),
	client        TEXT    NOT NULL,
	runtime       TEXT    NOT NULL DEFAULT '',
	model         TEXT    NOT NULL DEFAULT '',
	host          TEXT    NOT NULL DEFAULT '',
	interventions TEXT    NOT NULL DEFAULT '[]',
	started_at    INTEGER NOT NULL,
	last_seen_at  INTEGER NOT NULL,
	ended_at      INTEGER,
	state         TEXT    NOT NULL CHECK (state IN ('online','stale','offline')),
	CHECK (ended_at IS NULL OR state = 'offline')
)`,
			`CREATE INDEX sessions_by_principal ON sessions (principal_id, ended_at)`,
			`CREATE INDEX sessions_by_credential ON sessions (credential_id)`,
			`CREATE INDEX sessions_live_by_last_seen ON sessions (last_seen_at) WHERE ended_at IS NULL AND state <> 'offline'`,
		},
	},
	// 19: Runs (issue #266, P3 epic #263, decision D8). One row per piece of
	// work an agent session reports. A run belongs to one channel and may
	// answer one message in it (message_id, NULL for none); that pair decides
	// who may see it, and the rule lives in audience.go beside the message
	// rule, which it is built on. principal_id is the session's principal,
	// copied so a run names its agent without a join. ended_at is set exactly
	// when the state is terminal (the CHECK says so, as RunV1.Validate does).
	// link and outcome are '' when absent. Timestamps are unix milliseconds
	// UTC. Rows are never deleted. No data is backfilled. The indexes serve
	// the channel listing and the roster's look-up of a session's runs.
	{
		name: "runs",
		stmts: []string{
			`CREATE TABLE runs (
	id           INTEGER PRIMARY KEY,
	session_id   INTEGER NOT NULL REFERENCES sessions (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	message_id   INTEGER REFERENCES messages (id),
	state        TEXT    NOT NULL CHECK (state IN ('queued','starting','running','blocked','waiting','completed','failed','cancelled')),
	task         TEXT    NOT NULL,
	link         TEXT    NOT NULL DEFAULT '',
	started_at   INTEGER NOT NULL,
	ended_at     INTEGER,
	outcome      TEXT    NOT NULL DEFAULT '',
	CHECK ((ended_at IS NULL) = (state NOT IN ('completed','failed','cancelled')))
)`,
			`CREATE INDEX runs_by_channel ON runs (channel_id, id)`,
			`CREATE INDEX runs_by_session ON runs (session_id, state)`,
		},
	},
	// 20: Run activity (issue #266). One row per entry an agent appends to
	// one of its runs. An entry has no visibility of its own: it is read only
	// through its run, by the run's rule. data is the entry's JSON detail as
	// the server encoded it, NULL when there is none. at is the server's
	// clock, unix milliseconds UTC. Rows are never deleted.
	{
		name: "run_activity",
		stmts: []string{
			`CREATE TABLE run_activity (
	id      INTEGER PRIMARY KEY,
	run_id  INTEGER NOT NULL REFERENCES runs (id),
	kind    TEXT    NOT NULL,
	summary TEXT    NOT NULL,
	outcome TEXT    NOT NULL DEFAULT '',
	data    BLOB,
	at      INTEGER NOT NULL
)`,
			`CREATE INDEX run_activity_by_run ON run_activity (run_id, id)`,
		},
	},
	// 21: Interventions (issue #287, P3 epic #263, decision D10). One row per
	// request a person makes of a run: take a message, cancel, pause or
	// resume. A row has no visibility of its own: it is read only through its
	// run, by the run's rule (audience.go). Only the server's side of the
	// story is kept: requested_by and requested_at are the person's request;
	// state, answered_at and reason are what the run's adapter reported, and
	// answered_at is set exactly when the state is no longer 'requested'. A
	// message has a body and no other kind has one (the CHECKs say so, as
	// InterventionV1.Validate does). Timestamps are unix milliseconds UTC.
	// Rows are never deleted, and nothing in this table changes a run. No data
	// is backfilled. The index serves the per-run list and the 16-open bound.
	{
		name: "interventions",
		stmts: []string{
			`CREATE TABLE interventions (
	id           INTEGER PRIMARY KEY,
	run_id       INTEGER NOT NULL REFERENCES runs (id),
	kind         TEXT    NOT NULL CHECK (kind IN ('message','cancel','pause','resume')),
	body         TEXT    NOT NULL DEFAULT '',
	state        TEXT    NOT NULL CHECK (state IN ('requested','acknowledged','applied','failed')),
	requested_by INTEGER NOT NULL REFERENCES principals (id),
	requested_at INTEGER NOT NULL,
	answered_at  INTEGER,
	reason       TEXT    NOT NULL DEFAULT '',
	CHECK ((answered_at IS NULL) = (state = 'requested')),
	CHECK ((kind = 'message') = (body <> '')),
	CHECK (state <> 'requested' OR reason = ''),
	CHECK (state <> 'failed' OR reason <> '')
)`,
			`CREATE INDEX interventions_by_run ON interventions (run_id, id)`,
		},
	},
	// 22: Search knows the channel (issue #235). The index of migration 15 had
	// no notion of a channel, so a search first found every message anywhere
	// with the words and only then kept the caller's channel: its cost grew
	// with the whole database. The index gets a second column, fts_channel,
	// holding the token "c<channel id>" (one whole token to the unicode61
	// tokenizer), and the search requires it, so FTS5 intersects the word's
	// postings with the channel's. An external-content table reads its columns
	// from the content table by name, so messages gets a virtual generated
	// column of that name: nothing is stored twice and the two cannot differ.
	// The old table and trigger are dropped and the index is rebuilt, so every
	// message that exists is indexed again, scoped ones included, as before.
	// Messages are never updated or deleted, as in migration 15. The generated
	// column appears in SELECT * on messages: a later migration that rebuilds
	// the table must name its columns, never copy it with a bare SELECT *.
	{
		name: "search_channel",
		stmts: []string{
			`ALTER TABLE messages ADD COLUMN fts_channel TEXT GENERATED ALWAYS AS ('c' || channel_id) VIRTUAL`,
			`DROP TRIGGER messages_fts_insert`,
			`DROP TABLE messages_fts`,
			`CREATE VIRTUAL TABLE messages_fts USING fts5(body, fts_channel, content='messages', content_rowid='id')`,
			`CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts (rowid, body, fts_channel) VALUES (new.id, new.body, new.fts_channel);
END`,
			`INSERT INTO messages_fts (messages_fts) VALUES ('rebuild')`,
		},
	},
	// 23: Read marks (issue #351). How far one person has read one channel:
	// the id of the newest message they marked, per principal and not per
	// credential, so a person's two clients share it. The mark is a plain
	// number and holds no message content; what is unread is worked out when
	// asked, by the visibility function. The mark only moves forward (the
	// upsert in MarkRead keeps the larger id). A row outlives the person's
	// membership of the channel, so rejoining picks the mark up again.
	{
		name: "read_marks",
		stmts: []string{
			`CREATE TABLE read_marks (
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	last_read_id INTEGER NOT NULL CHECK (last_read_id >= 0),
	updated_at   INTEGER NOT NULL,
	PRIMARY KEY (principal_id, channel_id)
)`,
		},
	},
	// 24: Invites (issue #436, ADR-008 §4). An invite is a second way to get
	// a credential: whoever holds its code joins as a new human principal
	// with the channels and grants the invite names. Only the SHA-256 of the
	// code is stored, as for credentials. max_uses NULL means uncapped (an
	// open link's default); a personal invite always has max_uses 1. The
	// invite row stays after it is used up, closed or expired: the account
	// records which invite and inviter it came through.
	//
	// principals gains the invite that made it and its maker, the right to
	// invite (nobody holds it until granted; operators can always invite) and
	// voice_allowed (every existing principal keeps voice, as today). The new
	// columns reference rows that may not exist yet, so they are nullable and
	// ADD COLUMN-safe. server_settings holds switches an operator flips at
	// runtime; invites_paused is the first.
	{
		name: "invites",
		stmts: []string{
			`CREATE TABLE invites (
	id                     INTEGER PRIMARY KEY,
	kind                   TEXT    NOT NULL CHECK (kind IN ('personal', 'open')),
	code_hash              TEXT    NOT NULL UNIQUE,
	created_by             INTEGER NOT NULL REFERENCES principals (id),
	created_at             INTEGER NOT NULL,
	expires_at             INTEGER NOT NULL,
	max_uses               INTEGER CHECK (max_uses IS NULL OR max_uses >= 1),
	uses                   INTEGER NOT NULL DEFAULT 0 CHECK (uses >= 0),
	closed_at              INTEGER,
	closed_by              INTEGER REFERENCES principals (id),
	voice                  INTEGER NOT NULL DEFAULT 0 CHECK (voice IN (0, 1)),
	may_invite             INTEGER NOT NULL DEFAULT 0 CHECK (may_invite IN (0, 1)),
	credential_lifetime_ms INTEGER NOT NULL CHECK (credential_lifetime_ms > 0),
	CHECK (kind = 'open' OR COALESCE(max_uses, 0) = 1)
)`,
			`CREATE INDEX invites_by_creator ON invites (created_by, kind)`,
			`CREATE TABLE invite_channels (
	invite_id  INTEGER NOT NULL REFERENCES invites (id),
	channel_id INTEGER NOT NULL REFERENCES channels (id),
	PRIMARY KEY (invite_id, channel_id)
)`,
			`ALTER TABLE principals ADD COLUMN invited_by INTEGER REFERENCES principals (id)`,
			`ALTER TABLE principals ADD COLUMN invite_id INTEGER REFERENCES invites (id)`,
			`ALTER TABLE principals ADD COLUMN may_invite INTEGER NOT NULL DEFAULT 0 CHECK (may_invite IN (0, 1))`,
			`ALTER TABLE principals ADD COLUMN voice_allowed INTEGER NOT NULL DEFAULT 1 CHECK (voice_allowed IN (0, 1))`,
			`CREATE INDEX principals_by_invite ON principals (invite_id) WHERE invite_id IS NOT NULL`,
			`CREATE TABLE server_settings (
	key        TEXT    PRIMARY KEY,
	value      TEXT    NOT NULL,
	updated_at INTEGER NOT NULL
)`,
		},
	},
	// 25: Who may decide a channel's approvals (issue #450). Until now any
	// human member could, which stops being safe once people join through
	// invites. can_decide is per membership; every existing membership keeps
	// the right (the column default), as does a member an operator adds
	// without saying otherwise. A member who joins through an invite is
	// inserted with 0.
	{
		name: "can_decide",
		stmts: []string{
			`ALTER TABLE channel_members ADD COLUMN can_decide INTEGER NOT NULL DEFAULT 1 CHECK (can_decide IN (0, 1))`,
		},
	},
	// 26: Renewable credentials (issue #439). renew_ms, when set, is how far
	// past a use the credential's expiry moves: a request that authenticates
	// with it sets expires_at to now + renew_ms, at most once a day
	// (ResolveCredentialDetail). NULL is a fixed expiry, or none, which every
	// existing credential keeps. A renewable credential always has an expiry,
	// so one left unused runs out.
	{
		name: "renewable_credentials",
		stmts: []string{
			`ALTER TABLE credentials ADD COLUMN renew_ms INTEGER CHECK (renew_ms IS NULL OR (renew_ms > 0 AND expires_at IS NOT NULL))`,
		},
	},
	// 27: Name keys (issue #441). name_key and name_skel are a principal
	// name's two keys (names.KeysOf): case-folded and reduced to its UTS #39
	// confusable skeleton, folding first and mapping first. Two names that
	// share either key are one name, and every write that sets a name
	// refuses a key someone else holds (claimNameTx). The check is in the
	// writing transaction, not a UNIQUE index, because a database may
	// already hold two names with one key ("Alice" and "alice"); those are
	// kept, and the Go step logs them. The keys are computed in Go, so the
	// step fills them for every existing row, and the triggers refuse a row
	// written without them: no path that creates or renames a principal can
	// forget them.
	{
		name: "name_keys",
		stmts: []string{
			`ALTER TABLE principals ADD COLUMN name_key TEXT`,
			`ALTER TABLE principals ADD COLUMN name_skel TEXT`,
			`CREATE INDEX principals_by_name_key ON principals (name_key)`,
			`CREATE INDEX principals_by_name_skel ON principals (name_skel)`,
			`CREATE TRIGGER principals_name_key_insert BEFORE INSERT ON principals
WHEN NEW.name_key IS NULL OR NEW.name_skel IS NULL
BEGIN
	SELECT RAISE(ABORT, 'principals.name_key and name_skel are required');
END`,
			`CREATE TRIGGER principals_name_key_update BEFORE UPDATE OF name, name_key, name_skel ON principals
WHEN NEW.name_key IS NULL OR NEW.name_skel IS NULL
BEGIN
	SELECT RAISE(ABORT, 'principals.name_key and name_skel are required');
END`,
		},
		step: fillNameKeys,
	},
	// 28: Hidden principals (issue #445). Deleting an account means disabling
	// and hiding it: hidden_at is when it was hidden, NULL for every existing
	// principal. A hidden principal is always disabled, which the CHECK holds
	// to; enabling it clears both. Names starting with "hidden-" are reserved
	// for hidden principals from now on, and the Go step logs any principal
	// that already has one: it keeps its name.
	{
		name: "hidden_principals",
		stmts: []string{
			`ALTER TABLE principals ADD COLUMN hidden_at INTEGER CHECK (hidden_at IS NULL OR disabled_at IS NOT NULL)`,
		},
		step: reportReservedNames,
	},
	// 29 (problemReportsMigration): Problem reports (issue #446). One row per
	// report a person sent. document is the report as the operator reads it
	// (schema.ProblemReportV1, JSON); the columns beside it are what a list
	// shows and filters on, and what changes when an operator files it.
	// Nothing existing changes, so nothing is backfilled.
	{
		name: "problem_reports",
		stmts: []string{
			`CREATE TABLE problem_reports (
	id             INTEGER PRIMARY KEY,
	principal_id   INTEGER NOT NULL REFERENCES principals (id),
	created_at     INTEGER NOT NULL,
	state          TEXT    NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'filed')),
	client_name    TEXT    NOT NULL,
	client_version TEXT    NOT NULL,
	server_version TEXT    NOT NULL,
	often          TEXT    NOT NULL,
	document       TEXT    NOT NULL,
	issue          TEXT,
	filed_at       INTEGER,
	filed_by       INTEGER REFERENCES principals (id),
	CHECK ((state = 'filed') = (issue IS NOT NULL AND filed_at IS NOT NULL))
)`,
			`CREATE INDEX problem_reports_by_principal ON problem_reports (principal_id, created_at)`,
		},
	},
	// 30: Sign-in links (issue #493). Number 30 on main, after problem
	// reports (29, issue #446). An operator makes a one-time code that
	// signs an existing person back in: whoever uses it gets a new credential
	// for principal_id. Only the SHA-256 of the code is stored, as for
	// invites. used_at and credential_id are set together by the one use;
	// closed_at is set when the person, or the operator who made it, is
	// disabled. The row stays afterwards, for the record.
	{
		name: "sign_in_links",
		stmts: []string{
			`CREATE TABLE sign_in_links (
	id            INTEGER PRIMARY KEY,
	code_hash     TEXT    NOT NULL UNIQUE,
	principal_id  INTEGER NOT NULL REFERENCES principals (id),
	created_by    INTEGER NOT NULL REFERENCES principals (id),
	created_at    INTEGER NOT NULL,
	expires_at    INTEGER NOT NULL,
	used_at       INTEGER,
	credential_id INTEGER REFERENCES credentials (id),
	closed_at     INTEGER,
	CHECK ((used_at IS NULL) = (credential_id IS NULL))
)`,
			`CREATE INDEX sign_in_links_by_principal ON sign_in_links (principal_id)`,
			`CREATE INDEX sign_in_links_by_creator ON sign_in_links (created_by)`,
		},
	},
	// 31 (guests): Temporary guests (issue #705, ADR-009,
	// docs/design/guests-and-accounts.md §7.3). A guest is a human member
	// principal with a guest_visits row: it is a guest exactly while that row
	// is active. The row is never deleted and its handle is UNIQUE, so no
	// handle is ever given out twice; the triggers keep a visit from leaving
	// a terminal state or being removed. message_guest_attribution is written
	// by the insert trigger in the posting transaction, for an author with an
	// active visit, and never changes: a guest post keeps its handle and
	// label through End visit, hide and conversion. history_after is the
	// membership's history bound (NULL for every existing membership, which
	// is no bound). idle_ms and last_used_at give a credential an idle bound
	// (NULL for every existing credential, which has none). open_channels,
	// the joining settings (absent rows are schema.DefaultJoinSettings) and
	// invites.join_as (every existing invite stays account-only) are the
	// policy columns the entry routes use. The Go step logs the principals
	// whose names are now in the reserved guest namespace; none is renamed.
	{
		name: "guests",
		stmts: []string{
			`CREATE TABLE guest_visits (
	principal_id INTEGER PRIMARY KEY REFERENCES principals (id),
	handle       TEXT    NOT NULL UNIQUE,
	label        TEXT,
	origin       TEXT    NOT NULL CHECK (origin IN ('address', 'invite')),
	invite_id    INTEGER REFERENCES invites (id),
	state        TEXT    NOT NULL CHECK (state IN ('active', 'ended', 'converted')),
	started_at   INTEGER NOT NULL,
	expires_at   INTEGER NOT NULL,
	idle_ms      INTEGER NOT NULL CHECK (idle_ms > 0),
	ended_at     INTEGER,
	end_reason   TEXT    CHECK (end_reason IS NULL OR end_reason IN ('end_visit', 'idle', 'expired', 'operator', 'restore')),
	converted_at INTEGER,
	CHECK ((state = 'ended') = (ended_at IS NOT NULL AND end_reason IS NOT NULL)),
	CHECK ((state = 'converted') = (converted_at IS NOT NULL)),
	CHECK ((origin = 'invite') = (invite_id IS NOT NULL))
)`,
			`CREATE INDEX guest_visits_active ON guest_visits (expires_at) WHERE state = 'active'`,
			`CREATE INDEX guest_visits_by_invite ON guest_visits (invite_id) WHERE invite_id IS NOT NULL`,
			`CREATE TRIGGER guest_visits_terminal BEFORE UPDATE ON guest_visits
WHEN OLD.state <> 'active' OR NEW.handle IS NOT OLD.handle OR NEW.label IS NOT OLD.label
  OR NEW.origin IS NOT OLD.origin OR NEW.invite_id IS NOT OLD.invite_id OR NEW.principal_id IS NOT OLD.principal_id
  OR NEW.started_at IS NOT OLD.started_at OR NEW.expires_at IS NOT OLD.expires_at OR NEW.idle_ms IS NOT OLD.idle_ms
BEGIN
	SELECT RAISE(ABORT, 'a guest visit only ever moves from active to ended or converted');
END`,
			`CREATE TRIGGER guest_visits_no_delete BEFORE DELETE ON guest_visits
BEGIN
	SELECT RAISE(ABORT, 'guest visits are never deleted');
END`,
			`ALTER TABLE channel_members ADD COLUMN history_after INTEGER CHECK (history_after IS NULL OR history_after >= 0)`,
			`CREATE TABLE message_guest_attribution (
	message_id INTEGER PRIMARY KEY REFERENCES messages (id),
	handle     TEXT    NOT NULL,
	label      TEXT
)`,
			`CREATE TRIGGER messages_guest_attribution AFTER INSERT ON messages
BEGIN
	INSERT INTO message_guest_attribution (message_id, handle, label)
	SELECT NEW.id, v.handle, v.label FROM guest_visits v
	WHERE v.principal_id = NEW.author_id AND v.state = 'active';
END`,
			`CREATE TRIGGER message_guest_attribution_no_update BEFORE UPDATE ON message_guest_attribution
BEGIN
	SELECT RAISE(ABORT, 'message guest attribution is immutable');
END`,
			`CREATE TRIGGER message_guest_attribution_no_delete BEFORE DELETE ON message_guest_attribution
BEGIN
	SELECT RAISE(ABORT, 'message guest attribution is immutable');
END`,
			`ALTER TABLE credentials ADD COLUMN idle_ms INTEGER CHECK (idle_ms IS NULL OR idle_ms > 0)`,
			`ALTER TABLE credentials ADD COLUMN last_used_at INTEGER`,
			`CREATE TABLE open_channels (
	channel_id INTEGER PRIMARY KEY REFERENCES channels (id),
	added_by   INTEGER REFERENCES principals (id),
	added_at   INTEGER NOT NULL
)`,
			`ALTER TABLE invites ADD COLUMN join_as TEXT NOT NULL DEFAULT 'account' CHECK (join_as IN ('account', 'guest', 'both'))`,
		},
		step: reportReservedGuestNames,
	},
	// 32 (passwordsMigration): Passwords and operator authentication (issue #707,
	// docs/design/guests-and-accounts.md §7.3). passwords holds one Argon2id
	// record per principal that has a password, never a password; a
	// principal with no row has none. auth_generation is the principal's
	// authentication generation: every credential, link, pending login and
	// setup token records the one it was issued under and is live only
	// while it is still the principal's, so one bump ends them all. Every
	// existing row is generation 0 and every principal starts at 0, so
	// nothing is invalidated by the migration itself. scope and
	// recent_auth_until are a credential's reach and its re-authentication
	// proof; purpose and label make a sign-in link one of the purposes of
	// schema.SignInLinkPurpose, every existing one sign_in. pending_logins
	// are the challenges an operator's password yields, bound to the
	// address they were issued to by address_key, a keyed HMAC of it that
	// the server makes and only it can check, never the address itself;
	// totp and setup_tokens are the operator's second factor and the
	// host-made setup tokens. Nothing is backfilled.
	{
		name: "passwords",
		stmts: []string{
			`CREATE TABLE passwords (
	principal_id INTEGER PRIMARY KEY REFERENCES principals (id),
	hash         TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
)`,
			`ALTER TABLE principals ADD COLUMN auth_generation INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE credentials ADD COLUMN auth_generation INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE credentials ADD COLUMN scope TEXT NOT NULL DEFAULT 'full' CHECK (scope IN ('full', 'setup'))`,
			`ALTER TABLE credentials ADD COLUMN recent_auth_until INTEGER`,
			`ALTER TABLE sign_in_links ADD COLUMN auth_generation INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE sign_in_links ADD COLUMN purpose TEXT NOT NULL DEFAULT 'sign_in' CHECK (purpose IN ('sign_in', 'device', 'reset', 'enrollment', 'conversion'))`,
			`ALTER TABLE sign_in_links ADD COLUMN label TEXT`,
			`CREATE TABLE pending_logins (
	id              INTEGER PRIMARY KEY,
	challenge_hash  TEXT    NOT NULL UNIQUE,
	principal_id    INTEGER NOT NULL REFERENCES principals (id),
	address_key     TEXT    NOT NULL,
	auth_generation INTEGER NOT NULL,
	created_at      INTEGER NOT NULL,
	expires_at      INTEGER NOT NULL,
	attempts        INTEGER NOT NULL DEFAULT 0,
	spent_at        INTEGER
)`,
			`CREATE INDEX pending_logins_by_principal ON pending_logins (principal_id)`,
			`CREATE TABLE totp (
	principal_id   INTEGER PRIMARY KEY REFERENCES principals (id),
	secret         BLOB,
	enrolled_at    INTEGER,
	pending_secret BLOB,
	pending_at     INTEGER,
	last_step      INTEGER NOT NULL DEFAULT 0
)`,
			`CREATE TABLE setup_tokens (
	id              INTEGER PRIMARY KEY,
	token_hash      TEXT    NOT NULL UNIQUE,
	principal_id    INTEGER NOT NULL REFERENCES principals (id),
	auth_generation INTEGER NOT NULL,
	created_at      INTEGER NOT NULL,
	expires_at      INTEGER NOT NULL,
	spent_at        INTEGER
)`,
			`CREATE INDEX setup_tokens_by_principal ON setup_tokens (principal_id)`,
		},
	},
	// 33 (channelNameKeyMigration): Channel name keys (issue #727,
	// docs/design/channel-rename.md §3.5). A channel name is unique by its
	// two keys, as a principal's is since migration 27: a name that reads
	// the same as another channel's is taken, on create and on rename
	// (claimChannelNameTx). As there, the check is in the writing
	// transaction, not a UNIQUE index, because a database may already hold
	// two channels with one key; those are kept, and the Go step logs them.
	// The step fills the keys of every existing channel and writes no audit
	// row; the triggers refuse a row written without them.
	{
		name: "channel_name_keys",
		stmts: []string{
			`ALTER TABLE channels ADD COLUMN name_key TEXT`,
			`ALTER TABLE channels ADD COLUMN name_skel TEXT`,
			`CREATE INDEX channels_by_name_key ON channels (name_key)`,
			`CREATE INDEX channels_by_name_skel ON channels (name_skel)`,
			`CREATE TRIGGER channels_name_key_insert BEFORE INSERT ON channels
WHEN NEW.name_key IS NULL OR NEW.name_skel IS NULL
BEGIN
	SELECT RAISE(ABORT, 'channels.name_key and name_skel are required');
END`,
			`CREATE TRIGGER channels_name_key_update BEFORE UPDATE OF name, name_key, name_skel ON channels
WHEN NEW.name_key IS NULL OR NEW.name_skel IS NULL
BEGIN
	SELECT RAISE(ABORT, 'channels.name_key and name_skel are required');
END`,
		},
		step: fillChannelNameKeys,
	},
	// 34 (ownerMarkMigration): the owner mark on principals (issue #788,
	// ADR-010, docs/design/delegated-administration.md §3.1). Every existing
	// operator is promoted so an upgraded server is never left without an
	// owner; reportPromotedOwners logs their live credentials and bound hooks.
	{
		name: "owner_mark",
		stmts: []string{
			`ALTER TABLE principals ADD COLUMN owner INTEGER NOT NULL DEFAULT 0
			CHECK (owner IN (0, 1) AND (owner = 0 OR role = 'operator'))`,
			`UPDATE principals SET owner = 1 WHERE role = 'operator'`,
		},
		step: reportPromotedOwners,
	},
	// 35 (channelManagesMigration): per-channel manager grant (issue #789,
	// ADR-010, docs/design/delegated-administration.md §3.2). Every existing
	// membership starts with manages = 0.
	{
		name: "channel_manages",
		stmts: []string{
			`ALTER TABLE channel_members ADD COLUMN manages INTEGER NOT NULL DEFAULT 0 CHECK (manages IN (0, 1))`,
		},
	},
	// 36: Temporary servers and password-only operators (issues #866 and
	// #875, ADR-011 items 1, 2.1 and 5, ADR-012 items 3 and 4). server_mode
	// is one row: the mode conchd last started in and whether it allowed
	// password-only operators (StartMode), kept so the next start can tell
	// when password-only stops and end what it made, and read by every
	// store-side check that lets a password-only operator through. No row
	// means no server has started since this migration: the next start
	// writes it. setup_totp_only marks a setup credential that has set its
	// operator's password where password-only is allowed: it keeps only the
	// authenticator routes and its own end (setupTOTPOnlyRoutes), so it
	// cannot replace the password again. It is on setup credentials only. Every existing credential starts without it,
	// so nothing changes for them.
	{
		name: "server_mode",
		stmts: []string{
			`CREATE TABLE server_mode (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	mode          TEXT    NOT NULL CHECK (mode IN ('normal', 'temporary')),
	password_only INTEGER NOT NULL CHECK (password_only IN (0, 1) AND (password_only = 1 OR mode = 'normal')),
	updated_at    INTEGER NOT NULL
)`,
			`ALTER TABLE credentials ADD COLUMN setup_totp_only INTEGER NOT NULL DEFAULT 0
			CHECK (setup_totp_only IN (0, 1) AND (setup_totp_only = 0 OR scope = 'setup'))`,
		},
	},
	// Message reactions (issue #765, docs/design/message-reactions.md §7.1). A
	// reaction is one durable record (message, principal, emoji): one principal
	// has reacted to one message with one canonical emoji key. The primary key
	// is that uniqueness rule, in the order the summary (group by emoji within
	// a message) and the reactor list (range over one emoji by principal) read
	// it. channel_id is the message's channel, checked in the write
	// transaction. guest_handle and guest_label are filled when the reactor is
	// in an active guest visit at write time and never updated, as
	// message_guest_attribution is for a message. Rows are never updated: only
	// the owner's own removal or a moderator's deletes one. They outlive the
	// reactor's access (leaving, disabling, hiding, ending a guest visit,
	// conversion) on purpose, as messages do. Nothing is backfilled.
	{
		name: "message_reactions",
		stmts: []string{
			`CREATE TABLE message_reactions (
	message_id   INTEGER NOT NULL REFERENCES messages (id),
	emoji        TEXT    NOT NULL,
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	created_at   INTEGER NOT NULL,
	guest_handle TEXT,
	guest_label  TEXT,
	PRIMARY KEY (message_id, emoji, principal_id)
) WITHOUT ROWID`,
			`CREATE INDEX message_reactions_by_principal ON message_reactions (message_id, principal_id)`,
		},
	},
	// 38: Message edits (issue #845, docs/design/message-editing.md §8). The
	// first migration under which a messages row changes: body and edited_at
	// only, and only by EditOwnMessage (audience.go). A trigger refuses an
	// UPDATE that names any other column. message_revisions keeps every
	// version of an edited message's text, append-only: revision 1 is the
	// text as posted, written by the first edit, so a message never edited
	// has no rows. messages_fts is external content: its entry is replaced by
	// deleting it with the old values and inserting the new, so old words
	// stop matching. This supersedes the "messages are never updated" of
	// migrations 15 and 22. Nothing is backfilled.
	{
		name: "message_edits",
		stmts: []string{
			`ALTER TABLE messages ADD COLUMN edited_at INTEGER`,
			`CREATE TABLE message_revisions (
	message_id INTEGER NOT NULL REFERENCES messages (id),
	revision   INTEGER NOT NULL CHECK (revision >= 1),
	body       TEXT    NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (message_id, revision)
)`,
			`CREATE TRIGGER message_revisions_no_update BEFORE UPDATE ON message_revisions
BEGIN SELECT RAISE(ABORT, 'message revisions are append-only'); END`,
			`CREATE TRIGGER message_revisions_no_delete BEFORE DELETE ON message_revisions
BEGIN SELECT RAISE(ABORT, 'message revisions are append-only'); END`,
			// A value comparison, not "UPDATE OF <columns>": the column list does not
			// fire for an update through the rowid alias, which would change id.
			`CREATE TRIGGER messages_only_body_changes BEFORE UPDATE ON messages
WHEN NEW.id IS NOT OLD.id OR NEW.channel_id IS NOT OLD.channel_id
  OR NEW.author_id IS NOT OLD.author_id OR NEW.created_at IS NOT OLD.created_at
  OR NEW.payload_schema IS NOT OLD.payload_schema OR NEW.payload_json IS NOT OLD.payload_json
  OR NEW.audience_kind IS NOT OLD.audience_kind OR NEW.net_id IS NOT OLD.net_id
  OR NEW.thread_root_id IS NOT OLD.thread_root_id
BEGIN SELECT RAISE(ABORT, 'only a message body and edited_at may change'); END`,
			`CREATE TRIGGER messages_edited_at_forward BEFORE UPDATE OF edited_at ON messages
WHEN NEW.edited_at IS NULL OR NEW.edited_at <= COALESCE(OLD.edited_at, OLD.created_at)
BEGIN SELECT RAISE(ABORT, 'edited_at must move forward'); END`,
			`CREATE TRIGGER messages_fts_update AFTER UPDATE OF body ON messages
BEGIN
	INSERT INTO messages_fts (messages_fts, rowid, body, fts_channel)
		VALUES ('delete', OLD.id, OLD.body, OLD.fts_channel);
	INSERT INTO messages_fts (rowid, body, fts_channel)
		VALUES (NEW.id, NEW.body, NEW.fts_channel);
END`,
		},
	},
	// 39 (permissionsMigration): Configurable role permissions (issue #1013,
	// ADR-014, docs/design/admin-roles.md §9). role_permissions holds the
	// cells of the permissions document that have been written. An absent
	// row reads as the catalog default (schema.Permission.Default), so the
	// table starts empty and every route behaves as before. permission has no CHECK, so a permission added later
	// needs no table rebuild; the store refuses an unknown one on write and
	// ignores one on read, and decides fixed cells in code
	// (schema.Permission.Fixed), never from a row. The Go step
	// (initializePermissions) maps a hide_members setting, where one exists,
	// onto the member cell of see_member_directory, writes the
	// permissions_revision setting as 1 and audits permissions_initialized.
	{
		name: "role_permissions",
		stmts: []string{
			`CREATE TABLE role_permissions (
	role       TEXT    NOT NULL CHECK (role IN ('member', 'operator')),
	permission TEXT    NOT NULL,
	granted    INTEGER NOT NULL CHECK (granted IN (0, 1)),
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (role, permission)
)`,
		},
		step: initializePermissions,
	},
	// 40 (communityMigration): One community (issue #979, ADR-013,
	// docs/design/community-model.md §6). These are the DDL steps: a
	// channel's visibility (step 1) and its default mark (step 2), with two
	// triggers in place of the cross-column CHECK an ADD COLUMN cannot carry
	// (a default channel is public); default_listed_by, who listed a default
	// channel, in place of open_channels.added_by (the lister rule of
	// ADR-014 §7.3; a principal id with no REFERENCES clause, which cannot
	// dangle because principals are never deleted); the record of the
	// history bounds step 5 clears; and invites.link (step 8), 'legacy' for
	// every existing invite. The Go step (migrateToCommunity) runs the
	// preflight and steps 3 to 11 in this same transaction. open_channels
	// stays, unread, until migration 46 drops it (I13).
	{
		name: "community",
		stmts: []string{
			`ALTER TABLE channels ADD COLUMN visibility TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('public', 'private'))`,
			`ALTER TABLE channels ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1))`,
			`ALTER TABLE channels ADD COLUMN default_listed_by INTEGER`,
			`CREATE TRIGGER channels_default_public_insert BEFORE INSERT ON channels
WHEN NEW.is_default = 1 AND NEW.visibility <> 'public'
BEGIN SELECT RAISE(ABORT, 'a default channel must be public'); END`,
			`CREATE TRIGGER channels_default_public_update BEFORE UPDATE OF is_default, visibility ON channels
WHEN NEW.is_default = 1 AND NEW.visibility <> 'public'
BEGIN SELECT RAISE(ABORT, 'a default channel must be public'); END`,
			`CREATE TABLE legacy_history_bounds (
	channel_id    INTEGER NOT NULL,
	principal_id  INTEGER NOT NULL,
	history_after INTEGER NOT NULL,
	cleared_at    INTEGER NOT NULL,
	PRIMARY KEY (channel_id, principal_id)
)`,
			`ALTER TABLE invites ADD COLUMN link TEXT NOT NULL DEFAULT 'legacy' CHECK (link IN ('legacy', 'member', 'guest'))`,
		},
		step: migrateToCommunity,
	},
	// 41 (archiveMigration): archive a channel without deleting it (issue
	// #844). archived_at is Unix seconds; NULL means the channel is live, so
	// every existing channel stays live.
	{
		name: "channel_archive",
		stmts: []string{
			`ALTER TABLE channels ADD COLUMN archived_at INTEGER`,
		},
	},
	// 42 (issuedByMigration): who issued each credential and hook (issue
	// #1024, ADR-014 O13, docs/design/admin-roles.md §7.5, §12 A12). The
	// principal that issued the row, NULL when no principal did or none is
	// on record. The Go step (backfillIssuedBy) fills it from the audit
	// trail: the latest credential_created, credential_rotated or
	// hook_created row naming the id whose actor is a principal; a row
	// from before those events carried their actor (e48b6e3, 2026-10-08)
	// stays NULL. The live paths (insertCredentialTx, CreateHookWithLabel)
	// write it from then on.
	{
		name: "issued_by",
		stmts: []string{
			`ALTER TABLE credentials ADD COLUMN issued_by INTEGER REFERENCES principals (id)`,
			`ALTER TABLE hooks ADD COLUMN issued_by INTEGER REFERENCES principals (id)`,
		},
		step: backfillIssuedBy,
	},
	// 43: AI administrators (issue #1326, slice S2 #1329,
	// docs/design/ai-administrators.md §7). An agent's manifest may carry a
	// grant from the agent-grantable subset of the operator permissions
	// (permissions, a JSON list, '[]' for none) and how its gated actions are
	// approved (admin, the JSON of AgentAdminV1, '' for none). admin_actions
	// is written by the admin door (#1330) in the transaction that raises a
	// gated action's approval, which is how the run proves the approval came
	// from the door and not from a client (#1330, F1 of #1328's review);
	// claimed_at is set once, by the run. Nothing changes on upgrade: no
	// agent holds anything until an owner grants it.
	{
		name: "ai_administrators",
		stmts: []string{
			`ALTER TABLE agent_manifests ADD COLUMN permissions TEXT NOT NULL DEFAULT '[]'`,
			`ALTER TABLE agent_manifests ADD COLUMN admin TEXT NOT NULL DEFAULT ''`,
			`CREATE TABLE admin_actions (
	approval_id  INTEGER PRIMARY KEY REFERENCES approvals (id),
	agent_id     INTEGER NOT NULL REFERENCES principals (id),
	action       TEXT    NOT NULL,
	requested_at INTEGER NOT NULL,
	claimed_at   INTEGER,
	ran_at       INTEGER,
	http_status  INTEGER,
	error_code   TEXT
)`,
		},
	},
	// 44 (cameraDefaultMigration): use_camera is on by default from now on
	// (issue #1361), and a server that existed before keeps it off. No SQL:
	// pinCameraOff stores the old value where no cell was stored.
	{name: "camera_default", step: pinCameraOff},
	// 45: Channel moderation (issue #849, docs/design/moderation.md §6 and
	// §7, signed off 2026-11-05). channel_bans keeps a principal out of a
	// channel, keyed by id so a rename, conversion or hide does not lift it;
	// no name is stored, the list reads the principal's current one.
	// message_removals marks a message removed: the messages row is never
	// touched (migration 38's messages_only_body_changes stays as it is) and
	// the tombstone is projected on read. Both are append-only in meaning;
	// the triggers make "no unremove" a database fact, as message revisions
	// are append-only. created_by and removed_by are NULL for a write with
	// authentication off (the system actor), as credentials.issued_by is.
	// Nothing is backfilled; no published field changes meaning.
	{
		name: "channel_moderation",
		stmts: []string{
			`CREATE TABLE channel_bans (
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	created_by   INTEGER REFERENCES principals (id),
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (channel_id, principal_id)
)`,
			`CREATE TABLE message_removals (
	message_id INTEGER PRIMARY KEY REFERENCES messages (id),
	channel_id INTEGER NOT NULL REFERENCES channels (id),
	removed_by INTEGER REFERENCES principals (id),
	removed_at INTEGER NOT NULL
)`,
			`CREATE TRIGGER message_removals_no_update BEFORE UPDATE ON message_removals
BEGIN SELECT RAISE(ABORT, 'message removals are permanent'); END`,
			`CREATE TRIGGER message_removals_no_delete BEFORE DELETE ON message_removals
BEGIN SELECT RAISE(ABORT, 'message removals are permanent'); END`,
		},
	},
	// 46: drop open_channels (issue #998, design I13). Migration 40 turned
	// every channel listed there into a public default channel
	// (channels.is_default, default_listed_by) and left the table in place,
	// unread, for one release cycle; nothing reads or writes it since. The
	// joining settings' open_channels is now a projection of the default
	// channels. Every other table is untouched. A rollback to an older
	// binary uses the pre-upgrade backup, not this table.
	{
		name: "drop_open_channels",
		stmts: []string{
			`DROP TABLE open_channels`,
		},
	},
	// 47 (channelTopicMigration): a channel's one-line topic (issue #1503,
	// docs/design/channel-topic.md). The empty string is no topic, so every
	// existing channel has none; there is no audit row and no fill step.
	{
		name: "channel_topic",
		stmts: []string{
			`ALTER TABLE channels ADD COLUMN topic TEXT NOT NULL DEFAULT ''`,
		},
	},
	// 48: per-credential notification preferences (issue #1713, Mobile M11-A,
	// docs/design/mobile-notifications.md §6.1). One row per credential, which
	// is one sign-in; no row means the defaults (policy off). muted is a JSON
	// array of channel ids, at most schema.MaxMutedChannels, ascending and
	// without duplicates, and is never checked against membership. The row
	// lives and dies with its credential: every site that sets
	// credentials.revoked_at deletes it in the same transaction
	// (endCredentialNotificationsTx), and the session sweep deletes the rows
	// of credentials that have expired or gone idle.
	{
		name: "notification_preferences",
		stmts: []string{
			`CREATE TABLE notification_preferences (
	credential_id          INTEGER PRIMARY KEY REFERENCES credentials (id),
	policy                 TEXT    NOT NULL CHECK (policy IN ('off', 'mentions', 'all')),
	preview                INTEGER NOT NULL CHECK (preview IN (0, 1)),
	quiet_when_unreachable INTEGER NOT NULL CHECK (quiet_when_unreachable IN (0, 1)),
	muted                  TEXT    NOT NULL CHECK (json_valid(muted)),
	updated_at             INTEGER NOT NULL
)`,
		},
	},
	// 49: push registrations (issue #1714, Mobile M11-B,
	// docs/design/mobile-notifications.md §5). One row per registration: an
	// address one credential (one sign-in) wants woken. id is 32 random bytes
	// in unpadded base64url. The target (endpoint, p256dh, auth, provider,
	// token) is write-only on the wire and is cleared when the row expires
	// (threat T9): the CHECK makes that a property of the table, not only of
	// the code that ends a registration. Only target_fingerprint, 8 bytes of
	// SHA-256 in hex, survives. A registration holds no preference. Every
	// site that revokes a credential expires its rows in the same transaction
	// (endCredentialNotificationsTx), and the session sweep expires those of
	// credentials that expired or went idle and those with no fetch and no
	// update for 35 days.
	{
		name: "push_registrations",
		stmts: []string{
			`CREATE TABLE push_registrations (
	id                 TEXT    PRIMARY KEY,
	credential_id      INTEGER NOT NULL REFERENCES credentials (id),
	principal_id       INTEGER NOT NULL REFERENCES principals (id),
	transport          TEXT    NOT NULL CHECK (transport IN ('webpush', 'relay')),
	platform           TEXT    NOT NULL CHECK (platform IN ('ios', 'android', 'web')),
	app                TEXT    NOT NULL,
	endpoint           TEXT    NOT NULL DEFAULT '',
	p256dh             TEXT    NOT NULL DEFAULT '',
	auth               TEXT    NOT NULL DEFAULT '',
	provider           TEXT    NOT NULL DEFAULT '',
	token              TEXT    NOT NULL DEFAULT '',
	target_fingerprint TEXT    NOT NULL,
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL,
	last_wake_at       INTEGER,
	last_fetch_at      INTEGER,
	state              TEXT    NOT NULL CHECK (state IN ('active', 'expired')),
	ended_at           INTEGER,
	end_reason         TEXT,
	CHECK (state = 'active' OR (ended_at IS NOT NULL AND end_reason IS NOT NULL
		AND endpoint = '' AND p256dh = '' AND auth = '' AND provider = '' AND token = ''))
)`,
			`CREATE INDEX push_registrations_by_credential ON push_registrations (credential_id) WHERE state = 'active'`,
			`CREATE INDEX push_registrations_by_principal ON push_registrations (principal_id) WHERE state = 'active'`,
		},
	},
	// 50: distinguish author removals from moderation, including a moderator
	// removing their own message. Existing rows keep their original meaning.
	{name: "removal_by_author", stmts: []string{`ALTER TABLE message_removals ADD COLUMN by_author INTEGER NOT NULL DEFAULT 0 CHECK (by_author IN (0, 1))`}},
	// 51: personal blocks (issue #1832, docs/design/blocks.md). One row per
	// (owner, blocked) pair: owner_id would rather not see or be alerted
	// about blocked_id. It is a preference of the owner's, read only for the
	// owner (their list, their feed, their wakes) and never for anyone
	// else, so no audit row is written: the audit log is read by operators,
	// and a block is not theirs to see. At most schema.MaxBlocks rows per
	// owner, enforced in PutBlock. The primary key serves "does owner block
	// author?", the only question the alert paths ask. Nothing is backfilled.
	{
		name: "personal_blocks",
		stmts: []string{
			`CREATE TABLE blocks (
	owner_id   INTEGER NOT NULL REFERENCES principals (id),
	blocked_id INTEGER NOT NULL REFERENCES principals (id),
	created_at INTEGER NOT NULL,
	PRIMARY KEY (owner_id, blocked_id),
	CHECK (owner_id <> blocked_id)
) WITHOUT ROWID`,
		},
	},
	// 52 (credentialProvenanceMigration): who made each credential (issue
	// #2042, provenance.go). credentials.self_made is 1 when the principal
	// made it for themselves, 0 when another principal made it or nobody
	// knows; sign_in_links.self_made is 1 for a device link made on a
	// self-made credential, which is what its redemption passes on. Every
	// existing row is 0, made by another: the conservative answer, since
	// which path made an old row is not on record. The DM and call routes
	// refuse a credential that is not self-made; nothing else reads it.
	// account_notices holds what a member is told about their own account
	// (account_notices.go): a password set through a link another principal
	// made. It starts empty; nothing is backfilled.
	{
		name: "credential_provenance",
		stmts: []string{
			`ALTER TABLE credentials ADD COLUMN self_made INTEGER NOT NULL DEFAULT 0 CHECK (self_made IN (0, 1))`,
			`ALTER TABLE sign_in_links ADD COLUMN self_made INTEGER NOT NULL DEFAULT 0 CHECK (self_made IN (0, 1))`,
			`CREATE TABLE account_notices (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	kind         TEXT    NOT NULL,
	by_name      TEXT    NOT NULL,
	at           INTEGER NOT NULL,
	dismissed_at INTEGER
)`,
			`CREATE INDEX account_notices_open ON account_notices (principal_id, id) WHERE dismissed_at IS NULL`,
		},
	},
	// 53 (dmMigration): local direct messages (issue #2017, ADR-017). The
	// statements are in dm_migration.go, beside the store code they serve.
	{name: "dm", stmts: dmMigration},
	// 54 (dmPolicyMigration): who may contact whom by direct message (issue
	// #2018, ADR-017 Decisions 4 and 9): principals.dm_allowed, the
	// operator's per-person switch, 1 for every existing row; and
	// dm_contact_preferences, a person's own preference, empty (everyone).
	// The server-wide switch is a server_settings row, absent (on). The
	// statements are in dm_policy.go.
	{name: "dm_policy", stmts: dmPolicyMigrationStatements},
	// 55 (privateCallMigration): private 1:1 calls (issue #2030, ADR-017).
	// The statements are in private_call.go.
	{name: "private_call", stmts: privateCallMigration},
	// 56 and 57: private-call media rooms and the retired-room sweep (#2032).
	{name: "private_call_media", stmts: privateCallMediaMigration},
	{name: "private_call_media_watch", stmts: privateCallMediaWatchMigration},
	// 58: per-conversation direct message IDs (#2236).
	{name: "dm_sequence", stmts: dmSequenceMigration},
	// 59: per-conversation direct message file IDs (#2023).
	{name: "dm_file_sequence", stmts: dmFileSequenceMigration},
	// 60 (agentAccessSweepMigration): revokes, once, the credentials and
	// hooks an operator issued to an agent that holds admin Permissions
	// (issue #2286). No SQL: sweepForeignIssuedAgentAccess does it.
	{name: "agent_access_sweep", step: sweepForeignIssuedAgentAccess},
	// 61: pending DM uploads may expire (#2292).
	{name: "dm_file_expiry", stmts: dmFileExpiryMigration},
	// 62: channel file ids are never reused after a pending upload expires
	// (#2323). The table rebuild is in channel_file_autoincrement_migration.go.
	{name: "channel_file_autoincrement", stmts: channelFileAutoincrementMigration},
	// 63: kept operator sign-ins (issue #2261, ADR-012 amendment).
	// Existing credentials and pending logins remain ordinary.
	{
		name: "kept_operator_sign_in",
		stmts: []string{
			`ALTER TABLE credentials ADD COLUMN kept INTEGER NOT NULL DEFAULT 0 CHECK (kept IN (0, 1))`,
			`ALTER TABLE credentials ADD COLUMN device_name TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE credentials ADD COLUMN kept_renewal_audited_at INTEGER`,
			`ALTER TABLE pending_logins ADD COLUMN keep_device_name TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE account_notices ADD COLUMN device_name TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE server_mode ADD COLUMN keep_operator_signin INTEGER NOT NULL DEFAULT 1 CHECK (keep_operator_signin IN (0, 1))`,
		},
	},
	// 64: operator-assisted password recovery (issue #2263, ADR-018).
	{
		name: "password_recovery_requests",
		stmts: []string{
			`CREATE TABLE password_recovery_requests (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	address      TEXT    NOT NULL,
	created_at   INTEGER NOT NULL,
	closed_at    INTEGER
)`,
			`CREATE INDEX password_recovery_requests_open
			 ON password_recovery_requests (id) WHERE closed_at IS NULL`,
			`CREATE UNIQUE INDEX password_recovery_requests_open_principal
			 ON password_recovery_requests (principal_id) WHERE closed_at IS NULL`,
			`ALTER TABLE account_notices ADD COLUMN recovery_request_id INTEGER REFERENCES password_recovery_requests (id)`,
			`CREATE INDEX account_notices_open_recovery_request
			 ON account_notices (recovery_request_id) WHERE recovery_request_id IS NOT NULL AND dismissed_at IS NULL`,
		},
	},
	// 65: channel posting mode for announcement channels (#2427).
	{name: "channel_posting", stmts: []string{
		`ALTER TABLE channels ADD COLUMN posting TEXT NOT NULL DEFAULT 'everyone' CHECK (posting IN ('everyone', 'managers'))`,
	}},
	// 66: recovery code sets (#2266, ADR-018 B-2).
	{
		name: "password_recovery_codes",
		stmts: []string{
			`CREATE TABLE password_recovery_codes (
			 code_hash TEXT PRIMARY KEY NOT NULL,
			 principal_id INTEGER NOT NULL REFERENCES principals (id) ON DELETE CASCADE
			)`,
			`CREATE INDEX password_recovery_codes_principal ON password_recovery_codes (principal_id)`,
		},
	},
	// 67: retryable principal provisioning by an immutable external reference (#2386).
	{name: "principal_external_ref", stmts: []string{
		`ALTER TABLE principals ADD COLUMN external_ref TEXT COLLATE BINARY`,
		`CREATE UNIQUE INDEX principals_external_ref_unique
			ON principals(external_ref) WHERE external_ref IS NOT NULL`,
	}},
	// 68: avatars (#2596, docs/design/avatars.md §3.1, §6): one re-encoded
	// PNG per principal, its bytes in the row, nothing to back-fill. The
	// index serves the authored clause of the avatar read (§3.6, §10):
	// whether a principal wrote anything in a channel.
	{name: "principal_avatars", stmts: []string{
		`CREATE TABLE principal_avatars (
	principal_id INTEGER PRIMARY KEY REFERENCES principals (id),
	sha256       TEXT    NOT NULL CHECK (length(sha256) = 64),
	media_type   TEXT    NOT NULL,
	width        INTEGER NOT NULL CHECK (width > 0),
	height       INTEGER NOT NULL CHECK (height > 0),
	size         INTEGER NOT NULL CHECK (size > 0),
	bytes        BLOB    NOT NULL,
	created_at   INTEGER NOT NULL
)`,
		`CREATE INDEX messages_by_author ON messages (author_id, channel_id)`,
	}},
	// 69 (setupChoiceMigration): the setup choice and the freeze of existing
	// servers (Permissions V2 B1, issue #2674, docs/design/permissions-v2/
	// 03-design.md §4.2). The table, the literal snapshot and the Go step
	// (freezePermissions) are in setup_choice_migration.go.
	{name: "setup_choice", stmts: setupChoiceTableStatements, step: freezePermissions},
	// 70: channel notification settings (issue #1831): a level per channel
	// and a mute that ends on its own, per credential as the preferences of
	// migration 48 are. A mute with no end has muted 1 and muted_until NULL;
	// muted_until is the end in Unix milliseconds. Nothing to back-fill: no
	// row is the defaults. See notification_channels.go.
	{name: "channel_notification_settings", stmts: []string{
		`CREATE TABLE channel_notification_settings (
	credential_id INTEGER NOT NULL REFERENCES credentials (id),
	channel_id    INTEGER NOT NULL REFERENCES channels (id),
	level         TEXT    NOT NULL CHECK (level IN ('default', 'off', 'mentions', 'all')),
	muted         INTEGER NOT NULL CHECK (muted IN (0, 1)),
	muted_until   INTEGER CHECK (muted_until IS NULL OR muted = 1),
	updated_at    INTEGER NOT NULL,
	PRIMARY KEY (credential_id, channel_id)
) WITHOUT ROWID`,
	}},
	// 71: personal voice preferences (issue #2630,
	// docs/design/voice-control-plane.md §14). One row per (owner,
	// participant) pair the owner has turned down or muted: owner_id hears
	// principal_id at volume_percent, 0 being a mute, and unmute_percent is
	// what an Unmute returns to (0: full volume). A participant at full
	// volume has no row. It is a preference of the owner's, read only for
	// the owner and never for anyone else, so no audit row is written: the
	// audit log is read by operators, and whom a person mutes is not theirs
	// to see. principal_id has no foreign key on purpose: the server stores
	// the id as given and never looks it up, so a write is no probe for who
	// exists (voice_preferences.go). At most schema.MaxVoiceVolumes rows per
	// owner and the upper bounds of the two volumes are enforced in
	// SetVoicePreferences, by the schema's Validate. Nothing is backfilled.
	{
		name: "voice_volumes",
		stmts: []string{
			`CREATE TABLE voice_volumes (
	owner_id       INTEGER NOT NULL REFERENCES principals (id),
	principal_id   INTEGER NOT NULL CHECK (principal_id > 0),
	volume_percent INTEGER NOT NULL CHECK (volume_percent >= 0),
	unmute_percent INTEGER NOT NULL DEFAULT 0 CHECK (unmute_percent >= 0),
	updated_at     INTEGER NOT NULL,
	PRIMARY KEY (owner_id, principal_id),
	CHECK (owner_id <> principal_id),
	CHECK (unmute_percent = 0 OR volume_percent = 0)
) WITHOUT ROWID`,
		},
	},
	// 72 (translationMigration): chat translation (issue #2836, slice T2 of
	// #2501, docs/design/chat-translation.md §4.1, §4.3; ADR-021). The two
	// derived cache tables, the people's preferences and the server's
	// provider state, and the triggers that invalidate the cache in the
	// transaction of an edit or a removal. Every table starts empty and
	// nothing reads them while no provider is configured. The statements are
	// in translation_migration.go.
	{name: "chat_translation", stmts: translationMigration},
	// 73: when each reader last marked a conversation read (issue #2240,
	// docs/design/direct-messages.md §2.1). updated_at stays the time
	// last_read_id last moved, as DMReadStateV1 reports it; read_at moves on
	// every mark, even one that changes nothing, and ends a missed-call entry
	// (missedCallPendingSQL) in an empty or fully read conversation. Existing
	// marks start at their updated_at.
	{name: "dm_read_marks_read_at", stmts: []string{
		`ALTER TABLE dm_read_marks ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0`,
		`UPDATE dm_read_marks SET read_at = updated_at`,
	}},
	// 74: the client a pending login's keep opt-in came from (issue #2856,
	// ADR-012 phone amendment), which picks the kept sign-in's bounds at
	// mint. Before it only the desktop could opt in, so a pending opt-in
	// already recorded is the desktop's.
	{
		name: "kept_sign_in_client",
		stmts: []string{
			`ALTER TABLE pending_logins ADD COLUMN keep_client TEXT NOT NULL DEFAULT ''`,
			`UPDATE pending_logins SET keep_client = 'desktop' WHERE keep_device_name <> ''`,
		},
	},
	// 75 (memberLinkRequestsMigration): member link requests (Permissions
	// V2 B2b, issue #2949, docs/design/permissions-v2/03-design.md §3.2 and
	// §9 row B2). A gate table linking each request's approval to the link
	// its claim mints, registered in the approval gate registry
	// (approval_gates.go), and the nullable approved_by and request_id on
	// invites. Nothing is backfilled: no request exists before it, and the
	// link-request channel is a server_settings row that is absent (requests
	// off) until an owner names one. The statements are in
	// member_link_requests.go.
	{name: "member_link_requests", stmts: memberLinkRequestsMigration},
	// 76: a hook's body format (issue #3036, webhook-adapter.md §13):
	// conch, discord or slack, set once at creation. Every existing hook
	// reads Conch's own shape, so it is 'conch'.
	{name: "hook_format", stmts: []string{
		`ALTER TABLE hooks ADD COLUMN format TEXT NOT NULL DEFAULT 'conch'`,
	}},
	// 77: when a credential's recent-auth proof was made (issue #3100,
	// ADR-012 step-up amendment, item 3), beside recent_auth_until, when it
	// ends. A proof slides on use up to RecentAuthCap after this
	// (slideRecentAuthTx), and every clearing path ends both values in one
	// statement (clearRecentAuthSQL). Nothing is backfilled: a proof that
	// stands at the migration has no start time, so by the slide's guard it
	// never slides and ends at its original ten minutes.
	{name: "recent_auth_since", stmts: []string{
		`ALTER TABLE credentials ADD COLUMN recent_auth_since INTEGER`,
	}},
	// 78: bot profiles (issue #2925, ADR-023, server-chatbots.md §2.1):
	// one row per profiled agent, never deleted. Nothing is backfilled: no
	// agent is a bot before an operator writes its profile. The statements
	// are in bot_profiles.go.
	{name: "bot_profiles", stmts: botProfilesMigration},
	// 79: the profiled-bot read contract (issue #2926, ADR-023,
	// server-chatbots.md §2.2, §2.4, §2.5): one reply and one run per (bot,
	// trigger), channel bot policies and hosted opt-ins, membership epochs
	// and the server-held bot cursors. Nothing is backfilled: a channel with
	// no policy has its defaults. The statements are in bot_contract.go.
	{name: "bot_contract", stmts: botContractMigration},
	// 80: membership provenance (Permissions V2 B5c, issue #3147, ADR-010
	// amendment of 2026-12-19, item 3): channel_members.via, how each
	// membership was made, with manages_ordinary beside it and
	// channels.visibility_ordinary, the two facts that keep standing from
	// coming back as an ordinary via. Each column defaults to its
	// fail-closed value, and the Go step backfills what the database can
	// show. The statements and the step are in membership_via.go.
	{name: "membership_via", stmts: membershipViaStatements, step: backfillMembershipVia},
	// 81: the limits block's stored values (Permissions V2 B6, issue
	// #3156, limits.go): lowered (or set) limits only. Nothing is
	// backfilled: an absent row is the default, so an upgrade changes no
	// answer.
	{name: "permission_limits", stmts: permissionLimitsMigration},
	// 82: agent sponsors (Permissions V2 B5d, issue #3148, ADR-010
	// amendment of 2026-12-19 item 1): one sponsor per agent, the name an
	// agent notice carries, and the backfill of every existing agent, which
	// pauses and narrows nothing. The statements and the step are in
	// sponsors.go.
	{name: "agent_sponsors", stmts: agentSponsorsMigration, step: backfillAgentSponsors},
	// 83: dual-identity audit (Permissions V2 B5e, issue #3149): the
	// sponsor of an agent's act, written with each row by insertAuditEvent.
	// Nothing is backfilled: a row is the sponsor as it was at the write,
	// and an older row records none. The statement is in audit.go.
	{name: "audit_sponsor", stmts: auditSponsorMigration},
	// 84: the lifetime channel cap's upgrade (Permissions V2 B6, issue
	// #3157, D-B6-1): a database with history gets the "no cap" record, so
	// no member of an existing server is refused a channel by the new
	// default; a new one records nothing and reads the default of 10. The
	// statements and the step are in channel_cap_migration.go.
	{name: "channels_per_member_no_cap", stmts: channelCapNoCapStatements, step: recordChannelCapNoCap},
	// 85: the names a channel membership notice carries (Permissions V2
	// B6c, issue #3158): account_notices.channel_name, member_name and
	// issuer_name, empty on every existing row. Nothing is backfilled: a
	// membership written on standing before it was not announced. The
	// statements are in account_notices.go.
	{name: "standing_notice", stmts: standingNoticeMigration},
	// 86: the member profile (Permissions V2 B6, issue #3159, ADR-014
	// amendment B6-C): the stored label, and the upgrade's one labelling of
	// a database with history by its member cells. It writes no cell, no
	// limit and no revision. The statements are in profiles.go, the step in
	// profile_migration.go.
	{name: "member_profile", stmts: memberProfileStatements, step: labelMemberProfile},
	// 87: the agent grant ceiling (Permissions V2 B5f, issue #3150, ADR-010
	// amendment of 2026-12-19 item 2): agent_grant_suspensions, the record
	// the on-change audit rows and notices are diffed against, and the Go
	// step of decision D-B5-2, which moves each agent already over its
	// backfilled sponsor's ceiling to the lowest-id owner, so the upgrade
	// suspends no grant. The statements and the step are in
	// sponsor_ceiling.go.
	{name: "agent_grant_ceiling", stmts: agentGrantSuspensionsMigration, step: reassignOverCeilingAgents},
	// 88: agent scope re-approval (Permissions V2 B5g, issue #3151, ADR-010
	// amendment of 2026-12-19 item 4): agent_scope_requests, the gate table
	// of a held widening, registered in approval_gates.go. No rows are
	// written: nothing was held before it. The agent-scope approval channel
	// is a server_settings row, absent until an owner names one. The
	// statements are in agent_scope_requests.go.
	{name: "agent_scope_requests", stmts: agentScopeRequestsMigration},
	// 89: the member-like agent grants (Permissions V2 B5h, issue #3152, ADR-010
	// amendment of 2026-12-19 item 7): agent_owned_channels, which agent
	// created each channel an agent created. No row is written: no agent
	// created one before. The statements are in agent_member_grants.go.
	{name: "agent_owned_channels", stmts: agentOwnedChannelsMigration},
	// 90: channel notices (issue #3189, server-chatbots.md §2.5): the
	// server-written lines of a channel, each written beside its change's
	// audit row, never updated or deleted, and a profiled bot's join
	// written by a trigger on every membership insert. Nothing is
	// backfilled: the changes before it are in the audit log. The
	// statements are in channel_notices.go.
	{name: "channel_notices", stmts: channelNoticesMigration},
	// 91: passkeys (issue #3084, ADR-025, docs/design/passkeys.md §9.3):
	// the passkeys table, each principal's WebAuthn user handle and
	// passkey-enrolled mark, and the passkey that minted each credential and
	// made its proof. Nothing is backfilled. The statements are in
	// passkeys.go.
	{name: "passkeys", stmts: passkeysMigrationStatements},
	// 92: temporary_rooms_voice (issue #3230): where a role's use_voice is
	// stored off, its new create_temporary_rooms (which requires voice and
	// defaults on for operators) is stored off too, so an upgraded server's
	// permissions stay a valid document. What anyone holds is unchanged.
	// The step is in temporary_rooms_default.go.
	{name: "temporary_rooms_voice", step: pinTemporaryRoomsWithVoice},
	// 93: made_with (issue #3415): the credential a credential, a webhook
	// or a sign-in link was made with, and the credential an agent scope
	// request came with, so everyone who stands behind one can be told.
	// Nothing is backfilled: what an older row was made with was never
	// recorded, and NULL says so. The statements are in
	// credential_chain.go.
	{name: "made_with", stmts: madeWithMigration},
	// 94: temporary_room_storage (Permissions V2 B3d, issue #3233): the
	// temporary-room and lobby columns of channels, the settings row,
	// written disabled, and the creations the hourly quota counts. No
	// existing row changes and nothing is backfilled. The statements are in
	// temporary_rooms.go.
	{name: "temporary_room_storage", stmts: temporaryRoomStorageMigration},
	// 95: temporary_room_lifecycle (Permissions V2 B3g, issue #3236): the
	// triggers that keep messages, their revisions and their removals for good
	// let go of those of a closed temporary room, a new one keeps a closed
	// room closed, and three partial indexes serve the purge. No row changes
	// and nothing is backfilled. The statements are in
	// temporary_room_lifecycle.go.
	{name: "temporary_room_lifecycle", stmts: temporaryRoomLifecycleMigration},
	// 96: channel_voice_mutes (issue #3607, docs/design/moderation.md §12.6,
	// signed off 2026-12-29): whose microphone a moderator muted for everyone
	// in a channel, on the pattern of channel_bans (migration 45): keyed by
	// id, no name stored, created_by NULL for a write with authentication
	// off. Unlike a removed message's row it may be deleted: a mute is
	// lifted. Nothing is backfilled and no existing row changes.
	{
		name: "channel_voice_mutes",
		stmts: []string{
			`CREATE TABLE channel_voice_mutes (
	channel_id   INTEGER NOT NULL REFERENCES channels (id),
	principal_id INTEGER NOT NULL REFERENCES principals (id),
	created_by   INTEGER REFERENCES principals (id),
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (channel_id, principal_id)
)`,
		},
	},
	// 97: invite_credentials (issue #3556): the credential an invite was made
	// with, where several people stand behind it and
	// invites.credential_issuer says 0. Nothing is backfilled: it was not
	// recorded. The statements are in invite_credentials.go.
	{name: "invite_credentials", stmts: inviteCredentialsMigration},
}

// migrations holds each migration's SQL statements, by position: the view of
// namedMigrations that applyMigration and the tests that build an old schema
// read.
var migrations = migrationStatements(namedMigrations)

// migrationSteps holds the Go code that runs inside a migration's transaction
// after its SQL statements, keyed by the migration's 1-based number (the schema
// version it produces). It is the view of namedMigrations' step fields.
var migrationSteps = migrationStepsByNumber(namedMigrations)

func migrationStatements(ms []migration) [][]string {
	out := make([][]string, len(ms))
	for i, m := range ms {
		out[i] = m.stmts
	}
	return out
}

func migrationStepsByNumber(ms []migration) map[int]func(ctx context.Context, tx *sql.Tx) error {
	out := map[int]func(ctx context.Context, tx *sql.Tx) error{}
	for i, m := range ms {
		if m.step != nil {
			// The step knows its own number, so an audit row it writes
			// takes the shape audit_events has at it (insertAuditEvent).
			step, n := m.step, i+1
			out[n] = func(ctx context.Context, tx *sql.Tx) error { return step(withMigrationNumber(ctx, n), tx) }
		}
	}
	return out
}

// MigrationNames returns the migrations' names in order; the name at index i
// is migration i+1. The migration lock generator (cmd/migrationlock) reads it.
func MigrationNames() []string {
	out := make([]string, len(namedMigrations))
	for i, m := range namedMigrations {
		out[i] = m.name
	}
	return out
}

// Store is the embedded SQLite database. It is safe for concurrent use.
type Store struct {
	db *sql.DB
	// avatarAttemptSlot serializes avatar attempt counts and refusal audits
	// before they acquire a database connection.
	avatarAttemptSlot chan struct{}
	// writeTurn is the line this store's writers stand in, and writeTurnWait
	// the longest any of them waits (write_queue.go).
	writeTurn     chan struct{}
	writeTurnWait time.Duration
	// writesFull is set while writes fail for want of space (write_full.go).
	writesFull atomic.Bool
	// The reads that many events sockets ask for at once and that are
	// answered together (joined_reads.go).
	joinedMembers     joinedReads[int64, int64, map[int64]bool]
	joinedMessages    joinedReads[messageKey, int64, joinedMessage]
	joinedUnread      joinedReads[unreadKey, unreadAsk, []UnreadCount]
	joinedSessions    joinedReads[listKey, struct{}, []Session]
	joinedMemberLists joinedReads[int64, struct{}, []ChannelMember]
	// reactionMu orders the opening of summary snapshots with commits of
	// reaction writes. reactionAsOf is the newest stamp issued under it.
	reactionMu   sync.Mutex
	reactionAsOf time.Time
	// rollbackSQL replaces "ROLLBACK" in withImmediateTx when set. Tests set
	// it to a statement that fails, to exercise the path where a transaction
	// cannot be ended and the connection must be discarded.
	rollbackSQL string
	// creators caches channelCreator by channel id: the creator's id, or 0
	// for none. The creation record is written in the channel's own
	// transaction and never changes, so an answer read after the commit is
	// final.
	creatorMu sync.Mutex
	creators  map[int64]int64
	// adminActionPermission, when set, maps an administrative catalog action
	// to the permission it needs, for decision-time authority (issue #2287;
	// OnAdminActionPermission).
	adminActionPermission func(action string) (schema.Permission, bool)
	// messagePosted, when set, is told of each channel message in the order of
	// their ids (OnMessagePosted, issue #3831).
	messagePosted func(msg Message, recipients []int64) (deliver func())
	// runsEnded, when set, is told which runs a committed transaction failed
	// because their session ended (issue #405).
	runsEnded func([]EndedRun)
	// agentsPaused, when set, is told which agents a committed transaction
	// paused because their sponsor was lost (issue #3148).
	agentsPaused func([]int64)
	// roomPresence, when set, says who is connected to a temporary room now,
	// and roomOwnersChanged is told which rooms changed owner in a committed
	// transaction (issue #3237, temporary_room_owner.go).
	roomPresence      func(roomID int64) []RoomParticipant
	roomOwnersChanged func([]RoomOwnerChange)
	// guestsEnded, when set, is told which guest visits a committed
	// transaction ended (issue #705).
	guestsEnded func([]EndedGuest)
	// authChanged, when set, is told which principals' authentication
	// generation a committed restore moved on (issue #716).
	authChanged func([]int64)
	// privateCallUpdate receives committed call revisions for live delivery.
	privateCallUpdate func(PrivateCallUpdate)
	// voiceRoomPrefix starts the name of each new voice room; empty means
	// the default. See SetVoiceRoomPrefix.
	voiceRoomPrefix string
	// serverKeys are the keys of the server's name, which no permanent
	// principal may take (issue #760); empty reserves nothing. See
	// SetServerName.
	serverKeys names.Keys
	// limitCeilings is the host layer of the limits block (limits.go,
	// SetLimitCeilings); unset, each limit's ceiling is its compiled bound.
	limitCeilings limitCeilingsHolder
	// reportedMessages, when set, is the messages of a closed temporary room
	// that are under an open report, which the purge keeps
	// (PurgeTemporaryRooms). No code sets it yet: a report on a message is
	// issue #1841's, and a problem report (reports.go) names no message. A
	// test sets it.
	reportedMessages func(ctx context.Context, tx execer, channelID int64) ([]int64, error)
}

// EndedRun names a run that ended with its session: the store changed it
// without SetRunState, so the server must be told to push it.
type EndedRun struct {
	ID, ChannelID int64
}

// OnRunsEnded sets the function the store calls, after the commit and never
// inside a transaction, with the runs a session-ending call failed. Set it
// before the store is used from more than one goroutine. There is one such
// function: a later call replaces the earlier one, so one store serves one
// Server.
func (s *Store) OnRunsEnded(fn func([]EndedRun)) { s.runsEnded = fn }

// announceRunsEnded tells the OnRunsEnded function about runs, if there are
// any. Callers reach it only after their transaction has committed.
func (s *Store) announceRunsEnded(runs []EndedRun) {
	if len(runs) > 0 && s.runsEnded != nil {
		s.runsEnded(runs)
	}
}

// Open opens (creating if necessary) the database at path, enables WAL mode
// and foreign-key enforcement on every connection, and applies any pending
// migrations. Migrations are idempotent: reopening an up-to-date database is
// a no-op. It refuses a schema in which a table refers to approvals outside
// the approval gate registry (CheckApprovalGateCoverage, issue #2672). Then
// it turns off any joining setting that admits guests
// (NormalizeGuestSettings, issue #1005).
func Open(ctx context.Context, path string) (*Store, error) {
	return OpenWithOptions(ctx, path, OpenOptions{})
}

// OpenOptions are the per-store resource caps of the open path (multi-community
// P2, 08 section 8.5, T-S3). Only the cell host sets them; the zero value
// means exactly what Open has always done: no cap on the pool, SQLite's
// default page cache and its default WAL autocheckpoint, and a DSN
// byte-identical to the single-mode one. secure_delete(1) is on in every mode
// and is not an option.
type OpenOptions struct {
	// MaxOpenConns caps the connection pool (sql.DB.SetMaxOpenConns). Zero is
	// no cap.
	MaxOpenConns int
	// CacheSizeKiB is the per-connection page cache in KiB (PRAGMA cache_size
	// with a negative value). Zero leaves SQLite's default.
	CacheSizeKiB int
	// WALAutocheckpointPages is PRAGMA wal_autocheckpoint, in pages. Zero
	// leaves SQLite's default.
	WALAutocheckpointPages int
	// Driver is the name of the database/sql driver. Empty is SQLite's own.
	// Only tests set it, to one that counts the statements it hands on.
	Driver string
}

// DefaultCellOpenOptions are the provisional values the cell host passes (08
// section 8.5); the benchmarks record the values finally used.
var DefaultCellOpenOptions = OpenOptions{
	MaxOpenConns:           32,
	CacheSizeKiB:           8 * 1024,
	WALAutocheckpointPages: 1000,
}

// OpenWithOptions is Open with per-store resource caps; see OpenOptions.
func OpenWithOptions(ctx context.Context, path string, opts OpenOptions) (*Store, error) {
	if opts.MaxOpenConns < 0 || opts.CacheSizeKiB < 0 || opts.WALAutocheckpointPages < 0 {
		return nil, fmt.Errorf("store: open %s: negative open option", path)
	}
	// The database holds the hashes of every bearer credential and hook
	// token and the whole message log, so it must never be readable by other
	// local users. Doing this before SQLite touches the file also fixes the
	// mode its -wal and -shm siblings are created with.
	if err := securePermissions(path); err != nil {
		return nil, err
	}

	// journal_mode is persistent but the other pragmas are per-connection,
	// so they are set in the DSN to cover every pooled connection.
	// secure_delete zeroes freed pages so a dropped or deleted secret does
	// not linger in the file.
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=secure_delete(1)"
	if opts.CacheSizeKiB > 0 {
		// A negative cache_size is a size in KiB rather than in pages.
		dsn += fmt.Sprintf("&_pragma=cache_size(-%d)", opts.CacheSizeKiB)
	}
	if opts.WALAutocheckpointPages > 0 {
		dsn += fmt.Sprintf("&_pragma=wal_autocheckpoint(%d)", opts.WALAutocheckpointPages)
	}

	driver := opts.Driver
	if driver == "" {
		driver = "sqlite"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// Keep connections warm across the 96-request auth bursts seen in #3043.
	// Larger bursts can still open more connections without retaining them all.
	// BenchmarkBearerAuthBurst ran without -race. Each result is the median
	// of 5 runs of 20 bursts after one warm-up burst.
	// requests    p50 ms before → after    p99 ms before → after    opens/burst before → after
	//       32                54.9 → 3.5                73.0 → 6.9                    33.0 → 0
	//       96               206.0 → 8.0              292.7 → 19.0                   109.2 → 0
	//      256             807.0 → 249.5            1745.3 → 393.5               332.4 → 145.9
	db.SetMaxIdleConns(96)
	if opts.MaxOpenConns > 0 {
		db.SetMaxOpenConns(opts.MaxOpenConns)
	}
	// Five seconds after a 96-request burst, caps of 2 and 96 used 59.8 and
	// 101.5 MiB RSS and 4.0 and 4.4 MiB Go HeapInuse, respectively (Linux,
	// median of five fresh BenchmarkBearerAuthBurstMemory processes).
	// One minute keeps back-to-back bursts warm and releases their SQLite
	// caches during quiet periods.
	db.SetConnMaxIdleTime(time.Minute)

	s := &Store{db: db, avatarAttemptSlot: make(chan struct{}, 1), writeTurn: newWriteTurn(), writeTurnWait: writeTurnWait}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	// The approval gate self-check (issue #2672): refuse to start while any
	// table refers to approvals outside the gate registry and its allowlist.
	if err := s.CheckApprovalGateCoverage(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Guests are removed for now (issue #1005): a database whose settings
	// still admit them is opened with them off, audited, or not at all.
	if changed, err := s.NormalizeGuestSettings(ctx); err != nil {
		_ = db.Close()
		return nil, err
	} else if changed {
		slog.Info("store: guests are removed for now; the joining settings that admitted them are turned off (a bare address open to both now offers accounts only)")
	}
	return s, nil
}

// securePermissions creates the database file with mode 0600 if it does not
// exist, and tightens it and its -wal/-shm siblings to 0600 if they are
// accessible to group or others. A tightening is reported in exactly one log
// line; a file that is already private logs nothing.
//
// path is a filesystem path, not a SQLite URI. Each file is inspected and
// changed through one open handle, so what is checked is what is changed: a
// name swapped for something else between the two steps cannot redirect the
// chmod. Only a regular file is touched.
func securePermissions(path string) error {
	// File modes do not protect a database in a directory every user can
	// write to: anyone could replace the files outright. That is the
	// operator's arrangement to fix, so it is reported rather than refused.
	// Only world-writable is flagged. Group-writable is the normal result of
	// a umask of 002 where each user has a private group, and warning about
	// it on every start would teach operators to ignore the line.
	if info, err := os.Stat(filepath.Dir(path)); err == nil && info.Mode().Perm()&0o002 != 0 { // #nosec G703 -- operator-configured data directory
		slog.Warn("store: the data directory is writable by other users, who could replace the database; restrict it to its owner",
			"dir", filepath.Dir(path), "mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	}
	var tightened []string
	for i, p := range []string{path, path + "-wal", path + "-shm"} {
		flags := os.O_RDWR
		if i == 0 {
			flags |= os.O_CREATE // only the database itself is created here
		}
		was, changed, err := restrictToOwner(p, flags)
		if err != nil {
			return err
		}
		if changed {
			tightened = append(tightened, fmt.Sprintf("%s (was %04o)", p, was))
		}
	}
	if len(tightened) > 0 {
		slog.Warn("store: database files were readable by other users; restricted to owner only (0600)", "files", tightened)
	}
	return nil
}

// restrictToOwner opens p, and if it is a regular file with any group or
// other permission bit set, makes it 0600. It reports the previous mode and
// whether it changed anything. A missing file is not an error.
func restrictToOwner(p string, flags int) (was os.FileMode, changed bool, err error) {
	f, err := os.OpenFile(p, flags, 0o600) // #nosec G304,G703 -- operator-configured data directory
	if os.IsNotExist(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: open %s: %w", p, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("store: close %s: %w", p, cerr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return 0, false, fmt.Errorf("store: stat %s: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		return 0, false, fmt.Errorf("store: %s is not a regular file", p)
	}
	was = info.Mode().Perm()
	if was&0o077 == 0 {
		return was, false, nil
	}
	if err := f.Chmod(0o600); err != nil {
		return was, false, fmt.Errorf("store: restrict permissions of %s: %w", p, err)
	}
	return was, true, nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	return s.db.Close()
}

// Ping verifies the database is reachable, acquiring a connection from the
// pool. It is used by the server's health endpoint.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("store: ping: %w", err)
	}
	return nil
}

// migrate applies every migration past the database's current schema version,
// each in its own transaction, bumping PRAGMA user_version as it goes.
func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if version > len(namedMigrations) {
		return fmt.Errorf("store: database schema version %d is newer than this binary (max %d)", version, len(namedMigrations))
	}

	for i := version; i < len(namedMigrations); i++ {
		if err := s.applyMigration(ctx, i); err != nil {
			return fmt.Errorf("store: apply migration %d (%s): %w", i+1, namedMigrations[i].name, err)
		}
	}
	return s.truncateWAL(ctx)
}

// truncateWAL folds the write-ahead log into the database and truncates it.
// It runs on every start, not only after a migration. Migration 10 replaced
// plaintext hook tokens with hashes, and their old page images can sit in WAL
// frames long after the table is gone: secure_delete zeroes pages in the
// database file, not frames already written to the log. Tying the checkpoint
// to "just migrated" would skip it for good if the process died between the
// migration's commit and the checkpoint, so it is unconditional and cheap.
//
// The pragma reports a blocked checkpoint in its result row, not as an error.
// Another process holding the database open is the only cause at startup; it
// is logged rather than fatal, since the next start tries again.
func (s *Store) truncateWAL(ctx context.Context) error {
	var busy, logFrames, checkpointed int
	if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("store: checkpoint at startup: %w", err)
	}
	if busy != 0 {
		slog.Warn("store: could not truncate the write-ahead log at startup because another process has the database open; it will be retried on the next start")
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, i int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	m := namedMigrations[i]
	for _, stmt := range m.stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if step := migrationSteps[i+1]; step != nil {
		if err := step(ctx, tx); err != nil {
			return err
		}
	}
	// PRAGMA does not accept bound parameters; i+1 is a trusted integer.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
		return err
	}
	return tx.Commit()
}
