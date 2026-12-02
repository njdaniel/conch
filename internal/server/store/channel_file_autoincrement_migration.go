package store

// channelFileAutoincrementMigration is migration 62 (#2323). Channel file rows
// may expire before they are attached. AUTOINCREMENT keeps an expired row's id
// from being issued again, so the file_uploaded, file_attached and file_expired
// audit events with subject file:<id> always name one upload. The rebuild keeps
// every row and its id, and recreates the one partial index and the foreign
// keys exactly as migration 16 declared them; the table has no triggers.
var channelFileAutoincrementMigration = []string{
	`CREATE TABLE files_with_autoincrement (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id  INTEGER NOT NULL REFERENCES channels (id),
	uploader_id INTEGER NOT NULL REFERENCES principals (id),
	filename    TEXT    NOT NULL,
	media_type  TEXT    NOT NULL,
	size        INTEGER NOT NULL CHECK (size >= 0),
	sha256      TEXT    NOT NULL CHECK (length(sha256) = 64),
	created_at  INTEGER NOT NULL,
	message_id  INTEGER REFERENCES messages (id)
)`,
	`INSERT INTO files_with_autoincrement (id, channel_id, uploader_id, filename, media_type, size, sha256, created_at, message_id)
	SELECT id, channel_id, uploader_id, filename, media_type, size, sha256, created_at, message_id FROM files`,
	`DROP TABLE files`,
	`ALTER TABLE files_with_autoincrement RENAME TO files`,
	`CREATE INDEX files_by_message ON files (message_id) WHERE message_id IS NOT NULL`,
}
