package store

// translationMigration is migration 72 (issue #2836, docs/design/
// chat-translation.md §4.1, §4.3).
//
//   - translation_detections: one detection per (kind, message, revision,
//     provider), shared by every target and every reader.
//   - translation_cache: one terminal outcome per (kind, message, revision,
//     target, provider): a translation, or unsupported_language, or failed
//     with its reason. A transient failure carries expires_at (the 24 h
//     recovery window, design §7); a deterministic outcome has none.
//
// No row of either names a reader: authorization is never cached, and every
// read re-runs the reader's visibility check. kind is channel or dm, because
// DM messages have their own id space; revision is the message's
// COALESCE(edited_at, created_at) in milliseconds, which only grows. Both
// tables are derived data: dropping them loses nothing but provider work.
//
//   - translation_preferences: one person's preference (design §6.1), with
//     the provider id whose disclosure they accepted and, for a hosted
//     provider, the one they opted in for (§5.2). Never audited: it is the
//     person's own.
//   - translation_state: the configured provider's id, the persisted
//     provider epoch (§4.5), and the operator's two switches. One row, made
//     on the first start with a provider.
//
// The triggers delete the affected cache rows in the transaction of the edit
// or the removal (§4.3), beside messages_fts_update, so a late provider result
// can find nothing to land beside: the conditional write (audience.go) checks
// the revision and the removal again before it inserts.
var translationMigration = []string{
	`CREATE TABLE translation_detections (
	kind         TEXT    NOT NULL CHECK (kind IN ('channel', 'dm')),
	message_id   INTEGER NOT NULL CHECK (message_id > 0),
	revision     INTEGER NOT NULL CHECK (revision > 0),
	provider_id  TEXT    NOT NULL,
	source_lang  TEXT    NOT NULL,
	confidence   INTEGER NOT NULL CHECK (confidence BETWEEN 0 AND 100),
	created_at   INTEGER NOT NULL,
	last_read_at INTEGER NOT NULL,
	PRIMARY KEY (kind, message_id, revision, provider_id)
) WITHOUT ROWID`,
	`CREATE INDEX translation_detections_lru ON translation_detections (last_read_at)`,
	`CREATE TABLE translation_cache (
	kind         TEXT    NOT NULL CHECK (kind IN ('channel', 'dm')),
	message_id   INTEGER NOT NULL CHECK (message_id > 0),
	revision     INTEGER NOT NULL CHECK (revision > 0),
	target_lang  TEXT    NOT NULL,
	provider_id  TEXT    NOT NULL,
	state        TEXT    NOT NULL CHECK (state IN ('translated', 'unsupported_language', 'failed')),
	reason       TEXT,
	parts_json   TEXT,
	expires_at   INTEGER,
	created_at   INTEGER NOT NULL,
	last_read_at INTEGER NOT NULL,
	PRIMARY KEY (kind, message_id, revision, target_lang, provider_id),
	CHECK ((state = 'translated') = (parts_json IS NOT NULL)),
	CHECK ((state = 'failed') = (reason IS NOT NULL))
) WITHOUT ROWID`,
	`CREATE INDEX translation_cache_lru ON translation_cache (last_read_at)`,
	`CREATE TABLE translation_preferences (
	principal_id               INTEGER PRIMARY KEY REFERENCES principals (id),
	target                     TEXT    NOT NULL,
	auto                       INTEGER NOT NULL CHECK (auto IN (0, 1)),
	never_translate            TEXT    NOT NULL CHECK (json_valid(never_translate)),
	disclosure_ack_provider_id TEXT,
	hosted_opt_in_provider_id  TEXT,
	updated_at                 INTEGER NOT NULL
)`,
	`CREATE TABLE translation_state (
	id             INTEGER PRIMARY KEY CHECK (id = 1),
	provider_id    TEXT    NOT NULL,
	provider_epoch INTEGER NOT NULL CHECK (provider_epoch >= 1),
	enabled        INTEGER NOT NULL CHECK (enabled IN (0, 1)),
	hosted_private INTEGER NOT NULL CHECK (hosted_private IN (0, 1)),
	updated_at     INTEGER NOT NULL
)`,
	// An edit: rows of every other revision of the message go.
	`CREATE TRIGGER translation_channel_edit AFTER UPDATE OF edited_at ON messages
BEGIN
	DELETE FROM translation_cache WHERE kind = 'channel' AND message_id = NEW.id AND revision <> NEW.edited_at;
	DELETE FROM translation_detections WHERE kind = 'channel' AND message_id = NEW.id AND revision <> NEW.edited_at;
END`,
	// A removal: every row of the message goes.
	`CREATE TRIGGER translation_channel_removal AFTER INSERT ON message_removals
BEGIN
	DELETE FROM translation_cache WHERE kind = 'channel' AND message_id = NEW.message_id;
	DELETE FROM translation_detections WHERE kind = 'channel' AND message_id = NEW.message_id;
END`,
	`CREATE TRIGGER translation_dm_edit AFTER UPDATE OF edited_at ON direct_messages
BEGIN
	DELETE FROM translation_cache WHERE kind = 'dm' AND message_id = NEW.id AND revision <> NEW.edited_at;
	DELETE FROM translation_detections WHERE kind = 'dm' AND message_id = NEW.id AND revision <> NEW.edited_at;
END`,
	`CREATE TRIGGER translation_dm_removal AFTER INSERT ON direct_message_removals
BEGIN
	DELETE FROM translation_cache WHERE kind = 'dm' AND message_id = NEW.message_id;
	DELETE FROM translation_detections WHERE kind = 'dm' AND message_id = NEW.message_id;
END`,
}
