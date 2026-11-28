package store

// dmSequenceMigration is migration 58 (#2236). Message IDs exposed to clients
// are now sequence numbers within a conversation. The old IDs stay private as
// row keys for attachments, revisions, removals and the FTS index.
var dmSequenceMigration = []string{
	`ALTER TABLE direct_messages ADD COLUMN sequence INTEGER NOT NULL DEFAULT 1
		CHECK (typeof(sequence) = 'integer' AND sequence > 0)`,
	`DROP TRIGGER direct_messages_only_body_changes`,
	`WITH numbered AS (
		SELECT id, ROW_NUMBER() OVER (PARTITION BY conversation_id ORDER BY id) AS sequence
		FROM direct_messages
	)
	UPDATE direct_messages SET sequence = numbered.sequence FROM numbered WHERE direct_messages.id = numbered.id`,
	`CREATE UNIQUE INDEX direct_messages_by_sequence ON direct_messages (conversation_id, sequence)`,
	`CREATE TRIGGER direct_messages_only_body_changes BEFORE UPDATE ON direct_messages
WHEN NEW.id IS NOT OLD.id OR NEW.conversation_id IS NOT OLD.conversation_id
  OR NEW.sequence IS NOT OLD.sequence
  OR NEW.author_id IS NOT OLD.author_id OR NEW.created_at IS NOT OLD.created_at
  OR NEW.client_nonce IS NOT OLD.client_nonce
  OR NEW.revision <= OLD.revision
  OR EXISTS (SELECT 1 FROM direct_message_removals WHERE message_id = OLD.id)
BEGIN SELECT RAISE(ABORT, 'only the body, edited_at and revision of a message that stands may change, the revision only forward'); END`,
	// Translate the old read boundary within the pair, including tombstones.
	`UPDATE dm_read_marks SET last_read_id = COALESCE((
		SELECT sequence FROM direct_messages
		WHERE conversation_id = dm_read_marks.conversation_id AND id <= dm_read_marks.last_read_id
		ORDER BY id DESC LIMIT 1
	), 0)`,
}
